package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func plannerTestExecutor(t *testing.T, reg *tool.Registry) *Agent {
	t.Helper()
	rt := NewRuntimeTools(reg)
	t.Cleanup(rt.Close)
	api := &mockProvider{name: "executor", chunks: []provider.Chunk{{Type: provider.ChunkText, Text: "ok"}, {Type: provider.ChunkDone}}}
	return New(api, reg, NewSession("executor"), Options{RuntimeTools: rt}, nil)
}

func TestCoordinatorPrivateResults(t *testing.T) {
	for _, wide := range []bool{false, true} {
		t.Run(fmt.Sprintf("unfiltered=%v", wide), func(t *testing.T) {
			reg := tool.NewRegistry()
			reg.Add(coordinatorTestTool{name: "sample", readOnly: true, output: strings.Repeat("a", 24000) + "private-middle" + strings.Repeat("z", 24000)})
			exec := plannerTestExecutor(t, reg)
			reader := func(ref string) provider.ToolCall {
				return provider.ToolCall{ID: "page", Name: "read_tool_result", Arguments: fmt.Sprintf(`{"ref":%q,"search":"private-middle"}`, ref)}
			}
			findRef := regexp.MustCompile("tr_[a-f0-9]{32}").FindString
			big := provider.ToolCall{ID: "large", Name: "sample", Arguments: "{}"}
			execRef := findRef(exec.executeOne(t.Context(), big).output)
			if execRef == "" {
				t.Fatal("missing executor result")
			}
			tools, opts := PlannerToolRegistry(reg), Options{}
			if wide {
				// Even a caller passing the executor's raw options must not share
				// the store or its tool_search catalog with the planner.
				tools, opts.RuntimeTools = reg, exec.runtimeTools
			}
			plan := testutil.NewMock("planner")
			c := NewCoordinator(plan, NewSession("research"), nil, tools, opts, exec, 0, nil, nil)
			t.Cleanup(c.ResetPlanner)
			run := func(call provider.ToolCall) string {
				t.Helper()
				// An inaccessible reference can trigger one final-readiness retry.
				plan.Reset()
				plan.SetScript(testutil.Turn{ToolCalls: []provider.ToolCall{call}}, testutil.Turn{Text: "review findings"}, testutil.Turn{Text: "unavailable"})
				if err := c.Run(t.Context(), "analyze"); err != nil {
					t.Fatal(err)
				}
				req := plan.Requests()[1]
				for _, schema := range req.Tools {
					if schema.Name == "tool_search" {
						t.Error("inherited parent catalog")
					}
				}
				last := req.Messages[len(req.Messages)-1]
				if last.Role != provider.RoleTool {
					t.Fatalf("missing result for %s", call.ID)
				}
				return last.Content
			}
			if strings.Contains(run(reader(execRef)), "private-middle") {
				t.Error("planner read executor result")
			}
			planRef := findRef(run(big))
			if planRef == "" || !strings.Contains(run(reader(planRef)), "private-middle") {
				t.Fatal("planner cannot page its own output")
			}
			if got := exec.executeOne(t.Context(), reader(planRef)); got.errMsg == "" {
				t.Error("executor read planner result")
			}
			if got := exec.executeOne(t.Context(), reader(execRef)); got.errMsg != "" || !strings.Contains(got.output, "private-middle") {
				t.Error("planner reset live executor result")
			}
			oldReader, ok := c.state.agent.tools.Get("read_tool_result")
			if !ok {
				t.Fatal("missing planner reader")
			}
			c.ResetPlanner()
			if _, err := oldReader.Execute(t.Context(), json.RawMessage(reader(planRef).Arguments)); err == nil {
				t.Error("detached planner reader still active")
			}
			if got := exec.executeOne(t.Context(), reader(execRef)); got.errMsg != "" || !strings.Contains(got.output, "private-middle") {
				t.Error("explicit planner reset retired executor result")
			}
			if got := run(reader(planRef)); strings.Contains(got, "private-middle") {
				t.Error("planner reference was not retired")
			}
			planRef = findRef(run(big))
			if planRef == "" {
				t.Fatal("missing replacement planner result")
			}
			exec.SetSession(NewSession("executor"))
			if got := run(reader(planRef)); strings.Contains(got, "private-middle") {
				t.Error("previous planner result survived SetSession")
			}
		})
	}
}

