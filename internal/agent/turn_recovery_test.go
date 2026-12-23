package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

type recoveryRead struct {
	fakeTool
	reads int
	steer func()
}

func (t *recoveryRead) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	t.reads++
	if t.steer != nil && t.reads == 10 {
		t.steer()
	}
	return "same observation", nil
}

func TestTurnRecoveryConcludesOnlyStalledReads(t *testing.T) {
	for _, variant := range []string{"stalled", "pagination", "steer", "provider-ignored", "cycle"} {
		t.Run(variant, func(t *testing.T) {
			total := 10
			if variant == "cycle" {
				total = 20
			}
			reg := tool.NewRegistry()
			rd := &recoveryRead{fakeTool: fakeTool{name: "read_file", readOnly: true}}
			reg.Add(rd)
			var turns []testutil.Turn
			for i := range total {
				offset := 0
				if variant == "pagination" {
					offset = i
				}
				if variant == "cycle" {
					offset = i % 2
				}
				turns = append(turns, testutil.Turn{ToolCalls: []provider.ToolCall{{
					ID: fmt.Sprint(i), Name: "read_file", Arguments: fmt.Sprintf(`{"path":"demo.txt","offset":%d}`, offset),
				}}})
			}
			final := testutil.Turn{Text: "Nothing new; could not complete the rest."}
			if variant == "provider-ignored" {
				final = testutil.Turn{ToolCalls: []provider.ToolCall{{ID: "not-allowed", Name: "read_file", Arguments: `{"path":"again.txt"}`}}}
			}
			m := testutil.NewMock("fixture", append(turns, final)...)
			a := New(m, reg, NewSession("fixture"), Options{MaxSteps: 25}, event.Discard)
			if variant == "steer" {
				rd.steer = func() { a.Steer("check a new input") }
			}
			err := a.Run(t.Context(), "inspect")
			if (err != nil) != (variant == "provider-ignored") {
				t.Fatalf("unexpected error: %v", err)
			}
			reqs := m.Requests()
			if len(reqs) != total+1 || rd.reads != total {
				t.Fatalf("reads=%d, requests=%d", rd.reads, len(reqs))
			}
			last := reqs[total]
			wrap := variant != "pagination" && variant != "steer"
			if (len(last.Tools) == 0) != wrap || strings.Contains(last.Messages[len(last.Messages)-1].Content, stalledRequest) != wrap {
				t.Fatal("wrap-up crossed a changed target or user steer, or was absent on stall")
			}
			for _, msg := range a.Session().Snapshot() {
				if strings.Contains(msg.Content, stalledRequest) {
					t.Fatal("transient guidance persisted as user input")
				}
			}
			if variant == "provider-ignored" && !strings.Contains(lastToolResult(a.Session(), "read_file"), "blocked:") {
				t.Fatal("unpaired tool call")
			}
		})
	}
}

type turnApproval struct {
	count       int
	allow       bool
	beforeReply func()
}

func (g *turnApproval) Approve(context.Context, string, string, json.RawMessage) (bool, bool, error) {
	g.count++
	if g.beforeReply != nil {
		g.beforeReply()
	}
	return g.allow, false, nil
}

func TestDeniedCommandIsNotAnExitCode(t *testing.T) {
	for _, name := range []string{"exec_command", "bash", "host_command"} {
		reg := tool.NewRegistry()
		var calls int32
		reg.Add(fakeTool{name: name, calls: &calls})
		gate := &stubGate{deny: map[string]bool{name: true}}
		a := New(nil, reg, NewSession("qa"), Options{Gate: gate}, event.Discard)
		result := a.executeOne(withCommandRefusals(t.Context()), provider.ToolCall{Name: name, Arguments: `{"command":"fixture"}`})
		if !result.blocked || calls != 0 || !strings.Contains(result.output, "denied by test policy") || !strings.Contains(result.output, "not run") || !strings.Contains(result.output, "another shell") {
			t.Fatalf("incorrect denial receipt: %q, calls=%d", result.output, calls)
		}
	}
}

