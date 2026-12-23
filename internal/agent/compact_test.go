package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

// fakeProvider returns a fixed reply and records the messages it was asked to
// complete, so tests can drive summarization without a network call.
type fakeProvider struct {
	reply string
	got   []provider.Message
	req   provider.Request
	usage *provider.Usage
}

type scriptedCompactionResponse struct {
	reply string
	err   error
}

type scriptedCompactionProvider struct {
	responses []scriptedCompactionResponse
	requests  []provider.Request
}

func (p *scriptedCompactionProvider) Name() string { return "scripted-compaction" }

func (p *scriptedCompactionProvider) Stream(_ context.Context, req provider.Request) (<-chan provider.Chunk, error) {
	p.requests = append(p.requests, req)
	index := len(p.requests) - 1
	if index >= len(p.responses) {
		index = len(p.responses) - 1
	}
	if index < 0 {
		return nil, fmt.Errorf("scripted provider has no response")
	}
	response := p.responses[index]
	if response.err != nil {
		return nil, response.err
	}
	ch := make(chan provider.Chunk, 2)
	ch <- provider.Chunk{Type: provider.ChunkText, Text: response.reply}
	ch <- provider.Chunk{Type: provider.ChunkDone}
	close(ch)
	return ch, nil
}

func (f *fakeProvider) Name() string { return "fake" }

func (f *fakeProvider) Stream(_ context.Context, req provider.Request) (<-chan provider.Chunk, error) {
	f.got = req.Messages
	f.req = req
	chunks := 2
	if f.usage != nil {
		chunks++
	}
	ch := make(chan provider.Chunk, chunks)
	ch <- provider.Chunk{Type: provider.ChunkText, Text: f.reply}
	if f.usage != nil {
		ch <- provider.Chunk{Type: provider.ChunkUsage, Usage: f.usage}
	}
	ch <- provider.Chunk{Type: provider.ChunkDone}
	close(ch)
	return ch, nil
}

func TestCompactionSummarizerEmitsAttributedUsageReceipt(t *testing.T) {
	prov := &fakeProvider{reply: "summary", usage: &provider.Usage{PromptTokens: 80, CompletionTokens: 20, TotalTokens: 100}}
	sinkEvents := make([]event.Event, 0, 1)
	sink := event.FuncSink(func(e event.Event) {
		if e.Kind == event.Usage {
			sinkEvents = append(sinkEvents, e)
		}
	})
	a := New(prov, tool.NewRegistry(), &Session{}, Options{
		Pricing:          &provider.Pricing{CacheHit: 0.007, Input: 0.22, Output: 0.66, Currency: "$"},
		ProviderEndpoint: "https://api.deepseek.com",
	}, sink)
	ctx, end := WithParentTurn(context.Background())
	defer end()
	parentTurnID, _ := ParentTurn(ctx)
	if _, err := a.summarize(ctx, []provider.Message{{Role: provider.RoleUser, Content: "old context"}}, ""); err != nil {
		t.Fatal(err)
	}
	if len(sinkEvents) != 1 {
		t.Fatalf("usage receipts = %d, want one", len(sinkEvents))
	}
	got := sinkEvents[0]
	if prov.req.ParentTaskID != parentTurnID {
		t.Error("compaction request lost its parent task")
	}
	if got.RequestID == "" || got.RequestID != prov.req.RequestID || got.ParentTurnID != parentTurnID || got.ProviderEndpoint != "https://api.deepseek.com" || got.Usage.TotalTokens != 100 {
		t.Fatalf("compaction usage receipt = %+v, request=%+v", got, prov.req)
	}
}

func compactionFailureSession() *Session {
	return &Session{Messages: []provider.Message{
		{Role: provider.RoleSystem, Content: "sys"},
		{Role: provider.RoleUser, Content: strings.Repeat("important context ", 160)},
		{Role: provider.RoleAssistant, Content: "first answer"},
		{Role: provider.RoleUser, Content: "continue"},
		{Role: provider.RoleAssistant, Content: "second answer"},
		{Role: provider.RoleUser, Content: "latest"},
		{Role: provider.RoleAssistant, Content: "ok"},
	}}
}

