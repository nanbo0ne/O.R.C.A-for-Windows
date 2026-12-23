package main

import (
	"context"
	"sync"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/hook"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

type dispatchReceiptRunner func(context.Context) error

func (run dispatchReceiptRunner) Run(ctx context.Context, _ string) error { return run(ctx) }

func TestConversationDispatchRequiresCommittedAnswer(t *testing.T) {
	for _, scenario := range []string{
		"blocked", "candidate", "wrong-turn", "wrong-controller", "child", "replaced", "session-change",
		"cancelled", "controller-cancelled", "plan-rejected", "committed", "later-candidate",
	} {
		t.Run(scenario, func(t *testing.T) {
			isolateDesktopUserDirs(t)
			tab := &WorkspaceTab{ID: "target", Ready: true}
			app := &App{tabs: map[string]*WorkspaceTab{tab.ID: tab}}
			b := NewConversationBroker(app)
			task := &DispatchTask{ID: "synthetic", sourceTabID: "source", targetTabID: tab.ID, Status: "queued", done: make(chan struct{})}
			b.tasks[task.ID] = task
			s := agent.NewSession("system")
			s.Add(provider.Message{Role: provider.RoleAssistant, Content: "prior answer"})
			other := control.New(control.Options{})
			defer other.Close()
			var ctrl *control.Controller
			sink := event.Lifecycle(event.FuncSink(func(e event.Event) {
				owner := ctrl
				if scenario == "wrong-controller" {
					owner = other
				}
				b.Observe(tab.ID, owner, e)
				if e.Kind == event.ApprovalRequest {
					ctrl.Approve(e.Approval.ID, false, false, false)
				}
			}))
			var hooks *hook.Runner
			blocked := false
			if scenario == "blocked" {
				hooks = hook.NewRunner([]hook.ResolvedHook{{
					Event: hook.UserPromptSubmit, HookConfig: hook.HookConfig{Command: "mock"},
				}}, t.TempDir(), func(context.Context, hook.SpawnInput) hook.SpawnResult {
					blocked = true
					return hook.SpawnResult{ExitCode: 2, Stderr: "synthetic block"}
				}, nil)
			}
			run := dispatchReceiptRunner(func(ctx context.Context) error {
				if scenario == "blocked" {
					t.Fatal("runner reached after prompt block")
				}
				id, _ := agent.ParentTurn(ctx)
				if scenario == "wrong-turn" {
					id = "unrelated"
				}
				sink.Emit(event.Event{Kind: event.TurnStarted, TurnID: id})
				s.Add(provider.Message{Role: provider.RoleAssistant, Content: "untrusted history tail"})
				sink.Emit(event.Event{Kind: event.Message, Text: "formal answer"})
				if scenario != "candidate" {
					commit := event.Event{Kind: event.AnswerCommitted, Text: "formal answer"}
					if scenario == "child" {
						commit.ChildID = "worker"
					}
					sink.Emit(commit)
				}
				switch scenario {
				case "controller-cancelled":
					ctrl.Cancel()
				case "session-change":
					ctrl.Resume(agent.NewSession("replacement"), "")
				case "later-candidate":
					sink.Emit(event.Event{Kind: event.Message, Text: "later candidate"})
				case "cancelled":
					if _, err := b.Cancel("source", task.ID); err != nil {
						t.Fatal(err)
					}
				case "replaced":
					app.mu.Lock()
					tab.Ctrl = other
					app.mu.Unlock()
				}
				return nil
			})
			ctrl = control.New(control.Options{Runner: run, Executor: agent.New(nil, nil, s, agent.Options{}, sink),
				AutoPlan: "off", Sink: sink, Hooks: hooks})
			defer ctrl.Close()
			if scenario == "plan-rejected" {
				ctrl.SetPlanMode(true)
			}
			tab.Ctrl, task.targetCtrl = ctrl, ctrl
			b.runDispatch(task, tab, &sync.Mutex{}, "synthetic instruction")
			if scenario == "blocked" && !blocked {
				t.Fatal("prompt hook not exercised")
			}
			switch scenario {
			case "committed", "later-candidate":
				if task.Status != "completed" || task.Result != "formal answer" || task.Error != "" {
					t.Fatalf("missing committed answer: %+v", task)
				}
			case "cancelled", "controller-cancelled":
				if task.Status != "cancelled" || task.Result != "" {
					t.Fatalf("cancellation lost: %+v", task)
				}
			default:
				if task.Status != "failed" || task.Result != "" || task.Error == "" {
					t.Fatalf("uncommitted dispatch reported success: %+v", task)
				}
			}
		})
	}
}
