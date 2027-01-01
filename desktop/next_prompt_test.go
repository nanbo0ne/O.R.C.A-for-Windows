package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

type promptHTTPBody struct {
	Model     string
	Messages  []struct{ Role, Content string }
	Tools     []json.RawMessage
	MaxTokens int `json:"max_tokens"`
}

func promptHTTPFixture(t *testing.T, gate func(*http.Request, promptHTTPBody)) (*App, *WorkspaceTab, <-chan promptHTTPBody) {
	t.Helper()
	requests := make(chan promptHTTPBody, 16)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		var body promptHTTPBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		requests <- body
		reply := "Synthetic answer for " + body.Model
		if len(body.Messages) == 2 && body.Messages[0].Content == nextPromptInstruction {
			reply = "Can you show an example?"
			if gate != nil {
				gate(r, body)
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", reply)
	}))
	t.Cleanup(server.Close)
	a, _ := libraryFixture(t)
	a.ctx = nil
	cfg := config.LoadForEdit(config.UserConfigPath())
	cfg.DefaultModel = "synthetic/alpha"
	cfg.Providers = []config.ProviderEntry{{
		Name: "synthetic", Kind: "openai", BaseURL: server.URL + "/v1", NoProxy: true, Keyless: true,
		Model: "alpha", Models: []string{"alpha", "bravo"},
	}}
	if err := cfg.SaveTo(config.UserConfigPath()); err != nil {
		t.Fatal(err)
	}
	tab := a.createTabEntryWithID("project", t.TempDir(), "synthetic-topic", "synthetic-tab")
	if err := setTopicTitleWithSource(tab.WorkspaceRoot, tab.TopicID, "Synthetic", topicTitleSourceManual); err != nil {
		t.Fatal(err)
	}
	tab.model = cfg.DefaultModel
	tab.sink = &tabEventSink{tabID: tab.ID, app: a}
	a.tabs[tab.ID], a.tabOrder, a.activeTabID = tab, []string{tab.ID}, tab.ID
	a.buildTabController(tab)
	if tab.Ctrl == nil {
		t.Fatalf("build: %s", tab.StartupErr)
	}
	return a, tab, requests
}

