package agent

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func measured(n float64) *float64 { return &n }

func TestSessionUsageReceiptsMergeAndMetrics(t *testing.T) {
	s := NewSession("synthetic")
	s.RecordRequest(RequestReceipt{ID: "one", Context: true, Usage: &provider.Usage{PromptTokens: 100, CacheHitTokens: 80}})
	s.RecordRequest(RequestReceipt{ID: "one", Context: true, Usage: &provider.Usage{CompletionTokens: 20, ReasoningTokens: 5, ReasoningTokensAvailable: true}, DurationMs: measured(1000), TTFTMs: measured(200), DecodeMs: measured(800)})
	s.RecordRequest(RequestReceipt{ID: "one", Usage: &provider.Usage{}})
	s.RecordRequest(RequestReceipt{ID: "two", Context: true, Usage: &provider.Usage{PromptTokens: 150, CompletionTokens: 30}, DurationMs: measured(2000), TTFTMs: measured(400), DecodeMs: measured(1600)})
	s.RecordRequest(RequestReceipt{ID: "aux", Usage: &provider.Usage{PromptTokens: 10, CompletionTokens: 2}})
	s.RecordUsageEvent(event.Event{Kind: event.TurnStarted, TurnID: "turn"})
	s.RecordUsageEvent(event.Event{Kind: event.TurnStarted, TurnID: "turn"})
	s.RecordUsageEvent(event.Event{Kind: event.ToolResult, Tool: event.Tool{ID: "tool", DurationMs: 123}})
	s.RecordUsageEvent(event.Event{Kind: event.ToolResult, Tool: event.Tool{ID: "tool", DurationMs: 123}})
	v := s.UsageStats()
	if v.RequestCount != 3 || v.PromptTokens != 260 || v.CompletionTokens != 52 || v.TotalTokens != 312 || v.ReasoningTokens != 5 || v.CacheHitTokens != 80 {
		t.Fatalf("totals: %+v", v)
	}
	if !v.ReasoningTokensPartial || !v.ReasoningTokensAvailable || v.TurnCount != 1 || v.ToolCount != 1 || v.ToolDurationMs != 123 {
		t.Fatalf("counts: %+v", v)
	}
	if v.AverageTTFTMs == nil || *v.AverageTTFTMs != 300 || v.OutputTPS == nil || *v.OutputTPS != 50.0/2.4 || v.ModelDurationMs != 3000 {
		t.Fatalf("metrics: %+v", v)
	}
	if !slices.Contains(v.Missing, "modelDurationMs") {
		t.Fatal("auxiliary timing must be missing")
	}
	if used, ok := s.ContextUsage(); !ok || used != 150 {
		t.Fatalf("context = %d/%v", used, ok)
	}
	if s.LastUsage().PromptTokens != 150 {
		t.Fatal("auxiliary overwrote last main receipt")
	}
}

func TestMissingInputPersistsOnlyAsLastMeasurement(t *testing.T) {
	s := NewSession("synthetic")
	s.Add(provider.Message{Role: provider.RoleUser, Content: "fixture"})
	rt := RuntimeContext{Generation: 5, ContextWindow: 16384}
	s.setRuntimeContext(rt)
	first := RequestReceipt{ID: "first", Context: true, Runtime: rt, Usage: &provider.Usage{PromptTokens: 2048, CompletionTokens: 30}}
	s.RecordRequest(first)
	s.RecordRequest(RequestReceipt{ID: "partial", Context: true, Runtime: rt, Usage: &provider.Usage{CompletionTokens: 12}})
	s.setRuntimeContext(rt)
	if n, current := s.ContextUsage(); n != 2048 || current {
		t.Fatalf("partial measurement: %d %v", n, current)
	}
	path := filepath.Join(t.TempDir(), "gap.jsonl")
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	restored, err := LoadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	restored.RecordRequest(RequestReceipt{ID: "missing", Context: true, DurationMs: measured(10)})
	if n, current := restored.ContextUsage(); n != 2048 || current {
		t.Fatal("restart lost prior input or claimed current")
	}
	if got := restored.UsageStats(); got.TotalTokens != 2090 || got.UsageRequestCount != 2 || got.RequestCount != 3 {
		t.Fatalf("re-counted an old request: %+v", got)
	}
	next := RequestReceipt{ID: "next", Context: true, Runtime: rt, Usage: &provider.Usage{PromptTokens: 3187, CompletionTokens: 3}}
	restored.RecordRequest(next)
	if n, current := restored.ContextUsage(); n != 3187 || !current {
		t.Fatal("failed to recover new measurement")
	}
	restored.RewriteContext([]provider.Message{{Role: provider.RoleSystem, Content: "summary"}}, &DisplayEntry{})
	restored.RecordRequest(next)
	restored.RecordRequest(RequestReceipt{ID: "late", Context: true, Runtime: rt, PromptChars: 12, Usage: &provider.Usage{PromptTokens: 999}})
	if n, _ := restored.ContextUsage(); n != 0 {
		t.Fatal("late receipt revived a compacted window")
	}
}

