package control

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

const optionalArgs = `{"questions":[{"header":"Style","question":"Report style?","options":[{"label":"Brief"},{"label":"Detailed"}]}]}`

func TestAsyncQuestionAndConversationProgress(t *testing.T) {
	for _, reply := range []bool{true, false} {
		reg := tool.NewRegistry()
		reg.Add(agent.NewAskTool())
		mp := testutil.NewMock("synthetic",
			testutil.Turn{ToolCalls: []provider.ToolCall{{ID: "question", Name: "request_user_input_async", Arguments: optionalArgs}}},
			testutil.Turn{ToolCalls: []provider.ToolCall{{ID: "progress", Name: "send_message_to_user_async", Arguments: `{"message":"Checked sample."}`}}},
			testutil.Turn{Text: "Finished independent checks."})
		var c *Controller
		var id string
		var notice bool
		sink := event.FuncSink(func(e event.Event) {
			switch e.Kind {
			case event.AskRequest:
				id = e.Ask.ID
				if !e.Ask.Async {
					t.Error("optional question lost the non-blocking flag")
				}
			case event.Notice:
				if !strings.Contains(e.Text, "Checked sample.") {
					return
				}
				notice = true
				if reply {
					c.AnswerQuestion(id, []event.AskAnswer{{QuestionID: "q1", Selected: []string{"Detailed"}}})
				}
			}
		})
		a := agent.New(mp, reg, agent.NewSession(""), agent.Options{}, sink)
		c = New(Options{Runner: a, Executor: a, Registry: reg, Sink: sink})
		c.EnableInteractiveApproval()
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		err := c.RunTurn(ctx, "Synthetic task")
		cancel()
		if err != nil || id == "" || !notice {
			t.Fatalf("optional question blocked independent progress: %v id=%s notice=%v", err, id, notice)
		}
		c.AnswerQuestion(id, []event.AskAnswer{{QuestionID: "q1", Selected: []string{"late-ignored"}}})
		count := 0
		for _, m := range a.Session().Snapshot() {
			if m.Role != provider.RoleUser {
				continue
			}
			if strings.Contains(m.Content, "late-ignored") {
				t.Fatal("expired answer injected")
			}
			if strings.Contains(m.Content, "Detailed") {
				count++
			}
		}
		if (reply && count != 1) || (!reply && count != 0) {
			t.Fatalf("reply=%v delivered %d", reply, count)
		}
		c.Close()
	}
}

func TestAsyncQuestionPromptDoesNotBlockApproval(t *testing.T) {
	ctx, end := agent.WithParentTurn(context.Background())
	defer end()
	turn, _ := agent.ParentTurn(ctx)
	a := agent.New(nil, tool.NewRegistry(), agent.NewSession(""), agent.Options{}, event.Discard)
	c := New(Options{Runner: a, Executor: a})
	c.activeTurnID, c.activeContext, c.running = turn, ctx, true
	defer c.Close()
	q := []event.AskQuestion{{ID: "q1", Prompt: "optional"}}
	answer := func([]event.AskAnswer) string { return "ok" }
	if err := c.AskAsync(ctx, q, answer); err != nil {
		t.Fatal(err)
	}
	if !c.promptMu.TryLock() {
		t.Fatal("optional question held the approval lock")
	}
	c.promptMu.Unlock()
	if err := c.AskAsync(ctx, q, answer); err == nil {
		t.Fatal("two concurrent cards")
	}
	end()
	deadline := time.Now().Add(time.Second)
	for {
		c.mu.Lock()
		left := len(c.asks)
		c.mu.Unlock()
		if left == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("expired prompt retained")
		}
		time.Sleep(time.Millisecond)
	}
}
