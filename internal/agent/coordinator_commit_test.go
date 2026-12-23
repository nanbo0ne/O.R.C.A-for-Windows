package agent

import (
	"context"
	"errors"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func TestCoordinatorOnlyExecutorCommits(t *testing.T) {
	for _, outcome := range []event.TurnOutcome{event.TurnOutcomeSuccess, event.TurnOutcomeFailed, event.TurnOutcomeCancelled} {
		t.Run(string(outcome), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var plan, answer, done event.Event
			var commits []event.Event
			sink := event.Lifecycle(event.FuncSink(func(e event.Event) {
				switch e.Kind {
				case event.Message:
					switch e.Text {
					case "plan":
						plan = e
					case "candidate":
						if outcome == event.TurnOutcomeCancelled {
							cancel()
						}
					case "answer":
						answer = e
					}
				case event.AnswerCommitted:
					commits = append(commits, e)
				case event.TurnDone:
					done = e
				}
			}))
			planner := &mockProvider{name: "planner", chunks: []provider.Chunk{
				{Type: provider.ChunkText, Text: "plan"}, {Type: provider.ChunkDone},
			}}
			exec := &mockProvider{name: "executor", streams: [][]provider.Chunk{
				{{Type: provider.ChunkText, Text: "candidate"}, {Type: provider.ChunkDone}},
				{{Type: provider.ChunkText, Text: "answer"}, {Type: provider.ChunkDone}},
			}}
			if outcome == event.TurnOutcomeFailed {
				exec.streams[1] = []provider.Chunk{{Type: provider.ChunkError, Err: errors.New("synthetic failure")}}
			}
			reg := tool.NewRegistry()
			reg.Add(coordinatorTestTool{name: "read_file", readOnly: true, output: "synthetic"})
			executor := New(exec, reg, NewSession("exec"), Options{}, sink)
			coord := NewCoordinator(planner, NewSession("plan"), nil, reg, Options{}, executor, 0, sink, nil)
			err := coord.Run(ctx, "synthetic task")
			if (err == nil) != (outcome == event.TurnOutcomeSuccess) ||
				errors.Is(err, context.Canceled) != (outcome == event.TurnOutcomeCancelled) {
				t.Fatalf("unexpected run error: %v", err)
			}
			sink.Emit(event.Event{Kind: event.TurnDone, Outcome: outcome, Err: err})
			if plan.MessageID == "" || done.TurnID != plan.TurnID || done.Outcome != outcome || done.Err != err {
				t.Fatalf("plan or terminal mismatch: plan=%+v done=%+v", plan, done)
			}
			if outcome != event.TurnOutcomeSuccess {
				if len(commits) != 0 || done.FinalItemID != "" || done.FinalMessageID != "" {
					t.Fatalf("uncommitted executor inherited a final answer: commits=%+v done=%+v", commits, done)
				}
				return
			}
			if len(commits) != 1 || commits[0].Text != "answer" || answer.MessageID == "" || answer.ItemID == "" ||
				commits[0].FinalMessageID != answer.MessageID || commits[0].FinalItemID != answer.ItemID ||
				done.FinalMessageID != answer.MessageID || done.FinalItemID != answer.ItemID {
				t.Fatalf("wrong executor receipt: answer=%+v commits=%+v done=%+v", answer, commits, done)
			}
		})
	}
}