func TestUsageIdentityDoesNotStoreEndpoint(t *testing.T) {
	a := &Agent{providerEndpoint: "https://one.invalid/v1?token=fixture"}
	a.SetUsageIdentity("provider/model")
	id := a.UsageIdentity()
	if len(id) != 64 {
		t.Fatalf("expected digest length; got %d", len(id))
	}
	b := &Agent{providerEndpoint: "https://two.invalid/v1"}
	b.SetUsageIdentity("provider/model")
	if b.UsageIdentity() == id {
		t.Fatal("different endpoints shared an identity")
	}
}

func TestSessionUsagePersistsRebuildAndCompaction(t *testing.T) {
	s := NewSession("synthetic")
	s.Add(provider.Message{Role: provider.RoleUser, Content: "fixture"})
	s.RecordRequest(RequestReceipt{ID: "one", Context: true, Usage: &provider.Usage{PromptTokens: 70000, CompletionTokens: 300}, DurationMs: measured(2000)})
	rebuilt := s.WithContext(s.Snapshot())
	path := filepath.Join(t.TempDir(), "synthetic.jsonl")
	if err := rebuilt.Save(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s.UsageStats(), loaded.UsageStats()) {
		t.Fatal("stats lost across rebuild/restart")
	}
	if used, ok := loaded.ContextUsage(); !ok || used != 70000 {
		t.Fatal("occupancy lost")
	}
	loaded.RewriteContext([]provider.Message{{Role: provider.RoleSystem, Content: "summary fixture"}}, &DisplayEntry{})
	loaded.RecordUsageEvent(event.Event{Kind: event.Usage, RequestID: "one", Usage: s.LastUsage()})
	if _, ok := loaded.ContextUsage(); ok {
		t.Fatal("compacted occupancy revived by a replay")
	}
	if loaded.UsageStats().TotalTokens != 70300 || loaded.LastUsage() == nil {
		t.Fatal("compaction erased cumulative/last receipt")
	}
	loaded.RecordRequest(RequestReceipt{ID: "two", Context: true, Usage: &provider.Usage{PromptTokens: 100, CompletionTokens: 10}})
	if used, ok := loaded.ContextUsage(); !ok || used != 100 {
		t.Fatal("new occupancy not measured")
	}
	if loaded.UsageStats().TotalTokens != 70410 {
		t.Fatal("cumulative totals replaced by context occupancy")
	}
}

func TestSessionUsageMissingAndPartial(t *testing.T) {
	s := NewSession("")
	s.RecordRequest(RequestReceipt{ID: "empty"})
	s.RecordRequest(RequestReceipt{ID: "zero", Usage: &provider.Usage{}})
	s.RecordRequest(RequestReceipt{ID: "partial", Context: true, Usage: &provider.Usage{CompletionTokens: 10}})
	v := s.UsageStats()
	if v.RequestCount != 3 || v.UsageRequestCount != 1 || v.TotalTokens != 10 || v.AverageTTFTMs != nil || v.OutputTPS != nil {
		t.Fatalf("unknown values invented: %+v", v)
	}
	if !slices.Contains(v.Missing, "usage") || !slices.Contains(v.Missing, "promptTokens") {
		t.Fatal(v.Missing)
	}
	if _, ok := s.ContextUsage(); ok {
		t.Fatal("output-only receipt cannot measure context")
	}
}

func TestSessionUsageReportedZeroReasoningAndTimingBoundary(t *testing.T) {
	s := NewSession("fixture")
	s.RecordRequest(RequestReceipt{ID: "zero-reasoning", Usage: &provider.Usage{ReasoningTokensAvailable: true}})
	v := s.UsageStats()
	if !v.ReasoningTokensAvailable || v.ReasoningTokensPartial || v.ReasoningTokens != 0 || !slices.Contains(v.Missing, "totalTokens") {
		t.Fatalf("explicit zero reasoning lost: %+v", v)
	}
	m := newRequestMeasurement("fixture", true)
	m.observe(provider.Chunk{Type: provider.ChunkText, Text: "fixture"})
	m.observe(provider.Chunk{Type: provider.ChunkDone})
	first := m.receipt()
	second := m.receipt()
	if *first.DurationMs != *second.DurationMs {
		t.Fatal("post-stream work changed measured model duration")
	}
}

