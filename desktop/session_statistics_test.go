package main

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func TestSessionStatisticsRestartWithoutDesktopAggregate(t *testing.T) {
	s := agent.NewSession("fixture")
	a := agent.New(usageProvider{usage: &provider.Usage{PromptTokens: 100, CompletionTokens: 20, ReasoningTokens: 3}}, tool.NewRegistry(), s, agent.Options{ContextWindow: 1000}, event.Discard)
	if err := a.Run(context.Background(), "fixture"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "fixture.jsonl")
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := agent.LoadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	rebuilt := agent.New(usageProvider{}, tool.NewRegistry(), loaded.WithContext(loaded.Snapshot()), agent.Options{ContextWindow: 1000}, event.Discard)
	ctrl := control.New(control.Options{Executor: rebuilt, Sink: event.Discard})
	tab := &WorkspaceTab{ID: "fixture", Ctrl: ctrl}
	app := &App{tabs: map[string]*WorkspaceTab{"fixture": tab}}
	panel := app.ContextPanel("fixture")
	info := app.ContextUsageForTab("fixture")
	if panel.UsedTokens != 100 || !panel.ContextUsedAvailable || panel.TotalTokens != 120 || panel.SessionPromptTokens != 100 || panel.RequestCount != 1 || !panel.LastRequestAvailable {
		t.Fatalf("panel: %+v", panel)
	}
	if info.Used != 100 || info.SessionTokens != 120 || info.SessionStats.TotalTokens != 120 || info.SessionStats.TurnCount != 1 {
		t.Fatalf("context: %+v", info)
	}
	rebuilt.Session().RewriteContext([]provider.Message{{Role: provider.RoleSystem, Content: "fixture summary"}}, &agent.DisplayEntry{})
	if after := app.ContextPanel("fixture"); after.UsedTokens != 0 || after.ContextUsedAvailable || after.TotalTokens != 120 {
		t.Fatalf("after compaction: %+v", after)
	}
}

func TestSessionStatisticsRebuildsAggregateFromReceipts(t *testing.T) {
	snapshot := tabTelemetrySnapshot{UsageEvents: []usageTelemetryEvent{
		{RequestID: "one", PromptTokens: 100, CompletionTokens: 20},
		{RequestID: "one", PromptTokens: 100, CompletionTokens: 20},
		{RequestID: "two", PromptTokens: 200, CompletionTokens: 30},
	}}
	stats, usage := sessionStatistics(nil, snapshot)
	if usage.TotalTokens != 350 || usage.RequestCount != 2 || stats.TotalTokens != 350 || stats.AverageTTFTMs != nil || stats.OutputTPS != nil {
		t.Fatalf("stats=%+v usage=%+v", stats, usage)
	}
	if !slices.Contains(stats.Missing, "averageTTFTMs") {
		t.Fatal(stats.Missing)
	}
}

func TestSessionStatisticsReadOnlyAnonymousHistoryAndNewUsage(t *testing.T) {
	s := agent.NewSession("fixture")
	s.RecordRequest(agent.RequestReceipt{ID: "new", Context: true, Usage: &provider.Usage{PromptTokens: 30, CompletionTokens: 4}})
	a := agent.New(usageProvider{}, tool.NewRegistry(), s, agent.Options{}, event.Discard)
	ctrl := control.New(control.Options{Executor: a, Sink: event.Discard})
	snapshot := tabTelemetrySnapshot{UsageEvents: []usageTelemetryEvent{
		{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120},
		{RequestID: "new", PromptTokens: 30, CompletionTokens: 4, TotalTokens: 34},
		{RequestID: "other", PromptTokens: 50, CompletionTokens: 6, TotalTokens: 56},
	}}
	before := s.UsageStats()
	for i := 0; i < 5; i++ {
		stats, usage := sessionStatistics(ctrl, snapshot)
		if stats.TotalTokens != 210 || stats.RequestCount != 3 || usage.TotalTokens != 210 {
			t.Fatalf("history/new union: %+v / %+v", stats, usage)
		}
		if !slices.Contains(stats.Missing, "historicalRequestIdentity") {
			t.Fatal(stats.Missing)
		}
	}
	if after := s.UsageStats(); after.RequestCount != before.RequestCount || after.TotalTokens != before.TotalTokens {
		t.Fatalf("read mutated live session: %+v", after)
	}
	if last := s.LastUsage(); last.PromptTokens != 30 {
		t.Fatalf("read changed main receipt: %+v", last)
	}
	if used, ok := s.ContextUsage(); !ok || used != 30 {
		t.Fatalf("read changed context: %d %v", used, ok)
	}
}