func TestRefusalsRespectAuthorityAndWorkspace(t *testing.T) {
	reg := tool.NewRegistry()
	for _, name := range []string{"bash", "exec_command", "host_command"} {
		reg.Add(fakeTool{name: name})
	}
	root := t.TempDir()
	rules := permission.New("allow", nil, []string{"exec_command", "bash", "host_command"}, nil)
	rules.WorkspaceDir = root
	ask := new(turnApproval)
	gate := permission.NewGate(rules, ask)
	a := New(nil, reg, NewSession("qa"), Options{Gate: gate}, event.Discard)
	turn, cancel := context.WithCancel(withCommandRefusals(t.Context()))
	defer cancel()
	base := provider.ToolCall{Name: "exec_command", Arguments: `{"command":"fixture check"}`}
	run := func(ctx context.Context, dir string) toolOutcome {
		raw, _ := json.Marshal(map[string]string{"command": "fixture check", "workdir": dir})
		return a.executeOne(ctx, provider.ToolCall{Name: "exec_command", Arguments: string(raw)})
	}
	if !run(turn, "../not-local").blocked || ask.count != 0 {
		t.Fatal("invalid scope reached approval")
	}
	if !run(turn, root).blocked || ask.count != 1 {
		t.Fatal("corrected scope did not ask")
	}
	if !a.executeOne(turn, base).blocked || ask.count != 1 {
		t.Fatal("workspace alias bypassed refusal")
	}
	childCtx := carryCommandRefusals(t.Context(), turn)
	access := delegatedAccess{parent: a, permit: a.toolPermit(), child: permission.NewGate(rules, nil)}
	child := New(nil, reg, NewSession("child"), Options{Gate: access}, event.Discard)
	if !child.executeOne(childCtx, provider.ToolCall{Name: "bash", Arguments: base.Arguments}).blocked || ask.count != 1 {
		t.Fatal("task repeated denied parent command")
	}
	ask.allow = true
	if run(turn, "two").blocked || ask.count != 2 {
		t.Fatal("different directory did not ask")
	}
	if run(newCommandRefusals(turn), ".").blocked || ask.count != 3 {
		t.Fatal("user correction must ask again")
	}
	if !run(turn, ".").blocked || ask.count != 3 {
		t.Fatal("correction mutated original job")
	}
	a.RelaxApproval(permission.NewGate(rules, ask))
	if run(turn, ".").blocked || ask.count != 4 {
		t.Fatal("new policy was not consulted")
	}
	if !child.executeOne(childCtx, provider.ToolCall{Name: "exec_command", Arguments: `{"command":"other task"}`}).blocked || ask.count != 4 {
		t.Fatal("stale child asked")
	}
	cancel()
	if childCtx.Err() != nil {
		t.Fatal("background job inherited foreground cancellation")
	}
}

func TestDelegationRelaysOnlyEquivalentInteractiveAsk(t *testing.T) {
	root := t.TempDir()
	for _, mode := range []string{"approve", "decline", "revoked", "missing", "other-root", "parent-allow", "parent-bypass", "child-deny", "parent-deny"} {
		t.Run(mode, func(t *testing.T) {
			ask := &turnApproval{allow: mode != "decline"}
			rules := permission.New("allow", nil, []string{"exec_command"}, nil)
			rules.WorkspaceDir = root
			owner := permission.NewGate(rules, ask)
			child := permission.NewGate(rules, nil)
			switch mode {
			case "missing":
				owner.Approver = nil
			case "other-root":
				owner.Policy.WorkspaceDir = t.TempDir()
			case "parent-allow":
				owner.Policy.Ask = nil
			case "parent-bypass":
				owner.Bypass = true
			case "child-deny":
				child.Policy = permission.New("deny", nil, nil, []string{"exec_command"})
			case "parent-deny":
				owner.Policy = permission.New("deny", nil, nil, []string{"exec_command"})
			}
			a := New(nil, tool.NewRegistry(), NewSession("root"), Options{Gate: owner}, event.Discard)
			if mode == "revoked" {
				ask.beforeReply = func() { a.SetPlanMode(true) }
			}
			d := delegatedAccess{parent: a, permit: a.toolPermit(), child: child}
			ok, _, err := d.Check(t.Context(), "exec_command", json.RawMessage(`{"command":"fixture probe"}`), false)
			count := 0
			if mode == "approve" || mode == "decline" || mode == "revoked" {
				count = 1
			}
			if ok != (mode == "approve") || err != nil || ask.count != count {
				t.Fatalf("allow=%v err=%v asked=%d", ok, err, ask.count)
			}
		})
	}
}