func TestSessionUsageLongConcurrentReplay(t *testing.T) {
	s := NewSession("synthetic")
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 3000; i++ {
				s.RecordRequest(RequestReceipt{ID: fmt.Sprint(i), Usage: &provider.Usage{PromptTokens: 1000000, CompletionTokens: 10}})
				if i%500 == 0 {
					_ = s.UsageStats()
				}
			}
		}()
	}
	wg.Wait()
	v := s.UsageStats()
	if v.RequestCount != 3000 || int64(v.PromptTokens) != 3000000000 || int64(v.TotalTokens) != 3000030000 {
		t.Fatalf("long totals: %+v", v)
	}
}

func TestSessionUsageStreamNilDuplicateMultiToolAndReset(t *testing.T) {
	p := testutil.NewMock("fixture", testutil.Turn{Chunks: []provider.Chunk{
		{Type: provider.ChunkUsage, Usage: nil},
		{Type: provider.ChunkUsage, Usage: &provider.Usage{PromptTokens: 100, CacheHitTokens: 50}},
		{Type: provider.ChunkUsage, Usage: &provider.Usage{PromptTokens: 100, CacheHitTokens: 50}},
		{Type: provider.ChunkUsage, Usage: &provider.Usage{CompletionTokens: 10}},
		{Type: provider.ChunkText, Text: "Done."}, {Type: provider.ChunkDone},
	}}, testutil.Turn{Text: "Done.", Usage: &provider.Usage{PromptTokens: 200, CompletionTokens: 20}})
	a := New(p, tool.NewRegistry(), NewSession("fixture"), Options{}, event.Discard)
	if err := a.Run(context.Background(), "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := a.Run(context.Background(), "fixture two"); err != nil {
		t.Fatal(err)
	}
	v := a.Session().UsageStats()
	if v.RequestCount != 2 || v.TurnCount != 2 || v.PromptTokens != 300 || v.CacheHitTokens != 50 || v.CompletionTokens != 30 || v.ModelDurationSampleCount != 2 {
		t.Fatalf("stream stats: %+v", v)
	}
	if h, _ := a.SessionCache(); h != 50 {
		t.Fatalf("cache duplicated: %d", h)
	}
	a.SetSession(NewSession("new"))
	if a.LastUsage() != nil || a.Session().UsageStats().RequestCount != 0 {
		t.Fatal("new session inherited previous usage")
	}
}

func TestSessionUsageMultiRoundTools(t *testing.T) {
	p := testutil.NewMock("fixture",
		testutil.Turn{ToolCalls: []provider.ToolCall{{ID: "first", Name: "echo", Arguments: `{"text":"one"}`}}, Usage: &provider.Usage{PromptTokens: 100, CompletionTokens: 10}},
		testutil.Turn{ToolCalls: []provider.ToolCall{{ID: "second", Name: "echo", Arguments: `{"text":"two"}`}}, Usage: &provider.Usage{PromptTokens: 200, CompletionTokens: 20}},
		testutil.Turn{Text: "Done.", Usage: &provider.Usage{PromptTokens: 300, CompletionTokens: 30}},
	)
	reg := tool.NewRegistry()
	reg.Add(echoTool{})
	a := New(p, reg, NewSession("fixture"), Options{MaxSteps: 10}, event.Discard)
	if err := a.Run(context.Background(), "fixture"); err != nil {
		t.Fatal(err)
	}
	v := a.Session().UsageStats()
	if v.RequestCount != 3 || v.TurnCount != 1 || v.ToolCount != 2 || v.TotalTokens != 660 || v.PromptTokens != 600 || v.CompletionTokens != 60 {
		t.Fatalf("multi-round stats: %+v", v)
	}
	if u := a.LastUsage(); u.PromptTokens != 300 {
		t.Fatalf("last receipt: %+v", u)
	}
	if p := v.LatestTurn; p == nil || p.Requests != 3 || p.CompletionTokens != 60 || p.TTFTMs == nil || (p.Samples > 0) != (p.OutputTPS != nil) {
		t.Fatalf("latest host turn must include the three main calls: %+v", p)
	}
}

