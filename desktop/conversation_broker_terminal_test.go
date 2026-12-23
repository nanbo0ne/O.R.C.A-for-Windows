package main

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/evidence"
)

func TestDispatchTerminalTabReceipt(t *testing.T) {
	for _, tc := range []struct {
		scenario, status string
		outcome          event.TurnOutcome
	}{
		{"completed", "completed", event.TurnOutcomeSuccess},
		{"failed", "failed", event.TurnOutcomeFailed},
		{"cancelled", "cancelled", event.TurnOutcomeCancelled},
		{"cancelled-with-error", "cancelled", event.TurnOutcomeCancelled},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			isolateDesktopUserDirs(t)
			// Exercise the actual tab sink without starting the autosave worker.
			tab := &WorkspaceTab{ID: "target", Ready: true, saving: true}
			app := &App{tabs: map[string]*WorkspaceTab{tab.ID: tab}}
			b := NewConversationBroker(app)
			app.conversationBroker = b
			tab.sink = &tabEventSink{app: app, tabID: tab.ID}
			sink := event.Lifecycle(tab.sink)
			run := dispatchReceiptRunner(func(ctx context.Context) error {
				id, _ := agent.ParentTurn(ctx)
				sink.Emit(event.Event{Kind: event.TurnStarted, TurnID: id})
				sink.Emit(event.Event{Kind: event.Message, Text: "candidate"})
				switch tc.scenario {
				case "failed":
					return errors.New("synthetic failure")
				case "cancelled-with-error":
					tab.Ctrl.Cancel()
					return errors.New("synthetic shutdown error")
				case "cancelled":
					tab.Ctrl.Cancel()
				default:
					sink.Emit(event.Event{Kind: event.AnswerCommitted, Text: "candidate"})
				}
				return nil
			})
			tab.Ctrl = control.New(control.Options{Runner: run, Sink: sink, AutoPlan: "off",
				Executor: agent.New(nil, nil, agent.NewSession("fixture"), agent.Options{}, sink)})
			defer tab.Ctrl.Close()
			task := &DispatchTask{ID: "task", sourceTabID: "source", targetTabID: tab.ID, targetCtrl: tab.Ctrl, Status: "queued", done: make(chan struct{})}
			b.tasks[task.ID] = task
			b.runDispatch(task, tab, &sync.Mutex{}, "fixture")
			if task.Status != tc.status || len(tab.turnTelemetry) != 1 {
				t.Fatalf("task=%+v turns=%+v", task, tab.turnTelemetry)
			}
			turn := tab.turnTelemetry[0]
			if turn.TurnID != task.turnID || turn.State != event.TurnStateFinished || turn.Outcome != tc.outcome ||
				(turn.FinalItemID != "") != (tc.status == "completed") || (turn.FinalMessageID != "") != (tc.status == "completed") {
				t.Fatalf("incorrect target terminal: %+v", turn)
			}
		})
	}
}

func TestDispatchTerminalWaitAndEvidence(t *testing.T) {
	for _, status := range []string{"failed", "cancelled", "completed"} {
		t.Run(status, func(t *testing.T) {
			b := NewConversationBroker(&App{})
			task := &DispatchTask{ID: "task", Status: "running", sourceTabID: "source", done: make(chan struct{})}
			b.tasks[task.ID] = task
			switch status {
			case "failed":
				b.finishTask(task, "", errors.New("synthetic failure"))
			case "cancelled":
				if _, err := b.Cancel("source", task.ID); err != nil {
					t.Fatal(err)
				}
			default:
				b.finishTask(task, "answer", nil)
			}
			// Waiting at the broker layer is a query, even on terminal failure.
			if got, err := b.Wait(t.Context(), "source", task.ID, time.Second); err != nil || got.Status != status {
				t.Fatalf("broker wait: %+v %v", got, err)
			}
			args := json.RawMessage(`{"task_id":"task"}`)
			wait := conversationWaitTool{broker: b, sourceTabID: "source"}
			raw, err := wait.Execute(t.Context(), args)
			var got DispatchTask
			if json.Unmarshal([]byte(raw), &got) != nil || got.ID != task.ID || got.Status != status ||
				got.Error != task.Error || got.Result != task.Result {
				t.Fatalf("lost task JSON: %q", raw)
			}
			if (err == nil) != (status == "completed") || errors.Is(err, context.Canceled) != (status == "cancelled") {
				t.Errorf("wait tool status=%s error=%v", status, err)
			}
			ledger := evidence.NewLedger()
			ledger.RecordToolResult(wait.Name(), args, raw, err, wait.ReadOnly())
			if _, failed := ledger.LatestUnrecoveredFailure(); failed != (status != "completed") {
				t.Errorf("incorrect evidence after %s", status)
			}
			ledger.Record(evidence.Receipt{ToolName: "read_file", Success: false})
			check := conversationStatusTool{broker: b, sourceTabID: "source"}
			body, queryErr := check.Execute(t.Context(), args)
			if queryErr != nil || body != raw {
				t.Fatalf("status should remain a query: %q %v", body, queryErr)
			}
			ledger.RecordToolResult(check.Name(), args, body, queryErr, check.ReadOnly())
			if failure, ok := ledger.LatestUnrecoveredFailure(); !ok || failure.ToolName != "read_file" {
				t.Error("status lookup cleared an unrelated execution failure")
			}
		})
	}
}

func TestDispatchTerminalLateCancel(t *testing.T) {
	for _, status := range []string{"completed", "failed", "cancelled"} {
		b := NewConversationBroker(&App{})
		task := &DispatchTask{ID: "task", Status: status, sourceTabID: "source", UpdatedAt: 1, done: make(chan struct{})}
		if status == "completed" {
			task.Result = "answer"
		} else if status == "failed" {
			task.Error = "synthetic failure"
		}
		close(task.done)
		b.tasks[task.ID] = task
		if _, err := b.Cancel("other", task.ID); err == nil {
			t.Fatal("terminal state leaked to another owner")
		}
		before, _ := json.Marshal(task)
		got, err := b.Cancel("source", task.ID)
		after, _ := json.Marshal(got)
		if err != nil || string(before) != string(after) || task.Status != status || task.UpdatedAt != 1 {
			t.Errorf("late cancel changed a terminal task: %s -> %s (%v)", before, after, err)
		}
	}
}

func TestDispatchTerminalCallerCancellation(t *testing.T) {
	b := NewConversationBroker(&App{})
	task := &DispatchTask{ID: "task", Status: "running", sourceTabID: "source", done: make(chan struct{})}
	b.tasks[task.ID] = task
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	wait := conversationWaitTool{broker: b, sourceTabID: "source"}
	if _, err := wait.Execute(ctx, json.RawMessage(`{"task_id":"task"}`)); !errors.Is(err, context.Canceled) || task.Status != "running" {
		t.Fatalf("waiting caller cancellation affected the target: %+v %v", task, err)
	}
}