func TestCompactModelUnavailablePreservesHistoryAndDoesNotRetry(t *testing.T) {
	prov := &scriptedCompactionProvider{responses: []scriptedCompactionResponse{{err: &provider.APIError{
		Provider: "Token Lens", Status: 404,
		Body: `{"error":{"type":"model_not_found","message":"deployment is unavailable"}}`,
	}}}}
	sess := compactionFailureSession()
	before := sess.Snapshot()
	archiveDir := t.TempDir()
	a := New(prov, tool.NewRegistry(), sess, Options{RecentKeep: 2, ArchiveDir: archiveDir}, event.Discard)

	err := a.compact(context.Background(), "manual", "", true)
	if err == nil || classifyCompactionError(err) != compactionModelUnavailable {
		t.Fatalf("compact error = %v, want model_unavailable", err)
	}
	if len(prov.requests) != 1 {
		t.Fatalf("model unavailable made %d requests, want one", len(prov.requests))
	}
	if !reflect.DeepEqual(sess.Snapshot(), before) {
		t.Fatal("model-unavailable compaction changed the live history")
	}
	entries, readErr := os.ReadDir(archiveDir)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("failed compaction created %d archive files", len(entries))
	}
}

func TestCompactUnsupportedEffortUsesOneScopedOmissionRetry(t *testing.T) {
	prov := &scriptedCompactionProvider{responses: []scriptedCompactionResponse{
		{err: &provider.APIError{Provider: "local", Status: 400, Body: `{"error":{"message":"unsupported parameter reasoning_effort"}}`}},
		{reply: "- preserved summary"},
	}}
	sess := compactionFailureSession()
	a := New(prov, tool.NewRegistry(), sess, Options{RecentKeep: 2}, event.Discard)

	if err := a.compact(context.Background(), "manual", "", true); err != nil {
		t.Fatalf("compact: %v", err)
	}
	if len(prov.requests) != 2 {
		t.Fatalf("requests = %d, want standard plus one fallback", len(prov.requests))
	}
	if prov.requests[0].Purpose != provider.RequestPurposeCompaction || prov.requests[1].Purpose != provider.RequestPurposeCompactionFallback {
		t.Fatalf("request purposes = %q, %q", prov.requests[0].Purpose, prov.requests[1].Purpose)
	}
	if prov.requests[1].ReasoningEffortOverride == nil || *prov.requests[1].ReasoningEffortOverride != "" {
		t.Fatalf("fallback effort override = %v, want explicit omission", prov.requests[1].ReasoningEffortOverride)
	}
	if prov.requests[1].DisableThinking {
		t.Fatal("effort-only fallback unexpectedly disabled thinking")
	}
	if !strings.Contains(sess.Messages[1].Content, "preserved summary") {
		t.Fatal("successful scoped fallback did not commit its summary")
	}
}

func TestCompactRequestShapeUsesToolFreeConversationFallback(t *testing.T) {
	prov := &scriptedCompactionProvider{responses: []scriptedCompactionResponse{
		{err: &provider.APIError{Provider: "local", Status: 422, Body: `{"error":{"message":"invalid request shape"}}`}},
		{reply: "- fallback summary"},
	}}
	sess := compactionFailureSession()
	a := New(prov, tool.NewRegistry(), sess, Options{RecentKeep: 2}, event.Discard)

	if err := a.compact(context.Background(), "manual", "", true); err != nil {
		t.Fatalf("compact: %v", err)
	}
	if len(prov.requests) != 2 || !prov.requests[1].DisableThinking || prov.requests[1].MaxTokens != compactionFallbackMaxTokens {
		t.Fatalf("fallback request = %+v", prov.requests)
	}
	if !strings.Contains(prov.requests[1].Messages[0].Content, "Compatibility fallback") {
		t.Fatalf("fallback prompt did not identify its restricted mode: %q", prov.requests[1].Messages[0].Content)
	}
}

func TestCompactContextTooLargeDoesNotRetryOrMutateHistory(t *testing.T) {
	prov := &scriptedCompactionProvider{responses: []scriptedCompactionResponse{{err: &provider.APIError{
		Provider: "local", Status: 400, Body: `{"error":{"message":"maximum context length exceeded"}}`,
	}}}}
	sess := compactionFailureSession()
	before := sess.Snapshot()
	a := New(prov, tool.NewRegistry(), sess, Options{RecentKeep: 2}, event.Discard)

	if err := a.compact(context.Background(), "manual", "", true); err == nil || classifyCompactionError(err) != compactionContextTooLarge {
		t.Fatalf("compact error = %v, want context_too_large", err)
	}
	if len(prov.requests) != 1 || !reflect.DeepEqual(sess.Snapshot(), before) {
		t.Fatalf("context error retried or changed history: requests=%d", len(prov.requests))
	}
}