func TestSessionStatisticsLegacyPromptEstimateAndAggregateBaseline(t *testing.T) {
	snapshot := tabTelemetrySnapshot{Usage: sessionUsageStats{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120, RequestCount: 1}}
	s := agent.NewSession("fixture")
	s.RecordRequest(agent.RequestReceipt{ID: "new", Usage: &provider.Usage{PromptTokens: 30, CompletionTokens: 4}})
	a := agent.New(usageProvider{}, tool.NewRegistry(), s, agent.Options{}, event.Discard)
	ctrl := control.New(control.Options{Executor: a, Sink: event.Discard})
	stats, _ := sessionStatistics(ctrl, snapshot)
	if stats.TotalTokens != 154 || stats.RequestCount != 2 {
		t.Fatalf("aggregate baseline lost new request: %+v", stats)
	}
	snapshot.UsageEvents = []usageTelemetryEvent{{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120}}
	used, available, source := contextUsageView(nil, snapshot, 0)
	if used != 100 || available || source != "historical_last_request_estimate" {
		t.Fatalf("historical prompt=%d/%v/%s", used, available, source)
	}
}

func TestSessionStatisticsRuntimeOccupancyEstimateIsReadOnly(t *testing.T) {
	live := agent.RuntimeContext{ContextWindow: 1048576, Generation: 1}
	a := agent.New(usageProvider{usage: &provider.Usage{PromptTokens: 100000, CompletionTokens: 10}}, tool.NewRegistry(), agent.NewSession("fixture"), agent.Options{RuntimeContext: func() agent.RuntimeContext { return live }}, event.Discard)
	if err := a.Run(context.Background(), "fixture"); err != nil {
		t.Fatal(err)
	}
	c := control.New(control.Options{Executor: a, Sink: event.Discard})
	before := c.SessionStats()
	epoch := a.Session().ContextEpoch()
	live = agent.RuntimeContext{ContextWindow: 262144, Generation: 2}
	for i := 0; i < 3; i++ {
		used, known, source := contextUsageView(c, tabTelemetrySnapshot{}, 100000)
		if used != 100000 || known || source != "historical_runtime_estimate" {
			t.Fatalf("estimate hidden by positive number: %d/%v/%s", used, known, source)
		}
		stats, _ := sessionStatistics(c, tabTelemetrySnapshot{})
		if stats.TotalTokens != 100010 {
			t.Fatal("hot switch changed cumulative usage")
		}
	}
	if a.Session().ContextEpoch() != epoch || c.SessionStats().RequestCount != before.RequestCount {
		t.Fatal("read invalidated context or changed accounting")
	}
}

