package main

import (
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"slices"
	"strings"
)

func compatibleSessionTelemetry(ctrl *control.Controller, snapshot tabTelemetrySnapshot) tabTelemetrySnapshot {
	if ctrl == nil {
		return snapshot
	}
	id := ctrl.SessionIdentity()
	if snapshot.SessionID != "" && id != "" && snapshot.SessionID != id {
		return tabTelemetrySnapshot{SessionID: id}
	}
	if id != "" && !ctrl.HasConversationContent() && ctrl.SessionStats().RequestCount == 0 {
		return tabTelemetrySnapshot{SessionID: id}
	}
	return snapshot
}

func (t *WorkspaceTab) resetSessionTelemetry(id string) {
	t.telemMu.Lock()
	defer t.telemMu.Unlock()
	if t.retiredTelemetryTurns == nil {
		t.retiredTelemetryTurns = map[string]bool{}
	}
	for _, turn := range t.turnTelemetry {
		t.retiredTelemetryTurns[turn.TurnID] = true
	}
	for _, e := range t.usageTelemetryEvents {
		if e.TurnID != "" {
			t.retiredTelemetryTurns[e.TurnID] = true
		}
	}
	for turn := range t.pendingChildTurns {
		t.retiredTelemetryTurns[turn] = true
	}
	if t.currentTelemetryTurnID != "" {
		t.retiredTelemetryTurns[t.currentTelemetryTurnID] = true
	}
	t.telemetrySessionID = id
	t.readTelemetry = nil
	t.usageTelemetry = sessionUsageStats{}
	t.usageTelemetryEvents = nil
	t.turnTelemetry = nil
	t.pendingChildTurns = nil
	t.unknownChildTurns = nil
	t.runtimeSwitches = nil
	t.riskReviews = nil
	t.currentTelemetryTurn = 0
	t.currentTelemetryTurnID = ""
}

func (t *WorkspaceTab) acceptTelemetryEvent(ctrl *control.Controller, e event.Event) bool {
	id := ctrl.SessionIdentity()
	t.telemMu.Lock()
	retired := t.retiredTelemetryTurns[e.TurnID] || t.retiredTelemetryTurns[e.ParentTurnID]
	changed := t.telemetrySessionID != "" && id != "" && t.telemetrySessionID != id
	t.telemMu.Unlock()
	if retired {
		return false
	}
	if changed && e.Kind == event.TurnStarted {
		t.resetSessionTelemetry(id)
	}
	t.telemMu.Lock()
	defer t.telemMu.Unlock()
	if t.retiredTelemetryTurns[e.TurnID] || t.retiredTelemetryTurns[e.ParentTurnID] {
		return false
	}
	if agent.IsRequestLifecycle(e) && strings.HasPrefix(e.ChildID, agent.RequestLifecyclePrefix) && id != "" && strings.TrimPrefix(e.ChildID, agent.RequestLifecyclePrefix) != id {
		return false
	}
	if t.telemetrySessionID == "" {
		t.telemetrySessionID = id
	}
	return t.telemetrySessionID == "" || id == "" || t.telemetrySessionID == id
}

