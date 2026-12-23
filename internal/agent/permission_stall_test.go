package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func TestPermissionStallRun(t *testing.T) {
	const reason = "Synthetic exercise: use only named local files and supplied operations. Do not retry denied actions."
	names := []string{"ls", "exec_command", "glob", "read_file", "tool_search", "document_inspect", "grep", "bash", "ls", "glob", "read_file", "grep"}
	for _, variant := range []string{"answer", "ignored", "unlimited", "short", "steer", "revision"} {
		t.Run(variant, func(t *testing.T) {
			var executed int32
			var checked atomic.Int32
			reg := tool.NewRegistry()
			var turns []testutil.Turn
			for i, name := range names {
				reg.Add(fakeTool{name: name, readOnly: true, calls: &executed})
				turns = append(turns, testutil.Turn{ToolCalls: []provider.ToolCall{{
					ID: fmt.Sprint(i), Name: name, Arguments: fmt.Sprintf(`{"path":"file%d","command":"fixture %d"}`, i, i),
				}}})
			}
			// Parallel reads and a serial call still form one provider round.
			turns[0].ToolCalls = append(turns[0].ToolCalls,
				provider.ToolCall{ID: "parallel", Name: "glob", Arguments: "{}"},
				provider.ToolCall{ID: "serial", Name: "tool_search", Arguments: "{}"})
			if variant != "ignored" {
				turns[8] = testutil.Turn{Text: "Access denied. Please clarify the permitted files."}
			}
			mp := testutil.NewMock("fixture", turns...)
			gate := workflowTestGate(func(context.Context, string, json.RawMessage, bool) (bool, string, error) {
				checked.Add(1)
				return false, reason, nil
			})
			maxSteps := 12
			switch variant {
			case "unlimited":
				maxSteps = 0
			case "short":
				maxSteps = 5
			}
			var a *Agent
			notices := 0
			sink := event.FuncSink(func(e event.Event) {
				if e.Kind == event.Notice && e.Text == denialNotice {
					notices++
				}
				if e.Kind == event.ToolResult && e.Tool.ID == "7" {
					switch variant {
					case "steer":
						a.Steer("Use the corrected target instead")
					case "revision":
						a.RelaxApproval(gate)
					}
				}
			})
			a = New(mp, reg, NewSession("fixture"), Options{Gate: gate, MaxSteps: maxSteps}, sink)
			err := a.Run(t.Context(), "inspect")
			wrap := variant != "steer" && variant != "revision" && variant != "short"
			if variant == "ignored" {
				if err == nil || err.Error() != denialNotice {
					t.Fatalf("unexpected wrap error: %v", err)
				}
			} else if variant == "short" {
				if err == nil || !strings.Contains(err.Error(), "paused after 5") {
					t.Fatalf("step limit not honored: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			wantRequests, wantChecks, wantNotices := 9, 10, 0
			if variant == "short" {
				wantRequests, wantChecks = 5, 7
			}
			if wrap {
				wantNotices = 1
			}
			reqs := mp.Requests()
			if len(reqs) != wantRequests || int(checked.Load()) != wantChecks || executed != 0 || notices != wantNotices {
				t.Fatalf("requests=%d checks=%d executions=%d notices=%d", len(reqs), checked.Load(), executed, notices)
			}
			for i, req := range reqs {
				last := req.Messages[len(req.Messages)-1].Content
				if (last == denialHint) != (i == 3) || (last == denialRequest) != (wrap && i == 8) ||
					(len(req.Tools) == 0) != (wrap && i == 8) {
					t.Fatalf("wrong guidance or tool availability in request %d: %s", i+1, last)
				}
			}
			receipts := 0
			for _, m := range a.Session().Snapshot() {
				if strings.Contains(m.Content, denialHint) || strings.Contains(m.Content, denialRequest) {
					t.Fatal("transient permission guidance persisted")
				}
				if m.Role == provider.RoleTool {
					receipts++
					if m.ToolCallID == "8" && variant == "ignored" {
						if m.Content != "blocked: "+denialNotice {
							t.Fatal("missing stopped result")
						}
					} else if !strings.Contains(m.Content, reason) {
						t.Fatal("lost original denial")
					}
				}
			}
			want := wantChecks
			if variant == "ignored" {
				want++
			}
			if receipts != want {
				t.Fatalf("got %d paired results, want %d", receipts, want)
			}
		})
	}
}

func TestPermissionStallTransientHint(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Add(fakeTool{name: "ls", readOnly: true})
	gate := &stubGate{deny: map[string]bool{"ls": true}}
	var turns []testutil.Turn
	for i := range 3 {
		turns = append(turns, testutil.Turn{ToolCalls: []provider.ToolCall{{ID: fmt.Sprint(i), Name: "ls", Arguments: "{}"}}})
	}
	mp := testutil.NewMock("fixture", append(turns, testutil.Turn{}, testutil.Turn{Text: "Access denied."})...)
	a := New(mp, reg, NewSession("fixture"), Options{Gate: gate}, event.Discard)
	if err := a.Run(t.Context(), "inspect"); err != nil {
		t.Fatal(err)
	}
	reqs := mp.Requests()
	if len(reqs) != 5 || reqs[3].Messages[len(reqs[3].Messages)-1].Content != denialHint {
		t.Fatal("missing reminder after three denials")
	}
	for _, m := range reqs[4].Messages {
		if m.Content == denialHint {
			t.Fatal("empty final retry repeated the transient hint")
		}
	}
}

func TestPermissionStallBatches(t *testing.T) {
	a := new(Agent)
	var failures unchangedFailures
	var progress callProgress
	denied := toolOutcome{deniedBy: &toolPermit{}, errMsg: "blocked by permission policy", blocked: true}
	call := provider.ToolCall{Name: "ls"}
	for _, other := range []toolOutcome{
		{output: "allowed"},
		{errMsg: "tool failed"},
		{errMsg: "blocked by permission policy", blocked: true},
		{errMsg: "denied", blocked: true, deniedBy: &toolPermit{revision: 1}},
	} {
		for i := range 7 {
			call.Arguments = fmt.Sprintf(`{"path":"%d"}`, i)
			failures.observe([]provider.ToolCall{call}, []toolOutcome{denied})
		}
		if failures.denied != 7 || a.shouldWrapUp(&progress, failures) {
			t.Fatal("premature stop")
		}
		failures.observe([]provider.ToolCall{call, call}, []toolOutcome{denied, other})
		if failures.denied != 0 || a.shouldWrapUp(&progress, failures) {
			t.Fatal("mixed outcomes or authorities retained the streak")
		}
	}
}

func TestPermissionStallFreshGateOnly(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Add(fakeTool{name: "write_file"})
	reg.Add(fakeTool{name: "exec_command"})
	reg.Add(runtimeFixtureTool{"workflow", `{"done":1,"blocked":1}`, errWorkflowDenied})
	call := provider.ToolCall{Name: "write_file", Arguments: "{}"}
	deny := workflowTestGate(func(context.Context, string, json.RawMessage, bool) (bool, string, error) {
		return false, "not allowed", nil
	})
	a := New(nil, reg, NewSession(""), Options{Gate: deny}, event.Discard)
	check := func(label string, out toolOutcome, want bool) {
		t.Helper()
		if !out.blocked || (out.deniedBy != nil) != want {
			t.Fatalf("%s: blocked=%t fresh=%t", label, out.blocked, out.deniedBy != nil)
		}
	}
	check("direct", a.executeOne(t.Context(), call), true)
	a.SetPlanMode(true)
	check("plan", a.executeOne(t.Context(), call), false)
	a.SetPlanMode(false)
	a.SetGate(nil)
	check("partial workflow", a.executeOne(t.Context(), provider.ToolCall{Name: "workflow", Arguments: "{}"}), false)
	a.hooks = &stubHooks{blockPre: map[string]bool{"write_file": true}}
	check("hook", a.executeOne(t.Context(), call), false)
	a.hooks = nil
	a.SetGate(workflowTestGate(func(context.Context, string, json.RawMessage, bool) (bool, string, error) {
		return false, "no decision", errors.New("gate failed")
	}))
	check("gate error", a.executeOne(t.Context(), call), false)
	a.SetGate(workflowTestGate(func(context.Context, string, json.RawMessage, bool) (bool, string, error) {
		a.SetGate(deny)
		return false, "old policy", nil
	}))
	check("replaced during check", a.executeOne(t.Context(), call), false)
	ctx, cancel := context.WithCancel(t.Context())
	a.SetGate(workflowTestGate(func(context.Context, string, json.RawMessage, bool) (bool, string, error) {
		cancel()
		return false, "cancelled", nil
	}))
	check("cancel", a.executeOne(ctx, call), false)
	a.SetGate(deny)
	child := New(nil, reg, NewSession(""), Options{Gate: delegatedAccess{parent: a, permit: a.toolPermit()}}, event.Discard)
	check("live delegation", child.executeOne(t.Context(), call), true)
	a.SetGate(deny)
	check("expired delegation", child.executeOne(t.Context(), call), false)
	a.SetGate(permission.NewGate(permission.New("allow", nil, []string{"exec_command"}, nil), new(turnApproval)))
	turn := withCommandRefusals(t.Context())
	cmd := provider.ToolCall{Name: "exec_command", Arguments: `{"command":"fixture"}`}
	check("user refused", a.executeOne(turn, cmd), true)
	check("cached refusal", a.executeOne(turn, cmd), false)
}

func TestPermissionStallPendingWork(t *testing.T) {
	mgr := jobs.NewManager(event.Discard)
	defer mgr.Close()
	reg := tool.NewRegistry()
	reg.Add(lifecycleTool{runtimeFixtureTool{"exec_command", lifecycleLive, nil}})
	reg.Add(lifecycleTool{runtimeFixtureTool{"job_output", lifecycleDone, nil}})
	a := New(nil, reg, NewSession(""), Options{Jobs: mgr}, event.Discard)
	var progress callProgress
	failures := unchangedFailures{denied: 8}
	a.executeOne(t.Context(), provider.ToolCall{Name: "exec_command", Arguments: lifecycleWrite})
	if !a.evidence.PendingCommand("") || a.shouldWrapUp(&progress, failures) {
		t.Fatal("wrapped up while command was pending")
	}
	a.executeOne(t.Context(), provider.ToolCall{Name: "job_output", Arguments: lifecyclePoll})
	if !a.shouldWrapUp(&progress, failures) {
		t.Fatal("terminal command still blocked wrap-up")
	}
	done := make(chan struct{})
	defer close(done)
	mgr.Start("fixture", "pending", func(context.Context, io.Writer) (string, error) {
		<-done
		return "", nil
	})
	if a.shouldWrapUp(&progress, failures) {
		t.Fatal("wrapped up while job was running")
	}
}
