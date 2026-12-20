package hosttools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

type runtimeSample struct {
	language, setup, use, fresh, fail, crash, block, increment, noisy string
}

var runtimeSamples = []runtimeSample{
	{
		language:  "python",
		setup:     "import os, math\nfrom collections import deque\nassert 'ORCA_TEST_SECRET' not in os.environ\nitems=deque([math.isqrt(16)])\nvars['second']='two'\ncount=0",
		use:       "items.append(math.isqrt(25))\nprint(vars['first'],vars['second'],sum(items))",
		fresh:     "print(int('items' not in globals() and not vars))",
		fail:      "raise ValueError('synthetic-error')",
		crash:     "import os\nos._exit(17)",
		block:     "import time\nopen('started','w').close()\ntime.sleep(30)",
		increment: "count+=1\nprint(count)",
		noisy:     "print('\\u6d4b'*400000)\nprint('__VARS__test',file=sys.stderr)",
	},
	{
		language:  "node",
		setup:     "const path=require('node:path'); if(process.env.ORCA_TEST_SECRET) throw Error('secret'); const items=new Set([4]); vars.second='two'; let count=0",
		use:       "items.add(Number(path.basename('/5'))); console.log(vars.first,vars.second,[...items].reduce((a,b)=>a+b))",
		fresh:     "console.log(Number(typeof items==='undefined' && !Object.keys(vars).length))",
		fail:      "throw Error('synthetic-error')",
		crash:     "process.exit(17)",
		block:     "require('node:fs').writeFileSync('started',''); new Promise(r=>setTimeout(r,30000))",
		increment: "console.log(++count)",
		noisy:     "console.log('\\u6d4b'.repeat(400000)); console.error('__VARS__test')",
	},
}

func runtimeFixture(t *testing.T, sample runtimeSample) (*RuntimeManager, tool.Tool) {
	t.Helper()
	m := NewRuntimeManager(t.TempDir())
	t.Cleanup(func() { _ = m.Close() })
	return m, runtimeItem(t, m, sample)
}

func runtimeItem(t *testing.T, m *RuntimeManager, sample runtimeSample) tool.Tool {
	t.Helper()
	local, err := discoverPrograms(t.Context(), m.workDir)
	if err != nil {
		t.Fatal(err)
	}
	if local.find(t.Context(), sample.language) == "" {
		t.Skipf("no local %s runtime", sample.language)
	}
	for _, item := range m.Tools() {
		if item.Name() == sample.language+"_repl_exec" {
			return item
		}
	}
	t.Fatal("runtime not registered")
	return nil
}

func submit(ctx context.Context, item tool.Tool, in replInput) (string, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return "", err
	}
	return item.Execute(ctx, raw)
}

func checkREPL(t *testing.T, ctx context.Context, item tool.Tool, in replInput, want string) {
	t.Helper()
	got, err := submit(ctx, item, in)
	if err != nil || got != want {
		t.Fatalf("%s: got %.256q, %v; want %q", item.Name(), got, err, want)
	}
}

func TestRuntimePersistenceAndReset(t *testing.T) {
	for _, sample := range runtimeSamples {
		t.Run(sample.language, func(t *testing.T) {
			t.Setenv("ORCA_TEST_SECRET", "synthetic-only")
			t.Setenv("NODE_OPTIONS", "--require=./forbidden-startup-script.js")
			t.Setenv("PYTHONHOME", t.TempDir())
			m, item := runtimeFixture(t, sample)
			ctx := agent.WithParentSession(t.Context(), "session-A")
			checkREPL(t, ctx, item, replInput{Code: sample.setup, Vars: map[string]string{"first": "one"}}, "Execution completed with no output.")
			checkREPL(t, agent.WithParentSession(t.Context(), "session-B"), item, replInput{Code: sample.fresh}, "1")
			checkREPL(t, ctx, item, replInput{Code: sample.use}, "one two 9")
			if _, err := submit(ctx, item, replInput{Code: sample.fail}); err == nil || !strings.Contains(err.Error(), "synthetic-error") {
				t.Fatalf("missing exception: %v", err)
			}
			out, err := submit(ctx, item, replInput{Code: sample.noisy})
			wantLarge := strings.Repeat("\u6d4b", maxREPLStream/3) + replTruncation + "\nstderr:\n__VARS__test"
			if err != nil || out != wantLarge {
				t.Fatalf("lost output framing: %d bytes, %v", len(out), err)
			}
			want := "\u6d4b\u8bd5 two 9"
			if sample.language == "python" {
				want = "\u6d4b\u8bd5 two 14"
			}
			checkREPL(t, ctx, item, replInput{Code: sample.use, Vars: map[string]string{"first": "\u6d4b\u8bd5"}}, want)
			checkREPL(t, ctx, item, replInput{Reset: true, Code: sample.fresh}, "1")
			checkREPL(t, ctx, item, replInput{Reset: true}, "Interpreter reset.")
			checkREPL(t, ctx, item, replInput{Code: sample.fresh}, "1")
			m.Reset()
			if len(m.slots) != 0 {
				t.Error("manager reset leaked slots")
			}
		})
	}
}