func TestTurnPerformanceFirstThoughtAndToolBoundary(t *testing.T) {
	m := newRequestMeasurement("stream", true)
	at := func(ms int, kind provider.ChunkType, text string) {
		m.observeAt(provider.Chunk{Type: kind, Text: text}, m.started.Add(time.Duration(ms)*time.Millisecond))
	}
	at(30, provider.ChunkReasoning, "")
	at(100, provider.ChunkReasoning, "one")
	at(250, provider.ChunkUsage, "")
	at(400, provider.ChunkReasoning, "two")
	at(600, provider.ChunkText, "answer")
	at(650, provider.ChunkReasoning, "three")
	at(750, provider.ChunkToolCallStart, "")
	at(1100, provider.ChunkDone, "")
	r := m.receipt()
	if *r.TTFTMs != 100 || *r.ReasoningMs != 600 || *r.DecodeMs != 1000 {
		t.Fatalf("first=%v thinking=%v decode=%v", *r.TTFTMs, *r.ReasoningMs, *r.DecodeMs)
	}
	m = newRequestMeasurement("thought-only", true)
	at(50, provider.ChunkReasoning, "one")
	at(450, provider.ChunkDone, "")
	if r := m.receipt(); *r.ReasoningMs != 400 || *r.DecodeMs != 400 {
		t.Fatalf("thought-only response: %+v", r)
	}
	m = newRequestMeasurement("one-buffer", true)
	at(120, provider.ChunkReasoning, "one")
	at(120, provider.ChunkText, "text")
	at(120, provider.ChunkDone, "")
	if r := m.receipt(); *r.TTFTMs != 120 || r.DecodeMs != nil || r.ReasoningMs != nil {
		t.Fatalf("a single batch provides TTFT but no measurable interval: %+v", r)
	}
	m = newRequestMeasurement("fractional", true)
	start := m.started.Add(574386600 * time.Nanosecond)
	m.observeAt(provider.Chunk{Type: provider.ChunkReasoning, Text: "one"}, start)
	m.observeAt(provider.Chunk{Type: provider.ChunkDone}, start.Add(49830700*time.Nanosecond))
	if r := m.receipt(); *r.DecodeMs != *r.ReasoningMs {
		t.Fatalf("inconsistent rounding for the same interval: %+v", r)
	}
}

func TestLatestTurnIgnoresHistoryAndAuxiliaryWork(t *testing.T) {
	s := NewSession("fixture")
	begin := func(id string) {
		s.RecordUsageEvent(event.Event{Kind: event.TurnStarted, TurnID: id})
		s.Add(provider.Message{Role: provider.RoleUser, Content: id})
	}
	begin("old")
	s.RecordRequest(RequestReceipt{ID: "old", Context: true, TTFTMs: measured(8100), DecodeMs: measured(5000), Usage: &provider.Usage{CompletionTokens: 10000}})
	begin("current")
	if p := s.UsageStats().LatestTurn; p == nil || p.TTFTMs != nil || p.OutputTPS != nil {
		t.Fatalf("waiting turn inherited old values: %+v", p)
	}
	s.RecordRequest(RequestReceipt{ID: "a", MainTurnID: "current", TTFTMs: measured(125)})
	if p := s.UsageStats().LatestTurn; *p.TTFTMs != 125 || p.OutputTPS != nil {
		t.Fatalf("first event: %+v", p)
	}
	s.RecordRequest(RequestReceipt{ID: "a", Context: true, DecodeMs: measured(500), ReasoningMs: measured(350), Usage: &provider.Usage{CompletionTokens: 80, ReasoningTokens: 50}})
	s.RecordUsageEvent(event.Event{Kind: event.ToolResult, Tool: event.Tool{ID: "delay", DurationMs: 60000}})
	s.RecordRequest(RequestReceipt{ID: "aux", DecodeMs: measured(5000), Usage: &provider.Usage{CompletionTokens: 5000}})
	s.RecordRequest(RequestReceipt{ID: "late", Context: true, MainTurnID: "old", DecodeMs: measured(9000), Usage: &provider.Usage{CompletionTokens: 9000}})
	s.RecordRequest(RequestReceipt{ID: "b", Context: true, MainTurnID: "current", TTFTMs: measured(3200), DecodeMs: measured(1500), ReasoningMs: measured(900), Usage: &provider.Usage{CompletionTokens: 120, ReasoningTokens: 70}})
	s.RecordRequest(RequestReceipt{ID: "b", Usage: &provider.Usage{CompletionTokens: 120}})
	p := s.UsageStatsWithReceipts([]RequestReceipt{{ID: "a", Usage: &provider.Usage{CompletionTokens: 80}}}).LatestTurn
	if p == nil || p.Requests != 2 || p.Samples != 2 || *p.TTFTMs != 125 || *p.OutputTPS != 100 || p.DecodeMs != 2000 || p.CompletionTokens != 200 || *p.ReasoningTokens != 120 || *p.ReasoningMs != 1250 || p.ReasoningPartial {
		t.Fatalf("unexpected turn performance: %+v", p)
	}
	*p.ReasoningMs = 0
	*p.TTFTMs = 1
	if again := s.UsageStats().LatestTurn; *again.TTFTMs != 125 || *again.ReasoningMs != 1250 {
		t.Fatal("mutable measurement escaped")
	}
	begin("legacy")
	s.RecordRequest(RequestReceipt{ID: "legacy", Context: true, TTFTMs: measured(400), DecodeMs: measured(800), Usage: &provider.Usage{CompletionTokens: 40, ReasoningTokens: 10}})
	if p := s.UsageStats().LatestTurn; *p.TTFTMs != 400 || *p.OutputTPS != 50 || p.ReasoningMs != nil || !p.ReasoningPartial {
		t.Fatalf("legacy boundary or missing reasoning time: %+v", p)
	}
	s.RecordRequest(RequestReceipt{ID: "untimed", Context: true, Usage: &provider.Usage{CompletionTokens: 200, ReasoningTokens: 20}})
	if p := s.UsageStats().LatestTurn; p.Samples != 1 || p.Requests != 2 || *p.OutputTPS != 50 || *p.ReasoningTokens != 30 || p.CompletionTokens != 240 {
		t.Fatalf("unpaired tokens skewed speed: %+v", p)
	}
}