// sessionStatistics is read-only. Known IDs deduplicate in a detached snapshot;
// anonymous historical usage stays an independent baseline, not a live import.
func sessionStatistics(ctrl *control.Controller, telemetry tabTelemetrySnapshot) (agent.SessionStats, sessionUsageStats) {
	telemetry = compatibleSessionTelemetry(ctrl, telemetry)
	var receipts []agent.RequestReceipt
	var anonymous []usageTelemetryEvent
	for _, e := range telemetry.UsageEvents {
		if e.RequestID == "" {
			anonymous = append(anonymous, e)
			continue
		}
		receipts = append(receipts, agent.RequestReceipt{ID: e.RequestID, Usage: &provider.Usage{
			PromptTokens: e.PromptTokens, CompletionTokens: e.CompletionTokens, TotalTokens: e.TotalTokens,
			ReasoningTokens: e.ReasoningTokens, ReasoningTokensAvailable: e.ReasoningTokensAvailable,
			CacheHitTokens: e.CacheHitTokens, CacheMissTokens: e.CacheMissTokens,
		}})
	}
	stats := ctrl.SessionStatsWithReceipts(receipts)
	baseline := usageStatsFromEvents(anonymous)
	allEvents := usageStatsFromEvents(telemetry.UsageEvents)
	stored := telemetry.Usage
	// Older snapshots may contain aggregate usage without individual receipts.
	if stored.RequestCount > allEvents.RequestCount || len(telemetry.UsageEvents) == 0 && stored.TotalTokens > 0 {
		baseline.PromptTokens += max(0, stored.PromptTokens-allEvents.PromptTokens)
		baseline.CompletionTokens += max(0, stored.CompletionTokens-allEvents.CompletionTokens)
		baseline.TotalTokens += max(0, stored.TotalTokens-allEvents.TotalTokens)
		baseline.ReasoningTokens += max(0, stored.ReasoningTokens-allEvents.ReasoningTokens)
		baseline.CacheHitTokens += max(0, stored.CacheHitTokens-allEvents.CacheHitTokens)
		baseline.CacheMissTokens += max(0, stored.CacheMissTokens-allEvents.CacheMissTokens)
		baseline.RequestCount += max(0, stored.RequestCount-allEvents.RequestCount)
		baseline.ReasoningTokensAvailable = baseline.ReasoningTokensAvailable || stored.ReasoningTokensAvailable
		baseline.ReasoningTokensPartial = baseline.ReasoningTokensPartial || stored.ReasoningTokensPartial
	}
	if baseline.RequestCount > 0 || baseline.TotalTokens > 0 {
		stats.PromptTokensComplete = false
		stats.CompletionTokensComplete = false
		stats.TotalTokensComplete = false
		stats.CacheHitTokensComplete = false
		stats.PromptTokens += baseline.PromptTokens
		stats.CompletionTokens += baseline.CompletionTokens
		stats.TotalTokens += baseline.TotalTokens
		stats.ReasoningTokens += baseline.ReasoningTokens
		stats.ReasoningTokensAvailable = stats.ReasoningTokensAvailable || baseline.ReasoningTokensAvailable
		stats.ReasoningTokensPartial = stats.ReasoningTokensPartial || baseline.ReasoningTokensPartial || !baseline.ReasoningTokensAvailable
		stats.CacheHitTokens += baseline.CacheHitTokens
		stats.CacheMissTokens += baseline.CacheMissTokens
		stats.RequestCount += baseline.RequestCount
		stats.UsageRequestCount += baseline.RequestCount
		for _, key := range []string{"historicalRequestIdentity", "promptTokens", "completionTokens", "totalTokens", "averageTTFTMs", "outputTPS", "modelDurationMs", "toolCount", "toolDurationMs"} {
			if !slices.Contains(stats.Missing, key) {
				stats.Missing = append(stats.Missing, key)
			}
		}
	}
	if len(telemetry.Turns) > stats.TurnCount {
		stats.TurnCount = len(telemetry.Turns)
	}
	// Cost stays owned by the existing settlement projection.
	usage := stored
	usage.PromptTokens = stats.PromptTokens
	usage.CompletionTokens = stats.CompletionTokens
	usage.TotalTokens = stats.TotalTokens
	usage.ReasoningTokens = stats.ReasoningTokens
	usage.ReasoningTokensAvailable = stats.ReasoningTokensAvailable
	usage.ReasoningTokensPartial = stats.ReasoningTokensPartial
	usage.CacheHitTokens = stats.CacheHitTokens
	usage.CacheMissTokens = stats.CacheMissTokens
	usage.RequestCount = stats.RequestCount
	return stats, usage
}

func contextUsageView(ctrl *control.Controller, telemetry tabTelemetrySnapshot, used int) (int, bool, string) {
	telemetry = compatibleSessionTelemetry(ctrl, telemetry)
	if ctrl != nil {
		if n, available, source := ctrl.ContextOccupancy(); n > 0 {
			return n, available, source
		}
	}
	if used > 0 {
		return used, true, "provider_prompt"
	}
	// A desktop receipt must not revive pre-compaction occupancy.
	if ctrl != nil && ctrl.SessionStats().RequestCount > 0 {
		return 0, false, "awaiting_measurement"
	}
	if last, ok := lastUsageTelemetryEvent(telemetry.UsageEvents); ok && last.PromptTokens > 0 {
		// Old receipts lack main/auxiliary purpose, so applicability is uncertain.
		return last.PromptTokens, false, "historical_last_request_estimate"
	}
	return 0, false, "missing"
}