func submitPromptTurn(t *testing.T, a *App, tab *WorkspaceTab, input string) string {
	t.Helper()
	// No Wails window in this test. Keep the actual sink and all telemetry.
	a.ctx, tab.sink.ctx = nil, nil
	previous := tab.Ctrl.TurnStatus().TurnID
	if err := a.Submit(input); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(10 * time.Second)
	for time.Now().Before(until) {
		status := tab.Ctrl.TurnStatus()
		turns := tab.telemetrySnapshot().Turns
		if status.TurnID != "" && status.TurnID != previous && !status.Running && len(turns) != 0 {
			last := turns[len(turns)-1]
			if last.TurnID == status.TurnID && last.State == event.TurnStateFinished {
				if last.Outcome != event.TurnOutcomeSuccess || last.FinalMessageID == "" {
					t.Fatalf("uncommitted turn: %s", last.Outcome)
				}
				waitForAutosaveIdle(t, tab)
				return a.ContextUsageForTab(tab.ID).ModelRef
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no TurnDone: %+v", tab.Ctrl.TurnStatus())
	return ""
}

func TestNextPromptSubmitHTTPAndSwitch(t *testing.T) {
	a, tab, requests := promptHTTPFixture(t, nil)
	for _, model := range []string{"alpha", "bravo"} {
		if model == "bravo" {
			a.ctx = context.Background()
			old := tab.Ctrl
			if err := a.SetModelForTab(tab.ID, "synthetic/bravo"); err != nil || tab.Ctrl == old {
				t.Fatalf("switch: %v", err)
			}
			if a.PredictNextPrompt(tab.ID, "synthetic/bravo", "before-turn") != "" {
				t.Fatal("replayed the old model's answer")
			}
		}
		input := "Explain synthetic " + model
		ref := submitPromptTurn(t, a, tab, input)
		if ref != "synthetic/"+model || len(requests) != 1 || (<-requests).Model != model {
			t.Fatalf("main request for %s: ref=%q pending=%d", model, ref, len(requests))
		}
		before := tab.Ctrl.DisplayHistory()
		if tab.nextPrompt.source == "" || tab.Ctrl.SessionIdentity() == "" || len(before) < 2 || !before[len(before)-2].Composed {
			t.Fatal("missing real source, session or composed user row")
		}
		if a.PredictNextPrompt(tab.ID, "synthetic/alpha-wrong", "wrong") != "" || len(requests) != 0 {
			t.Fatal("wrong source was used")
		}
		if got := a.PredictNextPrompt(tab.ID, ref, "predict-"+model); got != "Can you show an example?" || len(requests) != 1 {
			t.Fatalf("prediction=%q, HTTP requests=%d, ref=%s", got, len(requests), ref)
		}
		req := <-requests
		if req.Model != model || len(req.Tools) != 0 || len(req.Messages) != 2 || req.MaxTokens != 256 || req.Messages[1].Role != "user" {
			t.Fatal("incorrect prediction model, tools, budget or messages")
		}
		var pair map[string]string
		if json.Unmarshal([]byte(req.Messages[1].Content), &pair) != nil || !reflect.DeepEqual(pair, map[string]string{"user": input, "assistant": "Synthetic answer for " + model}) {
			t.Fatal("sent more than the last visible exchange")
		}
		if a.PredictNextPrompt(tab.ID, ref, "again") != "" || len(requests) != 0 || !reflect.DeepEqual(tab.Ctrl.DisplayHistory(), before) {
			t.Fatal("prediction repeated or modified the conversation")
		}
		t.Logf("%s: Submit -> committed TurnDone -> one tool-free HTTP prediction", ref)
	}
}

func TestNextPromptCancelAndStale(t *testing.T) {
	for _, action := range []string{"cancel", "change-source"} {
		t.Run(action, func(t *testing.T) {
			started, release := make(chan struct{}, 2), make(chan struct{})
			a, tab, requests := promptHTTPFixture(t, func(r *http.Request, _ promptHTTPBody) {
				started <- struct{}{}
				select {
				case <-release:
				case <-r.Context().Done():
				}
			})
			ref := submitPromptTurn(t, a, tab, "Synthetic question")
			result := make(chan string, 1)
			go func() { result <- a.PredictNextPrompt(tab.ID, ref, "live") }()
			lifecycleWait(t, started)
			a.CancelNextPrompt(tab.ID, "old")
			if a.PredictNextPrompt(tab.ID, ref, "duplicate") != "" || len(requests) != 2 {
				t.Fatal("overlapping prediction")
			}
			if action == "cancel" {
				a.CancelNextPrompt(tab.ID, "live")
			} else {
				cfg := config.LoadForEdit(config.UserConfigPath())
				p, ok := cfg.Provider("synthetic")
				if !ok {
					t.Fatal("missing synthetic provider")
				}
				p.BaseURL += "/changed"
				if err := cfg.SaveTo(config.UserConfigPath()); err != nil {
					t.Fatal(err)
				}
				close(release)
			}
			select {
			case got := <-result:
				if got != "" {
					t.Fatal("returned a cancelled or stale prediction")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("prediction did not stop")
			}
		})
	}
}

func TestNextPromptAccount(t *testing.T) {
	isolateDesktopUserDirs(t)
	f := newAccountStreamFixture(t, "openai")
	f.settled.Store(true)
	ctx := provider.WithoutRequestReplay(t.Context())
	req := nextPromptRequest(ctx, "synthetic-session", event.NewRequestID(), integrationPrompt, nil)
	if req.ConversationID != "synthetic-session" || !req.DisableThinking {
		t.Fatal("prediction lost session attribution or inherited chat thinking")
	}
	f.mu.Lock()
	f.expectedRequestID = req.RequestID
	f.mu.Unlock()
	stream, err := f.registeredProvider().Stream(ctx, req)
	if err != nil || readNextPrompt(ctx, stream) != integrationOutput {
		t.Fatalf("account prediction failed: %v", err)
	}
	f.assertSettled()
	doc, err := f.document()
	if err != nil || len(doc.Records) != 1 || doc.Records[0].Purpose != "next_prompt" || doc.Records[0].TurnID != req.ParentTaskID {
		t.Fatal("incorrect account receipt attribution")
	}
}

func TestNextPromptReasoningBudget(t *testing.T) {
	for _, tc := range []struct {
		levels []string
		want   string
		budget int
	}{
		{[]string{"high", "xhigh", "low"}, "low", 1024},
		{[]string{"low", "none"}, "none", 256},
		{nil, "", 1024},
	} {
		e := &config.ProviderEntry{Name: "relay-test", Model: "lens-main", Kind: "openai", BaseURL: "https://relay.example/v1", Effort: "xhigh", SupportedEfforts: tc.levels}
		r := nextPromptRequest(t.Context(), "session", "turn", "hi", e)
		got := ""
		if r.ReasoningEffortOverride != nil {
			got = *r.ReasoningEffortOverride
		}
		if got != tc.want || r.MaxTokens != tc.budget || r.DisableThinking != (got == "") || e.Effort != "xhigh" {
			t.Fatalf("levels=%v, effort=%q, max=%d, disabled=%t", tc.levels, got, r.MaxTokens, r.DisableThinking)
		}
	}
}

func TestNextPromptRejectsUnsafeStream(t *testing.T) {
	for _, chunk := range []provider.Chunk{
		{Type: provider.ChunkToolCall}, {Type: provider.ChunkToolCallStart}, {Type: provider.ChunkError},
		{Type: provider.ChunkText, Text: strings.Repeat("x", 513)},
		{Type: provider.ChunkText, Text: "Assistant: answering"},
		{Type: provider.ChunkText, Text: "first\nsecond"},
		{Type: provider.ChunkUsage, Usage: &provider.Usage{FinishReason: "length"}},
	} {
		ch := make(chan provider.Chunk, 3)
		ch <- chunk
		ch <- provider.Chunk{Type: provider.ChunkText, Text: "suggestion"}
		ch <- provider.Chunk{Type: provider.ChunkDone}
		if readNextPrompt(t.Context(), ch) != "" {
			t.Fatal("unsafe response accepted")
		}
	}
}

func TestNextPromptInputPrivacy(t *testing.T) {
	rows := []agent.DisplayEntry{
		{Kind: "message", Message: provider.Message{Role: provider.RoleUser, Content: "hidden-old"}},
		{Kind: "message", Composed: true, DisplayText: "Please review @[private.txt](.orca/attachments/hidden.txt) @.orca/attachments/hidden.png", Message: provider.Message{Role: provider.RoleUser, Content: "hidden-composed", Files: []provider.FileContent{{Data: []byte("hidden-file")}}}},
		{Kind: "message", Message: provider.Message{Role: provider.RoleAssistant, Content: "hidden-call", ToolCalls: []provider.ToolCall{{Name: "hidden"}}}},
		{Kind: "message", Message: provider.Message{Role: provider.RoleTool, Content: "hidden-result"}},
		{Kind: "message", Message: provider.Message{Role: provider.RoleAssistant, Content: "Reviewed", ReasoningContent: "hidden-thought"}},
	}
	input := nextPromptInput(rows)
	if input == "" || strings.Contains(input, "hidden") || strings.Contains(input, "private") || !strings.Contains(input, "Please review") {
		t.Fatal("unsafe projection")
	}
	rows[1].DisplayText = ""
	if nextPromptInput(rows) != "" || nextPromptInput(rows[:4]) != "" {
		t.Fatal("used hidden user content or partial answer")
	}
}