func TestSessionUsageSummaryDoesNotChangeOccupancy(t *testing.T) {
	s := NewSession("fixture")
	s.RecordRequest(RequestReceipt{ID: "main", Context: true, Usage: &provider.Usage{PromptTokens: 10000, CompletionTokens: 100}})
	p := testutil.NewMock("fixture", testutil.Turn{Text: "summary", Usage: &provider.Usage{PromptTokens: 8000, CompletionTokens: 200}})
	a := New(p, tool.NewRegistry(), s, Options{}, event.Discard)
	if _, err := a.summarizeAttempt(context.Background(), s.Snapshot(), "", summaryAttempt{}); err != nil {
		t.Fatal(err)
	}
	if v := s.UsageStats(); v.RequestCount != 2 || v.TotalTokens != 18300 {
		t.Fatalf("summary stats: %+v", v)
	}
	if used, ok := s.ContextUsage(); !ok || used != 10000 {
		t.Fatalf("summary changed context to %d/%v", used, ok)
	}
}

func TestSessionUsageFailureWithoutUsageAndDefensiveCopies(t *testing.T) {
	p := testutil.NewMock("fixture", testutil.Turn{StreamError: fmt.Errorf("fixture failure")})
	a := New(p, tool.NewRegistry(), NewSession("fixture"), Options{}, event.Discard)
	if err := a.Run(context.Background(), "fixture"); err == nil {
		t.Fatal("wanted failure")
	}
	v := a.Session().UsageStats()
	if v.RequestCount != 1 || v.UsageRequestCount != 0 || v.TotalTokens != 0 || v.AverageTTFTMs != nil || v.OutputTPS != nil || !slices.Contains(v.Missing, "usage") {
		t.Fatalf("failure stats: %+v", v)
	}
	u := &provider.Usage{PromptTokens: 50}
	ms := measured(12)
	a.Session().RecordRequest(RequestReceipt{ID: "copy", Context: true, Usage: u, DurationMs: ms})
	u.PromptTokens = 999
	*ms = 999
	a.LastUsage().PromptTokens = 999
	if v := a.Session().UsageStats(); v.PromptTokens != 50 || v.ModelDurationMs >= 999 {
		t.Fatalf("caller mutated ledger: %+v", v)
	}
}

