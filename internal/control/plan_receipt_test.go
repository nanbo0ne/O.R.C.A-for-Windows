package control

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

type planReceiptProvider struct {
	calls int
	fail  error
}

func (*planReceiptProvider) Name() string { return "plan-receipt" }

func (p *planReceiptProvider) Stream(_ context.Context, _ provider.Request) (<-chan provider.Chunk, error) {
	p.calls++
	text := "proposal"
	if p.calls > 1 {
		if p.fail != nil {
			return nil, p.fail
		}
		text = "execution answer"
	}
	ch := make(chan provider.Chunk, 3)
	ch <- provider.Chunk{Type: provider.ChunkText, Text: text}
	ch <- provider.Chunk{Type: provider.ChunkUsage, Usage: &provider.Usage{TotalTokens: 7}}
	ch <- provider.Chunk{Type: provider.ChunkDone}
	close(ch)
	return ch, nil
}

func TestPlanReceiptAfterApproval(t *testing.T) {
	for _, tc := range []struct {
		name    string
		approve bool
		fail    error
		outcome event.TurnOutcome
	}{
		{"failed", true, errors.New("synthetic failure"), event.TurnOutcomeFailed},
		{"cancelled", true, context.Canceled, event.TurnOutcomeCancelled},
		{"success", true, nil, event.TurnOutcomeSuccess},
		{"declined", false, nil, event.TurnOutcomeSuccess},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var c *Controller
			var proposal, answer, done event.Event
			var tokens int
			sink := event.Lifecycle(event.FuncSink(func(e event.Event) {
				switch e.Kind {
				case event.ApprovalRequest:
					c.Approve(e.Approval.ID, tc.approve, false, false)
				case event.Message:
					if e.Text == "proposal" {
						proposal = e
					} else if e.Text == "execution answer" {
						answer = e
					}
				case event.Usage:
					tokens += e.Usage.TotalTokens
				case event.TurnDone:
					done = e
				}
			}))
			p := &planReceiptProvider{fail: tc.fail}
			a := agent.New(p, tool.NewRegistry(), agent.NewSession(""), agent.Options{}, sink)
			c = New(Options{Runner: a, Executor: a, Sink: sink})
			c.SetPlanMode(true)
			err := c.runTurnWithRaw(context.Background(), "task", "task")
			if !errors.Is(err, tc.fail) || c.PlanMode() == tc.approve {
				t.Fatalf("unexpected execution result: %v, plan=%v", err, c.PlanMode())
			}
			sink.Emit(event.Event{Kind: event.TurnDone, TurnID: proposal.TurnID, Outcome: tc.outcome, Err: err})
			if proposal.MessageID == "" || proposal.TurnID == "" || done.TurnID != proposal.TurnID || done.Outcome != tc.outcome {
				t.Fatalf("lost proposal or terminal state: proposal=%+v done=%+v", proposal, done)
			}
			want := proposal
			wantTokens := 7
			if tc.approve {
				want = answer
				if tc.fail == nil {
					wantTokens += 7
					if answer.MessageID == "" || answer.MessageID == proposal.MessageID {
						t.Fatal("missing distinct execution answer")
					}
				}
			}
			if tokens != wantTokens || done.FinalItemID != want.ItemID || done.FinalMessageID != want.MessageID {
				t.Fatalf("tokens=%d want %d; final=%q/%q want %q/%q", tokens, wantTokens, done.FinalItemID, done.FinalMessageID, want.ItemID, want.MessageID)
			}
		})
	}
}

func TestPlanReceiptRejectsDuplicateCallIDs(t *testing.T) {
	seed := PlanTodosJSON("1. Inspect source\n2. Inspect output")
	manual := provider.ToolCall{ID: "same", Name: "complete_step", Arguments: `{"step":"1","result":"claimed","evidence":[{"kind":"manual","summary":"claimed"}]}`}
	files := provider.ToolCall{ID: "same", Name: "complete_step", Arguments: `{"step":"2","result":"checked","evidence":[{"kind":"files","paths":["output.txt"],"summary":"checked"}]}`}
	batch := func(calls ...provider.ToolCall) agent.DisplayEntry {
		return agent.DisplayEntry{Message: provider.Message{Role: provider.RoleAssistant, ToolCalls: calls}}
	}
	ok := agent.DisplayEntry{Message: provider.Message{Role: provider.RoleTool, Name: "complete_step", ToolCallID: files.ID}, ToolStatus: "done"}
	failed := ok
	failed.ToolStatus, failed.ToolError = "error", "missing evidence"
	other := provider.ToolCall{ID: files.ID, Name: "read_file"}
	for _, calls := range [][]provider.ToolCall{{manual, files}, {files, manual}, {manual, manual, files}, {files, other}, {other, files}} {
		if got := signedPlanTodosJSON(seed, []agent.DisplayEntry{batch(calls...), ok, failed}); got != "" {
			t.Errorf("ambiguous receipt advanced seed: %s", got)
		}
	}
	unique, signed := files, ok
	unique.ID, signed.Message.ToolCallID = "unique", "unique"
	for _, entries := range [][]agent.DisplayEntry{
		{batch(manual, files), ok, failed, batch(files), ok},
		{batch(manual, files, unique), ok, failed, signed},
	} {
		got := signedPlanTodosJSON(seed, entries)
		if strings.Count(got, `"completed"`) != 1 || !strings.Contains(got, `"in_progress"`) {
			t.Fatalf("unambiguous receipt did not advance exactly one step: %s", got)
		}
	}
}
