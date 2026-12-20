package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/diff"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
)

type workflowTestGate func(context.Context, string, json.RawMessage, bool) (bool, string, error)

func (g workflowTestGate) Check(ctx context.Context, n string, args json.RawMessage, ro bool) (bool, string, error) {
	if g == nil {
		return true, "", nil
	}
	return g(ctx, n, args, ro)
}

type workflowFixture struct {
	w    *WorkflowTool
	a    *Agent
	root string
	dir  string
}

func newWorkflowFixture(t *testing.T, gate workflowTestGate, sink event.Sink) *workflowFixture {
	t.Helper()
	return workflowAt(t.TempDir(), t.TempDir(), gate, sink)
}

func workflowAt(root, dir string, gate workflowTestGate, sink event.Sink) *workflowFixture {
	reg := tool.NewRegistry()
	for _, b := range (builtin.Workspace{Dir: root}).Tools("read_file", "write_file", "edit_file", "multi_edit", "ls", "glob", "grep") {
		reg.Add(b)
	}
	w := NewWorkflowTool(reg, dir, root)
	reg.Add(w)
	if gate == nil {
		gate = func(context.Context, string, json.RawMessage, bool) (bool, string, error) { return true, "", nil }
	}
	a := New(nil, reg, NewSession("synthetic"), Options{Gate: gate}, sink)
	return &workflowFixture{w: w, a: a, root: root, dir: dir}
}

func (f *workflowFixture) execute(ctx context.Context, input string) (string, error) {
	ctx = withCallContext(ctx, "wf", f.a.sink, nil)
	return f.w.Execute(f.a.WithWorkflowContext(ctx), json.RawMessage(input))
}

func workflowSession() context.Context {
	return WithParentSession(context.Background(), "test-session")
}

func workflowFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func workflowWantFile(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Fatalf("file %s: %q %v; want %q", path, got, err, want)
	}
}

func TestWorkflowChainingApprovalAndEvidence(t *testing.T) {
	var gates []string
	var events []event.Event
	f := newWorkflowFixture(t, func(ctx context.Context, name string, args json.RawMessage, readOnly bool) (bool, string, error) {
		if readOnly != (name != "write_file" && name != "workflow") {
			t.Errorf("wrong gate mode: %s", name)
		}
		if name == "write_file" && !strings.Contains(string(args), "keep this") {
			t.Errorf("approval got unresolved arguments: %s", args)
		}
		gates = append(gates, name)
		return true, "", nil
	}, event.FuncSink(func(e event.Event) { events = append(events, e) }))
	src := filepath.Join(f.root, "a.txt")
	dst := filepath.Join(f.root, "result.txt")
	workflowFile(t, src, "not returned\nkeep this\nkeep too\n")
	workflowFile(t, dst, "before")
	var snapshots []string
	f.a.SetPreEditHook(func(ch diff.Change) {
		workflowWantFile(t, dst, "before")
		snapshots = append(snapshots, ch.Path)
	})
	input := `{"id":"chain","items":[{"id":"a","src":"a.txt","dst":"result.txt"}],"steps":[
        {"id":"source","tool":"read_file","args":{"path":{"$ref":"item.src"}},"select":{"contains":"keep","as":"first"}},
        {"id":"save","tool":"write_file","args":{"path":{"$ref":"item.dst"},"content":{"$ref":"source"}}},
        {"id":"verify","tool":"grep","args":{"path":{"$ref":"item.dst"},"pattern":"keep"},"select":{"as":"count"}}
    ],"return":["verify"]}`
	out := f.a.executeOne(f.a.WithWorkflowContext(workflowSession()), provider.ToolCall{ID: "wf", Name: "workflow", Arguments: input})
	if out.errMsg != "" || !strings.Contains(out.output, `"verify":1`) || strings.Contains(out.output, "keep") || strings.Contains(out.output, "not returned") {
		t.Fatalf("unexpected projection: %+v", out)
	}
	workflowWantFile(t, dst, "2\u2192keep this")
	if strings.Join(gates, ",") != "workflow,read_file,write_file,read_file,grep" || len(snapshots) != 1 || snapshots[0] != dst {
		t.Fatalf("gate or snapshot mismatch: %v %v", gates, snapshots)
	}
	if !f.a.evidence.HasSuccessfulWrite([]string{dst}) || !f.a.evidence.HasSuccessfulReadOrWrite([]string{src}) {
		t.Fatal("real inner tool receipts missing")
	}
	var starts, results, progress int
	for _, e := range events {
		switch e.Kind {
		case event.ToolDispatch, event.ToolResult:
			if e.Tool.ParentID != "wf" || !strings.HasPrefix(e.Tool.ID, "wf/a/") {
				t.Fatalf("bad child event: %+v", e.Tool)
			}
			if e.Kind == event.ToolDispatch {
				starts++
			} else {
				results++
			}
		case event.ToolProgress:
			if e.Tool.ID == "wf" {
				progress++
			}
		}
	}
	if starts != 4 || results != 4 || progress == 0 {
		t.Fatalf("incomplete lifecycle %d/%d/%d", starts, results, progress)
	}
}