func TestMaybeCompactBacksOffAfterProviderFailure(t *testing.T) {
	prov := &scriptedCompactionProvider{responses: []scriptedCompactionResponse{{err: &provider.APIError{
		Provider: "local", Status: 404, Body: `{"error":{"code":"model_not_found"}}`,
	}}}}
	a := New(prov, tool.NewRegistry(), compactionFailureSession(), Options{ContextWindow: 100, RecentKeep: 2}, event.Discard)
	usage := &provider.Usage{PromptTokens: 100}
	a.maybeCompact(context.Background(), usage)
	a.maybeCompact(context.Background(), usage)
	if len(prov.requests) != 1 {
		t.Fatalf("backoff did not suppress repeated auto-compaction: requests=%d", len(prov.requests))
	}
	a.compactionBackoffUntil = time.Now().Add(-time.Millisecond)
	a.maybeCompact(context.Background(), usage)
	if len(prov.requests) != 2 {
		t.Fatalf("expired backoff did not permit a later retry: requests=%d", len(prov.requests))
	}
}

func TestTailStart(t *testing.T) {
	// 10-char content → with tokPerChar 1.0, each non-empty message costs 10
	// "tokens"; tool-call messages carry name+args instead.
	msg := func(role provider.Role, n int) provider.Message {
		return provider.Message{Role: role, Content: strings.Repeat("x", n)}
	}
	u := func(n int) provider.Message { return msg(provider.RoleUser, n) }
	as := func(n int) provider.Message { return msg(provider.RoleAssistant, n) }
	ac := provider.Message{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "1", Name: "f", Arguments: "{}"}}}
	to := func(n int) provider.Message {
		return provider.Message{Role: provider.RoleTool, ToolCallID: "1", Name: "f", Content: strings.Repeat("x", n)}
	}

	sys := provider.Message{Role: provider.RoleSystem}
	cases := []struct {
		name    string
		msgs    []provider.Message
		head    int
		budget  int
		minKeep int
		wantStr int
	}{
		// Budget 25 fits the two newest 10-char messages (20) but not a third (30);
		// the tail stops at the third-from-last.
		{"budget-bounds-tail", []provider.Message{u(10), as(10), u(10), as(10), u(10)}, 0, 25, 2, 3},
		// A single huge recent message can't blow the budget below minKeep: the last
		// two are kept regardless.
		{"min-keep-floor", []provider.Message{u(10), as(10), u(10), as(10), to(9999)}, 0, 25, 2, 3},
		// The boundary lands on an orphan tool result and must move back onto its
		// assistant so the tail begins with the tool_calls.
		{"align-off-tool", []provider.Message{sys, u(10), ac, to(10), ac, to(10)}, 1, 0, 1, 4},
		// A generous budget keeps everything down to the first compactable message
		// after the head.
		{"budget-keeps-all", []provider.Message{sys, u(10), as(10), u(10)}, 1, 100000, 2, 2},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			start := tailStart(tc.msgs, tc.head, tc.budget, 1.0, tc.minKeep)
			if start != tc.wantStr {
				t.Errorf("start = %d, want %d", start, tc.wantStr)
			}
			if tc.msgs[start].Role == provider.RoleTool {
				t.Errorf("recent tail begins with orphan tool message at %d", start)
			}
		})
	}
}

func TestEstimateMessagesTokensIncludesBoundedImageBudget(t *testing.T) {
	image := provider.ImageContent{Path: ".orca/attachments/chart.png", Name: "chart.png", MediaType: "image/png", Size: 5 * 1024 * 1024}
	base := EstimateContextTokens([]provider.Message{{Role: provider.RoleUser, Content: "inspect"}})
	one := EstimateContextTokens([]provider.Message{{Role: provider.RoleUser, Content: "inspect", Images: []provider.ImageContent{image}}})
	two := EstimateContextTokens([]provider.Message{{Role: provider.RoleUser, Content: "inspect", Images: []provider.ImageContent{image, image}}})
	if one <= base {
		t.Fatalf("one image estimate = %d, base = %d; image budget was omitted", one, base)
	}
	if got, want := two-one, one-base; got != want {
		t.Fatalf("second image delta = %d, first image delta = %d; image count should be additive", got, want)
	}

	withHugeData := image
	withHugeData.Data = strings.Repeat("A", 64*1024*1024)
	if got := EstimateContextTokens([]provider.Message{{Role: provider.RoleUser, Images: []provider.ImageContent{withHugeData}}}); got != EstimateContextTokens([]provider.Message{{Role: provider.RoleUser, Images: []provider.ImageContent{image}}}) {
		t.Fatalf("base64 payload changed estimate; hydrated image data must not inflate compaction accounting")
	}

	longMetadata := provider.ImageContent{Path: strings.Repeat("p", 64*1024), Name: strings.Repeat("n", 64*1024), MediaType: "image/png"}
	if got := estimateImageTokens(longMetadata); got != maxEstimatedImageTokensPerImage {
		t.Fatalf("long metadata estimate = %d, want cap %d", got, maxEstimatedImageTokensPerImage)
	}
}

