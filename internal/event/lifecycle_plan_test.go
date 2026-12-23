package event

import "testing"

func TestLifecyclePlanExecutionBoundaryIsTurnScoped(t *testing.T) {
	for _, id := range []string{"old", "", "current"} {
		t.Run("signal-"+id, func(t *testing.T) {
			var last Event
			sink := Lifecycle(FuncSink(func(e Event) {
				if e.Kind == PlanExecutionStarted {
					t.Fatal("internal plan boundary escaped into the display stream")
				}
				last = e
			}))
			sink.Emit(Event{Kind: TurnStarted, TurnID: "current"})
			sink.Emit(Event{Kind: Message, Text: "proposal"})
			proposal := last
			sink.Emit(Event{Kind: AnswerCommitted})
			sink.Emit(Event{Kind: PlanExecutionStarted, TurnID: id})
			sink.Emit(Event{Kind: TurnStarted, TurnID: "current"})
			sink.Emit(Event{Kind: TurnDone, TurnID: "current"})
			if id == "current" {
				if last.Outcome != TurnOutcomeInterrupted || last.FinalItemID != "" || last.FinalMessageID != "" {
					t.Fatalf("missing execution answer inherited proposal: %+v", last)
				}
			} else if last.Outcome != TurnOutcomeSuccess || last.FinalItemID != proposal.ItemID || last.FinalMessageID != proposal.MessageID {
				t.Fatalf("unrelated boundary revoked active answer: %+v", last)
			}
		})
	}
}