func TestRuntimeWorkspaceReplaced(t *testing.T) {
	for _, sample := range runtimeSamples {
		t.Run(sample.language, func(t *testing.T) {
			m, item := runtimeFixture(t, sample)
			ctx := WithRuntimeScope(t.Context(), "same-session", "same-policy")
			// Release the Windows current-directory lock without leaving the test tree.
			leave := "\nos.chdir('..')"
			if sample.language == "node" {
				leave = "\nprocess.chdir('..')"
			}
			checkREPL(t, ctx, item, replInput{Code: sample.setup + leave}, "Execution completed with no output.")
			old := m.slots[interpreterKey{"same-session", sample.language}].process
			if err := os.Rename(m.workDir, filepath.Join(t.TempDir(), "previous")); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(m.workDir, 0700); err != nil {
				t.Fatal(err)
			}
			for _, reset := range []bool{false, true} {
				out, err := submit(ctx, item, replInput{Code: sample.fresh, Reset: reset})
				if err == nil || !strings.Contains(err.Error(), "workspace") || out != "" || !old.exited() {
					t.Fatalf("submission crossed workspace replacement (reset=%v): %q, %v", reset, out, err)
				}
			}
			reopened := NewRuntimeManager(m.workDir)
			defer reopened.Close()
			checkREPL(t, ctx, runtimeItem(t, reopened, sample), replInput{Code: sample.fresh}, "1")
		})
	}
}

func TestRuntimeSwitchLanguageAndScope(t *testing.T) {
	py, js := runtimeSamples[0], runtimeSamples[1]
	m, python := runtimeFixture(t, py)
	node := runtimeItem(t, m, js)
	ctx := WithRuntimeScope(t.Context(), "shared", "before")
	checkREPL(t, ctx, python, replInput{Code: py.setup}, "Execution completed with no output.")
	checkREPL(t, ctx, node, replInput{Code: js.setup}, "Execution completed with no output.")
	checkREPL(t, ctx, python, replInput{Code: py.increment}, "1")
	checkREPL(t, ctx, node, replInput{Reset: true, Code: js.fresh}, "1")
	checkREPL(t, ctx, python, replInput{Code: py.increment}, "2")
	checkREPL(t, ctx, node, replInput{Code: js.setup}, "Execution completed with no output.")
	changed := WithRuntimeScope(ctx, "shared", "after")
	checkREPL(t, changed, node, replInput{Code: js.fresh}, "1")
	// Switching policy in Node must retire Python even if its next call
	// comes back with the original policy identity.
	checkREPL(t, ctx, python, replInput{Code: py.fresh}, "1")
}

func TestRuntimeScopeAndExit(t *testing.T) {
	for _, sample := range runtimeSamples {
		t.Run(sample.language, func(t *testing.T) {
			m, item := runtimeFixture(t, sample)
			ctx := WithRuntimeScope(t.Context(), "shared", "epoch1")
			checkREPL(t, ctx, item, replInput{Code: sample.setup}, "Execution completed with no output.")
			checkREPL(t, WithRuntimeScope(t.Context(), "shared", "epoch2"), item, replInput{Code: sample.fresh}, "1")
			checkREPL(t, ctx, item, replInput{Code: sample.fresh}, "1")
			checkREPL(t, ctx, item, replInput{Code: sample.setup}, "Execution completed with no output.")
			if _, err := submit(ctx, item, replInput{Code: sample.crash}); err == nil || !strings.Contains(err.Error(), "reset") {
				t.Fatalf("exit: %v", err)
			}
			checkREPL(t, ctx, item, replInput{Code: sample.fresh}, "1")
			if err := m.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := submit(ctx, item, replInput{Code: sample.fresh}); err == nil {
				t.Fatal("closed runtime accepted work")
			}
		})
	}
}