func TestTailStartSmallSession(t *testing.T) {
	sys := provider.Message{Role: provider.RoleSystem}
	usr := provider.Message{Role: provider.RoleUser, Content: "hi"}
	for i, msgs := range [][]provider.Message{
		{sys, usr}, // system + one message: nothing fits the tail; must not index msgs[len]
		{sys},
		{usr},
		{},
	} {
		head := 0
		if len(msgs) > 0 && msgs[0].Role == provider.RoleSystem {
			head = 1
		}
		start := tailStart(msgs, head, 16384, 0.25, 2)
		if start < head || start > len(msgs) {
			t.Errorf("case %d: start=%d out of bounds [%d,%d]", i, start, head, len(msgs))
		}
	}
}

func TestCompactRetainsWholeToolBatch(t *testing.T) {
	dir := t.TempDir()
	s := NewSession("system")
	s.Add(provider.Message{Role: provider.RoleUser, Content: "initial"})
	s.Add(provider.Message{Role: provider.RoleAssistant, Content: strings.Repeat("x", 20000)})
	s.Add(provider.Message{Role: provider.RoleUser, Content: "keep this constraint"})
	calls := []provider.ToolCall{{ID: "x", Name: "grep"}, {ID: "y", Name: "read_file"}, {ID: "z", Name: "glob"}}
	s.Add(provider.Message{Role: provider.RoleAssistant, ToolCalls: calls})
	for _, c := range calls {
		s.AddToolResult(provider.Message{Role: provider.RoleTool, ToolCallID: c.ID, Name: c.Name, Content: strings.Repeat(c.ID, 3200)}, "done", "")
	}
	before := s.Snapshot()
	p := &fakeProvider{reply: "checkpoint"}
	a := New(p, tool.NewRegistry(), s, Options{ContextWindow: 8192, RecentKeep: 2, ArchiveDir: dir}, nil)
	if err := a.compact(t.Context(), "manual", "", true); err != nil {
		t.Fatal(err)
	}
	after := a.requestMessages()
	if len(after) < 6 || !reflect.DeepEqual(after[len(after)-4:], before[len(before)-4:]) {
		t.Fatal("tail lost the calling assistant or one of its three tool results")
	}
	removed := before[1 : len(before)-(len(after)-2)]
	if len(p.got) != 2 || p.got[1].Content != renderTranscript(removed) {
		t.Fatal("a discarded message was not included in the summary request")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("archive entries=%d err=%v", len(entries), err)
	}
	data, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if err != nil || strings.Count(string(data), "\n") != len(removed) || !strings.Contains(string(data), "keep this constraint") {
		t.Fatalf("archive does not cover the summarized region: %v", err)
	}
}

func TestCompactRejectsIncompleteCheckpoint(t *testing.T) {
	for _, reason := range []string{"length", "content_filter", "repetition_truncation", "tool_calls", "stop", ""} {
		t.Run(reason, func(t *testing.T) {
			dir := t.TempDir()
			s := NewSession("system")
			for _, text := range []string{"original", "source", "recent", "last"} {
				s.Add(provider.Message{Role: provider.RoleUser, Content: text})
			}
			before := s.Snapshot()
			p := &fakeProvider{reply: "nonempty checkpoint", usage: &provider.Usage{FinishReason: reason, TotalTokens: 19}}
			a := New(p, tool.NewRegistry(), s, Options{ArchiveDir: dir}, nil)
			err := a.compact(t.Context(), "manual", "", true)
			if reason == "stop" || reason == "" {
				if err != nil || s.RewriteVersion() != 1 {
					t.Fatalf("normal completion rejected: %v", err)
				}
				return
			}
			files, readErr := os.ReadDir(dir)
			if err == nil || !provider.ReplayForbidden(err) || s.RewriteVersion() != 0 ||
				!reflect.DeepEqual(s.Snapshot(), before) || readErr != nil || len(files) != 0 {
				t.Fatalf("incomplete checkpoint committed or retried: err=%v files=%d", err, len(files))
			}
			if stats := s.UsageStats(); stats.TotalTokens != 19 || stats.RequestCount != 1 {
				t.Fatalf("incorrect usage for discarded checkpoint: %+v", stats)
			}
		})
	}
}

