package agent

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider/openai"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

type runtimeContextProvider struct {
	requests []provider.Request
	respond  func(context.Context, provider.Request, int) ([]provider.Chunk, error)
}

func (*runtimeContextProvider) Name() string { return "synthetic-runtime-context" }
func (p *runtimeContextProvider) Stream(ctx context.Context, r provider.Request) (<-chan provider.Chunk, error) {
	p.requests = append(p.requests, r)
	chunks, err := p.respond(ctx, r, len(p.requests)-1)
	if err != nil {
		return nil, err
	}
	ch := make(chan provider.Chunk, len(chunks))
	for _, c := range chunks {
		ch <- c
	}
	close(ch)
	return ch, nil
}
func runtimeReply(prompt int) []provider.Chunk {
	return []provider.Chunk{{Type: provider.ChunkText, Text: "Done."}, {Type: provider.ChunkUsage, Usage: &provider.Usage{PromptTokens: prompt, CompletionTokens: 10}}, {Type: provider.ChunkDone}}
}
func liveRuntimeFixture(t *testing.T) (func(int, int64), func() RuntimeContext) {
	t.Helper()
	name, base, key := t.Name(), "https://synthetic.invalid", "synthetic-key"
	t.Cleanup(func() { openai.PublishReasoning(name, base, key, nil) })
	return func(window int, generation int64) {
			openai.PublishReasoning(name, base, key, map[string]openai.CatalogReasoning{"lens-main": {ContextWindow: window, Generation: generation}})
		}, func() RuntimeContext {
			spec := openai.LiveReasoning(name, base, key, "lens-main")
			return RuntimeContext{ContextWindow: spec.ContextWindow, Generation: spec.Generation}
		}
}

func TestRuntimeContextRealAgentHotSwitchAndSameWindowGeneration(t *testing.T) {
	publish, live := liveRuntimeFixture(t)
	windows := []int{1048576, 262144, 1048576, 1048576}
	prompts := []int{400000, 90000, 100000, 110000}
	p := &runtimeContextProvider{}
	var a *Agent
	p.respond = func(_ context.Context, _ provider.Request, i int) ([]provider.Chunk, error) {
		if a.ContextWindow() != windows[i] {
			t.Fatalf("request %d used stale window %d", i, a.ContextWindow())
		}
		if i > 0 {
			if n, known, source := a.ContextOccupancy(); n != prompts[i-1] || known || source != "historical_runtime_estimate" {
				t.Fatalf("old usage presented as current: %d/%v/%s", n, known, source)
			}
		}
		return runtimeReply(prompts[i]), nil
	}
	a = New(p, tool.NewRegistry(), NewSession("fixture system"), Options{ContextWindow: 777, RuntimeContext: live}, event.Discard)
	for i, window := range windows {
		publish(window, int64(i+1))
		if err := a.Run(context.Background(), fmt.Sprint("fixture ", i)); err != nil {
			t.Fatal(err)
		}
		if n, known, _ := a.ContextOccupancy(); n != prompts[i] || !known {
			t.Fatalf("new usage not current: %d/%v", n, known)
		}
		if v := a.Session().UsageStats(); v.RequestCount != i+1 {
			t.Fatalf("catalog update counted a request: %+v", v)
		}
	}
	if v := a.Session().UsageStats(); v.TotalTokens != 700040 || v.TurnCount != 4 {
		t.Fatalf("hot switch lost history: %+v", v)
	}
	for i, r := range p.requests {
		if r.RequestID == "" {
			t.Fatal("missing request id")
		}
		for j := 0; j < i; j++ {
			if p.requests[j].RequestID == r.RequestID {
				t.Fatal("reused request id")
			}
		}
	}
	// A missing catalog keeps the last applied window rather than reverting to config.
	openai.PublishReasoning(t.Name(), "https://synthetic.invalid", "synthetic-key", nil)
	a.refreshRuntimeContext()
	if a.ContextWindow() != 1048576 {
		t.Fatal("catalog miss erased cached limit")
	}
}