func TestRuntimeConcurrentUpdates(t *testing.T) {
	for _, sample := range runtimeSamples {
		t.Run(sample.language, func(t *testing.T) {
			_, item := runtimeFixture(t, sample)
			checkREPL(t, t.Context(), item, replInput{Code: sample.setup}, "Execution completed with no output.")
			var wg sync.WaitGroup
			const n = 12
			results := make(chan string, n)
			for range n {
				wg.Go(func() {
					got, err := submit(t.Context(), item, replInput{Code: sample.increment})
					if err != nil {
						t.Error(err)
						return
					}
					results <- got
				})
			}
			wg.Wait()
			close(results)
			seen := map[string]bool{}
			for v := range results {
				seen[v] = true
			}
			for i := 1; i <= n; i++ {
				if !seen[strconv.Itoa(i)] {
					t.Fatalf("lost update %d: %v", i, seen)
				}
			}
		})
	}
}

func TestRuntimeCancellationAndTimeout(t *testing.T) {
	for _, sample := range runtimeSamples {
		t.Run(sample.language, func(t *testing.T) {
			m, item := runtimeFixture(t, sample)
			checkREPL(t, t.Context(), item, replInput{Code: sample.setup}, "Execution completed with no output.")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { _, err := submit(ctx, item, replInput{Code: sample.block}); done <- err }()
			deadline := time.After(5 * time.Second)
			for {
				if _, err := os.Stat(filepath.Join(m.workDir, "started")); err == nil {
					break
				}
				select {
				case <-deadline:
					t.Fatal("no startup marker")
				case err := <-done:
					t.Fatalf("ended before cancellation: %v", err)
				case <-time.After(10 * time.Millisecond):
				}
			}
			wait, stop := context.WithTimeout(t.Context(), 50*time.Millisecond)
			defer stop()
			if _, err := submit(wait, item, replInput{Code: sample.increment}); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("queued call: %v", err)
			}
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("active call: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("cancel did not reap process")
			}
			checkREPL(t, t.Context(), item, replInput{Code: sample.fresh}, "1")
			if _, err := submit(t.Context(), item, replInput{Code: sample.block, TimeoutSeconds: 1}); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("timeout: %v", err)
			}
			checkREPL(t, t.Context(), item, replInput{Code: sample.fresh}, "1")
		})
	}
}