func TestTurnDenialCannotChangeShell(t *testing.T) {
	ask := new(turnApproval)
	g := permission.NewGate(permission.New("allow", nil, []string{"exec_command"}, nil), ask)
	reg := tool.NewRegistry()
	for _, name := range []string{"exec_command", "host_command", "bash"} {
		reg.Add(fakeTool{name: name})
	}
	a := New(nil, reg, NewSession("fixture"), Options{Gate: g}, event.Discard)
	ctx := withCommandRefusals(t.Context())
	for _, name := range []string{"exec_command", "host_command", "bash"} {
		args := `{"command":"fixture action"}`
		if name == "exec_command" {
			args = `{"description":"different label","command":"  fixture action\n"}`
		}
		if o := a.executeOne(ctx, provider.ToolCall{Name: name, Arguments: args}); !o.blocked {
			t.Fatalf("rerouted through %s", name)
		}
	}
	if ask.count != 1 {
		t.Fatal("repeated approval request")
	}
	if a.executeOne(ctx, provider.ToolCall{Name: "bash", Arguments: `{"command":"different action"}`}).blocked {
		t.Fatal("blocked unrelated work")
	}
	fresh := withCommandRefusals(t.Context())
	if a.executeOne(fresh, provider.ToolCall{Name: "bash", Arguments: `{"command":"fixture action"}`}).blocked {
		t.Fatal("refusal leaked across turns")
	}
}

func TestUnavailableFileDoesNotBecomeNewWorkByPaging(t *testing.T) {
	for _, outcome := range []toolOutcome{
		{errMsg: "blocked by permission policy", blocked: true},
		{errMsg: "missing", pathMissing: true},
	} {
		var failures unchangedFailures
		var progress callProgress
		agent := new(Agent)
		for index, name := range []string{"one.txt", "./one.txt", "one.txt\t"} {
			raw, _ := json.Marshal(map[string]any{"path": name, "offset": index * 3, "limit": index + 1})
			failures.observe([]provider.ToolCall{{Name: "read_file", Arguments: string(raw)}}, []toolOutcome{outcome})
			if agent.shouldWrapUp(&progress, failures) != (index == 2) {
				t.Fatalf("unavailable page count=%d", failures.count)
			}
		}
		corrected := []provider.ToolCall{{Name: "read_file", Arguments: `{"path":"other.txt","offset":1}`}}
		failures.observe(corrected, []toolOutcome{outcome})
		if failures.count != 1 || agent.shouldWrapUp(&progress, failures) {
			t.Fatal("new path suppressed")
		}
		failures.observe(corrected, []toolOutcome{{output: "recovered"}})
		if failures.count != 0 || agent.shouldWrapUp(&progress, failures) {
			t.Fatal("successful read did not clear missing path")
		}
	}
	var progress unchangedFailures
	for page := range 12 {
		progress.observe([]provider.ToolCall{{Name: "read_file", Arguments: fmt.Sprintf(`{"path":"one.txt","offset":%d}`, page)}}, []toolOutcome{{errMsg: "invalid range"}})
	}
	if progress.count != 1 {
		t.Fatal("distinct range errors should preserve the requested page")
	}
}

