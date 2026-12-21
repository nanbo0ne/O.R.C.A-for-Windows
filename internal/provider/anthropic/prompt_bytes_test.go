package anthropic

import (
	"encoding/json"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

func TestContextCompositionWire(t *testing.T) {
	raw := "original"
	req := provider.Request{
		Tools: []provider.ToolSchema{{Name: "f"}},
		Messages: []provider.Message{
			{Role: provider.RoleSystem, Content: "sys"},
			{Role: provider.RoleSystem, Content: "more"},
			{Role: provider.RoleTool, Content: "orphan"},
			{Role: provider.RoleUser, Content: "ask", Images: []provider.ImageContent{{MediaType: "image/png", Data: "AAAA"}}},
			{Role: provider.RoleAssistant, Content: "ok", ReasoningContent: "shown", ProtocolReasoningContent: &raw, ReasoningSignature: "sig",
				ToolCalls: []provider.ToolCall{{ID: "1", Name: "f", Arguments: ""}}},
			{Role: provider.RoleTool, ToolCallID: "1", Content: ""},
		},
	}
	c := &client{}
	r := c.buildRequest(req)
	tools, err := json.Marshal(r.Tools)
	if err != nil {
		t.Fatal(err)
	}
	want := provider.PromptBytes{System: 7, User: 3, Assistant: 2, Tools: len(tools), Tool: 5 + len("(no output)")}
	if got := r.promptBytes(); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	c.thinking = "adaptive"
	want.Reasoning = len("shown")
	want.Other = len("sig")
	if got := c.buildRequest(req).promptBytes(); got != want {
		t.Fatalf("replay: %+v, want %+v", got, want)
	}
	req.DisableThinking = true
	if got := c.buildRequest(req).promptBytes(); got.Reasoning != 0 || got.Other != 0 {
		t.Fatalf("stripped reasoning: %+v", got)
	}
}