func TestCompactReplacesHistory(t *testing.T) {
	prov := &fakeProvider{reply: "- goal: do X\n- changed file Y"}
	bigStep := strings.Repeat("important implementation detail ", 80)
	sess := &Session{Messages: []provider.Message{
		{Role: provider.RoleSystem, Content: "sys"},
		{Role: provider.RoleUser, Content: "task " + bigStep},
		{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "1", Name: "read_file", Arguments: "{}"}}},
		{Role: provider.RoleTool, ToolCallID: "1", Name: "read_file", Content: "file contents"},
		{Role: provider.RoleAssistant, Content: "did a step"},
		{Role: provider.RoleUser, Content: "next"},
		{Role: provider.RoleAssistant, Content: "ok"},
	}}
	dir := t.TempDir()
	a := New(prov, tool.NewRegistry(), sess, Options{RecentKeep: 2, ArchiveDir: dir}, event.Discard)

	if err := a.compact(context.Background(), "manual", "", true); err != nil {
		t.Fatalf("compact: %v", err)
	}
	if got := sess.RewriteVersion(); got != 1 {
		t.Fatalf("rewrite version = %d, want 1", got)
	}

	// system + summary + last 2 verbatim.
	if got := len(sess.Messages); got != 4 {
		t.Fatalf("len = %d, want 4: %+v", got, sess.Messages)
	}
	if sess.Messages[0].Role != provider.RoleSystem {
		t.Errorf("message 0 = %s, want system", sess.Messages[0].Role)
	}
	summary := sess.Messages[1]
	if summary.Role != provider.RoleUser || !strings.Contains(summary.Content, "<context-checkpoint>") || !strings.Contains(summary.Content, "CONTEXT CHECKPOINT") || !strings.Contains(summary.Content, "do X") {
		t.Errorf("summary message = %+v", summary)
	}
	if sess.Messages[2].Content != "next" || sess.Messages[3].Content != "ok" {
		t.Errorf("recent tail not preserved: %+v", sess.Messages[2:])
	}

	// The 4 dropped originals were archived, one JSON object per line.
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("archive dir: entries=%d err=%v", len(entries), err)
	}
	data, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if err != nil {
		t.Fatalf("read archive: %v", err)
	}
	if lines := strings.Count(strings.TrimSpace(string(data)), "\n") + 1; lines != 4 {
		t.Errorf("archived %d lines, want 4:\n%s", lines, data)
	}
	if !strings.HasSuffix(entries[0].Name(), ".jsonl") {
		t.Errorf("archive name = %q, want .jsonl", entries[0].Name())
	}
}

// TestCompactEmitsEvents covers the card-driving signals: a CompactionStarted
// (before the summarizer runs) then a CompactionDone carrying the trigger,
// message count, and summary — in that order.
func TestCompactEmitsEvents(t *testing.T) {
	prov := &fakeProvider{reply: "- goal: do X"}
	sess := &Session{Messages: []provider.Message{
		{Role: provider.RoleSystem, Content: "sys"},
		{Role: provider.RoleUser, Content: "task"},
		{Role: provider.RoleAssistant, Content: "step one"},
		{Role: provider.RoleUser, Content: "more"},
		{Role: provider.RoleAssistant, Content: "step two"},
		{Role: provider.RoleUser, Content: "next"},
		{Role: provider.RoleAssistant, Content: "ok"},
	}}
	var got []event.Event
	sink := event.FuncSink(func(e event.Event) { got = append(got, e) })
	a := New(prov, tool.NewRegistry(), sess, Options{RecentKeep: 2}, sink)

	if err := a.compact(context.Background(), "auto", "", true); err != nil {
		t.Fatalf("compact: %v", err)
	}

	startedAt, doneAt := -1, -1
	for i, e := range got {
		switch e.Kind {
		case event.CompactionStarted:
			startedAt = i
			if e.Compaction.Trigger != "auto" {
				t.Errorf("started trigger = %q, want auto", e.Compaction.Trigger)
			}
		case event.CompactionDone:
			doneAt = i
			c := e.Compaction
			if c.Trigger != "auto" || c.Messages == 0 || !strings.Contains(c.Summary, "do X") {
				t.Errorf("done event = %+v", c)
			}
		}
	}
	if startedAt < 0 {
		t.Fatal("no CompactionStarted event emitted")
	}
	if doneAt < 0 {
		t.Fatal("no CompactionDone event emitted")
	}
	if startedAt > doneAt {
		t.Errorf("CompactionStarted (%d) must precede CompactionDone (%d)", startedAt, doneAt)
	}
}