func TestCoordinatorResetDuringPlanning(t *testing.T) {
	for _, duringExecution := range []bool{false, true} {
		t.Run(fmt.Sprintf("executing=%v", duringExecution), func(t *testing.T) {
			waiting := &taskScopeWaitingAdmission{
				taskScopeProvider: newTaskScopeProvider(t, taskScopeAnswer()),
				entered:           make(chan taskScopeRecord, 1),
				decision:          make(chan error, 1),
			}
			var p provider.Provider = waiting
			exec := plannerTestExecutor(t, tool.NewRegistry())
			if duringExecution {
				p = testutil.NewMock("planner", testutil.Turn{Text: "synthetic plan"})
				exec.prov = waiting
			}
			c := NewCoordinator(p, NewSession("planner"), nil, nil, Options{}, exec, 0, nil, nil)
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- c.Run(ctx, "waiting for admission") }()
			select {
			case <-waiting.entered:
			case <-ctx.Done():
				t.Fatal("provider admission not reached")
			}
			if err := c.Run(ctx, "overlapping turn"); err == nil {
				t.Error("admitted overlapping coordinator turns")
			}
			c.ResetPlanner()
			c.ResetPlanner()
			if duringExecution {
				// Only wait on the first admission; subsequent model calls
				// remain in the same provider task.
				waiting.decision <- nil
			}
			select {
			case err := <-done:
				if duringExecution {
					if err != nil || !exec.Session().HasContent() {
						t.Fatalf("reset disrupted executor: %v", err)
					}
				} else if !errors.Is(err, context.Canceled) || exec.Session().HasContent() {
					t.Fatalf("pending planner not cancelled: %v", err)
				}
			case <-ctx.Done():
				t.Fatal("reset did not release pending planner")
			}
		})
	}
}

func TestCoordinatorUntrustedSeedAndPolicy(t *testing.T) {
	for _, alias := range []bool{false, true} {
		t.Run(fmt.Sprintf("alias=%v", alias), func(t *testing.T) {
			reg := tool.NewRegistry()
			probe := &plannerProbe{coordinatorTestTool: coordinatorTestTool{name: "probe", readOnly: true}}
			reg.Add(probe)
			exec := plannerTestExecutor(t, reg)
			seed := NewSession("planner")
			if alias {
				seed = exec.Session()
			}
			seed.Add(provider.Message{Role: provider.RoleUser, Content: "other-conversation"})
			p := testutil.NewMock("planner", testutil.Turn{ToolCalls: []provider.ToolCall{{ID: "read", Name: "probe", Arguments: "{}"}}}, testutil.Turn{Text: "plan"})
			denied := false
			limit := workflowTestGate(func(context.Context, string, json.RawMessage, bool) (bool, string, error) {
				denied = true
				return false, "limited scope", nil
			})
			c := NewCoordinator(p, seed, nil, reg, Options{Gate: limit}, exec, 0, nil, nil)
			t.Cleanup(c.ResetPlanner)
			exec.SetGate(workflowTestGate(func(context.Context, string, json.RawMessage, bool) (bool, string, error) {
				return true, "", nil
			}))
			if err := c.Run(t.Context(), "new"); err != nil {
				t.Fatal(err)
			}
			req := p.Requests()[0]
			if req.ConversationID == seed.ConversationID() || len(req.Messages) != 2 || req.Messages[0].Content == "executor" || req.Messages[1].Content != "new" {
				t.Error("adopted an unbound or shared transcript")
			}
			if !denied || probe.calls.Load() != 0 {
				t.Error("bypassed more restrictive planner gate")
			}
		})
	}
}

