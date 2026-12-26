package gatewayconnect

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

const (
	chatRoute = "POST /v1/chat/completions"
	callID    = "synthetic-call-39"
	readyArgs = `{"label":"ready"}`
)

func stream(deltas ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, delta := range deltas {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":%s}]}\n\n", delta)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}
}

func toolDelta(index int, id, name, args string) string {
	return fmt.Sprintf(`{"tool_calls":[{"index":%d,"id":%q,"type":"function","function":{"name":%q,"arguments":%q}}]}`, index, id, name, args)
}

func validCall() http.HandlerFunc {
	return stream(toolDelta(0, callID, "studio_check", readyArgs))
}

// Inspect the actual adapter payload. No registered tools, workspace,
// system message, previous conversation or credential belongs in this body.
func checkRound(t *testing.T, r *http.Request, round int) string {
	t.Helper()
	var req struct {
		Model     string
		Stream    bool
		MaxTokens int `json:"max_tokens"`
		Tools     []struct {
			Type     string
			Function struct {
				Name       string
				Parameters struct {
					AdditionalProperties *bool                      `json:"additionalProperties"`
					Properties           map[string]json.RawMessage `json:"properties"`
				}
			}
		}
		Messages []struct {
			Role, Name, Content string
			ToolCallID          string `json:"tool_call_id"`
			ToolCalls           []struct {
				ID, Type string
				Function struct{ Name, Arguments string }
			} `json:"tool_calls"`
		}
	}
	body, err := io.ReadAll(r.Body)
	if err != nil || json.Unmarshal(body, &req) != nil {
		t.Error("invalid probe request body")
		return ""
	}
	if bytes.Contains(body, []byte(testKey)) || req.Model != testModel || !req.Stream ||
		req.MaxTokens != 512 || r.Header.Get("Accept") != "text/event-stream" {
		t.Errorf("round %d: expected a bounded, credential-free streaming payload", round)
	}
	if len(req.Tools) != 1 || req.Tools[0].Type != "function" || req.Tools[0].Function.Name != "studio_check" {
		t.Errorf("round %d: only studio_check should be available", round)
	} else {
		schema := req.Tools[0].Function.Parameters
		if schema.AdditionalProperties == nil || *schema.AdditionalProperties || len(schema.Properties) != 1 || schema.Properties["label"] == nil {
			t.Error("studio_check must only accept a label")
		}
	}
	msgs := req.Messages
	if len(msgs) != 2*round-1 {
		t.Errorf("round %d: unexpected history length %d", round, len(msgs))
		return ""
	}
	if msgs[0].Role != "user" || msgs[0].Content != "Call studio_check once with label ready. Then reply with only the receipt returned by that tool." {
		t.Error("expected only the synthetic connection instruction")
	}
	if round == 1 {
		return ""
	}
	if msgs[1].Role != "assistant" || len(msgs[1].ToolCalls) != 1 {
		t.Error("missing assistant call in second request")
		return ""
	}
	call, result := msgs[1].ToolCalls[0], msgs[2]
	if call.ID != callID || call.Type != "function" || call.Function.Name != "studio_check" || call.Function.Arguments != readyArgs ||
		result.Role != "tool" || result.ToolCallID != call.ID || result.Name != call.Function.Name {
		t.Error("tool result does not match the streamed assistant call")
	}
	if b, err := hex.DecodeString(result.Content); err != nil || len(b) != 5 || strings.Contains(msgs[0].Content, result.Content) {
		t.Error("expected a fresh five-byte hex receipt")
	}
	return result.Content
}