func TestUnavailableReadRotationOnlyStopsWithoutProgress(t *testing.T) {
	var failures unchangedFailures
	var progress callProgress
	a := new(Agent)
	read := func(path string, out toolOutcome) bool {
		raw, _ := json.Marshal(map[string]any{"path": path})
		failures.observe([]provider.ToolCall{{Name: "read_file", Arguments: string(raw)}}, []toolOutcome{out})
		return a.shouldWrapUp(&progress, failures)
	}
	missing := toolOutcome{errMsg: "missing", pathMissing: true}
	denied := toolOutcome{errMsg: "blocked by permission policy", blocked: true}
	for i, path := range []string{"a.txt", "b.txt", "./a.txt", "c.txt", "d.txt", "a.txt"} {
		if read(path, denied) != (i == 5) {
			t.Fatalf("rotation at %d", i)
		}
	}
	if read("new.txt", denied) || read("a.txt", missing) || read("a.txt", missing) {
		t.Fatal("new name or changed failure treated as a loop")
	}
	read("ok.txt", toolOutcome{output: "progress"})
	for _, path := range []string{"a.txt", "a.txt", "b", "c", "d", "e", "f", "a.txt"} {
		if read(path, missing) {
			t.Fatal("progress or intervening distinct inputs did not expire stale evidence")
		}
	}
}

func TestUnavailableReadRegroupingAndMixedSuccess(t *testing.T) {
	var failures unchangedFailures
	denied := toolOutcome{errMsg: "blocked by permission policy", blocked: true}
	batch := func(paths ...string) bool {
		var calls []provider.ToolCall
		var out []toolOutcome
		for _, p := range paths {
			raw, _ := json.Marshal(map[string]string{"path": p})
			calls = append(calls, provider.ToolCall{Name: "read_file", Arguments: string(raw)})
			if p == "success" {
				out = append(out, toolOutcome{output: "content"})
			} else {
				out = append(out, denied)
			}
		}
		failures.observe(calls, out)
		return failures.revisited
	}
	if batch("a", "a", "./a") || batch("b", "a") || !batch("a", "c") {
		t.Fatal("the same denied target in three batches should stop, independent of order and duplicate entries")
	}
	if batch("a", "success") || batch("a") || batch("b", "a") {
		t.Fatal("mixed success must reset the whole window")
	}
}

func TestTurnFailureCaptionIsNotNewWork(t *testing.T) {
	var u unchangedFailures
	calls := []provider.ToolCall{{Name: "exec_command"}}
	out := []toolOutcome{{errMsg: "missing runtime"}}
	for i := range 8 {
		calls[0].Arguments = fmt.Sprintf(`{"description":"try %d","command":"tool --version","workdir":"one"}`, i)
		u.observe(calls, out)
	}
	if u.count != 8 {
		t.Fatal("same failure hidden behind a new caption")
	}
	calls[0].Arguments = `{"command":"tool --version","workdir":"two"}`
	u.observe(calls, out)
	if u.count != 1 {
		t.Fatal("changed working directory did not reset the retry count")
	}
}

func TestTurnFailureRetriesRespectTargets(t *testing.T) {
	var u unchangedFailures
	var p callProgress
	a := &Agent{}
	calls := []provider.ToolCall{{Name: "read_file", Arguments: `{"path":"same"}`}}
	out := []toolOutcome{{errMsg: "not found"}}
	for i := range 8 {
		calls[0].ID = fmt.Sprint(i)
		u.observe(calls, out)
		if a.shouldWrapUp(&p, u) != (i == 7) {
			t.Fatal("incorrect threshold")
		}
	}
	calls[0].Arguments = `{"path":"corrected"}`
	u.observe(calls, out)
	if a.shouldWrapUp(&p, u) {
		t.Fatal("corrected path was mistaken for a retry")
	}
	calls[0].Name = "job_output"
	for range 20 {
		u.observe(calls, out)
	}
	if a.shouldWrapUp(&p, u) {
		t.Fatal("command polling was mistaken for a retry")
	}
}