// TestCompactInjectsFocusAndPreCompactHook checks that /compact <focus> text and
// a PreCompact hook's output both reach the summarizer's system prompt.
func TestCompactInjectsFocusAndPreCompactHook(t *testing.T) {
	prov := &fakeProvider{reply: "- ok"}
	sess := &Session{Messages: []provider.Message{
		{Role: provider.RoleSystem, Content: "sys"},
		{Role: provider.RoleUser, Content: "task"},
		{Role: provider.RoleAssistant, Content: "step one"},
		{Role: provider.RoleUser, Content: "more"},
		{Role: provider.RoleAssistant, Content: "step two"},
		{Role: provider.RoleUser, Content: "next"},
		{Role: provider.RoleAssistant, Content: "ok"},
	}}
	a := New(prov, tool.NewRegistry(), sess, Options{RecentKeep: 2, Hooks: &stubHooks{preCompactOut: "KEEP-THE-MIGRATION-PLAN"}}, event.Discard)

	if err := a.compact(context.Background(), "manual", "focus on the auth refactor", true); err != nil {
		t.Fatalf("compact: %v", err)
	}
	if len(prov.got) == 0 || prov.got[0].Role != provider.RoleSystem {
		t.Fatalf("summarizer wasn't asked with a system prompt: %+v", prov.got)
	}
	sys := prov.got[0].Content
	if !strings.Contains(sys, "CONTEXT CHECKPOINT") {
		t.Errorf("checkpoint system prompt missing CONTEXT CHECKPOINT: %q", sys)
	}
	if !strings.Contains(sys, "focus on the auth refactor") {
		t.Errorf("summary system prompt missing the /compact focus text: %q", sys)
	}
	if !strings.Contains(sys, "KEEP-THE-MIGRATION-PLAN") {
		t.Errorf("summary system prompt missing the PreCompact hook output: %q", sys)
	}
}

func TestManualCompactBypassesAutoCooldown(t *testing.T) {
	prov := &fakeProvider{reply: "- checkpoint"}
	sess := &Session{Messages: []provider.Message{
		{Role: provider.RoleSystem, Content: "sys"},
		{Role: provider.RoleUser, Content: strings.Repeat("old context ", 200)},
		{Role: provider.RoleAssistant, Content: "old answer"},
		{Role: provider.RoleUser, Content: "next"},
		{Role: provider.RoleAssistant, Content: "ok"},
	}}
	a := New(prov, tool.NewRegistry(), sess, Options{ContextWindow: 100, RecentKeep: 2, ArchiveDir: t.TempDir()}, event.Discard)
	a.autoCompactCooldown = true

	if err := a.CompactNow(context.Background(), "manual focus"); err != nil {
		t.Fatalf("CompactNow: %v", err)
	}
	if len(prov.got) == 0 {
		t.Fatal("manual compact should bypass the auto cooldown")
	}
	if !strings.Contains(prov.got[0].Content, "manual focus") {
		t.Fatalf("manual focus missing from checkpoint prompt: %q", prov.got[0].Content)
	}
}

func TestCompactRewriteVersionFeedsCacheDiagnostics(t *testing.T) {
	prov := &fakeProvider{reply: "- summary"}
	sess := &Session{Messages: []provider.Message{
		{Role: provider.RoleSystem, Content: "sys"},
		{Role: provider.RoleUser, Content: "a"},
		{Role: provider.RoleAssistant, Content: "b"},
		{Role: provider.RoleUser, Content: "c"},
		{Role: provider.RoleAssistant, Content: "d"},
		{Role: provider.RoleUser, Content: "e"},
		{Role: provider.RoleAssistant, Content: "f"},
	}}
	a := New(prov, tool.NewRegistry(), sess, Options{RecentKeep: 2}, event.Discard)
	before := CaptureShape("sys", nil, sess.RewriteVersion())

	if err := a.compact(context.Background(), "auto", "", true); err != nil {
		t.Fatalf("compact: %v", err)
	}

	after := CaptureShape("sys", nil, sess.RewriteVersion())
	diag := CompareShape(before, after, &provider.Usage{CacheMissTokens: 10})
	if !diag.PrefixChanged {
		t.Fatalf("diagnostics should report prefix change: %+v", diag)
	}
	if len(diag.PrefixChangeReasons) != 1 || diag.PrefixChangeReasons[0] != "log_rewrite" {
		t.Fatalf("change reasons = %v, want [log_rewrite]", diag.PrefixChangeReasons)
	}
}

