package event

import (
	"context"
	"errors"
	"testing"
)

func TestLifecycleTerminalUsesOnlyCommittedIDs(t *testing.T) {
	for _, tc := range []struct {
		outcome TurnOutcome
		err     error
	}{
		{TurnOutcomeSuccess, nil},
		{TurnOutcomeFailed, errors.New("synthetic failure")},
		{TurnOutcomeCancelled, context.Canceled},
	} {
		t.Run(string(tc.outcome), func(t *testing.T) {
			var last Event
			s := Lifecycle(FuncSink(func(e Event) { last = e }))
			s.Emit(Event{Kind: TurnStarted, TurnID: "outer"})
			s.Emit(Event{Kind: Message, Text: "first"})
			s.Emit(Event{Kind: AnswerCommitted})
			s.Emit(Event{Kind: Message, Text: "executor"})
			executor := last
			s.Emit(Event{Kind: AnswerCommitted})
			s.Emit(Event{Kind: Message, Text: "uncommitted candidate"})
			s.Emit(Event{Kind: TurnDone, Outcome: tc.outcome, Err: tc.err})
			if last.Outcome != tc.outcome || last.Err != tc.err || last.TurnID != "outer" {
				t.Fatalf("terminal changed: %+v", last)
			}
			if executor.ItemID == "" || executor.MessageID == "" ||
				last.FinalItemID != executor.ItemID || last.FinalMessageID != executor.MessageID {
				t.Fatalf("terminal lost committed executor IDs: message=%+v done=%+v", executor, last)
			}
		})
	}
}