func TestWorkflowDeniedIsNeverAutomaticallyRetried(t *testing.T) {
	var writes, snapshots int
	deny := true
	f := newWorkflowFixture(t, func(_ context.Context, name string, _ json.RawMessage, _ bool) (bool, string, error) {
		if name == "write_file" {
			writes++
			if deny {
				return false, "not now", nil
			}
		}
		return true, "", nil
	}, nil)
	f.a.SetPreEditHook(func(diff.Change) { snapshots++ })
	input := `{"id":"denied","retries":2,"steps":[{"id":"w","tool":"write_file","args":{"path":"test","content":"ok"}}]}`
	out, err := f.execute(workflowSession(), input)
	if err == nil || !strings.Contains(out, `"status":"blocked"`) || writes != 1 || snapshots != 0 {
		t.Fatalf("%q %v gate=%d snapshots=%d", out, err, writes, snapshots)
	}
	dst := filepath.Join(f.root, "test")
	if _, err := os.Stat(dst); !os.IsNotExist(err) || f.a.evidence.HasSuccessfulWrite([]string{dst}) {
		t.Fatal("denial changed state")
	}
	deny = false
	out, err = f.execute(workflowSession(), `{"resume":true,`+input[1:])
	if err != nil || writes != 2 || snapshots != 1 {
		t.Fatalf("fresh permission required: %q %v", out, err)
	}
	workflowWantFile(t, dst, "ok")
}

func TestWorkflowReadWavesAndCancellation(t *testing.T) {
	for _, serial := range []bool{false, true} {
		t.Run(fmt.Sprintf("serial_%t", serial), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(provider.WithSerialTaskTools(workflowSession(), serial), 5*time.Second)
			defer cancel()
			var active, peak, calls atomic.Int32
			want := int32(2)
			if serial {
				want = 1
			}
			var once sync.Once
			ready := make(chan struct{})
			f := newWorkflowFixture(t, func(ctx context.Context, name string, _ json.RawMessage, ro bool) (bool, string, error) {
				calls.Add(1)
				n := active.Add(1)
				defer active.Add(-1)
				for v := peak.Load(); n > v && !peak.CompareAndSwap(v, n); v = peak.Load() {
				}
				if n == want {
					once.Do(func() { close(ready) })
				}
				select {
				case <-ready:
					return true, "", nil
				case <-ctx.Done():
					return false, "timeout", ctx.Err()
				}
			}, nil)
			input := `{"parallel":2,"items":[{"id":"z"},{"id":"b"},{"id":"a"},{"id":"d"}],"steps":[{"id":"s","tool":"ls","args":{}}],"return":[]}`
			out, err := f.execute(ctx, input)
			if err != nil || peak.Load() != want || calls.Load() != 4 || strings.Contains(out, "results") || strings.Index(out, `"z"`) > strings.Index(out, `"a"`) {
				t.Fatalf("output=%s err=%v peak=%d calls=%d", out, err, peak.Load(), calls.Load())
			}
		})
	}
	ctx, cancel := context.WithCancel(workflowSession())
	defer cancel()
	var calls int
	f := newWorkflowFixture(t, func(_ context.Context, _ string, _ json.RawMessage, _ bool) (bool, string, error) {
		calls++
		cancel()
		return true, "", nil
	}, nil)
	input := `{"id":"stop","items":[{"id":"a"},{"id":"b"}],"steps":[{"id":"save","tool":"write_file","args":{"path":{"$ref":"item.id"},"content":"no"}}]}`
	if _, err := f.execute(ctx, input); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("cancellation: %v calls=%d", err, calls)
	}
	if files, err := os.ReadDir(f.root); err != nil || len(files) != 0 {
		t.Fatalf("cancelled call wrote files: %v %v", files, err)
	}
	if _, err := f.execute(ctx, input); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatal("cancelled request reached gate")
	}
}

func TestWorkflowReadRetryAndPartialFailure(t *testing.T) {
	var gates int
	var f *workflowFixture
	f = newWorkflowFixture(t, func(ctx context.Context, name string, args json.RawMessage, ro bool) (bool, string, error) {
		gates++
		if gates == 2 {
			workflowFile(t, filepath.Join(f.root, "retry"), "found")
		}
		return true, "", nil
	}, nil)
	input := `{"retries":1,"on_error":"continue","items":[{"id":"retry"},{"id":"missing"},{"id":"retryAgain","path":"retry"}],"steps":[{"id":"r","tool":"read_file","args":{"path":{"$ref":"item.id"}}}]}`
	workflowFile(t, filepath.Join(f.root, "retryAgain"), "last")
	out, err := f.execute(workflowSession(), input)
	if err == nil || gates != 5 || !strings.Contains(out, `"done":2`) || !strings.Contains(out, `"failed":1`) || !strings.Contains(out, "last") || !strings.Contains(out, "found") {
		t.Fatalf("retry and continue: %q %v, gates=%d", out, err, gates)
	}
}
