package control

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func TestSessionStatisticsClassifiersPersistWithoutChangingContext(t *testing.T) {
	plan := NewProviderAutoPlanClassifier(testutil.NewMock("fixture", testutil.Turn{Text: `{"needs_plan":true,"reason":"fixture"}`}))
	risk := NewProviderRiskClassifier(testutil.NewMock("fixture", testutil.Turn{Text: `{"level":"low","reason":"fixture"}`, Usage: &provider.Usage{PromptTokens: 20, CompletionTokens: 5}}))
	s := agent.NewSession("fixture")
	a := agent.New(testutil.NewMock("fixture"), tool.NewRegistry(), s, agent.Options{}, event.Discard)
	c := New(Options{Executor: a, Classifier: plan, RiskClassifier: risk, Sink: event.Discard})
	if _, _, err := c.classifier.NeedsPlan(context.Background(), "fixture", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := c.riskClassifier.Assess(context.Background(), permission.RiskInput{}); err != nil {
		t.Fatal(err)
	}
	stats := c.SessionStats()
	if stats.RequestCount != 2 || stats.UsageRequestCount != 1 || stats.TotalTokens != 25 || !slices.Contains(stats.Missing, "usage") {
		t.Fatalf("classifier stats: %+v", stats)
	}
	if a.LastUsage() != nil {
		t.Fatal("auxiliary classifier became last main request")
	}
	if _, ok := s.ContextUsage(); ok {
		t.Fatal("classifier measured main context")
	}
	if plan.usageSink != nil || risk.usageSink != nil {
		t.Fatal("shared classifier modified")
	}
	before := c.SessionStats()
	_ = c.SessionStatsWithReceipts([]agent.RequestReceipt{{ID: "view-only", Usage: &provider.Usage{PromptTokens: 999}}})
	if after := c.SessionStats(); after.TotalTokens != before.TotalTokens || after.RequestCount != before.RequestCount {
		t.Fatal("statistics read mutated controller session")
	}
}

func TestSessionStatisticsBranchPersistsInheritedAndNewRequestIDs(t *testing.T) {
	dir := t.TempDir()
	parentPath := filepath.Join(dir, "synthetic-parent.jsonl")
	p := testutil.NewMock("fixture", testutil.Turn{Text: "Done.", Usage: &provider.Usage{PromptTokens: 10, CompletionTokens: 4}}, testutil.Turn{Text: "Done.", Usage: &provider.Usage{PromptTokens: 20, CompletionTokens: 5}})
	s := agent.NewSession("fixture")
	a := agent.New(p, tool.NewRegistry(), s, agent.Options{}, event.Discard)
	c := New(Options{Executor: a, SessionDir: dir, SessionPath: parentPath, Sink: event.Discard})
	if err := a.Run(context.Background(), "parent fixture"); err != nil {
		t.Fatal(err)
	}
	childPath, err := c.Branch("synthetic child")
	if err != nil {
		t.Fatal(err)
	}
	if v := c.SessionStats(); v.RequestCount != 1 || v.TotalTokens != 14 {
		t.Fatalf("inherited branch usage: %+v", v)
	}
	requests := p.Requests()
	c.RecordUsageEvent(event.Event{Kind: event.Usage, RequestID: requests[0].RequestID, Usage: &provider.Usage{PromptTokens: 10, CompletionTokens: 4}})
	if err := a.Run(context.Background(), "child fixture"); err != nil {
		t.Fatal(err)
	}
	if err := c.Snapshot(); err != nil {
		t.Fatal(err)
	}
	parent, err := agent.LoadSession(parentPath)
	if err != nil {
		t.Fatal(err)
	}
	child, err := agent.LoadSession(childPath)
	if err != nil {
		t.Fatal(err)
	}
	if v := parent.UsageStats(); v.RequestCount != 1 || v.TotalTokens != 14 {
		t.Fatalf("parent changed: %+v", v)
	}
	if v := child.UsageStats(); v.RequestCount != 2 || v.TotalTokens != 39 || v.TurnCount != 2 {
		t.Fatalf("child usage lost/duplicated: %+v", v)
	}
	requests = p.Requests()
	if len(requests) != 2 || requests[0].RequestID == requests[1].RequestID {
		t.Fatalf("branch reused request identity: %+v", requests)
	}
}

func TestSessionStatisticsRuntimeWindowAndEstimatedOccupancy(t *testing.T) {
	live := agent.RuntimeContext{ContextWindow: 1048576, Generation: 1}
	p := testutil.NewMock("fixture", testutil.Turn{Text: "Done.", Usage: &provider.Usage{PromptTokens: 200000, CompletionTokens: 10}}, testutil.Turn{Text: "Done.", Usage: &provider.Usage{PromptTokens: 50000, CompletionTokens: 10}})
	a := agent.New(p, tool.NewRegistry(), agent.NewSession("fixture"), agent.Options{ContextWindow: 128000, RuntimeContext: func() agent.RuntimeContext { return live }}, event.Discard)
	c := New(Options{Executor: a, Sink: event.Discard})
	if err := a.Run(context.Background(), "fixture"); err != nil {
		t.Fatal(err)
	}
	if used, window := c.ContextSnapshot(); used != 200000 || window != 1048576 {
		t.Fatalf("snapshot: %d/%d", used, window)
	}
	if meta := c.ContextMetadata(); !meta.Confirmed || meta.Source != "runtime_catalog" {
		t.Fatalf("runtime metadata: %+v", meta)
	}
	live = agent.RuntimeContext{ContextWindow: 262144, Generation: 2}
	before := c.SessionStats()
	for i := 0; i < 3; i++ {
		if used, known, source := c.ContextOccupancy(); used != 200000 || known || source != "historical_runtime_estimate" {
			t.Fatalf("stale occupancy: %d/%v/%s", used, known, source)
		}
	}
	if c.SessionStats().RequestCount != before.RequestCount {
		t.Fatal("read-only views imported runtime events as requests")
	}
	if err := a.Run(context.Background(), "next fixture"); err != nil {
		t.Fatal(err)
	}
	if used, window := c.ContextSnapshot(); used != 50000 || window != 262144 {
		t.Fatalf("new snapshot: %d/%d", used, window)
	}
}

func TestSessionStatisticsOrdinaryModelSwitchKeepsTotalsButNotMeasurement(t *testing.T) {
	old := agent.New(testutil.NewMock("same-provider", testutil.Turn{Text: "Done.", Usage: &provider.Usage{PromptTokens: 100, CompletionTokens: 20}}), tool.NewRegistry(), agent.NewSession("fixture"), agent.Options{ContextWindow: 262144, ProviderEndpoint: "https://synthetic.invalid"}, event.Discard)
	first := New(Options{Executor: old, ModelRef: "provider/model-A", ProviderKind: "openai", Sink: event.Discard})
	if err := old.Run(context.Background(), "fixture"); err != nil {
		t.Fatal(err)
	}
	if _, known, _ := first.ContextOccupancy(); !known {
		t.Fatal("fresh source A not measured")
	}
	carried := old.Session().WithContext(old.Session().Snapshot())
	next := agent.New(testutil.NewMock("same-provider", testutil.Turn{Text: "Done.", Usage: &provider.Usage{PromptTokens: 60, CompletionTokens: 10}}), tool.NewRegistry(), carried, agent.Options{ContextWindow: 262144, ProviderEndpoint: "https://synthetic.invalid"}, event.Discard)
	second := New(Options{Executor: next, ModelRef: "provider/model-B", ProviderKind: "openai", Sink: event.Discard})
	if n, known, source := second.ContextOccupancy(); n != 100 || known || source != "historical_model_estimate" {
		t.Fatalf("cross-model measurement: %d/%v/%s", n, known, source)
	}
	if second.SessionStats().TotalTokens != 120 {
		t.Fatal("model switch erased consumption")
	}
	if err := next.Run(context.Background(), "next fixture"); err != nil {
		t.Fatal(err)
	}
	if n, known, _ := second.ContextOccupancy(); n != 60 || !known || second.SessionStats().TotalTokens != 190 {
		t.Fatal("new model did not establish its own baseline")
	}
}

func TestSessionStatisticsScopedReceiverRejectsReplacedSession(t *testing.T) {
	a := agent.New(testutil.NewMock("fixture"), tool.NewRegistry(), agent.NewSession("old"), agent.Options{}, event.Discard)
	c := New(Options{Executor: a, Sink: event.Discard})
	old := c.SessionIdentity()
	a.SetSession(agent.NewSession("new"))
	if c.RecordUsageEventForSession(old, event.Event{Kind: event.Usage, RequestID: "late", Usage: &provider.Usage{PromptTokens: 999}}) || c.SessionStats().RequestCount != 0 {
		t.Fatal("receiver check raced into replacement session")
	}
	if c.RecordUsageEventForSession(c.SessionIdentity(), event.Event{Kind: event.ChildDone, ChildID: agent.RequestLifecyclePrefix + old, RequestID: "late-child"}) {
		t.Fatal("old request scope accepted by new receiver")
	}
}

func TestSessionStatisticsAuxiliaryReceiptKeepsBoundOwner(t *testing.T) {
	a := agent.New(testutil.NewMock("fixture"), tool.NewRegistry(), agent.NewSession("old"), agent.Options{}, event.Discard)
	c := New(Options{Executor: a, Sink: event.Discard})
	old := a.Session()
	sink := (&sessionUsageRecorder{controller: c}).BindUsage(context.Background())
	a.SetSession(agent.NewSession("new"))
	sink.Emit(event.Event{Kind: event.Usage, RequestID: "late-review", Usage: &provider.Usage{PromptTokens: 10, CompletionTokens: 5}})
	if c.SessionStats().RequestCount != 0 || old.UsageStats().TotalTokens != 15 || old.UsageStats().RequestCount != 1 {
		t.Fatal("auxiliary receipt migrated to replacement session")
	}
}