func TestSessionUsageNoReplayPreservesOriginalReceiptSeparately(t *testing.T) {
	for _, interrupted := range []bool{false, true} {
		t.Run(fmt.Sprint(interrupted), func(t *testing.T) {
			cause := error(errors.New("synthetic failed completion"))
			if interrupted {
				cause = &provider.StreamInterruptedError{Err: cause}
			}
			failure := provider.NoRequestReplay(cause)
			u := &provider.Usage{PromptTokens: 3, CompletionTokens: 6, TotalTokens: 9}
			p := testutil.NewMock("fixture", testutil.Turn{Chunks: []provider.Chunk{
				{Type: provider.ChunkText, Text: "partial"},
				{Type: provider.ChunkToolCall, ToolCall: &provider.ToolCall{ID: "do-not-execute", Name: "echo", Arguments: `{}`}},
				{Type: provider.ChunkUsage, Usage: u}, {Type: provider.ChunkError, Err: failure},
			}})
			s := NewSession("fixture")
			sink := &recordSink{}
			a := New(p, tool.NewRegistry(), s, Options{}, sink)
			_, _, _, calls, receipt, recoverable, started, err := a.stream(context.Background(), 1, "failed-request", requestFrame{schemas: a.toolSchemas()})
			if receipt != u || calls != nil || recoverable || !started || !errors.Is(err, cause) || !provider.ReplayForbidden(err) {
				t.Fatalf("unsafe failed stream: receipt=%p want=%p calls=%v recoverable=%v started=%v err=%v", receipt, u, calls, recoverable, started, err)
			}
			if p.CallCount() != 1 || len(sink.kinds(event.Usage)) != 0 || len(sink.kinds(event.AnswerCommitted)) != 0 {
				t.Fatal("failure replayed or published success")
			}
			if v := s.UsageStats(); v.RequestCount != 1 || v.TotalTokens != 9 || v.ToolCount != 0 || v.OutputTPS != nil {
				t.Fatalf("failed ledger: %+v", v)
			}
			u.TotalTokens = 999
			view := s.UsageStatsWithReceipts([]RequestReceipt{{ID: "failed-request", Usage: &provider.Usage{PromptTokens: 3, CompletionTokens: 6, TotalTokens: 9}}})
			if view.RequestCount != 1 || view.TotalTokens != 9 || s.UsageStats().TotalTokens != 9 {
				t.Fatal("raw receipt mutation or replay changed the ledger")
			}
		})
	}
}

type usageDiagnosticProvider struct{ requests []provider.Request }

func (*usageDiagnosticProvider) Name() string { return "synthetic-usage-diagnostic" }

func (p *usageDiagnosticProvider) Stream(ctx context.Context, r provider.Request) (<-chan provider.Chunk, error) {
	p.requests = append(p.requests, r)
	ch := make(chan provider.Chunk, 3)
	if len(p.requests) == 1 {
		provider.RecordCancellationDiagnostic(ctx, syntheticCancellationSnapshot{})
		ch <- provider.Chunk{Type: provider.ChunkUsage, Usage: &provider.Usage{PromptTokens: 3, CompletionTokens: 6, TotalTokens: 9}}
		ch <- provider.Chunk{Type: provider.ChunkText, Text: "partial"}
	} else {
		ch <- provider.Chunk{Type: provider.ChunkText, Text: "Done."}
		ch <- provider.Chunk{Type: provider.ChunkUsage, Usage: &provider.Usage{PromptTokens: 10, CompletionTokens: 4, TotalTokens: 14}}
	}
	ch <- provider.Chunk{Type: provider.ChunkDone}
	close(ch)
	return ch, nil
}