func awaitRuntime(t *testing.T, ready func() bool) {
	t.Helper()
	end := time.Now().Add(8 * time.Second)
	for !ready() {
		if time.Now().After(end) {
			t.Fatal("runtime condition timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRuntimeInterruptsActiveAndQueued(t *testing.T) {
	for _, sample := range runtimeSamples {
		for _, boundary := range []string{"close", "reset"} {
			t.Run(sample.language+"/"+boundary, func(t *testing.T) {
				m, item := runtimeFixture(t, sample)
				checkREPL(t, t.Context(), item, replInput{Code: sample.setup}, "Execution completed with no output.")
				key := interpreterKey{"", sample.language}
				p := m.slots[key].process
				done := make(chan error, 2)
				run := func(code string) { _, err := submit(t.Context(), item, replInput{Code: code}); done <- err }
				go run(sample.block)
				awaitRuntime(t, func() bool {
					_, err := os.Stat(filepath.Join(m.workDir, "started"))
					return err == nil
				})
				go run(sample.increment)
				awaitRuntime(t, func() bool {
					m.mu.Lock()
					defer m.mu.Unlock()
					slot := m.slots[key]
					return slot != nil && slot.users == 2
				})
				if boundary == "reset" {
					checkREPL(t, t.Context(), item, replInput{Reset: true}, "Interpreter reset.")
				} else if err := m.Close(); err != nil {
					t.Fatal(err)
				}
				if !p.exited() {
					t.Error("returned before process was reaped")
				}
				for range 2 {
					select {
					case err := <-done:
						if !errors.Is(err, context.Canceled) {
							t.Fatalf("unexpected completion: %v", err)
						}
					case <-time.After(5 * time.Second):
						t.Fatal("call did not return")
					}
				}
			})
		}
	}
}

func TestRuntimeIdleAndWorkingDirectory(t *testing.T) {
	for _, sample := range runtimeSamples {
		t.Run(sample.language, func(t *testing.T) {
			m, item := runtimeFixture(t, sample)
			if err := os.Mkdir(filepath.Join(m.workDir, "child"), 0755); err != nil {
				t.Fatal(err)
			}
			change, check := "import os; os.chdir('child')", "print(int(os.path.isdir('child')))"
			if sample.language == "node" {
				change = "process.chdir('child')"
				check = "console.log(Number(require('node:fs').existsSync('child')))"
			}
			checkREPL(t, t.Context(), item, replInput{Code: change}, "Execution completed with no output.")
			p := m.slots[interpreterKey{"", sample.language}].process
			m.mu.Lock()
			m.idle = 100 * time.Millisecond
			m.mu.Unlock()
			checkREPL(t, t.Context(), item, replInput{Code: check}, "1")
			awaitRuntime(t, func() bool {
				m.mu.Lock()
				defer m.mu.Unlock()
				return len(m.slots) == 0 && p.exited()
			})
		})
	}
}

func TestRuntimeExistingToolsManager(t *testing.T) {
	host := Tools(t.TempDir())
	m := RuntimeManagerFromTools(host)
	if m == nil {
		t.Fatal("host tools have no runtime owner")
	}
	defer m.Close()
	if RuntimeManagerFromTools(nil) != nil {
		t.Error("unregistered runtime allocated")
	}
	for _, item := range m.Tools() {
		if RuntimeManagerFromTools([]tool.Tool{item}) != m {
			t.Error("different REPL owners")
		}
	}
}

func TestRuntimeInputAndToolContract(t *testing.T) {
	m := NewRuntimeManager(t.TempDir())
	defer m.Close()
	for _, item := range m.Tools() {
		if item.ReadOnly() || !json.Valid(item.Schema()) {
			t.Fatalf("bad schema or approval class: %s", item.Name())
		}
		for _, bad := range []string{
			"{", "{}", `{"vars":{"x":1}}`, `{"code":"x","timeout_seconds":601}`, `{"code":"x","timeout_seconds":-1}`,
			`{"code":"x","session":"spoof"}`, `{"reset":true,"permission":"spoof"}`, `{"reset":true} {}`,
			strings.Repeat(" ", maxREPLInput+1),
		} {
			if _, err := item.Execute(t.Context(), json.RawMessage(bad)); err == nil {
				t.Error("accepted invalid request")
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := submit(ctx, item, replInput{Code: "x"}); !errors.Is(err, context.Canceled) {
			t.Errorf("pre-cancel: %v", err)
		}
		if len(m.slots) != 0 {
			t.Error("invalid work created a slot")
		}
	}
}

type runtimeGate struct{ id int }

func (*runtimeGate) Check(context.Context, string, json.RawMessage, bool) (bool, string, error) {
	panic("REPL must not request a second approval")
}

type runtimeSliceGate []string

func (runtimeSliceGate) Check(context.Context, string, json.RawMessage, bool) (bool, string, error) {
	panic("REPL must not request a second approval")
}

func TestRuntimeBoundAuthority(t *testing.T) {
	if (runtimeScope{gate: runtimeSliceGate{"a"}}).sameAuthority(runtimeScope{gate: runtimeSliceGate{"a"}}) {
		t.Fatal("non-comparable gate allowed reuse")
	}
	for _, sample := range runtimeSamples {
		t.Run(sample.language, func(t *testing.T) {
			m, item := runtimeFixture(t, sample)
			parent := agent.WithParentSession(t.Context(), "bound")
			before, after := &runtimeGate{1}, &runtimeGate{2}
			ctx := m.BindContext(parent, item.Name(), before)
			checkREPL(t, ctx, item, replInput{Code: sample.setup}, "Execution completed with no output.")
			checkREPL(t, m.BindContext(parent, item.Name(), before), item, replInput{Code: sample.increment}, "1")
			checkREPL(t, m.BindContext(parent, item.Name(), after), item, replInput{Code: sample.fresh}, "1")
			checkREPL(t, m.BindContext(parent, item.Name(), before), item, replInput{Code: sample.fresh}, "1")
			m.Reset()
			if _, err := submit(ctx, item, replInput{Code: sample.fresh}); !errors.Is(err, context.Canceled) {
				t.Fatalf("stale bound request: %v", err)
			}
		})
	}
}

func TestRuntimeBoundedSlots(t *testing.T) {
	m := NewRuntimeManager(t.TempDir())
	defer m.Close()
	for i := range maxInterpreters {
		if _, err := m.reserve(t.Context(), interpreterKey{fmt.Sprint(i), "node"}, runtimeScope{}, replInput{}); err != nil {
			t.Fatal(err)
		}
	}
	checkREPL(t, t.Context(), nodeRepl{m}, replInput{Reset: true}, "Interpreter reset.")
	if _, err := m.reserve(t.Context(), interpreterKey{"extra", "node"}, runtimeScope{}, replInput{}); err == nil {
		t.Fatal("exceeded interpreter limit")
	}
}

func TestRuntimeSplitFences(t *testing.T) {
	var stream replStream
	done := stream.begin([]byte("abcdef"))
	for _, b := range []byte("abcde stdout\r\nabcdef1late") {
		_, _ = stream.Write([]byte{b})
	}
	select {
	case <-done:
	default:
		t.Fatal("missed split fence")
	}
	if out, failed := stream.finish(); !failed || out != "abcde stdout" {
		t.Fatalf("bad framing: %q failed=%v", out, failed)
	}
}