func TestRuntimeContextShrinkRejectionPreservesHistoryWithoutReplay(t *testing.T) {
	publish, live := liveRuntimeFixture(t)
	publish(1048576, 1)
	limit := &provider.APIError{Status: 400, Body: `{"error":{"code":"context_length_exceeded"}}`}
	p := &runtimeContextProvider{respond: func(_ context.Context, _ provider.Request, i int) ([]provider.Chunk, error) {
		if i == 1 {
			return nil, limit
		}
		return runtimeReply(600000), nil
	}}
	a := New(p, tool.NewRegistry(), NewSession("keep the opening system"), Options{ContextWindow: 1048576, RuntimeContext: live}, event.Discard)
	if err := a.Run(context.Background(), "keep opening user"); err != nil {
		t.Fatal(err)
	}
	before := a.Session().Snapshot()
	publish(262144, 2)
	err := a.Run(context.Background(), "next fixture")
	if !errors.Is(err, limit) || !provider.ReplayForbidden(err) || !strings.Contains(err.Error(), "262144") || !strings.Contains(err.Error(), "compact") {
		t.Fatalf("unclear shrink error: %v", err)
	}
	if len(p.requests) != 2 {
		t.Fatal("oversize request replayed")
	}
	after := a.Session().Snapshot()
	if !reflect.DeepEqual(before, after[:len(before)]) || len(after) != len(before)+1 {
		t.Fatal("shrink deleted or rewrote opening history")
	}
	if n, known, _ := a.ContextOccupancy(); n != 600000 || known {
		t.Fatal("old usage lost or trusted after rejection")
	}
	if v := a.Session().UsageStats(); v.RequestCount != 2 || v.TotalTokens != 600010 || v.UsageRequestCount != 1 {
		t.Fatalf("failed request accounting: %+v", v)
	}
	publish(1048576, 3)
	if err := a.Run(context.Background(), "restored window"); err != nil {
		t.Fatal(err)
	}
	if len(p.requests) != 3 || a.ContextWindow() != 1048576 {
		t.Fatal("restore did not take effect")
	}
}

func TestRuntimeContextCancelAndNoReplayKeepDiagnosticAndReceipt(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		t.Run(fmt.Sprint(cancelled), func(t *testing.T) {
			publish, live := liveRuntimeFixture(t)
			publish(262144, 8)
			u := &provider.Usage{PromptTokens: 3, CompletionTokens: 6, TotalTokens: 9}
			cause := errors.New("synthetic no replay")
			p := &runtimeContextProvider{respond: func(ctx context.Context, _ provider.Request, _ int) ([]provider.Chunk, error) {
				provider.RecordCancellationDiagnostic(ctx, syntheticCancellationSnapshot{})
				chunks := []provider.Chunk{{Type: provider.ChunkUsage, Usage: u}, {Type: provider.ChunkText, Text: "partial"}}
				if !cancelled {
					chunks = append(chunks, provider.Chunk{Type: provider.ChunkError, Err: provider.NoRequestReplay(cause)})
				} else {
					chunks = append(chunks, provider.Chunk{Type: provider.ChunkDone})
				}
				return chunks, nil
			}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			sink := &recordSink{}
			a := New(p, tool.NewRegistry(), NewSession("fixture"), Options{RuntimeContext: live}, event.FuncSink(func(e event.Event) {
				sink.Emit(e)
				if cancelled && e.Kind == event.Text {
					cancel()
				}
			}))
			err := a.Run(ctx, "fixture")
			if !provider.ReplayForbidden(err) || len(p.requests) != 1 || len(sink.kinds(event.AnswerCommitted)) != 0 {
				t.Fatalf("lost no-replay: %v", err)
			}
			if cancelled && !errors.Is(err, context.Canceled) || !cancelled && !errors.Is(err, cause) {
				t.Fatalf("lost cause: %v", err)
			}
			if v := a.Session().UsageStats(); v.RequestCount != 1 || v.TotalTokens != 9 || v.ToolCount != 0 || v.OutputTPS != nil {
				t.Fatalf("partial usage: %+v", v)
			}
		})
	}
}