func TestSessionUsageCancellationDiagnosticRestoreAndNewRequestID(t *testing.T) {
	u := &provider.Usage{PromptTokens: 3, CompletionTokens: 6, TotalTokens: 9}
	p := &usageDiagnosticProvider{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := NewSession("fixture")
	sink := &recordSink{}
	a := New(p, tool.NewRegistry(), s, Options{}, event.FuncSink(func(e event.Event) {
		sink.Emit(e)
		if e.Kind == event.Text {
			cancel()
		}
	}))
	err := a.Run(ctx, "fixture")
	if !errors.Is(err, context.Canceled) || !provider.ReplayForbidden(err) || len(p.requests) != 1 || len(sink.kinds(event.AnswerCommitted)) != 0 {
		t.Fatalf("cancel diagnostic/replay: %v", err)
	}
	if v := s.UsageStats(); v.RequestCount != 1 || v.TotalTokens != 9 || v.ToolCount != 0 {
		t.Fatalf("cancelled usage: %+v", v)
	}
	path := filepath.Join(t.TempDir(), "synthetic-cancel.jsonl")
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	a = New(p, tool.NewRegistry(), loaded, Options{}, event.Discard)
	if err := a.Run(context.Background(), "continue fixture"); err != nil {
		t.Fatal(err)
	}
	reqs := p.requests
	if len(reqs) != 2 || reqs[0].RequestID == "" || reqs[1].RequestID == "" || reqs[0].RequestID == reqs[1].RequestID {
		t.Fatalf("request identities: %+v", reqs)
	}
	loaded.RecordUsageEvent(event.Event{Kind: event.Usage, RequestID: reqs[0].RequestID, Usage: u})
	if v := loaded.UsageStats(); v.RequestCount != 2 || v.TotalTokens != 23 || v.TurnCount != 2 {
		t.Fatalf("restored/new usage: %+v", v)
	}
}

func TestSessionUsageRestoresIncompleteReceiptOrder(t *testing.T) {
	u := sessionUsage{
		Requests: map[string]RequestReceipt{"a": {}, "b": {}, "c": {}},
		Order:    []string{"c", "invalid", "c"},
	}
	u.restoreReceiptOrder()
	if !slices.Equal(u.Order, []string{"a", "b", "c"}) {
		t.Fatalf("restored order: %v", u.Order)
	}
}

func TestSessionUsageStableReceiptOrder(t *testing.T) {
	s := NewSession("fixture")
	var sum float64
	for i, ms := range []float64{0.1, 0.2, 0.3} {
		sum += ms
		s.RecordRequest(RequestReceipt{ID: fmt.Sprint(i), DurationMs: measured(ms), TTFTMs: measured(ms)})
	}
	for range 64 {
		v := s.UsageStats()
		if v.ModelDurationMs != sum || v.AverageTTFTMs == nil || *v.AverageTTFTMs != sum/3 {
			t.Fatalf("receipt order changed: duration %.17g, want %.17g", v.ModelDurationMs, sum)
		}
	}
}

func TestSessionUsageBranchPrefixesAndHistoryDoNotShareOrLoseReceipts(t *testing.T) {
	p := testutil.NewMock("fixture",
		testutil.Turn{ToolCalls: []provider.ToolCall{{ID: "fixture-tool", Name: "echo", Arguments: `{"text":"fixture"}`}}, Usage: &provider.Usage{PromptTokens: 3, CompletionTokens: 6}},
		testutil.Turn{Text: "Done.", Usage: &provider.Usage{PromptTokens: 3, CompletionTokens: 2}}, testutil.Turn{Text: "Done.", Usage: &provider.Usage{PromptTokens: 20, CompletionTokens: 5}})
	s := NewSession("fixture")
	reg := tool.NewRegistry()
	reg.Add(echoTool{})
	a := New(p, reg, s, Options{}, event.Discard)
	if err := a.Run(context.Background(), "first"); err != nil {
		t.Fatal(err)
	}
	boundary := len(s.Snapshot())
	if err := a.Run(context.Background(), "second"); err != nil {
		t.Fatal(err)
	}
	tip := s.ClonePrefix(len(s.Snapshot()))
	prefix := s.ClonePrefix(boundary)
	if !reflect.DeepEqual(tip.UsageStats(), s.UsageStats()) {
		t.Fatal("tip branch lost statistics")
	}
	if v := prefix.UsageStats(); v.RequestCount != 2 || v.TotalTokens != 14 || v.TurnCount != 1 || v.ToolCount != 1 {
		t.Fatalf("prefix included later requests or lost earlier ones: %+v", v)
	}
	if _, ok := prefix.ContextUsage(); ok {
		t.Fatal("historical fork invented current occupancy")
	}
	path := filepath.Join(t.TempDir(), "synthetic-prefix.jsonl")
	if err := prefix.Save(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded.UsageStats(), prefix.UsageStats()) {
		t.Fatal("prefix statistics did not restore")
	}
	tip.RecordRequest(RequestReceipt{ID: "child-only", Usage: &provider.Usage{PromptTokens: 2, CompletionTokens: 1}})
	if v := s.UsageStats(); v.RequestCount != 3 || v.TotalTokens != 39 {
		t.Fatalf("branch mutated original: %+v", v)
	}
	if v := tip.UsageStats(); v.RequestCount != 4 || v.TotalTokens != 42 {
		t.Fatalf("branch lost new usage: %+v", v)
	}
}

func TestSessionUsageLegacyPrefixDoesNotInventRequestBoundaries(t *testing.T) {
	s := NewSession("fixture")
	s.Add(provider.Message{Role: provider.RoleUser, Content: "first"})
	s.RecordRequest(RequestReceipt{ID: "legacy", Usage: &provider.Usage{PromptTokens: 10, CompletionTokens: 4}})
	s.mu.Lock()
	r := s.usage.Requests["legacy"]
	r.HistoryBoundary = nil
	s.usage.Requests["legacy"] = r
	s.mu.Unlock()
	boundary := len(s.Snapshot())
	s.Add(provider.Message{Role: provider.RoleUser, Content: "later"})
	if v := s.ClonePrefix(len(s.Snapshot())).UsageStats(); v.TotalTokens != 14 || v.RequestCount != 1 {
		t.Fatalf("legacy tip lost usage: %+v", v)
	}
	if v := s.ClonePrefix(boundary).UsageStats(); !slices.Contains(v.Missing, "historicalRequestBoundary") || !slices.Contains(v.Missing, "requestCount") {
		t.Fatalf("legacy prefix invented certainty: %+v", v)
	}
}

func TestSessionUsagePerFieldCompleteness(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		u                         *provider.Usage
		prompt, completion, total bool
	}{
		{"empty", &provider.Usage{ReasoningTokensAvailable: true}, false, false, false},
		{"prompt-only", &provider.Usage{PromptTokens: 100}, true, false, false},
		{"output-only", &provider.Usage{CompletionTokens: 10}, false, true, false},
		{"total-only", &provider.Usage{TotalTokens: 110}, false, false, true},
		{"complete", &provider.Usage{PromptTokens: 100, CompletionTokens: 10}, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewSession("fixture")
			s.RecordRequest(RequestReceipt{ID: "fixture", Usage: tc.u})
			v := s.UsageStats()
			if v.PromptTokensComplete != tc.prompt || v.CompletionTokensComplete != tc.completion || v.TotalTokensComplete != tc.total {
				t.Fatalf("field completeness: %+v", v)
			}
			for key, known := range map[string]bool{"promptTokens": tc.prompt, "completionTokens": tc.completion, "totalTokens": tc.total} {
				if slices.Contains(v.Missing, key) == known {
					t.Fatalf("missing %s contradicts completeness: %+v", key, v)
				}
			}
		})
	}
}