func TestCompactFoldsSingleLargeMessage(t *testing.T) {
	prov := &fakeProvider{reply: "- captured the large file contents"}
	sess := &Session{Messages: []provider.Message{
		{Role: provider.RoleSystem, Content: "sys"},
		{Role: provider.RoleTool, ToolCallID: "1", Name: "read_file", Content: strings.Repeat("large output line\n", 500)},
		{Role: provider.RoleUser, Content: "next"},
		{Role: provider.RoleAssistant, Content: "ok"},
	}}
	a := New(prov, tool.NewRegistry(), sess, Options{RecentKeep: 2, ArchiveDir: t.TempDir()}, event.Discard)

	if err := a.compact(context.Background(), "auto", "", false); err != nil {
		t.Fatalf("compact: %v", err)
	}
	if got := len(sess.Messages); got != 4 {
		t.Fatalf("len = %d, want 4: %+v", got, sess.Messages)
	}
	if !strings.Contains(sess.Messages[1].Content, "large file contents") {
		t.Fatalf("single large message was not summarized: %+v", sess.Messages)
	}
	if len(prov.got) == 0 || !strings.Contains(prov.got[1].Content, "large output line") {
		t.Fatalf("summarizer did not receive the large message: %+v", prov.got)
	}
}

func TestCompactSkipsSingleSmallMessage(t *testing.T) {
	prov := &fakeProvider{reply: "- should not be called"}
	sess := &Session{Messages: []provider.Message{
		{Role: provider.RoleSystem, Content: "sys"},
		{Role: provider.RoleUser, Content: "tiny"},
		{Role: provider.RoleUser, Content: "next"},
		{Role: provider.RoleAssistant, Content: "ok"},
	}}
	a := New(prov, tool.NewRegistry(), sess, Options{RecentKeep: 2, ArchiveDir: t.TempDir()}, event.Discard)

	if err := a.compact(context.Background(), "auto", "", false); err != nil {
		t.Fatalf("compact: %v", err)
	}
	if got := len(sess.Messages); got != 4 {
		t.Fatalf("small single message should not compact, len = %d", got)
	}
	if len(prov.got) != 0 {
		t.Fatalf("summarizer was called for tiny region: %+v", prov.got)
	}
}

func TestMaybeCompactThreshold(t *testing.T) {
	// A large early user message gives the fold real value; with a 100-token window
	// the soft (50%), trigger (80%), and force (90%) thresholds are easy to hit.
	newSess := func() *Session {
		return &Session{Messages: []provider.Message{
			{Role: provider.RoleSystem, Content: "sys"},
			{Role: provider.RoleUser, Content: strings.Repeat("a ", 500)},
			{Role: provider.RoleAssistant, Content: "b"},
			{Role: provider.RoleUser, Content: "c"},
			{Role: provider.RoleAssistant, Content: "d"},
			{Role: provider.RoleUser, Content: "e"},
			{Role: provider.RoleAssistant, Content: "f"},
		}}
	}

	// Below 50% of the window: untouched.
	sess := newSess()
	a := New(&fakeProvider{reply: "s"}, tool.NewRegistry(), sess, Options{ContextWindow: 100, RecentKeep: 2, ArchiveDir: t.TempDir()}, event.Discard)
	a.maybeCompact(context.Background(), &provider.Usage{PromptTokens: 49})
	if len(sess.Messages) != 7 {
		t.Errorf("below threshold should not compact, len = %d", len(sess.Messages))
	}

	// At/above 50% only emits a soft notice; it does not rewrite the cache prefix.
	sess = newSess()
	prov := &fakeProvider{reply: "s"}
	var notices []event.Event
	a = New(prov, tool.NewRegistry(), sess, Options{ContextWindow: 100, RecentKeep: 2, ArchiveDir: t.TempDir()}, event.FuncSink(func(e event.Event) {
		if e.Kind == event.Notice {
			notices = append(notices, e)
		}
	}))
	a.maybeCompact(context.Background(), &provider.Usage{PromptTokens: 50})
	if len(sess.Messages) != 7 {
		t.Errorf("soft threshold should not compact, len = %d", len(sess.Messages))
	}
	if len(prov.got) != 0 {
		t.Fatalf("soft threshold called summarizer: %+v", prov.got)
	}
	if len(notices) != 1 || !strings.Contains(notices[0].Text, "context reached 50%") {
		t.Fatalf("soft threshold notice = %+v", notices)
	}
	a.maybeCompact(context.Background(), &provider.Usage{PromptTokens: 60})
	if len(notices) != 1 {
		t.Fatalf("soft threshold notice should only emit once, got %d", len(notices))
	}

	// At/above 80%: compacts when the fold is economically worthwhile. The
	// token-budgeted tail keeps the small recent messages, so the large early
	// message is the only foldable region — folding it installs a summary at
	// index 1 (the count is unchanged because one message becomes one summary).
	sess = newSess()
	a = New(&fakeProvider{reply: "s"}, tool.NewRegistry(), sess, Options{ContextWindow: 100, RecentKeep: 2, ArchiveDir: t.TempDir()}, event.Discard)
	a.maybeCompact(context.Background(), &provider.Usage{PromptTokens: 80})
	if !strings.Contains(sess.Messages[1].Content, "<context-checkpoint>") {
		t.Errorf("compact threshold should fold the large early message, got: %+v", sess.Messages[1])
	}

	// No context window: compaction disabled.
	sess = newSess()
	a = New(&fakeProvider{reply: "s"}, tool.NewRegistry(), sess, Options{RecentKeep: 2, ArchiveDir: t.TempDir()}, event.Discard)
	a.maybeCompact(context.Background(), &provider.Usage{PromptTokens: 1 << 30})
	if len(sess.Messages) != 7 {
		t.Errorf("no window should disable compaction, len = %d", len(sess.Messages))
	}
}