func TestRuntimeContextCalibrationUsesRequestBaselineAndLegacyBecomesEstimate(t *testing.T) {
	publish, live := liveRuntimeFixture(t)
	publish(1048576, 1)
	p := &runtimeContextProvider{respond: func(_ context.Context, r provider.Request, _ int) ([]provider.Chunk, error) {
		return runtimeReply(charsOfMessages(r.Messages)), nil
	}}
	a := New(p, tool.NewRegistry(), NewSession("fixture"), Options{RuntimeContext: live}, event.Discard)
	if err := a.Run(context.Background(), "fixture input"); err != nil {
		t.Fatal(err)
	}
	a.Session().Add(provider.Message{Role: provider.RoleUser, Content: strings.Repeat("later", 2000)})
	if ratio := a.tokPerChar(); ratio != 1 {
		t.Fatalf("ratio used grown history or dead atomic: %f", ratio)
	}
	publish(262144, 2)
	a.refreshRuntimeContext()
	if ratio := a.tokPerChar(); ratio != fallbackTokPerChar {
		t.Fatalf("old tokenizer calibrated new generation: %f", ratio)
	}
	legacy := NewSession("legacy fixture")
	legacy.RecordRequest(RequestReceipt{ID: "legacy", Context: true, Usage: &provider.Usage{PromptTokens: 100, CompletionTokens: 10}})
	path := filepath.Join(t.TempDir(), "synthetic-legacy.jsonl")
	if err := legacy.Save(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	a.SetSession(loaded)
	a.refreshRuntimeContext()
	if n, known, source := a.ContextOccupancy(); n != 100 || known || source != "historical_runtime_estimate" {
		t.Fatalf("legacy occupancy: %d/%v/%s", n, known, source)
	}
	if v := a.Session().UsageStats(); v.RequestCount != 1 || v.TotalTokens != 110 {
		t.Fatalf("legacy ledger modified: %+v", v)
	}
}

func TestRuntimeContextFreshUsageDrivesCompactionThreshold(t *testing.T) {
	publish, live := liveRuntimeFixture(t)
	publish(1048576, 1)
	p := &runtimeContextProvider{respond: func(_ context.Context, _ provider.Request, _ int) ([]provider.Chunk, error) {
		return runtimeReply(230000), nil
	}}
	a := New(p, tool.NewRegistry(), NewSession("fixture"), Options{RuntimeContext: live}, event.Discard)
	if err := a.Run(context.Background(), "fixture"); err != nil {
		t.Fatal(err)
	}
	a.maybeCompact(context.Background(), a.LastUsage())
	if a.autoCompactCooldown {
		t.Fatal("1M used 256K threshold")
	}
	publish(262144, 2)
	a.maybeCompact(context.Background(), a.LastUsage())
	if a.autoCompactCooldown || len(p.requests) != 1 {
		t.Fatal("old estimated usage triggered compaction")
	}
	if err := a.Run(context.Background(), "fresh fixture"); err != nil {
		t.Fatal(err)
	}
	a.maybeCompact(context.Background(), a.LastUsage())
	if !a.autoCompactCooldown {
		t.Fatal("fresh 256K usage did not use smaller threshold")
	}
	publish(1048576, 3)
	a.refreshRuntimeContext()
	if a.autoCompactCooldown || a.compactStuck {
		t.Fatal("restored slot inherited stale compaction latches")
	}
}

func TestRuntimeContextRefreshesBetweenToolCallsWithinOneTurn(t *testing.T) {
	publish, live := liveRuntimeFixture(t)
	publish(1048576, 1)
	var a *Agent
	p := &runtimeContextProvider{respond: func(_ context.Context, r provider.Request, i int) ([]provider.Chunk, error) {
		if i == 0 {
			if a.ContextWindow() != 1048576 {
				t.Fatal("initial window")
			}
			return []provider.Chunk{{Type: provider.ChunkToolCall, ToolCall: &provider.ToolCall{ID: "fixture-echo", Name: "echo", Arguments: `{"text":"fixture"}`}}, {Type: provider.ChunkUsage, Usage: &provider.Usage{PromptTokens: 100, CompletionTokens: 10}}, {Type: provider.ChunkDone}}, nil
		}
		if i != 1 || a.ContextWindow() != 262144 || r.Purpose != provider.RequestPurposeTurn {
			t.Fatal("next tool/model iteration did not refresh the runtime slot")
		}
		return runtimeReply(120), nil
	}}
	reg := tool.NewRegistry()
	reg.Add(echoTool{})
	a = New(p, reg, NewSession("fixture system"), Options{RuntimeContext: live}, event.FuncSink(func(e event.Event) {
		if e.Kind == event.ToolResult {
			publish(262144, 2)
		}
	}))
	if err := a.Run(context.Background(), "fixture"); err != nil {
		t.Fatal(err)
	}
	if v := a.Session().UsageStats(); v.RequestCount != 2 || v.ToolCount != 1 || v.TurnCount != 1 || v.TotalTokens != 240 {
		t.Fatalf("per-request refresh double counted tools/requests: %+v", v)
	}
}

func TestRuntimeContextEstimateDoesNotVetoLargeTextAndPreflightCancelIsNotARequest(t *testing.T) {
	publish, live := liveRuntimeFixture(t)
	publish(262144, 4)
	p := &runtimeContextProvider{respond: func(_ context.Context, _ provider.Request, _ int) ([]provider.Chunk, error) {
		return runtimeReply(100), nil
	}}
	s := NewSession("fixture system")
	s.Add(provider.Message{Role: provider.RoleUser, Content: strings.Repeat("large fixture ", 100000)})
	a := New(p, tool.NewRegistry(), s, Options{RuntimeContext: live}, event.Discard)
	if err := a.Run(context.Background(), "fixture"); err != nil {
		t.Fatalf("character estimate incorrectly vetoed request: %v", err)
	}
	if len(p.requests) != 1 {
		t.Fatal("large estimate did not reach the provider exactly once")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, _, _, _, _, _, err := a.stream(ctx, 1, "never-dispatched", requestFrame{schemas: a.toolSchemas()})
	if !errors.Is(err, context.Canceled) || len(p.requests) != 1 || s.UsageStats().RequestCount != 1 {
		t.Fatal("preflight cancellation became a billed request")
	}
}
