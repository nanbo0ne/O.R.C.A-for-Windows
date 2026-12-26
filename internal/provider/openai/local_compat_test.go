package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

type localReply struct {
	text, reasoning strings.Builder
	starts, calls   []provider.ToolCall
	usage           []*provider.Usage
	done            int
	err             error
}

// Exercise the real POST and the reconnect boundary, not just the JSON decoder.
func localCompletion(t *testing.T, key, contentType, body string) *localReply {
	t.Helper()
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != "POST" || r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected route: %s %s", r.Method, r.URL.Path)
		}
		if strings.TrimSpace(key) == "" {
			if _, set := r.Header["Authorization"]; set {
				t.Error("unexpected Authorization header on keyless request")
			}
		} else if r.Header.Get("Authorization") != "Bearer "+key {
			t.Error("missing or changed bearer")
		}
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != "fixture" || !req.Stream || req.StreamOptions == nil || !req.StreamOptions.IncludeUsage {
			t.Errorf("streaming request changed: %+v, %v", req, err)
		}
		w.Header().Set("Content-Type", contentType)
		io.WriteString(w, body)
	}))
	defer srv.Close()
	p, err := New(provider.Config{Name: "local", Model: "fixture", BaseURL: srv.URL + "/v1", APIKey: key, HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ch, err := p.Stream(ctx, provider.Request{Messages: []provider.Message{{Role: provider.RoleUser, Content: "fixture"}}})
	if err != nil {
		t.Fatal(err)
	}
	var got localReply
	for c := range ch {
		if got.err != nil || got.done != 0 {
			t.Fatalf("unexpected chunk after terminal event: %+v", c)
		}
		switch c.Type {
		case provider.ChunkText:
			got.text.WriteString(c.Text)
		case provider.ChunkReasoning:
			got.reasoning.WriteString(c.Text)
		case provider.ChunkToolCallStart:
			got.starts = append(got.starts, *c.ToolCall)
		case provider.ChunkToolCall:
			got.calls = append(got.calls, *c.ToolCall)
		case provider.ChunkUsage:
			got.usage = append(got.usage, c.Usage)
		case provider.ChunkDone:
			got.done++
		case provider.ChunkError:
			got.err = c.Err
		}
	}
	if requests.Load() != 1 || ctx.Err() != nil {
		t.Fatalf("requests=%d, ctx=%v, error=%v", requests.Load(), ctx.Err(), got.err)
	}
	return &got
}

func TestLocalChatAuthorization(t *testing.T) {
	for name, key := range map[string]string{"empty": "", "blank": " \t ", "bearer": "synthetic-token"} {
		t.Run(name, func(t *testing.T) {
			got := localCompletion(t, key, "text/event-stream", "data: [DONE]\n\n")
			if got.err != nil || got.done != 1 {
				t.Fatalf("done=%d err=%v", got.done, got.err)
			}
		})
	}
}

func TestLocalChatStream(t *testing.T) {
	body := "\ufeff: keepalive\r\nevent: message\r\n" +
		`data: {"choices":[` + "\r\n" +
		`data: {"delta":{"reasoning_content":"a","reasoning":"a"}}]}` + "\r\n\r\n" +
		`data:{"choices":[{"delta":{"reasoning_content":"","reasoning":"b"}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"content":"<tool_call>fake</tool_call>"},"finish_reason":"stop"}]}` + "\n\n" +
		`data: {"choices":[],"usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10}}` + "\n\ndata: [DONE]\n\n"
	got := localCompletion(t, "", "text/event-stream; charset=utf-8", body)
	if got.err != nil || got.done != 1 || got.reasoning.String() != "ab" || got.text.String() != "<tool_call>fake</tool_call>" || len(got.calls)+len(got.starts) != 0 {
		t.Fatalf("text=%q reasoning=%q done=%d err=%v", got.text.String(), got.reasoning.String(), got.done, got.err)
	}
	if len(got.usage) != 1 || got.usage[0].TotalTokens != 10 || got.usage[0].FinishReason != "stop" {
		t.Fatalf("usage: %+v", got.usage)
	}
}

func TestLocalChatToolDeltas(t *testing.T) {
	const body = `data: {"choices":[{"delta":{"tool_calls":[{"index":1,"function":{"name":"second","arguments":"{\"b\":"}},{"index":0,"id":"call_","type":"function","function":{"name":"read_","arguments":""}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"1","function":{"name":"item","arguments":"{\"a\":"}},{"index":1,"function":{"arguments":"2}"}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1}"}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`
	got := localCompletion(t, "", "text/event-stream", body)
	if got.err != nil || got.done != 1 || len(got.calls) != 2 || len(got.starts) != 2 {
		t.Fatalf("calls=%+v starts=%+v done=%d err=%v", got.calls, got.starts, got.done, got.err)
	}
	a, b := got.calls[0], got.calls[1]
	if a.ID != "call_1" || a.Name != "read_item" || a.Arguments != `{"a":1}` || b.ID == "" || b.ID == a.ID || b.Name != "second" || b.Arguments != `{"b":2}` {
		t.Fatalf("misassembled: %+v", got.calls)
	}
	for i, start := range got.starts {
		if start.ID != got.calls[i].ID || start.Name != got.calls[i].Name || start.Arguments != "" {
			t.Fatalf("starts=%+v final=%+v", got.starts, got.calls)
		}
	}
}

func TestLocalChatIndexlessHistory(t *testing.T) {
	const body = `data: {"choices":[{"delta":{"tool_calls":[{"id":"a","function":{"name":"read","arguments":"{\"x\":"}},{"id":"b","function":{"name":"read","arguments":"{\"x\":"}}]}}]}
data: {"choices":[{"delta":{"tool_calls":[{"id":"b","function":{"arguments":"2}"}},{"id":"a","function":{"arguments":"1}"}}]}}]}
data: [DONE]
`
	got := localCompletion(t, "", "text/event-stream", body)
	if got.err != nil || len(got.calls) != 2 || got.calls[0].Arguments != `{"x":1}` || got.calls[1].Arguments != `{"x":2}` {
		t.Fatalf("calls=%+v err=%v", got.calls, got.err)
	}
	c := &client{model: "fixture"}
	req := c.buildRequest(provider.Request{Messages: []provider.Message{
		{Role: provider.RoleAssistant, ToolCalls: got.calls},
		{Role: provider.RoleTool, ToolCallID: "b", Content: "result-b"},
		{Role: provider.RoleTool, ToolCallID: "a", Content: "result-a"},
	}})
	if len(req.Messages) != 3 || req.Messages[1].ToolCallID != "a" || req.Messages[1].Content != "result-a" ||
		req.Messages[2].ToolCallID != "b" || req.Messages[2].Content != "result-b" {
		t.Fatalf("history=%+v", req.Messages)
	}
	data, err := json.Marshal(req.Messages[0].ToolCalls)
	if err != nil || strings.Contains(string(data), `"index":`) {
		t.Fatalf("delta-only index in history: %s, %v", data, err)
	}
}

func TestLocalChatReasoningVariants(t *testing.T) {
	for _, message := range []string{
		`{"content":"<think>plan</think>answer","reasoning_content":"plan"}`,
		`{"content":"answer","reasoning_content":"plan","reasoning":{"tokens":1}}`,
		`{"content":"answer","reasoning":"plan"}`,
	} {
		got := localCompletion(t, "", "application/json", `{"choices":[{"message":`+message+`,"finish_reason":"stop"}]}`)
		if got.err != nil || got.done != 1 || got.text.String() != "answer" || got.reasoning.String() != "plan" || len(got.usage) != 0 {
			t.Fatalf("text=%q reasoning=%q usage=%v err=%v", got.text.String(), got.reasoning.String(), got.usage, got.err)
		}
	}
}

func TestLocalChatLateToolID(t *testing.T) {
	const body = `data: {"choices":[{"delta":{"tool_calls":[{"index":4,"function":{"name":"lookup","arguments":"{"}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":4,"id":"late","function":{"name":"lookup","arguments":"}"}}]},"finish_reason":"tool_calls"}]}

data: {"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}

`
	got := localCompletion(t, "", "text/event-stream", body)
	if got.err != nil || len(got.calls) != 1 || len(got.starts) != 1 || got.starts[0].ID != "late" || got.calls[0].ID != "late" ||
		got.calls[0].Name != "lookup" || got.calls[0].Arguments != "{}" || len(got.usage) != 1 || got.usage[0].FinishReason != "tool_calls" {
		t.Fatalf("starts=%+v calls=%+v usage=%+v err=%v", got.starts, got.calls, got.usage, got.err)
	}
}

func TestLocalChatJSON(t *testing.T) {
	const body = `{
		"choices":[{"message":{"role":"assistant","reasoning":"plan","content":"answer","tool_calls":[
			{"type":"function","function":{"name":"one","arguments":"{\"x\":1}"}},
			{"id":"remote","function":{"name":"two","arguments":{"y":2}}}
		]},"finish_reason":"tool_calls"}],
		"usage":{"prompt_tokens":4,"completion_tokens":1,"total_tokens":5}
	}`
	for _, mime := range []string{"application/json; charset=utf-8", "text/plain"} {
		got := localCompletion(t, "", mime, body)
		if got.err != nil || got.done != 1 || got.text.String() != "answer" || got.reasoning.String() != "plan" {
			t.Fatalf("%s: text=%q reasoning=%q err=%v", mime, got.text.String(), got.reasoning.String(), got.err)
		}
		if len(got.usage) != 1 || got.usage[0].FinishReason != "tool_calls" || got.usage[0].TotalTokens != 5 {
			t.Fatalf("usage: %+v", got.usage)
		}
		if len(got.calls) != 2 || got.calls[0].ID == "" || got.calls[0].Arguments != `{"x":1}` || got.calls[1].ID != "remote" || got.calls[1].Arguments != `{"y":2}` {
			t.Fatalf("JSON calls=%+v", got.calls)
		}
	}
}

func TestLocalChatRejectsIncompleteResponse(t *testing.T) {
	const partial = `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"one","function":{"name":"read","arguments":"{}"}},{"index":1,"function":{"name":"read","arguments":"{"}}]}}]}` + "\n\n"
	for name, body := range map[string]string{
		"cut":               partial,
		"cut before name":   `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{"}}]}}]}` + "\n\n",
		"bad arguments":     partial + "data: [DONE]\n\n",
		"server error":      partial + `data: {"error":{"message":"upstream failure"}}` + "\n\ndata: [DONE]\n\n",
		"error event":       "event: error\ndata: {\"message\":\"failed\"}\n\n",
		"empty error event": "event: error\n\n",
		"finish error":      `data: {"choices":[{"delta":{},"finish_reason":"error"}]}` + "\n\ndata: [DONE]\n\n",
		"string error":      `{"error":"fixture failed"}`,
		"json error":        `{"error":{"message":"fixture failed"}}`,
		"unknown body":      `{"message":"not a completion"}`,
		"truncated JSON":    `{"choices":[{"message":{"content":"unfinished"}}`,
		"trailing JSON":     `{"choices":[{"message":{"content":"ignored"}}]}{}`,
		"missing arguments": `{"choices":[{"message":{"tool_calls":[{"function":{"name":"read"}}]}}]}`,
		"null arguments":    `{"choices":[{"message":{"tool_calls":[{"function":{"name":"read","arguments":null}}]}}]}`,
		"array arguments":   `{"choices":[{"message":{"tool_calls":[{"function":{"name":"read","arguments":"[]"}}]}}]}`,
		"duplicate id":      `{"choices":[{"message":{"tool_calls":[{"id":"a","function":{"name":"one","arguments":"{}"}},{"id":"a","function":{"name":"two","arguments":"{}"}}]}}]}`,
		"non-assistant":     `{"choices":[{"message":{"role":"user","tool_calls":[{"function":{"name":"read","arguments":"{}"}}]}}]}`,
		"untrusted role":    `data: {"choices":[{"delta":{"role":"user","tool_calls":[{"function":{"name":"read","arguments":"{}"}}]}}]}` + "\n\ndata: [DONE]\n\n",
		"no tool payload":   `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}` + "\n\n",
		"missing name":      `{"choices":[{"message":{"tool_calls":[{"function":{"arguments":"{}"}}]}}]}`,
		"length":            `data: {"choices":[{"delta":{"tool_calls":[{"function":{"name":"read","arguments":"{}"}}]},"finish_reason":"length"}]}` + "\n\n",
		"ambiguous":         partial + `data: {"choices":[{"delta":{"tool_calls":[{"function":{"arguments":"}"}}]}}]}` + "\n\ndata: [DONE]\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			mime := "text/event-stream"
			if strings.HasPrefix(body, "{") {
				mime = "application/json"
			}
			got := localCompletion(t, "", mime, body)
			if got.err == nil || got.done != 0 || len(got.calls) != 0 {
				t.Fatalf("calls=%+v done=%d err=%v", got.calls, got.done, got.err)
			}
			if strings.HasPrefix(name, "cut") && !provider.IsStreamInterrupted(got.err) {
				t.Fatalf("cut not classified as interrupted: %v", got.err)
			}
			if (name == "error event" || name == "json error" || name == "string error") && !strings.Contains(got.err.Error(), "failed") {
				t.Fatalf("lost upstream error: %v", got.err)
			}
		})
	}
}
