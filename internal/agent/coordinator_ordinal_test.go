package agent

import (
	"context"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func TestPlannerMessagesDoNotConsumeExecutorOrdinals(t *testing.T) {
	var items []event.Event
	var plan, planItem, answer, done event.Event
	var planText string
	var tokens int
	sink := event.Lifecycle(event.FuncSink(func(e event.Event) {
		switch e.Kind {
		case event.Text:
			if e.Text == "plan" {
				planText += e.Text
			}
		case event.Message:
			if e.Text == "plan" {
				plan = e
			} else if e.Text == "answer" {
				answer = e
			}
		case event.Usage:
			tokens += e.Usage.TotalTokens
		case event.ItemCompleted:
			if e.ItemType == event.ItemAgentMessage {
				items = append(items, e)
			} else if e.ItemType == event.ItemPlan {
				planItem = e
			}
		case event.TurnDone:
			done = e
		}
	}))
	planner := &mockProvider{name: "planner", chunks: []provider.Chunk{
		{Type: provider.ChunkText, Text: "plan"},
		{Type: provider.ChunkUsage, Usage: &provider.Usage{TotalTokens: 3}},
		{Type: provider.ChunkDone},
	}}
	exec := &mockProvider{name: "executor", streams: [][]provider.Chunk{
		{{Type: provider.ChunkToolCall, ToolCall: &provider.ToolCall{ID: "read", Name: "read_file", Arguments: `{}`}}, {Type: provider.ChunkDone}},
		{{Type: provider.ChunkText, Text: "answer"}, {Type: provider.ChunkUsage, Usage: &provider.Usage{TotalTokens: 5}}, {Type: provider.ChunkDone}},
	}}
	reg := tool.NewRegistry()
	reg.Add(coordinatorTestTool{name: "read_file", readOnly: true, output: "synthetic"})
	executor := New(exec, reg, NewSession("executor"), Options{}, sink)
	coord := NewCoordinator(planner, NewSession("planner"), nil, reg, Options{}, executor, 0, sink, nil)
	if err := coord.Run(context.Background(), "synthetic task"); err != nil {
		t.Fatal(err)
	}
	sink.Emit(event.Event{Kind: event.TurnDone})
	if planText != "plan" || plan.MessageID == "" || plan.MessageID == answer.MessageID || tokens != 8 {
		t.Fatalf("planner display or usage lost: text=%q plan=%+v tokens=%d", planText, plan, tokens)
	}
	if plan.ItemType != event.ItemPlan || planItem.MessageID != plan.MessageID || planItem.ItemID != plan.ItemID {
		t.Fatalf("plan message and lifecycle disagree: message=%+v item=%+v", plan, planItem)
	}
	if len(items) != 1 || items[0].MessageID != answer.MessageID || items[0].ItemID != done.FinalItemID ||
		done.FinalMessageID != answer.MessageID || done.Outcome != event.TurnOutcomeSuccess {
		t.Fatalf("executor ordinals=%d; plan=%q answer=%q final=%q", len(items), plan.MessageID, answer.MessageID, done.FinalMessageID)
	}
}