func TestMaybeCompactForceCeilingBypassesEconomics(t *testing.T) {
	sess := &Session{Messages: []provider.Message{
		{Role: provider.RoleSystem, Content: "sys"},
		{Role: provider.RoleUser, Content: "small old request"},
		{Role: provider.RoleAssistant, Content: "small old answer"},
		{Role: provider.RoleUser, Content: "next"},
		{Role: provider.RoleAssistant, Content: "ok"},
	}}
	prov := &fakeProvider{reply: "forced summary"}
	a := New(prov, tool.NewRegistry(), sess, Options{ContextWindow: 100, RecentKeep: 2, ArchiveDir: t.TempDir()}, event.Discard)

	a.maybeCompact(context.Background(), &provider.Usage{PromptTokens: 90})
	// The checkpoint target may shorten the recent tail to land below the target
	// context budget, but it keeps the minimum recent messages.
	//
	if got := len(sess.Messages); got != 4 {
		t.Fatalf("len = %d, want 4 after target-bounded checkpoint: %+v", got, sess.Messages)
	}
	if !strings.Contains(sess.Messages[1].Content, "forced summary") {
		t.Fatalf("forced compact did not install summary: %+v", sess.Messages)
	}
	if len(prov.got) == 0 {
		t.Fatalf("summarizer was not called at force ceiling")
	}
}

func TestMaybeCompactSkipsLowValueRegionBeforeForceCeiling(t *testing.T) {
	sess := &Session{Messages: []provider.Message{
		{Role: provider.RoleSystem, Content: "sys"},
		{Role: provider.RoleUser, Content: "small old request"},
		{Role: provider.RoleAssistant, Content: "small old answer"},
		{Role: provider.RoleUser, Content: "next"},
		{Role: provider.RoleAssistant, Content: "ok"},
	}}
	prov := &fakeProvider{reply: "should not summarize"}
	a := New(prov, tool.NewRegistry(), sess, Options{ContextWindow: 100, RecentKeep: 2, ArchiveDir: t.TempDir()}, event.Discard)

	a.maybeCompact(context.Background(), &provider.Usage{PromptTokens: 80})
	if got := len(sess.Messages); got != 5 {
		t.Fatalf("low-value region should not compact before force ceiling, len = %d", got)
	}
	if len(prov.got) != 0 {
		t.Fatalf("summarizer was called for low-value non-forced region: %+v", prov.got)
	}
}

func TestMaybeCompactFoldsSingleLargeMessageAtThreshold(t *testing.T) {
	sess := &Session{Messages: []provider.Message{
		{Role: provider.RoleSystem, Content: "sys"},
		{Role: provider.RoleUser, Content: strings.Repeat("large prompt chunk ", 500)},
		{Role: provider.RoleUser, Content: "next"},
		{Role: provider.RoleAssistant, Content: "ok"},
	}}
	a := New(&fakeProvider{reply: "single large summary"}, tool.NewRegistry(), sess, Options{ContextWindow: 100, RecentKeep: 2, ArchiveDir: t.TempDir()}, event.Discard)

	a.maybeCompact(context.Background(), &provider.Usage{PromptTokens: 80})
	if got := len(sess.Messages); got != 4 {
		t.Fatalf("len = %d, want 4: %+v", got, sess.Messages)
	}
	if !strings.Contains(sess.Messages[1].Content, "single large summary") {
		t.Fatalf("single large message was not compacted at threshold: %+v", sess.Messages)
	}
}