func TestSessionStatisticsClearAndNewDoNotReimportOldTelemetry(t *testing.T) {
	for _, operation := range []string{"clear", "new"} {
		t.Run(operation, func(t *testing.T) {
			a := agent.New(usageProvider{usage: &provider.Usage{PromptTokens: 100, CompletionTokens: 20}}, tool.NewRegistry(), agent.NewSession("fixture"), agent.Options{}, event.Discard)
			ctrl := control.New(control.Options{Executor: a, SystemPrompt: "fixture", Sink: event.Discard})
			if err := a.Run(context.Background(), "fixture"); err != nil {
				t.Fatal(err)
			}
			tab := &WorkspaceTab{ID: "fixture", Ctrl: ctrl, Scope: "project"}
			tab.telemetrySessionID = ctrl.SessionIdentity()
			tab.currentTelemetryTurnID = "old-turn"
			tab.recordUsage(event.Event{Kind: event.Usage, RequestID: "old-request", ParentTurnID: "old-turn", Usage: &provider.Usage{PromptTokens: 100, CompletionTokens: 20}})
			stale := tab.telemetrySnapshot()
			app := &App{tabs: map[string]*WorkspaceTab{"fixture": tab}, activeTabID: "fixture"}
			var err error
			if operation == "clear" {
				err = app.ClearSession()
			} else {
				err = app.NewSession()
			}
			if err != nil {
				t.Fatal(err)
			}
			if info := app.ContextUsageForTab("fixture"); info.SessionTokens != 0 || info.RequestCount != 0 || info.PromptTokens != 0 {
				t.Fatalf("old usage survived %s: %+v", operation, info)
			}
			if stats, _ := sessionStatistics(ctrl, stale); stats.TotalTokens != 0 || stats.RequestCount != 0 {
				t.Fatal("read reimported previous identity")
			}
			sink := &tabEventSink{tabID: "fixture", app: app}
			sink.Emit(event.Event{Kind: event.Usage, RequestID: "old-late", ParentTurnID: "old-turn", Usage: &provider.Usage{PromptTokens: 999}})
			sink.Emit(event.Event{Kind: event.ChildDone, RequestID: "old-child", ChildID: agent.RequestLifecyclePrefix + stale.SessionID})
			if ctrl.SessionStats().RequestCount != 0 {
				t.Fatal("late event contaminated replacement session")
			}
			if err := a.Run(context.Background(), "new fixture"); err != nil {
				t.Fatal(err)
			}
			if info := app.ContextUsageForTab("fixture"); info.SessionTokens != 120 || info.RequestCount != 1 {
				t.Fatalf("new usage added old tokens: %+v", info)
			}
		})
	}
}

func TestSessionStatisticsRejectsMismatchedSnapshotAfterFork(t *testing.T) {
	s := agent.NewSession("fixture")
	s.Add(provider.Message{Role: provider.RoleUser, Content: "fixture"})
	s.RecordRequest(agent.RequestReceipt{ID: "kept", Context: true, Usage: &provider.Usage{PromptTokens: 100, CompletionTokens: 20}})
	parent := agent.New(usageProvider{}, tool.NewRegistry(), s, agent.Options{}, event.Discard)
	old := control.New(control.Options{Executor: parent, Sink: event.Discard})
	snapshot := tabTelemetrySnapshot{SessionID: old.SessionIdentity(), UsageEvents: []usageTelemetryEvent{{RequestID: "discarded", PromptTokens: 900, CompletionTokens: 100}}}
	child := agent.New(usageProvider{}, tool.NewRegistry(), s.ClonePrefix(len(s.Snapshot())), agent.Options{}, event.Discard)
	current := control.New(control.Options{Executor: child, Sink: event.Discard})
	stats, _ := sessionStatistics(current, snapshot)
	if stats.TotalTokens != 120 || stats.RequestCount != 1 {
		t.Fatalf("parent tab telemetry leaked into fork: %+v", stats)
	}
}

func TestSessionStatisticsRewindRejectsLateRemovedTurn(t *testing.T) {
	a := agent.New(usageProvider{}, tool.NewRegistry(), agent.NewSession("fixture"), agent.Options{}, event.Discard)
	ctrl := control.New(control.Options{Executor: a, Sink: event.Discard})
	tab := &WorkspaceTab{ID: "fixture", Ctrl: ctrl, turnTelemetry: []turnTelemetryRecord{{TurnID: "kept", CheckpointTurn: 1}, {TurnID: "removed", CheckpointTurn: 2}}, pendingChildTurns: map[string]map[string]struct{}{"removed": {"child": {}}}}
	tab.rewindTelemetryBefore(2)
	if tab.acceptTelemetryEvent(ctrl, event.Event{Kind: event.Usage, ParentTurnID: "removed", RequestID: "late"}) {
		t.Fatal("rewound child receipt re-entered retained history")
	}
	if len(tab.pendingChildTurns) != 0 || len(tab.telemetrySnapshot().Turns) != 1 {
		t.Fatal("rewound child lifecycle was retained")
	}
}
