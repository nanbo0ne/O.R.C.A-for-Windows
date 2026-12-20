package agent_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

// A session grant on a planner read must flow through the controller's real
// approval path. The headless gate has no approver and cannot stand in for it.
func TestCoordinatorControllerPlannerApproval(t *testing.T) {
	for _, boundary := range []string{"clear", "new", "resume", "same-resume", "rebind", "late"} {
		t.Run(boundary, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			dir := t.TempDir()
			reg := tool.NewRegistry()
			rt := agent.NewRuntimeTools(reg)
			policy := permission.New("ask", nil, []string{"clock"}, nil)
			planner, api := testutil.NewMock("planner"), testutil.NewMock("executor")
			read := testutil.Turn{ToolCalls: []provider.ToolCall{{ID: "clock", Name: "clock", Arguments: "{}"}}}
			for i := 0; i < 3; i++ {
				planner.Append(read, testutil.Turn{Text: "plan"})
				for n := 0; n < 4; n++ {
					api.Append(testutil.Turn{Text: "done"})
				}
			}
			exec := agent.New(api, reg, agent.NewSession("executor"), agent.Options{RuntimeTools: rt, Gate: permission.NewGate(policy, nil)}, nil)
			coord := agent.NewCoordinator(planner, agent.NewSession("planner"), nil, reg, agent.Options{}, exec, 0, nil, nil)
			var ctrl *control.Controller
			prompts := 0
			sink := event.FuncSink(func(e event.Event) {
				if e.Kind != event.ApprovalRequest {
					return
				}
				if e.Approval.Tool != "clock" {
					t.Errorf("unexpected approval: %q", e.Approval.Tool)
				}
				prompts++
				if boundary == "late" && prompts == 1 {
					// Retire A after the prompt was published, before its reply.
					ctrl.SetSessionPath(filepath.Join(dir, "replacement.jsonl"))
				}
				ctrl.Approve(e.Approval.ID, prompts == 1, true, false)
			})
			ctrl = control.New(control.Options{Runner: coord, Executor: exec, Registry: reg, Sink: sink, Policy: policy, AutoPlan: "off",
				SessionDir: dir, SessionPath: filepath.Join(dir, "initial.jsonl"), SystemPrompt: "executor", Cleanup: rt.Close})
			defer ctrl.Close()
			ctrl.EnableInteractiveApproval()
			run := func(wantAllowed bool) {
				t.Helper()
				if err := ctrl.RunTurn(ctx, "sample"); err != nil {
					t.Fatal(err)
				}
				req := planner.LastRequest()
				last := req.Messages[len(req.Messages)-1]
				if last.Role != provider.RoleTool || strings.Contains(last.Content, "elapsed_ms") != wantAllowed {
					t.Errorf("unexpected read result, prompts=%d, want allow=%v", prompts, wantAllowed)
				}
			}
			if boundary == "late" {
				if err := ctrl.RunTurn(ctx, "obsolete"); err == nil || exec.Session().HasContent() {
					t.Fatal("retired planner was handed off")
				}
				planner.SetScript(read, testutil.Turn{Text: "plan"})
				run(false)
				if prompts != 2 {
					t.Fatal("late session approval reached the replacement")
				}
				return
			}
			run(true)
			ctrl.EnableInteractiveApproval()
			run(true)
			if prompts != 1 {
				t.Fatalf("expected one interactive approval in A, got %d", prompts)
			}
			path := filepath.Join(dir, "other.jsonl")
			var err error
			switch boundary {
			case "new":
				err = ctrl.NewSession()
			case "clear":
				err = ctrl.ClearSession()
			case "resume":
				ctrl.Resume(agent.NewSession("executor"), path)
			case "same-resume":
				ctrl.Resume(exec.Session().WithContext(exec.Session().Snapshot()), ctrl.SessionPath())
			case "rebind":
				ctrl.SetSessionPath(path)
			}
			if err != nil {
				t.Fatal(err)
			}
			run(boundary == "same-resume")
			if boundary != "same-resume" && prompts != 2 {
				t.Error("session-only approval escaped into B")
			}
		})
	}
}