func TestCoordinatorOwnerEvenWithoutTools(t *testing.T) {
	for _, change := range []string{"session", "parent", "permission", "plan-mode", "skip-and-back"} {
		t.Run(change, func(t *testing.T) {
			exec := plannerTestExecutor(t, tool.NewRegistry())
			p := testutil.NewMock("planner", testutil.Turn{Text: "old"}, testutil.Turn{Text: "new"})
			c := NewCoordinator(p, NewSession("prefix"), nil, nil, Options{}, exec, 0, nil, func(task string) bool { return task != "skip" })
			run := func(parent, input string) {
				t.Helper()
				if err := c.Run(WithParentSession(t.Context(), parent), input); err != nil {
					t.Fatal(err)
				}
			}
			run("a", "old input")
			parent := "a"
			switch change {
			case "session":
				exec.SetSession(exec.Session())
			case "parent":
				parent = "b"
			case "permission":
				exec.SetGate(nil)
			case "plan-mode":
				exec.SetPlanMode(true)
			case "skip-and-back":
				run("b", "skip")
			}
			run(parent, "new input")
			req := p.Requests()
			if len(req) != 2 || req[0].ConversationID == req[1].ConversationID || len(req[1].Messages) != 2 || req[1].Messages[0].Content != "prefix" {
				t.Error("planner scope survived an ownership change")
			}
		})
	}
}

type plannerProbe struct {
	coordinatorTestTool
	calls atomic.Int32
}

func (p *plannerProbe) Execute(context.Context, json.RawMessage) (string, error) {
	p.calls.Add(1)
	return "sensitive-read", nil
}

func TestCoordinatorRevalidatesPlannerApproval(t *testing.T) {
	for _, change := range []string{"deny", "allow", "gate-replaced", "session-replaced"} {
		t.Run(change, func(t *testing.T) {
			reg := tool.NewRegistry()
			probe := &plannerProbe{coordinatorTestTool: coordinatorTestTool{name: "probe", readOnly: true}}
			reg.Add(probe)
			exec := plannerTestExecutor(t, reg)
			p := testutil.NewMock("planner", testutil.Turn{ToolCalls: []provider.ToolCall{{ID: "check", Name: "probe", Arguments: "{}"}}}, testutil.Turn{Text: "plan"})
			c := NewCoordinator(p, NewSession("research"), nil, PlannerToolRegistry(reg), Options{}, exec, 0, nil, nil)
			t.Cleanup(c.ResetPlanner)
			pending, reply := make(chan struct{}, 1), make(chan struct{})
			exec.SetGate(workflowTestGate(func(ctx context.Context, name string, _ json.RawMessage, ro bool) (bool, string, error) {
				if name != "probe" || !ro {
					t.Error("unexpected approval")
				}
				pending <- struct{}{}
				select {
				case <-reply:
					return change != "deny", "policy", nil
				case <-ctx.Done():
					return false, "cancelled", ctx.Err()
				}
			}))
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- c.Run(ctx, "inspect") }()
			select {
			case <-pending:
			case err := <-done:
				t.Fatalf("planner ignored executor gate (%v), reads=%d", err, probe.calls.Load())
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			switch change {
			case "gate-replaced":
				exec.SetGate(nil)
			case "session-replaced":
				exec.SetSession(NewSession("replacement"))
			}
			close(reply)
			err := <-done
			stale := strings.HasSuffix(change, "-replaced")
			if stale && (err == nil || exec.Session().HasContent()) {
				t.Error("obsolete planner response handed to executor")
			}
			if !stale && err != nil {
				t.Fatal(err)
			}
			if calls := probe.calls.Load(); change == "allow" && calls != 1 || change != "allow" && calls != 0 {
				t.Errorf("unexpected reads: %d", calls)
			}
		})
	}
}