func TestSessionUsageMissingChildRequestsAndLateSessionIsolation(t *testing.T) {
	p := testutil.NewMock("fixture", testutil.Turn{Text: "Done.", Usage: &provider.Usage{PromptTokens: 100, CompletionTokens: 20}}, testutil.Turn{Text: "Done.", Usage: &provider.Usage{PromptTokens: 100, CompletionTokens: 20}})
	parent := New(p, tool.NewRegistry(), NewSession("fixture"), Options{}, event.Discard)
	for i := 0; i < 2; i++ {
		if err := parent.Run(context.Background(), "fixture"); err != nil {
			t.Fatal(err)
		}
	}
	original := parent.Session()
	turn := original.activeUsageTurn
	captured := subSinkFor("synthetic-parent-tool", parent.sink, turn)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			child := New(&runtimeContextProvider{respond: func(context.Context, provider.Request, int) ([]provider.Chunk, error) {
				return nil, errors.New("synthetic child stream failure")
			}}, tool.NewRegistry(), NewSession("child"), Options{}, captured)
			if err := child.Run(context.Background(), "fixture"); err == nil {
				t.Error("expected child failure")
			}
		}()
	}
	wg.Wait()
	v := original.UsageStats()
	if v.RequestCount != 10 || v.UsageRequestCount != 2 || v.TotalTokens != 240 || !slices.Contains(v.Missing, "usage") || v.PromptTokensComplete || v.CompletionTokensComplete || v.TotalTokensComplete {
		t.Fatalf("missing child usage lost: %+v", v)
	}
	parent.SetSession(NewSession("new fixture"))
	late := New(&runtimeContextProvider{respond: func(context.Context, provider.Request, int) ([]provider.Chunk, error) { return runtimeReply(7), nil }}, tool.NewRegistry(), NewSession("late child"), Options{}, captured)
	if err := late.Run(context.Background(), "fixture"); err != nil {
		t.Fatal(err)
	}
	if parent.Session().UsageStats().RequestCount != 0 || original.UsageStats().RequestCount != 11 || original.UsageStats().TotalTokens != 257 {
		t.Fatal("late child moved into replacement session or was lost from original")
	}
	path := filepath.Join(t.TempDir(), "synthetic-children.jsonl")
	if err := original.Save(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.UsageStats().RequestCount != 11 {
		t.Fatal("missing children did not persist")
	}
}