// Only the providers are scripted. The executor, tool runtime, branch files,
// checkpoints and refresh-on-lease path are the ones the controller uses.
func TestCoordinatorControllerBoundaries(t *testing.T) {
	const prefix = "standing planner context"
	for _, boundary := range []string{"same", "clear", "new", "resume", "rewind", "rewind-empty", "fork", "branch", "switch", "rebind", "background", "background-same-tail", "restart"} {
		t.Run(boundary, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "synthetic-a.jsonl")
			planner := testutil.NewMock("planner",
				testutil.Turn{Text: "private-plan-A"}, testutil.Turn{Text: "plan-B"})
			start := func() (*control.Controller, *agent.Agent) {
				reg := tool.NewRegistry()
				rt := agent.NewRuntimeTools(reg)
				api := testutil.NewMock("executor")
				for i := 0; i < 2; i++ {
					api.Append(testutil.Turn{ToolCalls: []provider.ToolCall{{ID: "tick", Name: "clock", Arguments: "{}"}}}, testutil.Turn{Text: "same-tail"})
				}
				exec := agent.New(api, reg, agent.NewSession("exec"), agent.Options{RuntimeTools: rt}, nil)
				coord := agent.NewCoordinator(planner, agent.NewSession(prefix), nil, reg, agent.Options{}, exec, 0, nil, nil)
				ctrl := control.New(control.Options{Runner: coord, Executor: exec, Registry: reg, SystemPrompt: "exec", SessionDir: dir, SessionPath: path,
					AutoPlan: "off", RefreshOnLease: boundary != "rewind-empty", Cleanup: rt.Close})
				return ctrl, exec
			}
			ctrl, exec := start()
			defer func() { ctrl.Close() }()
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			if boundary == "rewind" {
				exec.Session().Add(provider.Message{Role: provider.RoleUser, Content: "earlier-task"})
				exec.Session().Add(provider.Message{Role: provider.RoleAssistant, Content: "earlier-answer"})
			}
			check(ctrl.RunTurn(t.Context(), "private-task-A"))
			a := planner.LastRequest()
			if a == nil || a.ConversationID == "" {
				t.Fatal("missing first planner request")
			}
			switch boundary {
			case "clear":
				check(ctrl.ClearSession())
			case "new":
				check(ctrl.NewSession())
			case "resume", "restart":
				s, err := agent.LoadSession(path)
				check(err)
				if boundary == "restart" {
					ctrl.Close()
					ctrl, exec = start()
				}
				ctrl.Resume(s, path)
			case "rewind", "rewind-empty":
				check(ctrl.Rewind(0, control.RewindConversation))
			case "fork":
				_, err := ctrl.Fork(0)
				check(err)
			case "branch":
				_, err := ctrl.Branch("synthetic-child")
				check(err)
			case "switch":
				_, err := ctrl.Branch("synthetic-child")
				check(err)
				_, err = ctrl.SwitchBranch(agent.BranchID(path))
				check(err)
			case "rebind":
				ctrl.SetSessionPath(filepath.Join(dir, "synthetic-b.jsonl"))
			case "background", "background-same-tail":
				// Another controller wrote to the pinned path while ours was idle.
				replacement := agent.NewSession("exec")
				replacement.Add(provider.Message{Role: provider.RoleUser, Content: "background-B"})
				if boundary == "background-same-tail" {
					for _, m := range exec.Session().Snapshot()[2:] {
						replacement.Add(m)
					}
				}
				check(replacement.Save(path))
			}
			check(ctrl.RunTurn(t.Context(), "fresh-task-B"))
			b := planner.LastRequest()
			if planner.CallCount() != 2 || b == nil || len(b.Messages) < 2 || b.Messages[0].Content != prefix ||
				!strings.Contains(b.Messages[len(b.Messages)-1].Content, "fresh-task-B") {
				t.Fatal("planner lost its system prefix or current input")
			}
			if boundary == "same" {
				if b.ConversationID != a.ConversationID || len(b.Messages) != 4 || b.Messages[2].Content != "private-plan-A" {
					t.Fatal("same-session planner stopped accumulating")
				}
			} else if b.ConversationID == a.ConversationID || len(b.Messages) != 2 {
				t.Errorf("stale planner history: same ID = %v, messages = %d", b.ConversationID == a.ConversationID, len(b.Messages))
			}
			var history strings.Builder
			for _, m := range exec.Session().Snapshot() {
				history.WriteString(m.Content)
			}
			if !strings.Contains(history.String(), "fresh-task-B") {
				t.Error("lost executor handoff")
			}
			switch boundary {
			case "same", "branch", "resume", "restart", "switch":
				if !strings.Contains(history.String(), "private-task-A") {
					t.Error("lost legitimate executor history")
				}
			case "background", "background-same-tail":
				if !strings.Contains(history.String(), "background-B") || strings.Contains(history.String(), "private-task-A") {
					t.Error("missed replacement on refresh")
				}
			case "clear", "new", "rewind", "rewind-empty", "fork":
				if boundary == "rewind" && !strings.Contains(history.String(), "earlier-task") {
					t.Error("lost executor history before rewind boundary")
				}
				if strings.Contains(history.String(), "private-task-A") {
					t.Error("unexpected executor carryover")
				}
			}
		})
	}
}