func TestProbePairsStreamedToolAndReceipt(t *testing.T) {
	first := func(w http.ResponseWriter, r *http.Request) {
		checkRound(t, r, 1)
		stream(toolDelta(0, callID, "studio_check", `{"label":`),
			toolDelta(0, "", "", `"ready"}`))(w, r)
	}
	second := func(w http.ResponseWriter, r *http.Request) {
		receipt := checkRound(t, r, 2)
		if len(receipt) != 10 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		stream(fmt.Sprintf(`{"content":%q}`, receipt[:5]), fmt.Sprintf(`{"content":%q}`, receipt[5:]))(w, r)
	}
	for _, tc := range []struct {
		name, path, want, key string
		catalog               []exchange
	}{
		{"custom prefix", "/team/v1", "/team/v1", testKey, []exchange{
			{"GET /team/v1/models", respond(200, testCatalog)},
		}},
		{"native path miss", "/api/v1", "/v1", testKey, []exchange{
			{"GET /api/v1/models", respond(200, testCatalog)},
			{"POST /api/v1/chat/completions", respond(404, "absent")},
		}},
		{"manual model without catalog", "/v1", "/v1", "", []exchange{
			{"GET /v1/models", respond(404, "absent")},
			{"GET /models", respond(405, "absent")},
		}},
		{"empty catalog", "/v1", "/v1", "", []exchange{
			{"GET /v1/models", respond(200, `{"data":[]}`)},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			route := "POST " + tc.want + "/chat/completions"
			base := scriptedServer(t, tc.key, append(tc.catalog, exchange{route, first}, exchange{route, second})...)
			token := tc.key
			if token != "" {
				token = "Bearer " + token
			}
			got := fixture.Probe(t.Context(), base+tc.path, token, " "+testModel+" ")
			if got.Code != "" || got.BaseURL != base+tc.want || got.Model != testModel || got.ElapsedMS < 0 {
				t.Errorf("probe: code=%q base=%q model=%q elapsed=%d", got.Code, got.BaseURL, got.Model, got.ElapsedMS)
			}
			if tc.path == "/team/v1" {
				if len(got.Catalog) != 1 || got.Catalog[0].ID != testModel {
					t.Error("same-endpoint probe lost its private catalog")
				}
			} else if len(got.Catalog) != 0 {
				t.Error("unexpected catalog for an empty, missing or different endpoint")
			}
			assertPrivate(t, got, callID, "studio_check", "receipt", "Catalog", "catalog", "ContextWindow")
		})
	}
}

func TestProbeManualDoesNotRequireListPermission(t *testing.T) {
	for _, path := range []string{"/v1", "/teams/research/v1"} {
		t.Run(path, func(t *testing.T) {
			route := "POST " + path + "/chat/completions"
			base := scriptedServer(t, testKey,
				exchange{route, func(w http.ResponseWriter, r *http.Request) {
					checkRound(t, r, 1)
					stream(toolDelta(0, callID, "studio_check", `{"label":"ready"}`))(w, r)
				}},
				exchange{route, func(w http.ResponseWriter, r *http.Request) {
					receipt := checkRound(t, r, 2)
					stream(fmt.Sprintf(`{"content":%q}`, receipt))(w, r)
				}})
			got := fixture.ProbeManual(t.Context(), base+path+"/chat/completions", "Authorization: Bearer "+testKey, testModel)
			if got.Code != "" || got.BaseURL != base+path || got.Model != testModel || len(got.Catalog) != 0 {
				t.Fatalf("manual connection code=%s metadata=%d", got.Code, len(got.Catalog))
			}
			assertPrivate(t, got)
		})
	}
}

func TestProbeRejectsBeforeNetwork(t *testing.T) {
	base := scriptedServer(t, "")
	for _, tc := range []struct{ address, key, model, code string }{
		{base + "?key=" + testKey, testKey, testModel, "address"},
		{base + "/prefix-" + testKey + "/v1", "Bearer " + testKey, testModel, "key"},
		{base, testKey + "\r\nBad: injected", testModel, "key"},
		{base, testKey, "model-" + testKey, "model"},
		{base, "", "mock-embedding", "model"},
		{base, "", "fake\u202eid", "model"},
	} {
		got := fixture.Probe(t.Context(), tc.address, tc.key, tc.model)
		manual := fixture.ProbeManual(t.Context(), tc.address, tc.key, tc.model)
		if manual.Code != tc.code {
			t.Errorf("manual code=%q, want %q", manual.Code, tc.code)
		}
		assertPrivate(t, manual)
		if got.Code != tc.code {
			t.Errorf("probe code=%q, want %q", got.Code, tc.code)
		}
		assertPrivate(t, got)
	}
	if got := fixture.Inspect(t.Context(), base, "bad key"); got.Code != "key" {
		t.Errorf("invalid catalog key: code=%q", got.Code)
	}
	if got := fixture.Inspect(t.Context(), base+"/"+testKey+"/v1", testKey); got.Code != "key" || got.BaseURL != "" {
		t.Error("catalog must reject a key in the URL without echoing it")
	}
}

