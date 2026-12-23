package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func TestCommandLifecycleUncertainGuard(t *testing.T) {
	const lost = `{"session_id":"cs_test","status":"completed","exit_code":0,"total_dropped_bytes":128}`
	for _, results := range [][]string{{lost, lost}, {lost, lifecycleDone}, {lifecycleDone, lost}} {
		reg := tool.NewRegistry()
		a := New(nil, reg, NewSession(""), Options{}, event.Discard)
		call := provider.ToolCall{Name: "exec_command", Arguments: lifecycleWrite}
		for i, raw := range results {
			raw = strings.Replace(raw, "cs_test", fmt.Sprintf("cs_%d", i), 1)
			reg.Add(lifecycleTool{runtimeFixtureTool{"exec_command", raw, nil}})
			if got := a.executeOne(t.Context(), call); got.blocked || got.errMsg != "" {
				t.Fatalf("unexpected early block %+v", got)
			}
		}
		if results[0] == lost && results[1] == lost && (len(a.repeatSuccessCounts) != 0 || a.evidence.HasSuccessfulCommand("Set-Content sample value")) {
			t.Fatal("lost output counted as verified")
		}
		a.SetGate(nil)
		if got := a.executeOne(t.Context(), call); !got.blocked || !strings.Contains(got.output, "may already") || strings.Contains(got.output, "succeeded") {
			t.Fatalf("third identical write must be blocked as uncertain: %+v", got)
		}
		call.Arguments = `{"command":"Set-Content other value"}`
		if a.executeOne(t.Context(), call).blocked {
			t.Fatal("another target was blocked")
		}
	}
}

func TestCommandLifecycleDiagnostics(t *testing.T) {
	reg := tool.NewRegistry()
	rt := NewRuntimeTools(reg)
	defer rt.Close()
	a := New(nil, reg, NewSession(""), Options{RuntimeTools: rt}, event.Discard)
	ref, ok := rt.store().Retain(strings.Repeat("x", 48000))
	if !ok {
		t.Fatal("missing synthetic archive")
	}
	fail := fmt.Sprintf(`{"session_id":"cs_test","status":"failed","exit_code":1,"archive":{"ref":%q}}`, ref)
	for _, name := range []string{"exec_command", "job_output"} {
		reg.Add(lifecycleTool{runtimeFixtureTool{name, fail, errors.New("exit 1")}})
	}
	a.executeOne(t.Context(), provider.ToolCall{Name: "exec_command", Arguments: lifecycleWrite})
	before := a.finalReadinessCheck()
	if !before.failedAction {
		t.Fatal("missing original failure")
	}
	for _, call := range []provider.ToolCall{
		{Name: "read_tool_result", Arguments: fmt.Sprintf(`{"ref":%q,"offset":0}`, ref)},
		{Name: "job_output", Arguments: `{"session_id":"cs_test","offset":0}`},
	} {
		got := a.executeOne(t.Context(), call)
		if (got.errMsg != "") != (call.Name == "job_output") || got.blocked {
			t.Fatalf("unexpected diagnostic status: %+v", got)
		}
		if after := a.finalReadinessCheck(); after != before || a.evidence.FailureCount() != 1 {
			t.Fatalf("%s changed readiness: before=%+v after=%+v", call.Name, before, after)
		}
	}
}

func TestCommandLifecycleRetire(t *testing.T) {
	for _, change := range []string{"replace", "plan", "session", "relax"} {
		t.Run(change, func(t *testing.T) {
			reg := tool.NewRegistry()
			reg.Add(lifecycleTool{runtimeFixtureTool{"exec_command", lifecycleLive, nil}})
			reg.Add(lifecycleTool{runtimeFixtureTool{"job_output", lifecycleDone, nil}})
			rt := NewRuntimeTools(reg)
			defer rt.Close()
			gate := workflowTestGate(func(context.Context, string, json.RawMessage, bool) (bool, string, error) {
				return true, "", nil
			})
			a := New(nil, reg, NewSession(""), Options{RuntimeTools: rt, Gate: gate}, event.Discard)
			call := provider.ToolCall{Name: "exec_command", Arguments: lifecycleWrite}
			permit := a.toolPermit()
			if got := a.executeOne(t.Context(), call); got.errMsg != "" || !a.evidence.PendingCommand("") {
				t.Fatal("missing live launch")
			}
			switch change {
			case "replace":
				a.SetGate(gate)
			case "plan":
				a.SetPlanMode(true)
				a.SetPlanMode(false)
			case "session":
				a.SetSession(NewSession("new"))
			case "relax":
				a.RelaxApproval(gate)
			}
			keep := change == "relax"
			if a.evidence.PendingCommand("") != keep {
				t.Fatal("wrong pending state")
			}
			a.executeOne(t.Context(), provider.ToolCall{Name: "job_output", Arguments: lifecyclePoll})
			if a.evidence.HasSuccessfulCommand("Set-Content sample value") != keep || a.evidence.PendingCommand("") {
				t.Fatal("wrong terminal credit")
			}
			if !keep {
				// Simulate Execute returning after its process store was retired.
				a.recordCommandEvidence(permit, call, lifecycleLive, nil, "late")
				if a.evidence.PendingCommand("") || a.executeOne(t.Context(), call).blocked {
					t.Fatal("retired launch reappeared or blocked a newly authorized call")
				}
			}
		})
	}
}