func TestProbeStopsAtFailure(t *testing.T) {
	valid := toolDelta(0, callID, "studio_check", readyArgs)
	echo := "private-detail " + testKey
	for _, tc := range []struct {
		name, code string
		round      int
		reply      http.HandlerFunc
	}{
		{"catalog auth", "auth", 0, respond(403, echo)},
		{"catalog busy", "busy", 0, respond(429, echo)},
		{"catalog redirect", "redirect", 0, redirectToTrap(t)},
		{"chat auth", "auth", 1, respond(401, echo)},
		{"chat busy", "busy", 1, respond(429, echo)},
		{"chat redirect", "redirect", 1, redirectToTrap(t)},
		{"bad request", "request", 1, respond(400, echo)},
		{"broken stream", "format", 1, stream("not-json")},
		{"oversized content", "format", 1, stream(fmt.Sprintf(`{"content":%q}`, strings.Repeat("a", 32769)))},
		{"plain echo", "tools", 1, stream(`{"content":"ready"}`)},
		{"wrong tool", "tools", 1, stream(toolDelta(0, callID, "not_a_tool", readyArgs))},
		{"wrong label", "tools", 1, stream(toolDelta(0, callID, "studio_check", `{"label":"wait"}`))},
		{"extra argument", "tools", 1, stream(toolDelta(0, callID, "studio_check", `{"label":"ready","extra":"x"}`))},
		{"long arguments", "tools", 1, stream(toolDelta(0, callID, "studio_check", strings.Repeat(" ", 513)+readyArgs))},
		{"long call ID", "tools", 1, stream(toolDelta(0, strings.Repeat("x", 513), "studio_check", readyArgs))},
		{"two calls", "tools", 1, stream(valid, toolDelta(1, "another", "studio_check", readyArgs))},
		{"wrong receipt", "receipt", 2, stream(`{"content":"not-the-receipt"}`)},
		{"second tool", "receipt", 2, stream(valid)},
		{"result refused", "receipt", 2, respond(422, echo)},
		{"second path miss", "receipt", 2, respond(404, echo)},
		{"second auth", "auth", 2, respond(403, echo)},
		{"second server error", "server", 2, respond(500, echo)},
		{"second redirect", "redirect", 2, redirectToTrap(t)},
		{"second broken stream", "format", 2, stream("not-json")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := []exchange{
				{"GET /v1/models", respond(200, testCatalog)},
				{chatRoute, validCall()},
				{chatRoute, nil},
			}
			steps[tc.round].reply = tc.reply
			base := scriptedServer(t, testKey, steps[:tc.round+1]...)
			got := fixture.Probe(t.Context(), base, testKey, testModel)
			if got.Code != tc.code || got.BaseURL != base+"/v1" {
				t.Errorf("code=%q base=%q, want %q at /v1", got.Code, got.BaseURL, tc.code)
			}
			assertPrivate(t, got, "private-detail", callID)
		})
	}
}

func TestProbeCancellation(t *testing.T) {
	for round, name := range []string{"catalog", "tool", "receipt"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			steps := []exchange{
				{"GET /v1/models", respond(200, testCatalog)},
				{chatRoute, validCall()},
				{chatRoute, nil},
			}
			steps[round].reply = func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				cancel()
				select {
				case <-r.Context().Done():
				case <-time.After(3 * time.Second):
					t.Error("cancel did not close the in-flight request")
				}
			}
			base := scriptedServer(t, "", steps[:round+1]...)
			if got := fixture.Probe(ctx, base, "", testModel); got.Code != "cancelled" {
				t.Errorf("code=%q, want cancelled", got.Code)
			}
		})
	}
	t.Run("expired before start", func(t *testing.T) {
		base := scriptedServer(t, "")
		ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
		defer cancel()
		if got := fixture.Probe(ctx, base, "", testModel); got.Code != "timeout" {
			t.Errorf("code=%q, want timeout", got.Code)
		}
	})
}
