package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/wailsapp/wails/v2/pkg/runtime"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/boot"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/netclient"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/product"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// --- WorkspaceTab -----------------------------------------------------------

// WorkspaceTab is one open conversation tab in the desktop. Each tab owns an
// independent controller (its own agent, session, tool registry, plugin host,
// memory, permissions) scoped to a workspace root, so multiple projects and
// topics can be active concurrently without interfering.
type WorkspaceTab struct {
	ID               string              // stable random id
	Scope            string              // "project" | "global" | "automation"
	WorkspaceRoot    string              // project root dir (empty for global)
	TopicID          string              // topic within the project
	TopicTitle       string              // display title
	SessionPath      string              // exact .jsonl file this tab continues
	Ctrl             *control.Controller // nil while booting / on error
	Label            string              // model label (for the tab badge)
	Ready            bool                // true once boot.Build completes
	StartupErr       string              // build error, surfaced to the frontend
	modelUnavailable bool
	ReadOnly         bool          // historical automation topics cannot be continued
	sink             *tabEventSink // routes events with this tab's ID

	draft          bool   // retained tab and workspace, not yet a conversation
	ActivityStatus string // transient project-tree status for the in-flight turn
	nextPrompt     nextPromptState

	// Per-turn autosave per tab.
	saveMu     sync.Mutex
	saving     bool
	saveAgain  bool
	saveTurnID string // latest TurnDone queued, even if coalesced with an in-flight save

	// readTelemetry tracks files read during this tab's session.
	readTelemetry          []readFileRecord
	usageTelemetry         sessionUsageStats
	usageTelemetryEvents   []usageTelemetryEvent
	turnTelemetry          []turnTelemetryRecord
	pendingChildTurns      map[string]map[string]struct{}
	unknownChildTurns      map[string]bool
	runtimeSwitches        []RuntimeSwitchRecord
	riskReviews            []event.RiskReviewAudit
	currentTelemetryTurn   int
	currentTelemetryTurnID string
	telemMu                sync.Mutex
	telemetryWriteMu       sync.Mutex
	telemetrySessionID     string
	retiredTelemetryTurns  map[string]bool

	model            string // active model ref (for meta)
	effort           *string
	mode             string // "normal" | "plan" | "yolo" | "plan-yolo"; yolo/full access is runtime-only
	goal             string
	toolApprovalMode string
	askWorkflow      bool
	stepThinking     bool
	enhancedMode     bool
	promptMode       string
	disabledMCP      map[string]ServerView
	mcpOrder         []string

	// runtimeMu serialises every operation that replaces Ctrl. The App mutex
	// protects the fields below; runtimeMu deliberately stays per-tab so an
	// unrelated conversation can still start or switch models concurrently.
	runtimeMu             sync.Mutex
	submitMu              sync.Mutex
	pendingSubmitEpoch    uint64
	pendingSubmitCount    int
	launchedPendingID     string
	launchedPendingTurn   string
	runtimeGeneration     uint64
	toolLibraryRevision   uint64 // version used to build Ctrl
	appliedToolLibrary    *ToolLibrarySettings
	runtimeReconfiguring  bool
	qaAwaitingModel       bool
	closing               bool
	pendingRuntimeSubmits []pendingRuntimeSubmit

	automationAccessOverride *bool // explicit grant/revocation during this tab's lifetime
}

type pendingRuntimeSubmit struct {
	display    string
	input      string
	epoch      uint64
	generation uint64
}

type recentConversationPrefs struct {
	UseDefault       bool    `json:"useDefault,omitempty"`
	Model            string  `json:"model,omitempty"`
	Effort           *string `json:"effort,omitempty"`
	ToolApprovalMode string  `json:"toolApprovalMode,omitempty"`
	PromptMode       string  `json:"promptMode,omitempty"`
	EnhancedMode     bool    `json:"enhancedModeEnabled,omitempty"`
	ModeInitialized  bool    `json:"modeInitialized,omitempty"`
}

const (
	scopeAutomation     = "automation"
	promptModeCoding    = "coding"
	promptModeAssistant = "assistant"
	promptModeOrca      = "orca"
	// Legacy values remain readable but are never persisted by V2.1.
	promptModeNormal   = "normal"
	promptModeEnhanced = "enhanced"
)

type RuntimeSwitchPhase string

const (
	RuntimeSwitchPreparing   RuntimeSwitchPhase = "preparing"
	RuntimeSwitchBuilding    RuntimeSwitchPhase = "building"
	RuntimeSwitchRestoring   RuntimeSwitchPhase = "restoring"
	RuntimeSwitchSwapping    RuntimeSwitchPhase = "swapping"
	RuntimeSwitchCompleted   RuntimeSwitchPhase = "completed"
	RuntimeSwitchFailed      RuntimeSwitchPhase = "failed"
	RuntimeSwitchInterrupted RuntimeSwitchPhase = "interrupted"
)

type RuntimeSwitchRecord struct {
	ID             string             `json:"id"`
	Generation     uint64             `json:"generation"`
	FromMode       string             `json:"fromMode"`
	ToMode         string             `json:"toMode"`
	AppliedMode    string             `json:"appliedMode,omitempty"`
	Phase          RuntimeSwitchPhase `json:"phase"`
	Progress       int                `json:"progress"`
	MessageIndex   int                `json:"messageIndex"`
	DisplayAfterID string             `json:"displayAfterId,omitempty"`
	CheckpointTurn int                `json:"checkpointTurn,omitempty"`
	StartedAt      int64              `json:"startedAt"`
	CompletedAt    int64              `json:"completedAt,omitempty"`
	Error          string             `json:"error,omitempty"`
}

type RuntimeSwitchProgress struct {
	TabID       string             `json:"tabId"`
	SwitchID    string             `json:"switchId"`
	Generation  uint64             `json:"generation"`
	FromMode    string             `json:"fromMode"`
	ToMode      string             `json:"toMode"`
	AppliedMode string             `json:"appliedMode,omitempty"`
	Phase       RuntimeSwitchPhase `json:"phase"`
	Progress    int                `json:"progress"`
	Recorded    bool               `json:"recorded"`
	StartedAt   int64              `json:"startedAt"`
	CompletedAt int64              `json:"completedAt,omitempty"`
	Error       string             `json:"error,omitempty"`
}

func normalizePromptMode(mode string, enhanced bool) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case promptModeCoding:
		return promptModeCoding
	case promptModeAssistant:
		return promptModeAssistant
	case promptModeOrca:
		return promptModeOrca
	case promptModeEnhanced:
		return promptModeCoding
	case promptModeNormal:
		return promptModeCoding
	default:
		return promptModeCoding
	}
}

func currentTabPromptMode(tab *WorkspaceTab) string {
	if tab == nil {
		return promptModeCoding
	}
	if tab.Scope == scopeAutomation {
		return promptModeOrca
	}
	return normalizeProductPromptMode(tab.promptMode, tab.enhancedMode)
}

func tabPromptModeIsEnhanced(tab *WorkspaceTab) bool {
	return false
}

const (
	topicStatusThinking            = "thinking"
	topicStatusStreaming           = "streaming"
	topicStatusWaitingConfirmation = "waiting_confirmation"
	topicStatusPaused              = "paused"
	topicStatusError               = "error"
)

type readFileRecord struct {
	Path      string `json:"path"`
	Turn      int    `json:"turn"`
	Time      int64  `json:"time"`
	Offset    int    `json:"offset,omitempty"`
	Limit     int    `json:"limit,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

type sessionUsageStats struct {
	PromptTokens             int     `json:"promptTokens"`
	CompletionTokens         int     `json:"completionTokens"`
	TotalTokens              int     `json:"totalTokens"`
	ReasoningTokens          int     `json:"reasoningTokens"`
	ReasoningTokensAvailable bool    `json:"reasoningTokensAvailable,omitempty"`
	ReasoningTokensPartial   bool    `json:"reasoningTokensPartial,omitempty"`
	CacheHitTokens           int     `json:"cacheHitTokens"`
	CacheMissTokens          int     `json:"cacheMissTokens"`
	RequestCount             int     `json:"requestCount"`
	ElapsedMs                int64   `json:"elapsedMs"`
	SessionCost              float64 `json:"sessionCost,omitempty"`
	CostAvailable            bool    `json:"costAvailable"`
	SessionCurrency          string  `json:"sessionCurrency,omitempty"`
	SessionCostUsd           float64 `json:"sessionCostUsd,omitempty"`

	activeTurnStartedAt int64
}

type usageTelemetryEvent struct {
	Turn                     int     `json:"turn"`
	TurnID                   string  `json:"turnId,omitempty"`
	RequestID                string  `json:"requestId,omitempty"`
	PromptTokens             int     `json:"promptTokens"`
	CompletionTokens         int     `json:"completionTokens"`
	TotalTokens              int     `json:"totalTokens"`
	ReasoningTokens          int     `json:"reasoningTokens"`
	ReasoningTokensAvailable bool    `json:"reasoningTokensAvailable,omitempty"`
	CacheHitTokens           int     `json:"cacheHitTokens"`
	CacheMissTokens          int     `json:"cacheMissTokens"`
	SessionCost              float64 `json:"sessionCost,omitempty"`
	CostAvailable            bool    `json:"costAvailable"`
	SessionCurrency          string  `json:"sessionCurrency,omitempty"`
	SessionCostUsd           float64 `json:"sessionCostUsd,omitempty"`
}

type turnTelemetryItem = event.TurnItem
type turnTelemetryRecord = event.TurnRecord

type tabTelemetrySnapshot struct {
	SessionID       string                  `json:"sessionId,omitempty"`
	Version         int                     `json:"version"`
	ReadFiles       []readFileRecord        `json:"readFiles"`
	Usage           sessionUsageStats       `json:"usage"`
	UsageEvents     []usageTelemetryEvent   `json:"usageEvents,omitempty"`
	Turns           []turnTelemetryRecord   `json:"turns,omitempty"`
	RuntimeSwitches []RuntimeSwitchRecord   `json:"runtimeSwitches,omitempty"`
	RiskReviews     []event.RiskReviewAudit `json:"riskReviews,omitempty"`
}

func lastUsageTelemetryEvent(events []usageTelemetryEvent) (usageTelemetryEvent, bool) {
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].PromptTokens+events[i].CompletionTokens+events[i].TotalTokens+events[i].CacheHitTokens+events[i].CacheMissTokens+events[i].ReasoningTokens > 0 || events[i].ReasoningTokensAvailable {
			return events[i], true
		}
	}
	return usageTelemetryEvent{}, false
}

func restoreTabEffort(entry *config.ProviderEntry, sameModel bool, value *string) *string {
	if sameModel {
		resolved, source := config.CatalogEffortEntry(entry)
		if source == "manual" && entry.Model == "lens-main" && value != nil && *value == "none" {
			return cloneStringPtr(value)
		}
		entry = resolved
	}
	return compatibleTabEffort(entry, value)
}

func compatibleTabEffort(entry *config.ProviderEntry, value *string) *string {
	if value == nil {
		return nil
	}
	if resolved, source := config.CatalogEffortEntry(entry); source != "manual" {
		entry = resolved
	}
	normalized, err := config.NormalizeEffort(entry, config.EffortDisplay(&config.ProviderEntry{Effort: *value}))
	if err != nil {
		return nil
	}
	return &normalized
}

func cloneStringPtr(v *string) *string {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

func cloneServerViewMap(in map[string]ServerView) map[string]ServerView {
	out := make(map[string]ServerView, len(in))
	for name, view := range in {
		out[name] = view
	}
	return out
}

func (t *WorkspaceTab) currentSessionPath() string {
	if t == nil {
		return ""
	}
	if t.Ctrl != nil {
		if path := strings.TrimSpace(t.Ctrl.SessionPath()); path != "" {
			return path
		}
	}
	return strings.TrimSpace(t.SessionPath)
}

func (t *WorkspaceTab) recordReadFile(rec readFileRecord) {
	t.telemMu.Lock()
	t.readTelemetry = append(t.readTelemetry, rec)
	t.telemMu.Unlock()
}

func (t *WorkspaceTab) recordTurnStarted(turn int, now int64) {
	t.telemMu.Lock()
	t.currentTelemetryTurn = turn
	if t.usageTelemetry.activeTurnStartedAt == 0 {
		t.usageTelemetry.activeTurnStartedAt = now
	}
	t.telemMu.Unlock()
}

func (t *WorkspaceTab) recordTurnDone(now int64) {
	t.telemMu.Lock()
	if started := t.usageTelemetry.activeTurnStartedAt; started > 0 && now >= started {
		t.usageTelemetry.ElapsedMs += now - started
		t.usageTelemetry.activeTurnStartedAt = 0
	}
	t.telemMu.Unlock()
}

func (t *WorkspaceTab) recordUsage(e event.Event) {
	if e.Usage == nil {
		return
	}
	u := e.Usage
	requestID := strings.TrimSpace(e.RequestID)
	t.telemMu.Lock()
	if t.retiredTelemetryTurns[e.TurnID] || t.retiredTelemetryTurns[e.ParentTurnID] {
		t.telemMu.Unlock()
		return
	}
	if requestID != "" {
		for _, previous := range t.usageTelemetryEvents {
			if previous.RequestID == requestID {
				t.telemMu.Unlock()
				return
			}
		}
	}
	previousRequests := t.usageTelemetry.RequestCount
	officialCost := requestID != "" && officialDeepSeekPricing(e.Pricing, e.ProviderEndpoint) && usageCostBreakdownAvailable(u)
	t.usageTelemetry.PromptTokens += u.PromptTokens
	t.usageTelemetry.CompletionTokens += u.CompletionTokens
	t.usageTelemetry.TotalTokens += usageTotalTokens(u)
	t.usageTelemetry.ReasoningTokens += u.ReasoningTokens
	if u.ReasoningTokensAvailable || u.ReasoningTokens > 0 {
		t.usageTelemetry.ReasoningTokensAvailable = true
	} else {
		t.usageTelemetry.ReasoningTokensPartial = true
	}
	if e.SessionHit+e.SessionMiss > 0 {
		t.usageTelemetry.CacheHitTokens = e.SessionHit
		t.usageTelemetry.CacheMissTokens = e.SessionMiss
	} else {
		t.usageTelemetry.CacheHitTokens += u.CacheHitTokens
		t.usageTelemetry.CacheMissTokens += u.CacheMissTokens
	}
	t.usageTelemetry.RequestCount++
	if e.Pricing != nil {
		cost := e.Pricing.Cost(u)
		currency := e.Pricing.Symbol()
		if previousRequests == 0 {
			t.usageTelemetry.CostAvailable = officialCost
			t.usageTelemetry.SessionCurrency = currency
		} else if !officialCost || t.usageTelemetry.SessionCurrency != currency {
			t.usageTelemetry.CostAvailable = false
		}
		if t.usageTelemetry.SessionCurrency == currency {
			t.usageTelemetry.SessionCost += cost
			t.usageTelemetry.SessionCostUsd = t.usageTelemetry.SessionCost
		}
	} else {
		t.usageTelemetry.CostAvailable = false
	}
	cost := 0.0
	currency := ""
	if e.Pricing != nil {
		cost = e.Pricing.Cost(u)
		currency = e.Pricing.Symbol()
	}
	t.usageTelemetryEvents = append(t.usageTelemetryEvents, usageTelemetryEvent{
		Turn:                     t.currentTelemetryTurn,
		TurnID:                   usageTurnID(e, t.currentTelemetryTurnID),
		RequestID:                requestID,
		PromptTokens:             u.PromptTokens,
		CompletionTokens:         u.CompletionTokens,
		TotalTokens:              usageTotalTokens(u),
		ReasoningTokens:          u.ReasoningTokens,
		ReasoningTokensAvailable: u.ReasoningTokensAvailable || u.ReasoningTokens > 0,
		CacheHitTokens:           u.CacheHitTokens,
		CacheMissTokens:          u.CacheMissTokens,
		SessionCost:              cost,
		CostAvailable:            officialCost,
		SessionCostUsd:           cost,
		SessionCurrency:          currency,
	})
	turnID := usageTurnID(e, t.currentTelemetryTurnID)
	if turnID != "" {
		for index := range t.turnTelemetry {
			turn := &t.turnTelemetry[index]
			if turn.TurnID != turnID {
				continue
			}
			turn.RequestCount++
			turn.Tokens += usageTotalTokens(u)
			if requestID != "" && officialDeepSeekPricing(e.Pricing, e.ProviderEndpoint) && usageCostBreakdownAvailable(u) {
				if turn.RequestCount == 1 {
					turn.CostAvailable = true
					turn.Currency = e.Pricing.Symbol()
				} else if !turn.CostAvailable || turn.Currency != e.Pricing.Symbol() {
					turn.CostAvailable = false
				}
				if turn.Currency == e.Pricing.Symbol() {
					turn.Cost += e.Pricing.Cost(u)
				}
			} else {
				// Known tokens are retained, but an unpriced request makes the
				// turn cost partial and therefore not displayable as authoritative.
				turn.CostAvailable = false
			}
			if t.turnCostBlockedLocked(turnID) {
				turn.CostAvailable = false
			}
			break
		}
	}
	if t.anyCostBlockedLocked() {
		t.usageTelemetry.CostAvailable = false
	}
	t.telemMu.Unlock()
}

// recordChildState tracks background work that outlives the provider call that
// launched it. A parent TurnDone cannot claim authoritative cost while a child
// is still unsettled; a settled child can clear that block only when its sink
// observed at least one usage receipt.
func (t *WorkspaceTab) recordChildState(e event.Event) {
	turnID := usageTurnID(e, "")
	childID := strings.TrimSpace(e.ChildID)
	if turnID == "" || childID == "" {
		return
	}
	t.telemMu.Lock()
	defer t.telemMu.Unlock()
	switch e.Kind {
	case event.ChildStarted:
		if t.retiredTelemetryTurns[e.TurnID] || t.retiredTelemetryTurns[e.ParentTurnID] {
			return
		}
		if t.pendingChildTurns == nil {
			t.pendingChildTurns = make(map[string]map[string]struct{})
		}
		if t.pendingChildTurns[turnID] == nil {
			t.pendingChildTurns[turnID] = make(map[string]struct{})
		}
		t.pendingChildTurns[turnID][childID] = struct{}{}
		t.usageTelemetry.CostAvailable = false
		for index := range t.turnTelemetry {
			if t.turnTelemetry[index].TurnID == turnID {
				t.turnTelemetry[index].CostAvailable = false
				break
			}
		}
	case event.ChildDone:
		if t.retiredTelemetryTurns[e.TurnID] || t.retiredTelemetryTurns[e.ParentTurnID] {
			return
		}
		children := t.pendingChildTurns[turnID]
		if children == nil {
			return
		}
		if _, ok := children[childID]; !ok {
			return
		}
		delete(children, childID)
		if len(children) == 0 {
			delete(t.pendingChildTurns, turnID)
		}
		if !e.ChildUsageReported {
			if t.unknownChildTurns == nil {
				t.unknownChildTurns = make(map[string]bool)
			}
			t.unknownChildTurns[turnID] = true
		}
		t.recomputeTurnCostLocked(turnID)
		t.refreshSessionCostAvailabilityLocked()
	}
}

func (t *WorkspaceTab) turnCostBlockedLocked(turnID string) bool {
	return len(t.pendingChildTurns[turnID]) > 0 || t.unknownChildTurns[turnID]
}

func (t *WorkspaceTab) anyCostBlockedLocked() bool {
	if len(t.unknownChildTurns) > 0 {
		return true
	}
	for _, children := range t.pendingChildTurns {
		if len(children) > 0 {
			return true
		}
	}
	return false
}

func (t *WorkspaceTab) anyCostBlocked() bool {
	t.telemMu.Lock()
	defer t.telemMu.Unlock()
	return t.anyCostBlockedLocked()
}

func (t *WorkspaceTab) recomputeTurnCostLocked(turnID string) {
	available := false
	seen := false
	currency := ""
	for _, receipt := range t.usageTelemetryEvents {
		if receipt.TurnID != turnID {
			continue
		}
		seen = true
		if !receipt.CostAvailable || receipt.SessionCurrency == "" || (currency != "" && receipt.SessionCurrency != currency) {
			available = false
			break
		}
		if currency == "" {
			currency = receipt.SessionCurrency
		}
		available = true
	}
	available = seen && available && !t.turnCostBlockedLocked(turnID)
	for index := range t.turnTelemetry {
		if t.turnTelemetry[index].TurnID == turnID {
			t.turnTelemetry[index].CostAvailable = available
			break
		}
	}
}

func (t *WorkspaceTab) refreshSessionCostAvailabilityLocked() {
	if t.anyCostBlockedLocked() {
		t.usageTelemetry.CostAvailable = false
		return
	}
	stats := usageStatsFromEvents(t.usageTelemetryEvents)
	t.usageTelemetry.CostAvailable = stats.CostAvailable
	if stats.SessionCurrency != "" {
		t.usageTelemetry.SessionCurrency = stats.SessionCurrency
	}
}

func (t *WorkspaceTab) recordLifecycle(e event.Event, now int64, checkpointTurn int) {
	if e.TurnID == "" {
		return
	}
	t.telemMu.Lock()
	defer t.telemMu.Unlock()
	if e.Kind == event.TurnStarted {
		if t.retiredTelemetryTurns[e.TurnID] || t.retiredTelemetryTurns[e.ParentTurnID] {
			return
		}
		t.currentTelemetryTurnID = e.TurnID
		if len(t.turnTelemetry) == 0 || t.turnTelemetry[len(t.turnTelemetry)-1].TurnID != e.TurnID {
			t.turnTelemetry = append(t.turnTelemetry, turnTelemetryRecord{TurnID: e.TurnID, CheckpointTurn: checkpointTurn, State: event.TurnStateInProgress, StartedAt: now})
		}
		return
	}
	if len(t.turnTelemetry) == 0 || t.turnTelemetry[len(t.turnTelemetry)-1].TurnID != e.TurnID {
		t.turnTelemetry = append(t.turnTelemetry, turnTelemetryRecord{TurnID: e.TurnID, CheckpointTurn: checkpointTurn, State: event.TurnStateInProgress, StartedAt: now})
	}
	turn := &t.turnTelemetry[len(t.turnTelemetry)-1]
	switch e.Kind {
	case event.ItemCompleted:
		ordinal := 0
		if e.ItemType == event.ItemAgentMessage {
			for _, item := range turn.Items {
				if item.Type == event.ItemAgentMessage {
					ordinal++
				}
			}
		}
		turn.Items = append(turn.Items, turnTelemetryItem{ItemID: e.ItemID, MessageID: e.MessageID, Type: e.ItemType, Status: e.ItemStatus, MessageOrdinal: ordinal})
	case event.AnswerCommitted:
		turn.FinalItemID = e.FinalItemID
		turn.FinalMessageID = e.FinalMessageID
	case event.TurnDone:
		turn.State = event.TurnStateFinished
		turn.Outcome = e.Outcome
		turn.FinalItemID = e.FinalItemID
		turn.FinalMessageID = e.FinalMessageID
		turn.CompletedAt = now
		if now >= turn.StartedAt {
			turn.ElapsedMs = now - turn.StartedAt
		}
		if e.Err != nil || e.Outcome == event.TurnOutcomeFailed || e.Outcome == event.TurnOutcomeCancelled || e.Outcome == event.TurnOutcomeInterrupted {
			// A request can fail or be cancelled without a final usage receipt.
			// Preserve known totals, but never present a partial turn as priced.
			turn.CostAvailable = false
		}
		if t.currentTelemetryTurnID == e.TurnID {
			t.currentTelemetryTurnID = ""
		}
	}
}

func runtimeSwitchTerminal(phase RuntimeSwitchPhase) bool {
	return phase == RuntimeSwitchCompleted || phase == RuntimeSwitchFailed || phase == RuntimeSwitchInterrupted
}

func (t *WorkspaceTab) startRuntimeSwitch(record RuntimeSwitchRecord) {
	t.telemMu.Lock()
	t.runtimeSwitches = append(t.runtimeSwitches, record)
	t.telemMu.Unlock()
}

func (t *WorkspaceTab) updateRuntimeSwitch(id string, phase RuntimeSwitchPhase, progress int, appliedMode, errText string, now int64) (RuntimeSwitchRecord, bool) {
	t.telemMu.Lock()
	defer t.telemMu.Unlock()
	for index := len(t.runtimeSwitches) - 1; index >= 0; index-- {
		record := &t.runtimeSwitches[index]
		if record.ID != id {
			continue
		}
		record.Phase = phase
		record.Progress = progress
		record.AppliedMode = appliedMode
		record.Error = errText
		if runtimeSwitchTerminal(phase) {
			record.CompletedAt = now
		}
		return *record, true
	}
	return RuntimeSwitchRecord{}, false
}

func interruptRuntimeSwitches(records []RuntimeSwitchRecord, now int64) ([]RuntimeSwitchRecord, bool) {
	changed := false
	for index := range records {
		if runtimeSwitchTerminal(records[index].Phase) {
			continue
		}
		records[index].Phase = RuntimeSwitchInterrupted
		records[index].AppliedMode = records[index].FromMode
		records[index].CompletedAt = now
		records[index].Error = "application closed before the mode switch completed"
		changed = true
	}
	return records, changed
}

// Read the sidecar before taking App.mu, then install it only for the winning
// generation, before the first turn can write its own snapshot.
func (t *WorkspaceTab) restoreSessionTelemetryLocked(ctrl *control.Controller, snapshot tabTelemetrySnapshot) {
	snapshot = compatibleSessionTelemetry(ctrl, snapshot)
	if len(snapshot.ReadFiles) == 0 && snapshot.Usage == (sessionUsageStats{}) && len(snapshot.UsageEvents) == 0 &&
		len(snapshot.Turns) == 0 && len(snapshot.RuntimeSwitches) == 0 && len(snapshot.RiskReviews) == 0 {
		return
	}
	switches, interrupted := interruptRuntimeSwitches(snapshot.RuntimeSwitches, time.Now().UnixMilli())
	id := ctrl.SessionIdentity()
	t.telemMu.Lock()
	t.telemetrySessionID = id
	t.readTelemetry = snapshot.ReadFiles
	t.usageTelemetry = snapshot.Usage
	t.usageTelemetryEvents = snapshot.UsageEvents
	t.turnTelemetry = snapshot.Turns
	t.runtimeSwitches = switches
	t.riskReviews = snapshot.RiskReviews
	t.telemMu.Unlock()
	if interrupted {
		t.persistTelemetry(ctrl.SessionPath())
	}
}

func (t *WorkspaceTab) telemetrySnapshot() tabTelemetrySnapshot {
	t.telemMu.Lock()
	defer t.telemMu.Unlock()
	records := make([]readFileRecord, len(t.readTelemetry))
	copy(records, t.readTelemetry)
	usage := t.usageTelemetry
	events := make([]usageTelemetryEvent, len(t.usageTelemetryEvents))
	copy(events, t.usageTelemetryEvents)
	turns := make([]turnTelemetryRecord, len(t.turnTelemetry))
	for i := range t.turnTelemetry {
		turns[i] = t.turnTelemetry[i]
		turns[i].Items = append([]turnTelemetryItem(nil), t.turnTelemetry[i].Items...)
	}
	runtimeSwitches := append([]RuntimeSwitchRecord(nil), t.runtimeSwitches...)
	riskReviews := append([]event.RiskReviewAudit(nil), t.riskReviews...)
	if started := usage.activeTurnStartedAt; started > 0 {
		now := time.Now().UnixMilli()
		if now >= started {
			usage.ElapsedMs += now - started
		}
	}
	usage.activeTurnStartedAt = 0
	if usage.RequestCount > 0 && !usage.ReasoningTokensPartial && !usage.ReasoningTokensAvailable {
		if len(events) == 0 {
			usage.ReasoningTokensPartial = true
		} else {
			for _, receipt := range events {
				if receipt.ReasoningTokensAvailable || receipt.ReasoningTokens > 0 {
					usage.ReasoningTokensAvailable = true
				} else {
					usage.ReasoningTokensPartial = true
				}
			}
		}
	}
	return tabTelemetrySnapshot{Version: 8, SessionID: t.telemetrySessionID, ReadFiles: records, Usage: usage, UsageEvents: events, Turns: turns, RuntimeSwitches: runtimeSwitches, RiskReviews: riskReviews}
}

func (t *WorkspaceTab) rewindTelemetryBefore(turn int) {
	t.telemMu.Lock()
	defer t.telemMu.Unlock()
	if t.retiredTelemetryTurns == nil {
		t.retiredTelemetryTurns = map[string]bool{}
	}
	for _, rec := range t.turnTelemetry {
		if rec.CheckpointTurn >= turn {
			t.retiredTelemetryTurns[rec.TurnID] = true
		}
	}
	for _, rec := range t.usageTelemetryEvents {
		if rec.Turn >= turn && rec.TurnID != "" {
			t.retiredTelemetryTurns[rec.TurnID] = true
		}
	}
	for id := range t.retiredTelemetryTurns {
		delete(t.pendingChildTurns, id)
		delete(t.unknownChildTurns, id)
	}
	filteredReads := t.readTelemetry[:0]
	for _, rec := range t.readTelemetry {
		if rec.Turn < turn {
			filteredReads = append(filteredReads, rec)
		}
	}
	t.readTelemetry = filteredReads
	filteredEvents := t.usageTelemetryEvents[:0]
	for _, ev := range t.usageTelemetryEvents {
		if ev.Turn < turn {
			filteredEvents = append(filteredEvents, ev)
		}
	}
	t.usageTelemetryEvents = filteredEvents
	filteredTurns := t.turnTelemetry[:0]
	for _, rec := range t.turnTelemetry {
		if rec.CheckpointTurn < turn {
			filteredTurns = append(filteredTurns, rec)
		}
	}
	t.turnTelemetry = filteredTurns
	filteredSwitches := t.runtimeSwitches[:0]
	for _, rec := range t.runtimeSwitches {
		if rec.CheckpointTurn < turn {
			filteredSwitches = append(filteredSwitches, rec)
		}
	}
	t.runtimeSwitches = filteredSwitches
	filteredReviews := t.riskReviews[:0]
	for _, rec := range t.riskReviews {
		if rec.Turn < turn {
			filteredReviews = append(filteredReviews, rec)
		}
	}
	t.riskReviews = filteredReviews
	t.usageTelemetry = usageStatsFromEvents(filteredEvents)
	t.currentTelemetryTurn = turn
	t.currentTelemetryTurnID = ""
}

func usageStatsFromEvents(events []usageTelemetryEvent) sessionUsageStats {
	var usage sessionUsageStats
	seenRequests := make(map[string]struct{}, len(events))
	accepted := 0
	for _, ev := range events {
		if ev.RequestID != "" {
			if _, seen := seenRequests[ev.RequestID]; seen {
				continue
			}
			seenRequests[ev.RequestID] = struct{}{}
		}
		usage.PromptTokens += ev.PromptTokens
		usage.CompletionTokens += ev.CompletionTokens
		usage.TotalTokens += firstNonZeroInt(ev.TotalTokens, ev.PromptTokens+ev.CompletionTokens)
		usage.ReasoningTokens += ev.ReasoningTokens
		if ev.ReasoningTokensAvailable || ev.ReasoningTokens > 0 {
			usage.ReasoningTokensAvailable = true
		} else {
			usage.ReasoningTokensPartial = true
		}
		usage.CacheHitTokens += ev.CacheHitTokens
		usage.CacheMissTokens += ev.CacheMissTokens
		usage.RequestCount++
		priced := ev.CostAvailable
		if accepted == 0 {
			usage.CostAvailable = priced
			usage.SessionCurrency = ev.SessionCurrency
		} else if !priced || usage.SessionCurrency == "" || usage.SessionCurrency != ev.SessionCurrency {
			usage.CostAvailable = false
		}
		if usage.SessionCurrency != "" && usage.SessionCurrency == ev.SessionCurrency {
			usage.SessionCost += ev.SessionCost
			usage.SessionCostUsd += firstNonZeroFloat(ev.SessionCostUsd, ev.SessionCost)
		}
		accepted++
	}
	return usage
}

func firstNonZeroFloat(values ...float64) float64 {
	for _, v := range values {
		if v != 0 {
			return v
		}
	}
	return 0
}

func firstNonZeroInt(values ...int) int {
	for _, v := range values {
		if v != 0 {
			return v
		}
	}
	return 0
}

// tabEventSink wraps a parent event.Sink and prepends a tabId to every wire
// event so the frontend can route it to the correct tab's reducer.
type tabEventSink struct {
	tabID string
	app   *App
	ctx   context.Context
}

func (s *tabEventSink) EmitRequestLifecycle(e event.Event) { s.Emit(e) }

func (s *tabEventSink) RecordRiskReviewAudit(audit event.RiskReviewAudit) {
	tab, sp := s.telemetryTab()
	if tab == nil {
		return
	}
	tab.telemMu.Lock()
	tab.riskReviews = append(tab.riskReviews, audit)
	tab.telemMu.Unlock()
	if sp != "" {
		tab.persistTelemetry(sp)
	}
}

func (s *tabEventSink) Emit(e event.Event) {
	var sourceID string
	var wireCtx context.Context
	var composition *agent.ContextComposition
	if s.app != nil {
		s.app.mu.RLock()
		wireCtx = s.ctx
		tab := s.app.tabs[s.tabID]
		var ctrl *control.Controller
		if tab != nil {
			ctrl = tab.Ctrl
		}
		s.app.mu.RUnlock()
		sourceID = ctrl.SessionIdentity()
		if tab != nil && !tab.acceptTelemetryEvent(ctrl, e) {
			return
		}
		if agent.IsRequestLifecycle(e) {
			if ctrl != nil {
				if !ctrl.RecordUsageEventForSession(sourceID, e) {
					return
				}
			}
			if e.Kind == event.ChildDone {
				s.app.scheduleTabSnapshot(s.tabID)
			}
			return
		}
	} else {
		wireCtx = s.ctx
	}
	s.observeWorkMonitor(e)
	if e.Kind == event.ChildStarted || e.Kind == event.ChildDone {
		// Child lifecycle is an internal accounting receipt. It must not become a
		// frontend event, but it must be persisted so a parent finishing at the
		// same time cannot expose pending cost.
		s.recordChildTelemetry(e)
		if e.Kind == event.ChildDone && s.app != nil {
			s.app.scheduleTabSnapshot(s.tabID)
		}
		return
	}
	var tab *WorkspaceTab
	if s.app != nil {
		s.app.mu.RLock()
		tab = s.app.tabs[s.tabID]
		var ctrl *control.Controller
		if tab != nil {
			ctrl = tab.Ctrl
		}
		s.app.mu.RUnlock()
		if s.app.conversationBroker != nil {
			s.app.conversationBroker.Observe(s.tabID, ctrl, e)
		}
		if ctrl != nil {
			if !ctrl.RecordUsageEventForSession(sourceID, e) {
				return
			}
		}
		if tab != nil {
			tab.recordLifecycle(e, time.Now().UnixMilli(), s.currentCheckpointTurn())
		}
		switch e.Kind {
		case event.TurnStarted:
			s.app.publishConversationDraft(tab, ctrl)
			s.recordTurnStarted()
		case event.Usage:
			if e.RequestID != "" {
				composition = ctrl.ContextComposition(e.RequestID)
			}
			s.recordUsageTelemetry(e)
		case event.TurnDone:
			s.recordTurnDone()
		}
		if tab != nil && e.Kind == event.TurnDone {
			e = tab.annotateTurnDone(e)
		}
	}
	if wireCtx != nil {
		wire := toWireTab(e, s.tabID)
		if wire.Usage != nil {
			wire.Usage.Composition = composition
		}
		if tab != nil && e.Kind == event.Usage && tab.anyCostBlocked() {
			wire = hideWireUsageCost(wire)
		}
		runtime.EventsEmit(wireCtx, eventChannel, wire)
	}
	if s.app != nil {
		if status, update := topicActivityStatusFromEvent(e); update && s.app.setTabActivityStatus(s.tabID, status) {
			s.app.emitProjectTreeChanged()
		}
	}
	// Record read_file successes in the tab's telemetry.
	if e.Kind == event.ToolResult && e.Tool.Name == "read_file" && e.Tool.Err == "" {
		s.recordReadTelemetry(e)
	}
	// Persist after each turn so a force-kill loses at most the in-flight prompt.
	if e.Kind == event.TurnDone && s.app != nil {
		s.app.queueTabSnapshot(s.tabID, e.TurnID)
	}
}

func topicActivityStatusFromEvent(e event.Event) (string, bool) {
	switch e.Kind {
	case event.TurnStarted, event.Reasoning, event.ToolDispatch, event.ToolProgress, event.ToolResult, event.CompactionStarted, event.CompactionDone, event.Retrying:
		return topicStatusThinking, true
	case event.Text, event.Message:
		return topicStatusStreaming, true
	case event.ApprovalRequest, event.AskRequest:
		return topicStatusWaitingConfirmation, true
	case event.TurnDone:
		if e.Outcome == event.TurnOutcomeFailed || e.Outcome == event.TurnOutcomeInterrupted || (e.Outcome == "" && e.Err != nil) {
			return topicStatusError, true
		}
		return "", true
	default:
		return "", false
	}
}

func (a *App) emitReady(ctx context.Context) {
	a.mu.RLock()
	hook := a.readyHook
	a.mu.RUnlock()
	if hook != nil {
		hook()
		return
	}
	if ctx != nil {
		runtime.EventsEmit(ctx, "agent:ready")
	}
}

func (s *tabEventSink) recordReadTelemetry(e event.Event) {
	if s.app == nil {
		return
	}
	s.app.mu.RLock()
	tab, ok := s.app.tabs[s.tabID]
	var ctrl *control.Controller
	if ok && tab != nil {
		ctrl = tab.Ctrl
	}
	s.app.mu.RUnlock()
	if !ok || tab == nil {
		return
	}
	turn := 0
	if ctrl != nil {
		turn = ctrl.Turn()
	}

	// Parse read_file args: {"path": "...", "offset": N, "limit": N}
	var args struct {
		Path   string `json:"path"`
		Offset int    `json:"offset"`
		Limit  int    `json:"limit"`
	}
	path := e.Tool.Args
	offset := 0
	limit := 0
	if err := json.Unmarshal([]byte(e.Tool.Args), &args); err == nil && args.Path != "" {
		path = args.Path
		offset = args.Offset
		limit = args.Limit
	}

	truncated := e.Tool.Truncated || strings.Contains(e.Tool.Output, "truncated") ||
		strings.Contains(e.Tool.Output, "File truncated")

	tab.recordReadFile(readFileRecord{
		Path:      path,
		Turn:      turn,
		Time:      time.Now().UnixMilli(),
		Offset:    offset,
		Limit:     limit,
		Truncated: truncated,
	})
	if ctrl == nil {
		return
	}
	if sp := ctrl.SessionPath(); sp != "" {
		tab.persistTelemetry(sp)
	}
}

func (s *tabEventSink) recordTurnStarted() {
	tab, sp := s.telemetryTab()
	if tab == nil {
		return
	}
	tab.recordTurnStarted(s.currentCheckpointTurn(), time.Now().UnixMilli())
	if sp != "" {
		tab.persistTelemetry(sp)
	}
}

func (s *tabEventSink) currentCheckpointTurn() int {
	if s.app == nil {
		return 0
	}
	s.app.mu.RLock()
	tab := s.app.tabs[s.tabID]
	var ctrl *control.Controller
	if tab != nil {
		ctrl = tab.Ctrl
	}
	s.app.mu.RUnlock()
	if ctrl == nil {
		return 0
	}
	cps := ctrl.Checkpoints()
	if len(cps) == 0 {
		return 0
	}
	return cps[len(cps)-1].Turn
}

func (s *tabEventSink) recordTurnDone() {
	tab, sp := s.telemetryTab()
	if tab == nil {
		return
	}
	tab.recordTurnDone(time.Now().UnixMilli())
	if sp != "" {
		tab.persistTelemetry(sp)
	}
}

func (s *tabEventSink) recordUsageTelemetry(e event.Event) {
	tab, sp := s.telemetryTab()
	if tab == nil {
		return
	}
	tab.recordUsage(e)
	if sp != "" {
		tab.persistTelemetry(sp)
	}
}

func (s *tabEventSink) recordChildTelemetry(e event.Event) {
	tab, sp := s.telemetryTab()
	if tab == nil {
		return
	}
	tab.recordChildState(e)
	if sp != "" {
		tab.persistTelemetry(sp)
	}
}

func (s *tabEventSink) telemetryTab() (*WorkspaceTab, string) {
	if s.app == nil {
		return nil, ""
	}
	s.app.mu.RLock()
	tab, ok := s.app.tabs[s.tabID]
	var ctrl *control.Controller
	if ok && tab != nil {
		ctrl = tab.Ctrl
	}
	s.app.mu.RUnlock()
	if !ok || tab == nil {
		return nil, ""
	}
	if ctrl == nil {
		return tab, ""
	}
	sp := ctrl.SessionPath()
	if sp == "" {
		return tab, ""
	}
	return tab, sp
}

// --- wire event with tab ----------------------------------------------------

func toWireTab(e event.Event, tabID string) wireEventTab {
	w := toWire(e)
	return wireEventTab{
		wireEvent:         w,
		TabID:             tabID,
		SessionHitTokens:  e.SessionHit,
		SessionMissTokens: e.SessionMiss,
		SessionCost:       0, // filled by frontend accumulator per tab
		SessionCurrency:   "",
		SessionCostUsd:    0, // deprecated compatibility alias
	}
}

func hideWireUsageCost(w wireEventTab) wireEventTab {
	if w.Usage != nil {
		w.Usage.Cost = 0
		w.Usage.CostUSD = 0
		w.Usage.Currency = ""
		w.Usage.CostAvailable = false
	}
	return w
}

// wireEventTab extends wireEvent with tab routing info. The frontend reducer
// uses tabId to dispatch to the correct per-tab state.
type wireEventTab struct {
	wireEvent
	TabID string `json:"tabId"`
	// Session-cumulative tokens per tab.
	SessionHitTokens  int `json:"sessionHitTokens,omitempty"`
	SessionMissTokens int `json:"sessionMissTokens,omitempty"`
	// SessionCost is filled by the frontend's per-tab accumulator.
	SessionCost     float64 `json:"sessionCost,omitempty"`
	CostAvailable   bool    `json:"costAvailable"`
	SessionCurrency string  `json:"sessionCurrency,omitempty"`
	// SessionCostUsd is a deprecated compatibility alias. It mirrors
	// SessionCost and does not imply USD.
	SessionCostUsd float64 `json:"sessionCostUsd,omitempty"`
}

// --- Tab management on App --------------------------------------------------

// TabMeta is the frontend-facing shape of one tab.
type TabMeta struct {
	ID                string            `json:"id"`
	Scope             string            `json:"scope"`
	WorkspaceRoot     string            `json:"workspaceRoot"`
	WorkspaceName     string            `json:"workspaceName"`
	TopicID           string            `json:"topicId"`
	TopicTitle        string            `json:"topicTitle"`
	Draft             bool              `json:"draft,omitempty"`
	DraftHasPages     bool              `json:"draftHasPages,omitempty"`
	ProjectColor      string            `json:"projectColor,omitempty"`
	Label             string            `json:"label"`
	Ready             bool              `json:"ready"`
	Running           bool              `json:"running"`
	TurnID            string            `json:"turnId,omitempty"`
	CancelRequested   bool              `json:"cancelRequested"`
	Outcome           event.TurnOutcome `json:"outcome,omitempty"`
	Mode              string            `json:"mode"`
	CollaborationMode string            `json:"collaborationMode"`
	ToolApprovalMode  string            `json:"toolApprovalMode"`
	AskWorkflow       bool              `json:"askWorkflowEnabled"`
	StepThinking      bool              `json:"stepThinkingEnabled"`
	PromptMode        string            `json:"promptMode"`
	EnhancedMode      bool              `json:"enhancedModeEnabled"`
	Goal              string            `json:"goal,omitempty"`
	GoalStatus        string            `json:"goalStatus,omitempty"`
	StartupErr        string            `json:"startupErr,omitempty"`
	ReadOnly          bool              `json:"readOnly,omitempty"`
	Active            bool              `json:"active"`
	Cwd               string            `json:"cwd"`
}

func (a *App) tabMeta(tab *WorkspaceTab, active bool) TabMeta {
	m := TabMeta{
		ID:                tab.ID,
		Scope:             tab.Scope,
		WorkspaceRoot:     tab.WorkspaceRoot,
		WorkspaceName:     workspaceName(tab.WorkspaceRoot),
		TopicID:           tab.TopicID,
		TopicTitle:        tab.TopicTitle,
		Label:             tab.Label,
		Draft:             tab.draft,
		DraftHasPages:     tab.draft && a.browser.topicHasPages(tab.ID, tab.TopicID, tab.Scope, tab.WorkspaceRoot),
		Ready:             tab.Ready,
		Mode:              currentTabMode(tab),
		CollaborationMode: currentTabCollaborationMode(tab),
		ToolApprovalMode:  currentTabToolApprovalMode(tab),
		AskWorkflow:       tab.askWorkflow,
		StepThinking:      tab.stepThinking,
		PromptMode:        currentTabPromptMode(tab),
		EnhancedMode:      tabPromptModeIsEnhanced(tab),
		Goal:              currentTabGoal(tab),
		GoalStatus:        currentTabGoalStatus(tab),
		StartupErr:        tab.StartupErr,
		ReadOnly:          tab.ReadOnly,
		Active:            active,
		Cwd:               tab.WorkspaceRoot,
	}
	if tab.Scope == "global" {
		m.ProjectColor = globalProjectColor()
		m.WorkspaceName = globalProjectTitle()
	} else if tab.Scope == "project" {
		m.ProjectColor = projectColor(tab.WorkspaceRoot)
	}
	if tab.Ctrl != nil {
		status := tab.Ctrl.TurnStatus()
		m.Running, m.TurnID, m.CancelRequested, m.Outcome = status.Running, status.TurnID, status.CancelRequested, status.Outcome
	}
	if !m.Running && tab.pendingSubmitCount > 0 {
		m.Running, m.TurnID, m.Outcome = true, pendingSubmitID(tab), ""
	}
	return m
}

// ListTabs returns every open tab's metadata for the frontend TabBar.
func (a *App) ListTabs() []TabMeta {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]TabMeta, 0, len(a.tabs))
	for _, id := range a.orderedTabIDsLocked() {
		if tab := a.tabs[id]; tab != nil {
			out = append(out, a.tabMeta(tab, tab.ID == a.activeTabID))
		}
	}
	return out
}

// History may spell an open root differently (notably Windows drive casing
// and junctions). Do not create a second owner for the same browser topic.
func (a *App) projectTabRoot(root string) string {
	root = normalizeProjectRoot(root)
	if root == "" || a.browser == nil {
		return root
	}
	a.mu.RLock()
	roots := make(map[string]struct{})
	for _, tab := range a.tabs {
		if tab != nil && tab.Scope == "project" && tab.WorkspaceRoot != "" {
			roots[tab.WorkspaceRoot] = struct{}{}
		}
	}
	a.mu.RUnlock()
	if _, found := roots[root]; found || len(roots) == 0 {
		return root
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return root
	}
	key := browserProfileKey("", "project", root)
	for candidate := range roots {
		if qaEnabled() && validateQAWorkspace(candidate) != nil {
			continue
		}
		if other, err := os.Stat(candidate); err == nil && os.SameFile(info, other) &&
			browserProfileKey("", "project", candidate) == key {
			return candidate
		}
	}
	return root
}

func (a *App) checkedProjectTabRoot(root string, activate bool) (string, error) {
	// Validate the supplied path before Abs, alias resolution or persistence.
	if qaEnabled() {
		if err := validateQAWorkspace(root); err != nil {
			return "", err
		}
	}
	root = a.projectTabRoot(root)
	if root == "" {
		return "", fmt.Errorf("workspaceRoot is required")
	}
	if activate {
		if qaEnabled() {
			if err := checkQAStateTarget(workspaceStatePath()); err != nil {
				return "", err
			}
			if err := addProject(root, ""); err != nil {
				return "", err
			}
			saveWorkspace(root)
		} else {
			saveWorkspace(root)
			_ = addProject(root, "")
		}
	}
	return root, nil
}

// OpenProjectTab builds a controller scoped to workspaceRoot and opens a tab
// for the given topic. If a tab with the same (workspaceRoot, topicID) is
// already open, it just activates the existing tab.
func (a *App) OpenProjectTab(workspaceRoot, topicID string) (TabMeta, error) {
	return a.openTopicTab("project", workspaceRoot, topicID, true)
}

// OpenGlobalTab opens a global-scope topic. Each global topic gets its own
// independent workspace root so standalone conversations cannot bleed files,
// attachments, memory, or tool cwd into one another.
func (a *App) OpenGlobalTab(topicID string) (TabMeta, error) {
	return a.openTopicTab("global", "", topicID, true)
}

// A broker open adds a normal tab but never selects it. Even a transient
// selection would retire the foreground browser UI and its pending prompts.
func (a *App) openTopicTab(scope, workspaceRoot, topicID string, activate bool) (TabMeta, error) {
	topicID = strings.TrimSpace(topicID)
	switch scope {
	case "project":
		var err error
		workspaceRoot, err = a.checkedProjectTabRoot(workspaceRoot, activate)
		if err != nil {
			return TabMeta{}, err
		}
	case "global":
		if topicID == "" {
			topicID = newTopicID()
		}
		var err error
		workspaceRoot, err = ensureIndependentWorkspaceRoot(topicID)
		if err != nil {
			return TabMeta{}, fmt.Errorf("create independent workspace: %w", err)
		}
	default:
		return TabMeta{}, fmt.Errorf("invalid conversation scope")
	}

	a.mu.Lock()
	var tab *WorkspaceTab
	for _, existing := range a.tabs {
		if existing.Scope == scope && existing.TopicID == topicID && (scope == "global" || existing.WorkspaceRoot == workspaceRoot) {
			tab = existing
			break
		}
	}
	created := tab == nil
	if created {
		tab = &WorkspaceTab{
			ID:               a.newUniqueTabIDLocked(),
			Scope:            scope,
			WorkspaceRoot:    workspaceRoot,
			TopicID:          topicID,
			TopicTitle:       topicTitleForTab(scope, workspaceRoot, topicID),
			mode:             "normal",
			toolApprovalMode: control.ToolApprovalAsk,
			disabledMCP:      map[string]ServerView{},
		}
		a.applyRecentPrefsToNewTabLocked(tab)
		key := closedTopicModelKey(scope, workspaceRoot, topicID)
		if ref := a.closedTopicModels[key]; ref != "" {
			// Resolve even a missing source as-is; only an explicit selection
			// may transfer this history to another provider.
			tab.model, tab.effort = ref, nil
			delete(a.closedTopicModels, key)
		}
		tab.sink = &tabEventSink{tabID: tab.ID, app: a}
		a.tabs[tab.ID] = tab
		a.tabOrder = append(a.tabOrder, tab.ID)
	} else if activate && scope == "global" && tab.WorkspaceRoot != workspaceRoot {
		tab.WorkspaceRoot = workspaceRoot
		if strings.TrimSpace(tab.TopicTitle) == "" {
			tab.TopicTitle = topicTitleForTab("global", "", topicID)
		}
	}
	var leave assistantMemoryCandidate
	if activate && a.activeTabID != tab.ID {
		leave = a.assistantMemoryCandidateForTabLocked(a.activeTabLocked())
		a.setActiveTabLocked(tab.ID)
	}
	if created || activate {
		a.saveTabsLocked()
	}
	a.mu.Unlock()

	if activate {
		a.markAssistantMemoryPendingForCandidate(leave, true)
	}
	if created {
		a.startTabControllerBuild(tab)
		if scope == "project" {
			a.emitProjectTreeChanged()
		}
	} else if activate {
		if err := a.activateQABlankTab(tab); err != nil {
			return TabMeta{}, err
		}
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.tabMeta(tab, a.activeTabID == tab.ID), nil
}

// OpenAutomationTab opens the canonical Orca topic. Calls from stale frontends
// that still reference a migrated automation topic are redirected to its new
// independent-workspace location.
func (a *App) OpenAutomationTab(topicID string) (TabMeta, error) {
	// A startup restore may already have a pinned owner for this topic.
	a.tabRestore.Wait()
	root := automationWorkspaceRoot()
	if root == "" {
		return TabMeta{}, fmt.Errorf("automation workspace is unavailable")
	}
	mainTopic, err := a.ensureAutomationMainTopic()
	if err != nil {
		return TabMeta{}, err
	}
	topicID = strings.TrimSpace(topicID)
	if topicID == "" {
		topicID = mainTopic.ID
	} else if topicID != mainTopic.ID {
		if stringSliceHas(loadProjectsFile().GlobalTopics, topicID) {
			return a.OpenGlobalTab(topicID)
		}
		topicID = mainTopic.ID
	}

	a.mu.Lock()
	leave := a.assistantMemoryCandidateForTabLocked(a.activeTabLocked())
	for _, tab := range a.tabs {
		if tab.Scope == scopeAutomation && tab.TopicID == topicID && !tab.ReadOnly {
			if a.activeTabID == tab.ID {
				leave = assistantMemoryCandidate{}
			}
			a.setActiveTabLocked(tab.ID)
			meta := a.tabMeta(tab, true)
			a.saveTabsLocked()
			a.mu.Unlock()
			a.markAssistantMemoryPendingForCandidate(leave, true)
			return a.activatedTabMeta(tab, meta)
		}
	}

	tabID := a.newUniqueTabIDLocked()
	tab := &WorkspaceTab{
		ID:               tabID,
		Scope:            scopeAutomation,
		WorkspaceRoot:    root,
		TopicID:          topicID,
		TopicTitle:       topicTitleForTab(scopeAutomation, root, topicID),
		mode:             "normal",
		promptMode:       promptModeOrca,
		toolApprovalMode: control.ToolApprovalAsk,
		disabledMCP:      map[string]ServerView{},
	}
	a.applyRecentPrefsToNewTabLocked(tab)
	tab.promptMode = promptModeOrca
	tab.enhancedMode = false
	if cfg, err := config.LoadForRoot(root); err == nil {
		if resolved, _, ok := cfg.ResolveModelWithFallback(strings.TrimSpace(cfg.Bot.Model)); ok {
			tab.model = resolved
		}
		if cfg.Desktop.AutomationFullAccess {
			tab.toolApprovalMode = control.ToolApprovalYolo
		}
	}
	tab.sink = &tabEventSink{tabID: tabID, app: a}
	a.tabs[tabID] = tab
	a.tabOrder = append(a.tabOrder, tabID)
	a.setActiveTabLocked(tabID)
	a.saveTabsLocked()
	a.mu.Unlock()

	a.markAssistantMemoryPendingForCandidate(leave, true)
	a.startTabControllerBuild(tab)
	a.emitProjectTreeChanged()
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.tabMeta(tab, true), nil
}

func stringSliceHas(values []string, want string) bool {
	for _, value := range values {
		if strings.TrimSpace(value) == want {
			return true
		}
	}
	return false
}

// EnsureBlankTab activates the existing blank tab for the target scope, or
// creates one if none exists. Reusing a blank tab keeps repeated "new session"
// clicks from piling up empty conversations.
func (a *App) EnsureBlankTab(scope, workspaceRoot string) (TabMeta, error) {
	return a.EnsureBlankTabKeepingDrafts(scope, workspaceRoot, nil)
}

// Only the composer knows which draft tabs contain unsent text or attachments.
// It passes their IDs, never their contents, when requesting a fresh page.
func (a *App) EnsureBlankTabKeepingDrafts(scope, workspaceRoot string, keep []string) (TabMeta, error) {
	scope = strings.TrimSpace(scope)
	if scope == scopeAutomation {
		return a.OpenAutomationTab("")
	}
	if scope != "project" {
		scope = "global"
	}

	if scope == "project" {
		var err error
		workspaceRoot, err = a.checkedProjectTabRoot(workspaceRoot, true)
		if err != nil {
			return TabMeta{}, err
		}
	} else {
		workspaceRoot = ""
	}

	a.mu.Lock()
	leave := a.assistantMemoryCandidateForTabLocked(a.activeTabLocked())
	for _, id := range a.orderedTabIDsLocked() {
		tab := a.tabs[id]
		if !slices.Contains(keep, id) && a.blankTabMatchesTargetLocked(tab, scope, workspaceRoot) {
			if a.activeTabID == tab.ID {
				leave = assistantMemoryCandidate{}
			}
			a.setActiveTabLocked(tab.ID)
			meta := a.tabMeta(tab, true)
			a.saveTabsLocked()
			a.mu.Unlock()
			a.markAssistantMemoryPendingForCandidate(leave, true)
			return a.activatedTabMeta(tab, meta)
		}
	}

	created, err := a.installBlankTabLocked(scope, workspaceRoot, nil)
	if err != nil {
		a.mu.Unlock()
		return TabMeta{}, err
	}
	meta := a.tabMeta(created, true)
	a.mu.Unlock()

	a.markAssistantMemoryPendingForCandidate(leave, true)
	a.startTabControllerBuild(created)
	a.emitProjectTreeChanged()
	return meta, nil
}

// Keep the slot, not the owner ID, when replacing a conversation. Native
// callbacks, tools and the old event sink can still address it while draining.
func (a *App) installBlankTabLocked(scope, root string, replace *WorkspaceTab) (*WorkspaceTab, error) {
	previousPrefs := a.recentPrefs
	if replace != nil {
		a.rememberConversationPrefsLocked(replace)
	}
	next, err := a.newBlankTabLocked(scope, root)
	if err != nil {
		a.recentPrefs = previousPrefs
		return nil, err
	}
	if replace == nil && scope == "project" {
		// Reuse only the key, not a normal OpenProjectTab: this is still a
		// draft, and the reuse decision must stay under the same owner lock.
		if id := a.indexedBlankTopicIDLocked(scope, root); id != "" {
			next.TopicID = id
		}
	}
	order := a.orderedTabIDsLocked()
	previousOrder, previousActive := a.tabOrder, a.activeTabID
	if replace == nil {
		order = append(order, next.ID)
	} else {
		for i, id := range order {
			if id == replace.ID {
				order[i] = next.ID
				break
			}
		}
		a.rememberClosedTopicModelLocked(replace)
		delete(a.tabs, replace.ID)
	}
	a.tabs[next.ID] = next
	a.tabOrder = order
	if replace == nil || previousActive == replace.ID {
		// Do not change native presentation until the selection is durable.
		a.activeTabID = next.ID
	} else {
		// A background /new inherits its own preferences without changing
		// the foreground selection or the defaults for the next UI tab.
		a.recentPrefs = previousPrefs
	}
	if err := a.saveTabsLocked(); err != nil {
		delete(a.tabs, next.ID)
		if replace != nil {
			delete(a.closedTopicModels, closedTopicModelKey(replace.Scope, replace.WorkspaceRoot, replace.TopicID))
			a.tabs[replace.ID] = replace
		}
		a.tabOrder, a.activeTabID, a.recentPrefs = previousOrder, previousActive, previousPrefs
		return nil, err
	}
	a.syncBrowserOwnerLocked(previousActive)
	return next, nil
}

// A new topic needs a new runtime owner as well as a persistent topic key.
// Both new-session entry points use the same defaults and independent roots.
func (a *App) newBlankTabLocked(scope, workspaceRoot string) (*WorkspaceTab, error) {
	if qaEnabled() && scope == "project" {
		if err := validateQAWorkspace(workspaceRoot); err != nil {
			return nil, err
		}
	}
	if scope == scopeAutomation {
		return nil, fmt.Errorf("open the existing Orca conversation instead")
	}
	topicID := newTopicID()
	if scope == "global" {
		var err error
		workspaceRoot, err = ensureIndependentWorkspaceRoot(topicID)
		if err != nil {
			return nil, fmt.Errorf("create independent workspace: %w", err)
		}
	} else if strings.TrimSpace(workspaceRoot) == "" {
		return nil, fmt.Errorf("workspaceRoot is required")
	}
	tabID := a.newUniqueTabIDLocked()
	created := &WorkspaceTab{
		ID:               tabID,
		Scope:            scope,
		WorkspaceRoot:    workspaceRoot,
		TopicID:          topicID,
		TopicTitle:       defaultTopicTitle,
		draft:            true,
		mode:             "normal",
		toolApprovalMode: control.ToolApprovalAsk,
		disabledMCP:      map[string]ServerView{},
	}
	a.applyRecentPrefsToNewTabLocked(created)
	created.sink = &tabEventSink{tabID: tabID, app: a}
	return created, nil
}

// blankTabMatchesTargetLocked returns true if tab is a reusable blank tab
// matching the given scope/project root — no running controller, no real history.
func (a *App) blankTabMatchesTargetLocked(tab *WorkspaceTab, scope, workspaceRoot string) bool {
	if tab == nil || !tab.draft || tab.Scope != scope || tab.ReadOnly || tab.closing || tab.pendingSubmitCount > 0 {
		return false
	}
	if scope == "project" && tab.WorkspaceRoot != workspaceRoot {
		return false
	}
	if a.browser.topicHasPages(tab.ID, tab.TopicID, scope, tab.WorkspaceRoot) {
		return false
	}
	if tab.Ctrl == nil {
		return true
	}
	if tab.Ctrl.Running() || len(tab.Ctrl.Jobs()) != 0 {
		return false
	}
	return !tab.Ctrl.HasConversationContent()
}

// indexedBlankTopicIDLocked finds a blank topic ID that is indexed on disk
// but not open in any tab — for reusing without creating a new topic.
func (a *App) indexedBlankTopicIDLocked(scope, workspaceRoot string) string {
	titleRoot := topicTitleRoot(scope, workspaceRoot)
	titles := loadTopicTitles(titleRoot)
	sources := loadTopicTitleSources(titleRoot)
	f := loadProjectsFile()

	var topicIDs []string
	if scope == "global" {
		topicIDs = orderedTopicIDs(f.GlobalTopics, titles)
	} else {
		for _, project := range f.Projects {
			if project.Root == workspaceRoot {
				topicIDs = orderedTopicIDs(project.Topics, titles)
				break
			}
		}
	}
	if len(topicIDs) == 0 {
		return ""
	}

	openTopics := map[string]bool{}
	for _, tab := range a.tabs {
		if tab == nil || tab.Scope != scope || strings.TrimSpace(tab.TopicID) == "" {
			continue
		}
		if scope == "project" && tab.WorkspaceRoot != workspaceRoot {
			continue
		}
		openTopics[tab.TopicID] = true
	}
	for _, topicID := range topicIDs {
		if openTopics[topicID] {
			continue
		}
		if !isDraftPlaceholder(titles[topicID], sources[topicID]) {
			continue
		}
		if path, _ := locationForTopic(scope, workspaceRoot).findSession(topicID); path != "" {
			continue
		}
		if a.browser.topicHasPages("", topicID, scope, workspaceRoot) {
			continue
		}
		return topicID
	}
	return ""
}

// setActiveTabLocked retires user-only browser UI even if the next
// conversation has no browser panel and will never present a viewport.
func (a *App) setActiveTabLocked(id string) {
	previous := a.activeTabID
	if previous == id {
		return
	}
	if tab := a.tabs[previous]; tab != nil {
		tab.nextPrompt.stop()
	}
	a.activeTabID = id
	a.syncBrowserOwnerLocked(previous)
}

func (a *App) syncBrowserOwnerLocked(previous string) {
	s := a.browser
	if s == nil || previous == a.activeTabID {
		return
	}
	hide := s.switchOwner(previous, a.activeTabID)
	if !hide || a.tabs[previous] == nil {
		// A detached tab is hidden synchronously by releaseDetachedTab.
		return
	}
	go func() {
		// Wait for the selection transaction to release App.mu. Native
		// presentation can synchronously call back into the app.
		a.mu.RLock()
		stillOpen := a.tabs[previous] != nil && a.activeTabID != previous
		a.mu.RUnlock()
		if stillOpen {
			s.hideBackground(previous)
		}
	}()
}

// A blank portable tab has already finished startup. Reserve its generation
// under a.mu, then load outside the lock, never retargeting to a newer selection.
func (a *App) activateQABlankTab(tab *WorkspaceTab) error {
	if !qaEnabled() || tab == nil {
		return nil
	}
	done, err := a.beginAppWork()
	if err != nil {
		return err
	}
	defer done()
	a.mu.Lock()
	if a.activeTabLocked() != tab || !tab.qaAwaitingModel || tab.Ctrl != nil ||
		tab.closing || tab.runtimeReconfiguring || tab.ReadOnly {
		a.mu.Unlock()
		return nil
	}
	generation := tab.beginRuntimeChangeLocked()
	a.mu.Unlock()
	return a.rebuildSettingsTab(tab, generation)
}

func (a *App) activatedTabMeta(tab *WorkspaceTab, meta TabMeta) (TabMeta, error) {
	if !qaEnabled() {
		return meta, nil
	}
	if err := a.activateQABlankTab(tab); err != nil {
		return TabMeta{}, err
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.tabMeta(tab, a.activeTabLocked() == tab), nil
}

// SetActiveTab switches the frontend's active tab.
func (a *App) SetActiveTab(tabID string) error {
	a.mu.Lock()
	if _, ok := a.tabs[tabID]; !ok {
		a.mu.Unlock()
		return fmt.Errorf("tab %q not found", tabID)
	}
	if tab := a.tabs[tabID]; qaEnabled() && tab.Scope == "project" {
		if err := validateQAWorkspace(tab.WorkspaceRoot); err != nil {
			a.mu.Unlock()
			return err
		}
	}
	if a.activeTabID == tabID {
		a.mu.Unlock()
		return nil
	}
	leave := a.assistantMemoryCandidateForTabLocked(a.activeTabLocked())
	a.setActiveTabLocked(tabID)
	tab := a.tabs[tabID]
	a.saveTabsLocked()
	a.mu.Unlock()
	a.markAssistantMemoryPendingForCandidate(leave, true)
	return a.activateQABlankTab(tab)
}

// ReorderTabs persists the frontend's manual tab order. The submitted order must
// contain every currently open tab exactly once.
func (a *App) ReorderTabs(tabIDs []string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(tabIDs) != len(a.tabs) {
		return fmt.Errorf("tab order length mismatch")
	}
	seen := make(map[string]bool, len(tabIDs))
	next := make([]string, 0, len(tabIDs))
	for _, id := range tabIDs {
		if _, ok := a.tabs[id]; !ok {
			return fmt.Errorf("tab %q not found", id)
		}
		if seen[id] {
			return fmt.Errorf("duplicate tab %q", id)
		}
		seen[id] = true
		next = append(next, id)
	}
	a.tabOrder = next
	a.saveTabsLocked()
	return nil
}

// CloseTab shuts down a tab's controller (snapshot + cancel + close) and
// removes it. The active tab cannot be closed when it is the last one; the
// frontend should prompt first.
func (a *App) CloseTab(tabID string) error {
	tab := a.tabByID(tabID)
	if tab == nil || tab.ID != tabID {
		return fmt.Errorf("tab %q not found", tabID)
	}
	// Serialize with foreground admission, not runtimeMu: an unfinished
	// build must be discardable even while it is blocked in a provider.
	tab.submitMu.Lock()
	a.mu.Lock()
	if a.tabs[tabID] != tab || tab.closing {
		a.mu.Unlock()
		tab.submitMu.Unlock()
		return fmt.Errorf("tab %q not found", tabID)
	}
	remaining := 0
	for _, other := range a.tabs {
		if other != tab && !other.closing {
			remaining++
		}
	}
	if remaining == 0 {
		a.mu.Unlock()
		tab.submitMu.Unlock()
		return fmt.Errorf("cannot close the last tab")
	}
	tab.closing = true
	generation := tab.beginRuntimeChangeLocked()
	ctrl := tab.Ctrl
	leave := a.assistantMemoryCandidateForTabLocked(tab)
	var saved bool
	var recoveryPath string
	var err error
	if ctrl != nil {
		saved, recoveryPath, err = ctrl.TryRetireIdleForClose()
	}
	a.mu.Unlock()
	tab.submitMu.Unlock()

	// Keep the owner registered until the old turn's final save has run.
	// Retire also prevents a stale controller reference starting another turn.
	if ctrl != nil && err == nil {
		if !saved {
			ctrl.Retire()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err = ctrl.WaitIdle(ctx)
		cancel()
	}
	a.mu.Lock()
	if a.tabs[tabID] != tab || tab.Ctrl != ctrl || tab.runtimeGeneration != generation {
		a.mu.Unlock()
		return fmt.Errorf("conversation changed while closing; try again")
	}
	// A replacement owner may have taken over the same path while we waited.
	if err == nil && ctrl != nil && !saved {
		recoveryPath, err = ctrl.SnapshotForClose()
	}
	if err == nil && tab.draft {
		if ctrl != nil && ctrl.HasConversationContent() {
			err = a.publishConversationDraftLocked(tab)
		} else {
			err = markClosedPlaceholder(tab)
		}
	}
	if err != nil {
		tab.closing, tab.runtimeReconfiguring = false, false
		a.mu.Unlock()
		return fmt.Errorf("could not finish closing conversation; retry close: %w", err)
	}
	ordered := a.orderedTabIDsLocked()
	closedIndex := -1
	for i, id := range ordered {
		if id == tabID {
			closedIndex = i
			break
		}
	}
	a.rememberClosedTopicModelLocked(tab)
	delete(a.tabs, tabID)
	a.removeTabOrderLocked(tabID)
	wasActive := a.activeTabID == tabID
	if wasActive {
		a.setActiveTabLocked("")
		if len(a.tabOrder) > 0 {
			nextIndex := closedIndex
			if nextIndex < 0 {
				nextIndex = 0
			}
			if nextIndex >= len(a.tabOrder) {
				nextIndex = len(a.tabOrder) - 1
			}
			a.setActiveTabLocked(a.tabOrder[nextIndex])
		}
	}
	next := a.activeTabLocked()
	a.saveTabsLocked()
	a.mu.Unlock()

	if recoveryPath != "" {
		// The original path now belongs to a different revision.
		slog.Warn("closed stale tab without replacing the current session", "recovery", recoveryPath)
	} else {
		a.markAssistantMemoryPendingForCandidate(leave, true)
	}
	a.releaseDetachedTab(tab, true)
	if wasActive {
		return a.activateQABlankTab(next)
	}
	return nil
}

// Native browser callbacks and controller shutdown can re-enter App. Only
// call this after detaching the tab and releasing a.mu.
func (a *App) releaseDetachedTab(tab *WorkspaceTab, snapshotted bool) {
	a.browser.releaseTabOwner(tab.ID)
	if tab.Ctrl != nil {
		if !snapshotted {
			tab.Ctrl.Cancel()
			_ = tab.Ctrl.Snapshot()
		}
		tab.Ctrl.Close()
	}
	if tab.sink != nil {
		a.mu.Lock()
		tab.sink.ctx = nil // stop further emissions (nil ctx → Emit becomes no-op)
		a.mu.Unlock()
	}
}

func (s *browserService) releaseTabOwner(owner string) {
	if s == nil {
		return
	}
	// Block stale registration and new tasks before waiting on native calls.
	// Keep the profile lease until closeOwner has drained the native pages.
	s.mu.Lock()
	s.revoked[owner] = true
	s.paused[owner] = true
	pages := make(map[string]bool)
	if o := s.owners[owner]; o != nil {
		for _, id := range o.tabs {
			pages[id] = true
		}
		if o.task != nil {
			o.task.budget.stopped = true
			o.task.cancel()
		}
	}
	s.mu.Unlock()

	// Trash and normal close retain the topic's pages, not its runtime IDs.
	s.saveMetadata(owner)
	s.closeOwner(owner)

	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.paused, owner)
	if s.shownOwner == owner {
		s.shownOwner = ""
	}
	for profile, task := range s.leases {
		if task.owner == owner {
			delete(s.leases, profile)
		}
	}
	for turn, budget := range s.budgets {
		if budget.owner == owner {
			budget.stopped = true
			delete(s.budgets, turn)
		}
	}
	for id, transfer := range s.downloads {
		if pages[transfer.TabID] && s.tabs[transfer.TabID] == nil {
			delete(s.downloads, id)
		}
	}
	for id, transfer := range s.uploads {
		if pages[transfer.TabID] && s.tabs[transfer.TabID] == nil {
			delete(s.uploads, id)
		}
	}
}

// buildTabController assembles a controller for a tab in the background, the
// same way buildController works for the single-controller App. On success it
// wires the controller and flips Ready; on failure it stores StartupErr.
func (a *App) startTabControllerBuild(tab *WorkspaceTab) {
	done, err := a.beginAppWork()
	if err != nil {
		return
	}
	if a.ctx == nil {
		defer done()
		a.buildTabController(tab)
		return
	}
	go func() { defer done(); a.buildTabController(tab) }()
}

// A failed model lookup leaves the same sink in place for a later recovery.
// Never reconnect a closed tab or a superseded build.
func (a *App) bindTabSinkForBuild(tab *WorkspaceTab, generation uint64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if tab == nil || generation == 0 || a.tabs[tab.ID] != tab || tab.closing || tab.runtimeGeneration != generation {
		return false
	}
	if tab.sink != nil {
		tab.sink.ctx = a.ctx
	}
	return true
}

func (a *App) buildTabController(tab *WorkspaceTab) {
	if qaEnabled() && tab.Scope == "project" {
		if err := validateQAWorkspace(tab.WorkspaceRoot); err != nil {
			a.mu.Lock()
			tab.StartupErr = err.Error()
			tab.Ready = true
			a.mu.Unlock()
			a.emitReady(a.ctx)
			return
		}
	}
	if migrationErr := a.desktopModelError(tab); migrationErr != "" {
		a.mu.Lock()
		tab.StartupErr = migrationErr
		tab.Ready = false
		a.mu.Unlock()
		a.emitReady(a.ctx)
		return
	}
	done, err := a.beginAppWork()
	if err != nil {
		return
	}
	defer done()
	generation := a.beginTabRuntimeReconfigure(tab)
	tab.runtimeMu.Lock()
	defer tab.runtimeMu.Unlock()
	buildSucceeded := false
	defer func() { a.finishTabRuntimeReconfigure(tab, generation, buildSucceeded) }()
	if !a.bindTabSinkForBuild(tab, generation) {
		return
	}
	wailsCtx := a.ctx

	root := tab.WorkspaceRoot
	if root == "" {
		if wd, err := os.Getwd(); err == nil {
			root = wd
		}
	}

	// Load config for this tab's workspace root.
	cfg, err := config.LoadForRoot(root)
	if err != nil {
		a.tabBuildFailed(tab, generation, err)
		return
	}

	// A key resolved from this project's .env is project-scoped; lift it into the
	// global credentials store so it follows the user to every other workspace.
	promoteProviderKeysToCredentials(cfg)

	a.mu.RLock()
	model := strings.TrimSpace(tab.model)
	a.mu.RUnlock()
	if tab.Scope == scopeAutomation && strings.TrimSpace(cfg.Bot.Model) != "" {
		model = strings.TrimSpace(cfg.Bot.Model)
	}
	requestedModel := model
	if qaEnabled() {
		if model == "" {
			model = cfg.DefaultModel
		}
		model = qaTabModel(cfg, model)
		if model == "" {
			a.qaBlankTab(tab, generation, cfg)
			return
		}
		requestedModel = model
	} else {
		model, err = a.startupTabModel(cfg, model)
		if err != nil {
			a.tabBuildFailed(tab, generation, err)
			return
		}
	}

	a.mu.Lock()
	if a.tabs[tab.ID] != tab || tab.runtimeGeneration != generation {
		a.mu.Unlock()
		return
	}
	tab.model = model
	tab.Label = model
	if entry, ok := cfg.ResolveModel(model); ok {
		tab.effort = restoreTabEffort(entry, requestedModel == model, tab.effort)
	}
	a.saveTabsLocked()
	entry := desktopTabEntry{Scope: tab.Scope, WorkspaceRoot: root, TopicID: tab.TopicID, SessionPath: tab.SessionPath}
	a.mu.Unlock()

	sessionDir := desktopSessionDir(root)
	var qaSession *agent.Session
	var pinned string
	if qaEnabled() {
		qaSession, pinned, err = qaRecoverSession(entry)
		if err != nil {
			a.tabBuildFailed(tab, generation, err)
			return
		}
		if pinned != "" {
			sessionDir = filepath.Dir(pinned)
		}
	} else {
		root, sessionDir, pinned = a.migratedTabSessionPaths(tab, root, sessionDir)
	}

	built, err := a.prepareTabController(tab, boot.Options{
		Model:          model,
		WorkspaceRoot:  root,
		SessionDir:     sessionDir,
		EffortOverride: cloneStringPtr(tab.effort),
	})
	// Boot may outlive a close, a deletion, or a newer build. In particular,
	// do not resume/prune or create branch metadata for a detached owner.
	if !a.tabRuntimeGenerationCurrent(tab, generation) {
		if err == nil {
			built.ctrl.Close()
		}
		return
	}
	if err != nil {
		a.tabBuildFailed(tab, generation, err)
		return
	}

	ctrl := built.ctrl

	var path string
	var telemetry tabTelemetrySnapshot
	if dir := ctrl.SessionDir(); dir != "" {
		migratedTopics := migrateLegacySessionsIntoGlobalTopics(dir)
		if len(migratedTopics) > 0 {
			a.emitProjectTreeChanged()
		}
		if tab.Scope == "global" && strings.TrimSpace(tab.TopicID) == "" && len(migratedTopics) > 0 {
			topicID := migratedTopics[0]
			topicTitle := topicTitleForTab("global", "", topicID)
			a.mu.Lock()
			tab.TopicID = topicID
			tab.TopicTitle = topicTitle
			a.saveTabsLocked()
			a.mu.Unlock()
		}
		// Prefer the exact session file persisted for this tab. Topic lookup is a
		// compatibility fallback for older desktop-tabs.json files that only stored
		// topicId and could pick the wrong session when one topic had multiple files.
		if qaEnabled() {
			path = pinned
			if qaSession != nil {
				ctrl.Resume(qaSession, path)
			} else if path != "" {
				ctrl.SetSessionPath(path)
			}
		} else if loaded, pinnedPath, ok := loadPinnedTabSession(dir, pinned); ok {
			if loaded != nil {
				ctrl.Resume(loaded, pinnedPath)
			} else {
				ctrl.SetSessionPath(pinnedPath)
			}
			path = pinnedPath
		}
		if !qaEnabled() && path == "" && tab.TopicID != "" {
			existingPath := locationForTopic(tab.Scope, root).findInDir(dir, tab.TopicID)
			if existingPath != "" {
				if loaded, err := agent.LoadSession(existingPath); err == nil {
					ctrl.Resume(loaded, existingPath)
					path = existingPath
				}
			}
		}
		if path == "" {
			path = agent.NewSessionPath(dir, ctrl.Label())
			ctrl.SetSessionPath(path)
		}
		if path != "" {
			telemetry = loadTelemetry(path + ".telemetry.json")
		}
	}

	a.mu.Lock()
	if a.tabs[tab.ID] != tab || tab.runtimeGeneration != generation {
		a.mu.Unlock()
		ctrl.Close()
		return
	}
	built.installLocked(tab)
	tab.qaAwaitingModel = false
	tab.Label = ctrl.Label()
	tab.Ready = true
	tab.StartupErr = ""
	tab.modelUnavailable = false
	if tab.draft && ctrl.HasConversationContent() {
		tab.draft = false
	}
	indexed := false
	if path != "" {
		// Publish the session path and topic while the generation is still
		// pinned. A later close must not race an out-of-lock index write.
		tab.restoreSessionTelemetryLocked(ctrl, telemetry)
		tab.persistInstalledPathLocked(path)
		a.saveTabsLocked()
		if !tab.ReadOnly && !tab.draft && strings.TrimSpace(tab.TopicID) != "" {
			indexed = ensureTopicIndexed(tab.Scope, tab.WorkspaceRoot, tab.TopicID, tab.TopicTitle, loadTopicTitleSource(topicTitleRoot(tab.Scope, tab.WorkspaceRoot), tab.TopicID)) == nil
		}
	}
	a.mu.Unlock()
	buildSucceeded = true
	if indexed {
		a.emitProjectTreeChanged()
	}
	a.emitReady(wailsCtx)
	if isBrokenAutoTopicTitle(loadTopicTitle(topicTitleRoot(tab.Scope, tab.WorkspaceRoot), tab.TopicID)) &&
		loadTopicTitleSource(topicTitleRoot(tab.Scope, tab.WorkspaceRoot), tab.TopicID) == topicTitleSourceAuto {
		go a.maybeAutoTitleTopic(tab)
	}
}

// Official desktop sessions can predate independent workspaces. Portable QA
// pins belong to its isolated profile and never participate in these migrations.
func (a *App) migratedTabSessionPaths(tab *WorkspaceTab, root, sessionDir string) (string, string, string) {
	topicID := strings.TrimSpace(tab.TopicID)
	if tab.Scope == "global" {
		migratedTopics := migrateLegacySessionsIntoGlobalTopics(config.SessionDir())
		if len(migratedTopics) > 0 {
			a.emitProjectTreeChanged()
		}
		if topicID == "" && len(migratedTopics) > 0 {
			topicID = migratedTopics[0]
			topicTitle := topicTitleForTab("global", "", topicID)
			a.mu.Lock()
			if strings.TrimSpace(tab.TopicID) == "" {
				tab.TopicID = topicID
				tab.TopicTitle = topicTitle
				a.saveTabsLocked()
			} else {
				topicID = strings.TrimSpace(tab.TopicID)
			}
			a.mu.Unlock()
		}
	}
	if topicID != "" {
		if existingPath, dir := locationForTopic(tab.Scope, root).findSession(topicID); dir != "" {
			if tab.Scope == "global" {
				sourcePath := existingPath
				if migratedPath, migratedDir, err := ensureGlobalTopicSessionInIndependentRoot(topicID, existingPath); err == nil {
					if migratedPath != "" {
						existingPath = migratedPath
						a.rememberMigratedTabSessionPath(tab, sourcePath, migratedPath)
					}
					if migratedDir != "" {
						dir = migratedDir
					}
				} else {
					a.noticeForTab(tab.ID, fmt.Sprintf("could not migrate independent session for topic %s: %v", topicID, err))
				}
				if root, err := ensureIndependentWorkspaceRoot(topicID); err == nil && tab.WorkspaceRoot != root {
					a.mu.Lock()
					tab.WorkspaceRoot = root
					root = tab.WorkspaceRoot
					a.saveTabsLocked()
					a.mu.Unlock()
				}
			}
			sessionDir = dir
		}
	}
	pinned := locationForTopic(tab.Scope, root).pinnedSession(tab.SessionPath, topicID)
	if pinnedDir := tabPinnedSessionDir(pinned); pinnedDir != "" {
		if tab.Scope == "global" && topicID != "" {
			if migratedPath, migratedDir, err := ensureGlobalTopicSessionInIndependentRoot(topicID, pinned); err == nil {
				if migratedPath != "" && migratedPath != tab.SessionPath {
					pinned = migratedPath
					a.mu.Lock()
					tab.SessionPath = migratedPath
					a.saveTabsLocked()
					a.mu.Unlock()
				}
				if migratedDir != "" {
					sessionDir = migratedDir
				} else {
					sessionDir = pinnedDir
				}
			} else {
				a.noticeForTab(tab.ID, fmt.Sprintf("could not migrate pinned independent session for topic %s: %v", topicID, err))
				sessionDir = pinnedDir
			}
		} else {
			sessionDir = pinnedDir
		}
	}

	return root, sessionDir, pinned
}

func (a *App) tabBuildFailed(tab *WorkspaceTab, generation uint64, err error) error {
	a.mu.Lock()
	if a.tabs[tab.ID] != tab || tab.runtimeGeneration != generation {
		a.mu.Unlock()
		return nil
	}
	if errors.Is(err, errDesktopModelNotConnected) && tab.Ctrl == nil && tab.draft && tab.SessionPath == "" && tab.Scope != scopeAutomation {
		tab.Ready = true
		tab.StartupErr, tab.Label, tab.model = "", "", ""
		tab.modelUnavailable = false
		tab.pendingSubmitEpoch++
		tab.pendingRuntimeSubmits = nil
		tab.pendingSubmitCount = 0
		a.mu.Unlock()
		a.emitReady(a.ctx)
		return nil
	}
	tab.StartupErr = err.Error()
	tab.modelUnavailable = errors.Is(err, boot.ErrUnknownModel)
	if tab.modelUnavailable && tab.Ctrl == nil {
		tab.Label = tab.model
	}
	tab.Ready = true
	a.mu.Unlock()
	a.emitReady(a.ctx)
	return err
}

// Only after checking both tab owner and generation, before releasing a.mu.
func (tab *WorkspaceTab) persistInstalledPathLocked(path string) {
	if path = canonicalTabSessionPath(path); path != "" {
		tab.SessionPath = path
		_ = saveTabSessionMeta(tab, path)
	}
}

func (a *App) beginTabRuntimeReconfigure(tab *WorkspaceTab) uint64 {
	if tab == nil {
		return 0
	}
	done, err := a.beginAppWork()
	if err != nil {
		return 0
	}
	defer done()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.tabs[tab.ID] != tab || tab.closing {
		return 0
	}
	return tab.beginRuntimeChangeLocked()
}

func (tab *WorkspaceTab) beginRuntimeChangeLocked() uint64 {
	tab.runtimeGeneration++
	tab.runtimeReconfiguring = true
	return tab.runtimeGeneration
}

func (a *App) tabRuntimeGenerationCurrent(tab *WorkspaceTab, generation uint64) bool {
	if tab == nil || generation == 0 {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.tabs[tab.ID] == tab && tab.runtimeGeneration == generation
}

func (a *App) finishTabRuntimeReconfigure(tab *WorkspaceTab, generation uint64, success bool) {
	if tab == nil {
		return
	}
	done, err := a.beginAppWork()
	if err != nil {
		return
	}
	defer done()
	a.mu.Lock()
	if generation == 0 || a.tabs[tab.ID] != tab || tab.runtimeGeneration != generation {
		a.mu.Unlock()
		return
	}
	tab.runtimeReconfiguring = false
	queued := append([]pendingRuntimeSubmit(nil), tab.pendingRuntimeSubmits...)
	if success {
		tab.pendingRuntimeSubmits = nil
	}
	a.mu.Unlock()
	if success && len(queued) > 0 {
		a.admittedWork.Add(1)
		go func() { defer a.admittedWork.Add(-1); a.drainRuntimeSubmits(tab, queued) }()
	}
}

func (a *App) drainRuntimeSubmits(tab *WorkspaceTab, queued []pendingRuntimeSubmit) {
	done, err := a.beginAppWork()
	if err != nil {
		return
	}
	defer done()
	for _, pending := range queued {
		for {
			a.mu.RLock()
			current := a.tabs[tab.ID] == tab && !tab.closing && pending.epoch == tab.pendingSubmitEpoch
			a.mu.RUnlock()
			if !current {
				return
			}
			releaseIdentity, err := a.beginToolLibraryAdmission(tab.ID, pending.input)
			// An accepted queue entry survives the previous turn. Rebuild only
			// once the tab is idle, without cancelling the turn or the queue.
			if err == errToolLibraryBusy {
				select {
				case <-time.After(50 * time.Millisecond):
					continue
				case <-a.bootContext().Done():
					return
				}
			}
			if err != nil {
				a.mu.Lock()
				if a.tabs[tab.ID] == tab && pending.epoch == tab.pendingSubmitEpoch {
					tab.pendingSubmitEpoch++
					tab.pendingSubmitCount = 0
					tab.pendingRuntimeSubmits = nil
				}
				a.mu.Unlock()
				a.noticeForTab(tab.ID, err.Error())
				return
			}
			tab.submitMu.Lock()
			a.mu.Lock()
			valid := a.tabs[tab.ID] == tab && !tab.closing && pending.epoch == tab.pendingSubmitEpoch
			a.mu.Unlock()
			if !valid {
				tab.submitMu.Unlock()
				releaseIdentity()
				return
			}
			ctrl := a.ctrlByTabID(tab.ID)
			if ctrl == nil {
				tab.submitMu.Unlock()
				releaseIdentity()
				return
			}
			if !ctrl.Running() {
				display := pending.display
				if display == "" {
					display = pending.input
				}
				if strings.TrimSpace(pending.input) == "/new" {
					// Consume only this reservation before /new checks for
					// competing submissions. Keep the drain's work admission.
					a.mu.Lock()
					if tab.pendingSubmitCount > 0 {
						tab.pendingSubmitCount--
					}
					a.mu.Unlock()
					a.submitAdmittedController(tab.ID, ctrl, display, pending.input)
					tab.submitMu.Unlock()
					releaseIdentity()
					break
				}
				a.submitAdmittedController(tab.ID, ctrl, display, pending.input)
				a.mu.Lock()
				tab.launchedPendingID = pendingSubmitID(tab)
				tab.launchedPendingTurn = ctrl.TurnStatus().TurnID
				if tab.pendingSubmitCount > 0 {
					tab.pendingSubmitCount--
				}
				a.mu.Unlock()
				tab.submitMu.Unlock()
				releaseIdentity()
				break
			}
			tab.submitMu.Unlock()
			releaseIdentity()
			select {
			case <-time.After(50 * time.Millisecond):
			case <-a.bootContext().Done():
				return
			}
		}
	}
}

func (a *App) rememberMigratedTabSessionPath(tab *WorkspaceTab, sourcePath, targetPath string) {
	if tab == nil || strings.TrimSpace(sourcePath) == "" || strings.TrimSpace(targetPath) == "" {
		return
	}
	if filepath.Clean(tab.SessionPath) != filepath.Clean(sourcePath) {
		return
	}
	a.rememberTabSessionPath(tab, targetPath)
}

// --- active tab helpers -----------------------------------------------------

// activeTab returns the currently active tab (nil when there are no tabs).
// Self-locking; safe to call from any goroutine without external lock.
func (a *App) activeTab() *WorkspaceTab {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.activeTabID == "" {
		return nil
	}
	return a.tabs[a.activeTabID]
}

// activeTabLocked is like activeTab but assumes the caller already holds a.mu
// (either RLock or Lock). Use this inside critical sections that already own
// the lock to avoid double-locking a write-lock holder.
func (a *App) activeTabLocked() *WorkspaceTab {
	if a.activeTabID == "" {
		return nil
	}
	return a.tabs[a.activeTabID]
}

// activeCtrl returns the controller of the active tab, or nil.
// Self-locking; safe to call from any goroutine without external lock.
func (a *App) activeCtrl() *control.Controller {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.activeCtrlLocked()
}

// activeCtrlLocked is like activeCtrl but assumes the caller already holds a.mu.
func (a *App) activeCtrlLocked() *control.Controller {
	t := a.activeTabLocked()
	if t == nil {
		return nil
	}
	return t.Ctrl
}

func (a *App) tabByID(tabID string) *WorkspaceTab {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.tabByIDLocked(tabID)
}

func (a *App) tabByIDLocked(tabID string) *WorkspaceTab {
	if strings.TrimSpace(tabID) == "" {
		return a.activeTabLocked()
	}
	return a.tabs[tabID]
}

func (a *App) ctrlByTabID(tabID string) *control.Controller {
	a.mu.RLock()
	defer a.mu.RUnlock()
	tab := a.tabByIDLocked(tabID)
	if tab == nil {
		return nil
	}
	return tab.Ctrl
}

// activeSink returns the active tab's event sink, or nil.
func (a *App) activeSink() *tabEventSink {
	a.mu.RLock()
	defer a.mu.RUnlock()
	t := a.activeTabLocked()
	if t == nil {
		return nil
	}
	return t.sink
}

// activeModel returns the active tab's model ref.
func (a *App) activeModel() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	t := a.activeTabLocked()
	if t == nil {
		return ""
	}
	return t.model
}

// activeDisabledMCP returns the active tab's disabled MCP map.
func (a *App) activeDisabledMCP() map[string]ServerView {
	a.mu.RLock()
	defer a.mu.RUnlock()
	t := a.activeTabLocked()
	if t == nil {
		return map[string]ServerView{}
	}
	return t.disabledMCP
}

// activeMCPOrder returns the active tab's MCP order.
func (a *App) activeMCPOrder() []string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	t := a.activeTabLocked()
	if t == nil {
		return nil
	}
	return t.mcpOrder
}

// --- autosave per tab -------------------------------------------------------

func (a *App) scheduleTabSnapshot(tabID string) {
	a.queueTabSnapshot(tabID, "")
}

func (a *App) queueTabSnapshot(tabID, turnID string) {
	a.mu.RLock()
	tab, ok := a.tabs[tabID]
	a.mu.RUnlock()
	if !ok {
		return
	}
	tab.saveMu.Lock()
	if turnID != "" {
		tab.saveTurnID = turnID
	}
	if tab.saving {
		tab.saveAgain = true
		tab.saveMu.Unlock()
		return
	}
	tab.saving = true
	tab.saveMu.Unlock()
	go a.tabSnapshotLoop(tab)
}

func (a *App) tabSnapshotLoop(tab *WorkspaceTab) {
	for {
		tab.submitMu.Lock()
		a.mu.RLock()
		ctrl := tab.Ctrl
		current := a.tabs[tab.ID] == tab && !tab.closing && !tab.runtimeReconfiguring
		draft := tab.draft
		a.mu.RUnlock()
		saved := current && ctrl != nil && ctrl.Snapshot() == nil
		if saved && draft && ctrl.HasConversationContent() {
			a.publishConversationDraft(tab, ctrl)
		}
		tab.submitMu.Unlock()
		if saved && !a.maybeAutoTitleTopic(tab) {
			a.emitProjectTreeChanged()
		}
		tab.saveMu.Lock()
		if tab.saveAgain {
			tab.saveAgain = false
			tab.saveMu.Unlock()
			continue
		}
		tab.saving = false
		tab.saveMu.Unlock()
		return
	}
}

func (a *App) maybeAutoTitleTopic(tab *WorkspaceTab) bool {
	done, err := a.beginAppWork()
	if err != nil {
		return false
	}
	defer done()
	if tab == nil {
		return false
	}
	a.mu.RLock()
	if a.tabs[tab.ID] != tab || tab.closing {
		a.mu.RUnlock()
		return false
	}
	topicID, workspaceRoot, scope, ctrl, modelRef := tab.TopicID, tab.WorkspaceRoot, tab.Scope, tab.Ctrl, tab.model
	a.mu.RUnlock()
	if strings.TrimSpace(topicID) == "" || ctrl == nil {
		return false
	}
	if boundModel := ctrl.ContextMetadata().ModelRef; boundModel != "" {
		modelRef = boundModel
	}
	sessionPath := ctrl.SessionPath()
	titleRoot := workspaceRoot
	if scope == "global" {
		titleRoot = ""
	}
	if source := loadTopicTitleSource(titleRoot, topicID); source != topicTitleSourceAuto {
		return false
	}
	currentTitle := strings.TrimSpace(loadTopicTitle(titleRoot, topicID))
	if currentTitle != "" && currentTitle != defaultTopicTitle && !isBrokenAutoTopicTitle(currentTitle) {
		return false
	}
	if sessionPath == "" {
		return false
	}
	nextTitle, updated := "", false
	if userText, assistantText := topicTitleInputsFromSession(sessionPath); userText != "" && assistantText != "" {
		nextTitle = topicTitleFromText(userText)
		if generated, err := a.generateTopicTitleWithProvider(workspaceRoot, userText, assistantText, modelRef); err == nil && generated != "" {
			nextTitle = generated
		}
		if nextTitle != "" && nextTitle != loadTopicTitle(titleRoot, topicID) {
			if err := setTopicTitleWithSource(titleRoot, topicID, nextTitle, topicTitleSourceAuto); err == nil {
				updated = true
			}
		}
	}
	if !updated {
		nextTitle, updated = autoTitleTopicFromSession(titleRoot, topicID, sessionPath)
		if !updated {
			return false
		}
	}
	a.updateTopicTitles(locationForTopic(scope, workspaceRoot), topicID, nextTitle)
	a.emitProjectTreeChanged()
	return true
}

func autoTitleTopicFromSession(workspaceRoot, topicID, sessionPath string) (string, bool) {
	if source := loadTopicTitleSource(workspaceRoot, topicID); source != topicTitleSourceAuto {
		return "", false
	}
	currentTitle := strings.TrimSpace(loadTopicTitle(workspaceRoot, topicID))
	if currentTitle != "" && currentTitle != defaultTopicTitle && !isBrokenAutoTopicTitle(currentTitle) {
		return "", false
	}
	userText, assistantText := topicTitleInputsFromSession(sessionPath)
	if userText == "" || assistantText == "" {
		return "", false
	}
	nextTitle := topicTitleFromText(userText)
	if nextTitle == "" || nextTitle == loadTopicTitle(workspaceRoot, topicID) {
		return "", false
	}
	if err := setTopicTitleWithSource(workspaceRoot, topicID, nextTitle, topicTitleSourceAuto); err != nil {
		return "", false
	}
	return nextTitle, true
}

func topicTitleInputsFromSession(path string) (string, string) {
	f, err := os.Open(path)
	if err != nil {
		return "", ""
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	resolveDisplay := sessionDisplayResolver(filepath.Dir(path), path)
	userText := ""
	assistantParts := make([]string, 0, 2)
	for {
		var msg struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		}
		if err := dec.Decode(&msg); err != nil {
			return userText, strings.Join(assistantParts, "\n\n")
		}
		switch msg.Role {
		case "user":
			content := control.StripComposePrefixes(resolveDisplay(msg.Content))
			if control.IsSyntheticUserMessage(content) {
				continue
			}
			content = cleanTopicTitleUserText(agent.HandoffTask(content))
			if content == "" {
				continue
			}
			if userText != "" {
				return userText, strings.Join(assistantParts, "\n\n")
			}
			userText = content
		case "assistant":
			if userText == "" {
				continue
			}
			content := strings.TrimSpace(msg.Content)
			if content != "" {
				assistantParts = append(assistantParts, content)
			}
		}
	}
}

func cleanTopicTitleUserText(content string) string {
	content = strings.TrimSpace(content)
	const referencedContextPrefix = "Referenced context:"
	if !strings.HasPrefix(content, referencedContextPrefix) {
		return content
	}

	rest := strings.TrimSpace(strings.TrimPrefix(content, referencedContextPrefix))
	for strings.HasPrefix(rest, "<") {
		lineEnd := strings.IndexByte(rest, '\n')
		if lineEnd < 0 {
			break
		}
		opening := rest[1:lineEnd]
		if space := strings.IndexAny(opening, " \t>"); space >= 0 {
			opening = opening[:space]
		}
		switch opening {
		case "file", "dir", "resource", "image":
		default:
			return ""
		}
		closeTag := "</" + opening + ">"
		closeAt := strings.Index(rest[lineEnd+1:], closeTag)
		if closeAt < 0 {
			return ""
		}
		rest = strings.TrimSpace(rest[lineEnd+1+closeAt+len(closeTag):])
	}
	return rest
}

func isBrokenAutoTopicTitle(title string) bool {
	title = strings.ToLower(strings.TrimSpace(title))
	for _, prefix := range []string{
		"referenced context",
		"<system-reminder",
		"<workflow-reminder",
		"<memory-update",
		"<background-jobs",
		"<context-checkpoint",
		"<compaction-summary",
	} {
		if strings.HasPrefix(title, prefix) {
			return true
		}
	}
	return false
}

func topicTitleFromSession(path string) string {
	userText, _ := topicTitleInputsFromSession(path)
	return topicTitleFromText(userText)
}

func (a *App) GenerateTopicTitle(scope, workspaceRoot, topicID string) (string, error) {
	topicID = strings.TrimSpace(topicID)
	if topicID == "" {
		return "", fmt.Errorf("topicID is required")
	}
	if scope == "global" {
		workspaceRoot = ""
	} else if workspaceRoot != "" {
		workspaceRoot = normalizeProjectRoot(workspaceRoot)
	}
	if scope == "" {
		var ok bool
		scope, workspaceRoot, ok = a.findTopicLocation(topicID)
		if !ok {
			return "", fmt.Errorf("topic %q not found", topicID)
		}
	}
	titleRoot := topicTitleRoot(scope, workspaceRoot)
	loc := locationForTopic(scope, workspaceRoot)
	sessionPath := ""
	modelRef := ""
	a.mu.RLock()
	for _, tab := range a.tabs {
		if tab == nil || tab.TopicID != topicID || tab.Ctrl == nil || !loc.same(locationForTopic(tab.Scope, tab.WorkspaceRoot)) {
			continue
		}
		sessionPath = loc.pinnedSession(tab.Ctrl.SessionPath(), topicID)
		modelRef = tab.Ctrl.ContextMetadata().ModelRef
		if modelRef == "" {
			modelRef = tab.model
		}
		break
	}
	a.mu.RUnlock()
	if sessionPath == "" {
		sessionPath, _ = loc.findSession(topicID)
	}
	if sessionPath == "" {
		return "", fmt.Errorf("topic %q has no saved session yet", topicID)
	}
	userText, assistantText := topicTitleInputsFromSession(sessionPath)
	if userText == "" {
		return "", fmt.Errorf("topic %q has no user message to title", topicID)
	}
	fallback := topicTitleFromText(userText)
	title := fallback
	if assistantText != "" {
		if generated, err := a.generateTopicTitleWithProvider(workspaceRoot, userText, assistantText, modelRef); err == nil && generated != "" {
			title = generated
		}
	}
	if title == "" {
		return "", fmt.Errorf("could not generate a title")
	}
	if err := setTopicTitleWithSource(titleRoot, topicID, title, topicTitleSourceAuto); err != nil {
		return "", err
	}
	a.updateTopicTitles(loc, topicID, title)
	a.emitProjectTreeChanged()
	return title, nil
}

func (a *App) generateTopicTitleWithProvider(workspaceRoot, userText, assistantText, modelRef string) (string, error) {
	cfg, err := config.LoadForRoot(workspaceRoot)
	if err != nil {
		return "", err
	}
	entry, err := exactAuxiliaryProvider(cfg, modelRef)
	if err != nil {
		return "", err
	}
	if err := automaticAuxiliaryAllowed(entry); err != nil {
		return "", err
	}
	prov, err := boot.NewProviderWithProxy(entry, netclient.ProxySpec{Mode: netclient.ModeAuto})
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(a.bootContext(), 20*time.Second)
	defer cancel()
	req := provider.Request{
		Temperature: 0.2,
		MaxTokens:   64,
		Messages: []provider.Message{
			{Role: provider.RoleSystem, Content: "You generate short Orca conversation titles. Output exactly one concise Chinese title, preferably 6-18 Chinese characters. Do not include quotes, prefixes, numbering, explanations, or newlines."},
			{Role: provider.RoleUser, Content: "User request:\n" + userText + "\n\nAssistant reply:\n" + assistantText},
		},
	}
	ch, err := prov.Stream(ctx, bindAuxiliaryRequest(ctx, auxiliaryTitle, req))
	if err != nil {
		return "", err
	}
	text, err := collectAuxiliaryText(ctx, ch)
	if err != nil {
		return "", err
	}
	return cleanGeneratedTopicTitle(text), nil
}

func cleanGeneratedTopicTitle(text string) string {
	text = strings.TrimSpace(text)
	text = strings.TrimFunc(text, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsPunct(r) || r == '#' })
	text = strings.Join(strings.Fields(text), "")
	if text == "" {
		return ""
	}
	runes := []rune(text)
	if len(runes) > 18 {
		text = string(runes[:18])
	}
	return topicTitleFromText(text)
}

func topicTitleFromText(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	text = strings.Join(strings.Fields(text), " ")
	text = strings.TrimFunc(text, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsPunct(r) })
	if text == "" {
		return ""
	}
	const maxRunes = 18
	runes := []rune(text)
	if len(runes) > maxRunes {
		text = strings.TrimRightFunc(string(runes[:maxRunes]), unicode.IsPunct) + "..."
	}
	if text == defaultTopicTitle {
		return ""
	}
	return text
}

// --- persistence: desktop-projects.json -------------------------------------

const desktopProjectsFile = "desktop-projects.json"
const tabsFileName = "desktop-tabs.json"
const desktopGlobalOrderToken = "__global__"
const automationMainTopicTitle = "Orca"

type desktopProject struct {
	Root   string   `json:"root"`
	Title  string   `json:"title,omitempty"`
	Color  string   `json:"color,omitempty"`
	Topics []string `json:"topics"` // ordered topic IDs
}

type desktopProjectFile struct {
	qaSource              *qaState
	GlobalTitle           string           `json:"globalTitle,omitempty"`
	GlobalColor           string           `json:"globalColor,omitempty"`
	GlobalTopics          []string         `json:"globalTopics,omitempty"`
	AutomationMainTopicID string           `json:"automationMainTopicId,omitempty"`
	AutomationTopics      []string         `json:"automationTopics,omitempty"`
	SidebarOrder          []string         `json:"sidebarOrder,omitempty"`
	Projects              []desktopProject `json:"projects"`
}

type desktopTabEntry struct {
	ID                   string  `json:"id"`
	Scope                string  `json:"scope"`
	WorkspaceRoot        string  `json:"workspaceRoot"`
	TopicID              string  `json:"topicId"`
	SessionPath          string  `json:"sessionPath,omitempty"`
	Draft                bool    `json:"draft,omitempty"`
	Model                string  `json:"model,omitempty"`
	Effort               *string `json:"effort,omitempty"`
	Mode                 string  `json:"mode,omitempty"`
	Goal                 string  `json:"goal,omitempty"`
	ToolApprovalMode     string  `json:"toolApprovalMode,omitempty"`
	AskWorkflow          bool    `json:"askWorkflowEnabled,omitempty"`
	StepThinking         bool    `json:"stepThinkingEnabled,omitempty"`
	PromptMode           string  `json:"promptMode,omitempty"`
	EnhancedMode         bool    `json:"enhancedModeEnabled,omitempty"`
	modelMigrationRecord json.RawMessage
}

type desktopTabsFile struct {
	DeepSeekModelVersion      int                     `json:"deepseekModelVersion,omitempty"`
	DeepSeekPendingModelRoots []string                `json:"deepseekPendingModelRoots,omitempty"`
	Tabs                      []desktopTabEntry       `json:"tabs"`
	ActiveTab                 string                  `json:"activeTab"`
	RecentConversationPrefs   recentConversationPrefs `json:"recentConversationPrefs,omitempty"`
	ClosedTopicModels         map[string]string       `json:"closedTopicModels,omitempty"`
	modelMigrationProjects    map[string]string
	modelMigrationSnapshot    *desktopModelSnapshot
}

func desktopConfigDir() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, "."+product.ConfigDirName)
	}
	return filepath.Join(dir, product.ConfigDirName)
}

func (a *App) saveTabsLocked() error {
	return a.writeTabsLocked(false)
}

// A caller that rolls back its entire change can return the write error
// directly. The next attempt still checks the same on-disk snapshot.
func (a *App) writeTabsLocked(canRollback bool) error {
	desktopModelStateMu.Lock()
	defer desktopModelStateMu.Unlock()
	if a.modelMigrationErr != "" {
		return fmt.Errorf("%s", a.modelMigrationErr)
	}
	dir := desktopConfigDir()
	if !qaEnabled() {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	var entries []desktopTabEntry
	for _, id := range a.orderedTabIDsLocked() {
		if tab := a.tabs[id]; tab != nil {
			entries = append(entries, desktopTabEntry{
				ID:               tab.ID,
				Scope:            tab.Scope,
				WorkspaceRoot:    tab.WorkspaceRoot,
				TopicID:          tab.TopicID,
				SessionPath:      tab.currentSessionPath(),
				Draft:            tab.draft,
				Model:            tab.model,
				Effort:           cloneStringPtr(tab.effort),
				Mode:             persistedTabMode(currentTabMode(tab)),
				Goal:             strings.TrimSpace(currentTabGoal(tab)),
				ToolApprovalMode: persistedToolApprovalMode(currentTabToolApprovalMode(tab)),
				AskWorkflow:      tab.askWorkflow,
				StepThinking:     tab.stepThinking,
				PromptMode:       currentTabPromptMode(tab),
				EnhancedMode:     tabPromptModeIsEnhanced(tab),
			})
		}
	}
	f := desktopTabsFile{DeepSeekModelVersion: a.deepSeekModelVersion, Tabs: entries, ActiveTab: a.activeTabID, RecentConversationPrefs: a.recentPrefs}
	f.DeepSeekPendingModelRoots = pendingDesktopModelRoots(a.modelMigrationProjects)
	if qaEnabled() {
		return a.saveQATabsLocked(f)
	}
	f.ClosedTopicModels = a.closedTopicModels
	if a.modelMigrationSnapshot != nil {
		if err := a.saveMigratedDesktopTabs(filepath.Join(dir, tabsFileName), f); err != nil {
			if canRollback {
				return err
			}
			a.modelMigrationErr = desktopModelStateError(err)
			if a.ctx != nil {
				runtime.EventsEmit(a.ctx, "agent:ready")
			}
			return err
		}
		return nil
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, tabsFileName)
	previous, err := readDesktopModelState(path)
	if err != nil {
		return err
	}
	return replaceDesktopModelSnapshot(path, previous, b)
}

func (a *App) orderedTabIDsLocked() []string {
	seen := make(map[string]bool, len(a.tabs))
	ordered := make([]string, 0, len(a.tabs))
	for _, id := range a.tabOrder {
		if _, ok := a.tabs[id]; ok && !seen[id] {
			ordered = append(ordered, id)
			seen[id] = true
		}
	}
	var missing []string
	for id := range a.tabs {
		if !seen[id] {
			missing = append(missing, id)
		}
	}
	sort.Strings(missing)
	ordered = append(ordered, missing...)
	if len(ordered) != len(a.tabOrder) || len(missing) > 0 {
		a.tabOrder = append([]string(nil), ordered...)
	}
	return ordered
}

func (a *App) removeTabOrderLocked(tabID string) {
	next := a.tabOrder[:0]
	for _, id := range a.tabOrder {
		if id != tabID {
			next = append(next, id)
		}
	}
	a.tabOrder = next
}

func loadTabsFile() desktopTabsFile {
	path := filepath.Join(desktopConfigDir(), tabsFileName)
	b, err := os.ReadFile(path)
	if err != nil {
		return desktopTabsFile{}
	}
	var f desktopTabsFile
	json.Unmarshal(b, &f)
	return f
}

func loadProjectsFile() desktopProjectFile {
	if qaEnabled() {
		return loadQAProjects()
	}
	path := filepath.Join(desktopConfigDir(), desktopProjectsFile)
	b, err := os.ReadFile(path)
	if err != nil {
		return desktopProjectFile{}
	}
	var f desktopProjectFile
	json.Unmarshal(b, &f)
	return normalizeProjectsFile(f)
}

func saveProjectsFile(f desktopProjectFile) error {
	if qaEnabled() {
		return saveQAProjects(f)
	}
	return saveDesktopIndex(filepath.Join(desktopConfigDir(), desktopProjectsFile), normalizeProjectsFile(f))
}

// ensureAutomationMainTopic creates the one writable automation topic. Older
// automation topics are migrated into ordinary independent workspaces.
func (a *App) ensureAutomationMainTopic() (TopicMeta, error) {
	// Controller startup also publishes this topic via ensureTopicIndexed.
	topicIndexMu.Lock()
	defer topicIndexMu.Unlock()

	root := automationWorkspaceRoot()
	if root == "" {
		return TopicMeta{}, fmt.Errorf("automation workspace is unavailable")
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return TopicMeta{}, err
	}
	f := loadProjectsFile()
	topicID := strings.TrimSpace(f.AutomationMainTopicID)
	createdAt := int64(0)
	if topicID == "" {
		topicID = newTopicID()
		createdAt = time.Now().UnixMilli()
		f.AutomationMainTopicID = topicID
	}
	if err := setTopicTitleWithSource(root, topicID, automationMainTopicTitle, topicTitleSourceManual); err != nil {
		return TopicMeta{}, err
	}
	if createdAt == 0 {
		createdAt = loadTopicCreatedAts(root)[topicID]
	}
	if createdAt == 0 {
		createdAt = time.Now().UnixMilli()
		if err := setTopicCreatedAt(root, topicID, createdAt); err != nil {
			return TopicMeta{}, err
		}
	}
	f.AutomationTopics = prependUniqueString(f.AutomationTopics, topicID)
	if err := migrateLegacyAutomationTopicsToGlobal(&f, root, topicID); err != nil {
		return TopicMeta{}, err
	}
	if err := saveProjectsFile(f); err != nil {
		return TopicMeta{}, err
	}
	return TopicMeta{ID: topicID, Title: automationMainTopicTitle, CreatedAt: createdAt}, nil
}

func migrateLegacyAutomationTopicsToGlobal(f *desktopProjectFile, automationRoot, mainTopicID string) error {
	if f == nil {
		return nil
	}
	mainTopicID = strings.TrimSpace(mainTopicID)
	legacyIDs := make([]string, 0, len(f.AutomationTopics))
	for _, topicID := range uniqueStrings(f.AutomationTopics) {
		topicID = strings.TrimSpace(topicID)
		if topicID != "" && topicID != mainTopicID {
			legacyIDs = append(legacyIDs, topicID)
		}
	}
	if len(legacyIDs) == 0 {
		f.AutomationTopics = []string{mainTopicID}
		return nil
	}

	automationTitles := loadTopicTitles(automationRoot)
	automationSources := loadTopicTitleSources(automationRoot)
	automationCreated := loadTopicCreatedAts(automationRoot)
	globalTitles := loadTopicTitles("")
	globalSources := loadTopicTitleSources("")
	globalCreated := loadTopicCreatedAts("")
	infos, listErr := agent.ListSessions(desktopSessionDir(automationRoot))
	if listErr != nil && !os.IsNotExist(listErr) {
		return listErr
	}

	for _, topicID := range legacyIDs {
		title := strings.TrimSpace(automationTitles[topicID])
		if title == "" {
			title = defaultTopicTitle
		}
		if strings.TrimSpace(globalTitles[topicID]) == "" {
			globalTitles[topicID] = title
		}
		if source := strings.TrimSpace(automationSources[topicID]); source != "" {
			globalSources[topicID] = source
		} else if strings.TrimSpace(globalSources[topicID]) == "" {
			globalSources[topicID] = topicTitleSourceManual
		}
		if globalCreated[topicID] == 0 {
			globalCreated[topicID] = automationCreated[topicID]
		}
		if globalCreated[topicID] == 0 {
			globalCreated[topicID] = time.Now().UnixMilli()
		}

		independentRoot, err := ensureIndependentWorkspaceRoot(topicID)
		if err != nil {
			return err
		}
		for _, info := range infos {
			if strings.TrimSpace(info.TopicID) != topicID {
				continue
			}
			meta, ok, err := agent.LoadBranchMeta(info.Path)
			if err != nil || !ok {
				continue
			}
			meta.Scope = "global"
			meta.WorkspaceRoot = independentRoot
			meta.TopicID = topicID
			meta.TopicTitle = title
			if err := agent.SaveBranchMetaPreserveUpdated(info.Path, meta); err != nil {
				return err
			}
		}
	}

	if err := saveTopicTitles("", globalTitles); err != nil {
		return err
	}
	if err := saveTopicTitleSources("", globalSources); err != nil {
		return err
	}
	if err := saveTopicCreatedAts("", globalCreated); err != nil {
		return err
	}
	f.GlobalTopics = uniqueStrings(append(legacyIDs, f.GlobalTopics...))
	f.AutomationTopics = []string{mainTopicID}
	return nil
}

func automationMainTopicID() string {
	return strings.TrimSpace(loadProjectsFile().AutomationMainTopicID)
}

func isAutomationMainTopic(topicID string) bool {
	mainID := automationMainTopicID()
	return mainID != "" && strings.TrimSpace(topicID) == mainID
}

func normalizeProjectRoot(root string) string {
	root = strings.TrimSpace(root)
	if root == "" {
		return ""
	}
	if abs, err := filepath.Abs(root); err == nil {
		return abs
	}
	return root
}

func normalizeProjectsFile(f desktopProjectFile) desktopProjectFile {
	out := desktopProjectFile{
		GlobalTitle:           strings.TrimSpace(f.GlobalTitle),
		GlobalColor:           normalizeProjectColor(f.GlobalColor),
		GlobalTopics:          uniqueStrings(f.GlobalTopics),
		AutomationMainTopicID: strings.TrimSpace(f.AutomationMainTopicID),
		AutomationTopics:      uniqueStrings(f.AutomationTopics),
	}
	if out.AutomationMainTopicID != "" {
		out.AutomationTopics = prependUniqueString(out.AutomationTopics, out.AutomationMainTopicID)
	}
	index := map[string]int{}
	for _, p := range f.Projects {
		root := normalizeProjectRoot(p.Root)
		if root == "" {
			continue
		}
		if automationRoot := normalizeProjectRoot(automationWorkspaceRoot()); automationRoot != "" && strings.EqualFold(filepath.Clean(root), filepath.Clean(automationRoot)) {
			out.AutomationTopics = uniqueStrings(append(out.AutomationTopics, p.Topics...))
			continue
		}
		p.Root = root
		p.Title = strings.TrimSpace(p.Title)
		p.Color = normalizeProjectColor(p.Color)
		p.Topics = uniqueStrings(p.Topics)
		if i, ok := index[root]; ok {
			if out.Projects[i].Title == "" && p.Title != "" {
				out.Projects[i].Title = p.Title
			}
			if out.Projects[i].Color == "" && p.Color != "" {
				out.Projects[i].Color = p.Color
			}
			out.Projects[i].Topics = uniqueStrings(append(out.Projects[i].Topics, p.Topics...))
			continue
		}
		index[root] = len(out.Projects)
		out.Projects = append(out.Projects, p)
	}
	out.SidebarOrder = normalizeSidebarOrder(f.SidebarOrder, out.Projects)
	return out
}

func normalizeSidebarOrder(order []string, projects []desktopProject) []string {
	projectRoots := make(map[string]bool, len(projects))
	for _, project := range projects {
		if project.Root != "" {
			projectRoots[project.Root] = true
		}
	}
	seen := make(map[string]bool, len(order))
	out := make([]string, 0, len(order))
	for _, value := range order {
		value = strings.TrimSpace(value)
		if value == desktopGlobalOrderToken {
			if !seen[value] {
				seen[value] = true
			}
			continue
		}
		root := normalizeProjectRoot(value)
		if root == "" || !projectRoots[root] || seen[root] {
			continue
		}
		seen[root] = true
		out = append(out, root)
	}
	if seen[desktopGlobalOrderToken] {
		out = append(out, desktopGlobalOrderToken)
	}
	return out
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

func prependUniqueString(values []string, value string) []string {
	value = strings.TrimSpace(value)
	if value == "" {
		return uniqueStrings(values)
	}
	return uniqueStrings(append([]string{value}, values...))
}

func removeString(values []string, value string) []string {
	value = strings.TrimSpace(value)
	if value == "" {
		return uniqueStrings(values)
	}
	out := make([]string, 0, len(values))
	for _, item := range uniqueStrings(values) {
		if item != value {
			out = append(out, item)
		}
	}
	return out
}

func orderedTopicIDs(explicit []string, titleMap map[string]string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(explicit)+len(titleMap))
	for _, tid := range explicit {
		tid = strings.TrimSpace(tid)
		if tid == "" || seen[tid] {
			continue
		}
		seen[tid] = true
		out = append(out, tid)
	}
	var remaining []string
	for tid := range titleMap {
		if !seen[tid] {
			remaining = append(remaining, tid)
		}
	}
	sort.Strings(remaining)
	return append(out, remaining...)
}

func projectTreeOrderKey(node ProjectNode) string {
	switch node.Kind {
	case "global_folder":
		return desktopGlobalOrderToken
	case "project":
		return normalizeProjectRoot(node.Root)
	default:
		return ""
	}
}

func applyProjectTreeOrder(nodes []ProjectNode, order []string) []ProjectNode {
	if len(order) == 0 {
		return projectTreeWithGlobalLast(nodes)
	}
	byKey := make(map[string]ProjectNode, len(nodes))
	for _, node := range nodes {
		key := projectTreeOrderKey(node)
		if key != "" {
			byKey[key] = node
		}
	}
	seen := make(map[string]bool, len(nodes))
	out := make([]ProjectNode, 0, len(nodes))
	for _, value := range order {
		key := strings.TrimSpace(value)
		if key != desktopGlobalOrderToken {
			key = normalizeProjectRoot(key)
		}
		if key == "" || seen[key] {
			continue
		}
		node, ok := byKey[key]
		if !ok {
			continue
		}
		seen[key] = true
		out = append(out, node)
	}
	for _, node := range nodes {
		key := projectTreeOrderKey(node)
		if key != "" && seen[key] {
			continue
		}
		if key != "" {
			seen[key] = true
		}
		out = append(out, node)
	}
	return projectTreeWithGlobalLast(out)
}

func projectTreeWithGlobalLast(nodes []ProjectNode) []ProjectNode {
	globalIdx := -1
	for i, node := range nodes {
		if node.Kind == "global_folder" {
			globalIdx = i
			break
		}
	}
	if globalIdx < 0 || globalIdx == len(nodes)-1 {
		return nodes
	}
	global := nodes[globalIdx]
	out := make([]ProjectNode, 0, len(nodes))
	out = append(out, nodes[:globalIdx]...)
	out = append(out, nodes[globalIdx+1:]...)
	out = append(out, global)
	return out
}

func projectDisplayName(p desktopProject) string {
	if title := strings.TrimSpace(p.Title); title != "" {
		return title
	}
	return workspaceName(p.Root)
}

func normalizeProjectColor(color string) string {
	switch strings.TrimSpace(strings.ToLower(color)) {
	case "red", "orange", "amber", "green", "teal", "blue", "purple", "pink":
		return strings.TrimSpace(strings.ToLower(color))
	default:
		return ""
	}
}

func projectColor(root string) string {
	root = normalizeProjectRoot(root)
	if root == "" {
		return globalProjectColor()
	}
	for _, p := range loadProjectsFile().Projects {
		if p.Root == root {
			return normalizeProjectColor(p.Color)
		}
	}
	return ""
}

func globalProjectColor() string {
	return normalizeProjectColor(loadProjectsFile().GlobalColor)
}

func globalProjectTitle() string {
	if title := strings.TrimSpace(loadProjectsFile().GlobalTitle); title != "" {
		return title
	}
	return "Global"
}

func addProject(root, title string) error {
	if qaEnabled() {
		if err := validateQAWorkspace(root); err != nil {
			return err
		}
	}
	root = normalizeProjectRoot(root)
	if root == "" {
		return fmt.Errorf("project root is required")
	}
	title = strings.TrimSpace(title)
	f := loadProjectsFile()
	for i, p := range f.Projects {
		if p.Root == root {
			if title != "" {
				f.Projects[i].Title = title
			}
			return saveProjectsFile(f)
		}
	}
	f.Projects = append(f.Projects, desktopProject{Root: root, Title: title})
	return saveProjectsFile(f)
}

func renameProject(root, title string) error {
	if qaEnabled() && root != "" {
		if err := validateQAWorkspace(root); err != nil {
			return err
		}
	}
	title = strings.TrimSpace(title)
	f := loadProjectsFile()
	if strings.TrimSpace(root) == "" {
		f.GlobalTitle = title
		return saveProjectsFile(f)
	}
	root = normalizeProjectRoot(root)
	for i, p := range f.Projects {
		if p.Root == root {
			f.Projects[i].Title = title
			return saveProjectsFile(f)
		}
	}
	f.Projects = append(f.Projects, desktopProject{Root: root, Title: title})
	return saveProjectsFile(f)
}

func setProjectColor(root, color string) error {
	if qaEnabled() && root != "" {
		if err := validateQAWorkspace(root); err != nil {
			return err
		}
	}
	root = normalizeProjectRoot(root)
	color = normalizeProjectColor(color)
	if root == "" {
		f := loadProjectsFile()
		f.GlobalColor = color
		return saveProjectsFile(f)
	}
	f := loadProjectsFile()
	for i, p := range f.Projects {
		if p.Root == root {
			f.Projects[i].Color = color
			return saveProjectsFile(f)
		}
	}
	f.Projects = append(f.Projects, desktopProject{Root: root, Color: color})
	return saveProjectsFile(f)
}

func removeProject(root string) error {
	root = normalizeProjectRoot(root)
	f := loadProjectsFile()
	projects := make([]desktopProject, 0, len(f.Projects))
	for _, p := range f.Projects {
		if p.Root != root {
			projects = append(projects, p)
		}
	}
	f.Projects = projects
	return saveProjectsFile(f)
}

func projectTitle(root string) string {
	root = normalizeProjectRoot(root)
	for _, p := range loadProjectsFile().Projects {
		if p.Root == root {
			return projectDisplayName(p)
		}
	}
	return workspaceName(root)
}

// --- topic helpers ----------------------------------------------------------

const (
	topicTitlesFile        = "desktop-topic-titles.json"
	topicTitleSourcesFile  = "desktop-topic-title-sources.json"
	topicCreatedAtsFile    = "desktop-topic-created-at.json"
	defaultTopicTitle      = "新的会话"
	topicTitleSourceAuto   = "auto"
	topicTitleSourceManual = "manual"
	topicTitleSourceDraft  = "draft"
)

func topicTitlesPath(workspaceRoot string) string {
	if workspaceRoot == "" {
		return filepath.Join(desktopConfigDir(), "global", topicTitlesFile)
	}
	return config.ProjectStatePath(workspaceRoot, topicTitlesFile)
}

func topicTitleSourcesPath(workspaceRoot string) string {
	if workspaceRoot == "" {
		return filepath.Join(desktopConfigDir(), "global", topicTitleSourcesFile)
	}
	return config.ProjectStatePath(workspaceRoot, topicTitleSourcesFile)
}

func topicCreatedAtsPath(workspaceRoot string) string {
	if workspaceRoot == "" {
		return filepath.Join(desktopConfigDir(), "global", topicCreatedAtsFile)
	}
	return config.ProjectStatePath(workspaceRoot, topicCreatedAtsFile)
}

func loadTopicTitles(workspaceRoot string) map[string]string {
	m := map[string]string{}
	if config.ValidateProfileDataPath(topicTitlesPath(workspaceRoot)) != nil {
		return m
	}
	b, err := os.ReadFile(topicTitlesPath(workspaceRoot))
	if err != nil {
		return m
	}
	json.Unmarshal(b, &m)
	return m
}

func loadTopicTitleSources(workspaceRoot string) map[string]string {
	m := map[string]string{}
	if config.ValidateProfileDataPath(topicTitleSourcesPath(workspaceRoot)) != nil {
		return m
	}
	b, err := os.ReadFile(topicTitleSourcesPath(workspaceRoot))
	if err != nil {
		return m
	}
	json.Unmarshal(b, &m)
	return m
}

func loadTopicCreatedAts(workspaceRoot string) map[string]int64 {
	m := map[string]int64{}
	if config.ValidateProfileDataPath(topicCreatedAtsPath(workspaceRoot)) != nil {
		return m
	}
	b, err := os.ReadFile(topicCreatedAtsPath(workspaceRoot))
	if err != nil {
		return m
	}
	json.Unmarshal(b, &m)
	return m
}

func saveTopicTitles(workspaceRoot string, m map[string]string) error {
	return saveDesktopIndex(topicTitlesPath(workspaceRoot), m)
}

func saveTopicTitleSources(workspaceRoot string, m map[string]string) error {
	return saveDesktopIndex(topicTitleSourcesPath(workspaceRoot), m)
}

func saveTopicCreatedAts(workspaceRoot string, m map[string]int64) error {
	return saveDesktopIndex(topicCreatedAtsPath(workspaceRoot), m)
}

func loadTopicTitle(workspaceRoot, topicID string) string {
	return loadTopicTitles(workspaceRoot)[topicID]
}

func loadTopicTitleSource(workspaceRoot, topicID string) string {
	return loadTopicTitleSources(workspaceRoot)[topicID]
}

func loadTopicCreatedAt(workspaceRoot, topicID string) int64 {
	return loadTopicCreatedAts(workspaceRoot)[topicID]
}

func topicTitleForTab(scope, workspaceRoot, topicID string) string {
	titleRoot := topicTitleRoot(scope, workspaceRoot)
	if title := strings.TrimSpace(loadTopicTitle(titleRoot, topicID)); title != "" {
		return title
	}
	if scope == "global" {
		return "Global"
	}
	if scope == scopeAutomation {
		return "Automation"
	}
	return defaultTopicTitle
}

func topicTitleRoot(scope, workspaceRoot string) string {
	if scope == "global" {
		return ""
	}
	if scope == scopeAutomation {
		return automationWorkspaceRoot()
	}
	return workspaceRoot
}

func forkTopicTitle(title string) string {
	base := strings.TrimSpace(title)
	if base == "" || base == defaultTopicTitle || base == "Global" {
		return "分叉会话"
	}
	if strings.HasSuffix(base, " · 分叉") {
		return base
	}
	return base + " · 分叉"
}

func setTopicTitle(workspaceRoot, topicID, title string) error {
	return setTopicTitleWithSource(workspaceRoot, topicID, title, topicTitleSourceManual)
}

func setTopicTitleWithSource(workspaceRoot, topicID, title, source string) error {
	m := loadTopicTitles(workspaceRoot)
	if strings.TrimSpace(title) == "" {
		delete(m, topicID)
	} else {
		m[topicID] = strings.TrimSpace(title)
	}
	if err := saveTopicTitles(workspaceRoot, m); err != nil {
		return err
	}

	sources := loadTopicTitleSources(workspaceRoot)
	if strings.TrimSpace(title) == "" || strings.TrimSpace(source) == "" {
		delete(sources, topicID)
	} else {
		sources[topicID] = strings.TrimSpace(source)
	}
	return saveTopicTitleSources(workspaceRoot, sources)
}

func setTopicTitleSource(workspaceRoot, topicID, source string) error {
	sources := loadTopicTitleSources(workspaceRoot)
	if strings.TrimSpace(source) == "" {
		delete(sources, topicID)
	} else {
		sources[topicID] = strings.TrimSpace(source)
	}
	return saveTopicTitleSources(workspaceRoot, sources)
}

func setTopicCreatedAt(workspaceRoot, topicID string, createdAt int64) error {
	created := loadTopicCreatedAts(workspaceRoot)
	topicID = strings.TrimSpace(topicID)
	if topicID == "" || createdAt <= 0 {
		delete(created, topicID)
	} else {
		created[topicID] = createdAt
	}
	return saveTopicCreatedAts(workspaceRoot, created)
}

func deleteTopicCreatedAt(workspaceRoot, topicID string) {
	created := loadTopicCreatedAts(workspaceRoot)
	delete(created, topicID)
	_ = saveTopicCreatedAts(workspaceRoot, created)
}

// topicIndexMu serializes recovery writes to desktop-projects.json and topic
// title indexes. Startup builds restored tabs concurrently, and each tab may
// repair its missing index.
var topicIndexMu sync.Mutex

func ensureTopicIndexed(scope, workspaceRoot, topicID, title, source string) error {
	if qaEnabled() && scope == "project" {
		if err := validateQAWorkspace(workspaceRoot); err != nil {
			return err
		}
	}
	topicID = strings.TrimSpace(topicID)
	if topicID == "" {
		return fmt.Errorf("topicID is required")
	}
	topicIndexMu.Lock()
	defer topicIndexMu.Unlock()
	if strings.TrimSpace(scope) == "global" {
		workspaceRoot = ""
	} else if strings.TrimSpace(scope) == scopeAutomation {
		workspaceRoot = automationWorkspaceRoot()
	} else {
		workspaceRoot = normalizeProjectRoot(workspaceRoot)
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = defaultTopicTitle
	}
	source = strings.TrimSpace(source)
	if source == "" {
		source = topicTitleSourceManual
	}
	if err := setTopicTitleWithSource(workspaceRoot, topicID, title, source); err != nil {
		return err
	}
	f := loadProjectsFile()
	if scope == scopeAutomation {
		f.AutomationTopics = prependUniqueString(f.AutomationTopics, topicID)
		return saveProjectsFile(f)
	}
	if workspaceRoot == "" {
		f.GlobalTopics = prependUniqueString(f.GlobalTopics, topicID)
		return saveProjectsFile(f)
	}
	for i, p := range f.Projects {
		if p.Root == workspaceRoot {
			f.Projects[i].Topics = prependUniqueString(p.Topics, topicID)
			return saveProjectsFile(f)
		}
	}
	f.Projects = append(f.Projects, desktopProject{Root: workspaceRoot, Topics: []string{topicID}})
	return saveProjectsFile(f)
}

// --- telemetry --------------------------------------------------------------

func (a *App) tabTelemetryPath(tabID string) string {
	a.mu.RLock()
	tab, ok := a.tabs[tabID]
	var ctrl *control.Controller
	if ok && tab != nil {
		ctrl = tab.Ctrl
	}
	a.mu.RUnlock()
	if !ok || ctrl == nil {
		return ""
	}
	sp := ctrl.SessionPath()
	if sp == "" {
		return ""
	}
	return sp + ".telemetry.json"
}

func (t *WorkspaceTab) persistTelemetry(sessionPath string) {
	if sessionPath == "" {
		return
	}
	// Capture only after gaining the writer lock so a slower event cannot
	// publish an older snapshot over the final turn. Don't hold telemMu for I/O.
	t.telemetryWriteMu.Lock()
	defer t.telemetryWriteMu.Unlock()
	_ = saveTelemetry(sessionPath+".telemetry.json", t.telemetrySnapshot())
}

func saveTelemetry(path string, snapshot tabTelemetrySnapshot) error {
	if snapshot.Version == 0 {
		snapshot.Version = 7
	}
	if snapshot.ReadFiles == nil {
		snapshot.ReadFiles = []readFileRecord{}
	}
	b, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return err
	}
	validate := func() error { return config.ValidateProfileDataPath(path) }
	if err := validate(); err != nil {
		return err
	}
	return publishDesktopStateFile(path, ".orca-telemetry-*.tmp", b, validate)
}

func loadTelemetry(path string) tabTelemetrySnapshot {
	b, err := os.ReadFile(path)
	if err != nil {
		return tabTelemetrySnapshot{Version: 2, ReadFiles: []readFileRecord{}}
	}
	var snapshot tabTelemetrySnapshot
	if err := json.Unmarshal(b, &snapshot); err == nil && (snapshot.Version > 0 || snapshot.ReadFiles != nil) {
		if snapshot.ReadFiles == nil {
			snapshot.ReadFiles = []readFileRecord{}
		}
		if snapshot.Usage.SessionCost == 0 && snapshot.Usage.SessionCostUsd > 0 {
			snapshot.Usage.SessionCost = snapshot.Usage.SessionCostUsd
		}
		return snapshot
	}
	var records []readFileRecord
	if err := json.Unmarshal(b, &records); err != nil || records == nil {
		records = []readFileRecord{}
	}
	return tabTelemetrySnapshot{Version: 1, ReadFiles: records}
}

// --- project tree -----------------------------------------------------------

// ProjectNode is one node in the sidebar project tree (a project folder or a
// topic leaf).
type ProjectNode struct {
	Key            string        `json:"key"`  // stable key for React
	Kind           string        `json:"kind"` // "project" | "topic" | "global_folder" | "global_topic"
	Label          string        `json:"label"`
	Root           string        `json:"root,omitempty"` // project workspace root
	TopicID        string        `json:"topicId,omitempty"`
	ProjectColor   string        `json:"projectColor,omitempty"`
	Turns          int           `json:"turns,omitempty"`
	CreatedAt      int64         `json:"createdAt,omitempty"`
	LastActivityAt int64         `json:"lastActivityAt,omitempty"`
	Open           bool          `json:"open,omitempty"`
	Running        bool          `json:"running,omitempty"`
	Status         string        `json:"status,omitempty"`
	Pinned         bool          `json:"pinned,omitempty"`
	ReadOnly       bool          `json:"readOnly,omitempty"`
	Primary        bool          `json:"primary,omitempty"`
	ProjectPath    *string       `json:"projectPath,omitempty"`
	Children       []ProjectNode `json:"children,omitempty"`
}

func normalizeTopicStatus(status string) string {
	switch status {
	case topicStatusThinking, topicStatusStreaming, topicStatusWaitingConfirmation, topicStatusPaused, topicStatusError:
		return status
	default:
		return ""
	}
}

func topicStatusPriority(status string) int {
	switch normalizeTopicStatus(status) {
	case topicStatusWaitingConfirmation:
		return 60
	case topicStatusStreaming:
		return 40
	case topicStatusThinking:
		return 30
	case topicStatusPaused:
		return 20
	case topicStatusError:
		return 10
	default:
		return 0
	}
}

func mergeTopicStatus(current, candidate string) string {
	if topicStatusPriority(candidate) > topicStatusPriority(current) {
		return normalizeTopicStatus(candidate)
	}
	return normalizeTopicStatus(current)
}

func activityStatusForTab(tab *WorkspaceTab) string {
	if tab == nil {
		return ""
	}
	status := normalizeTopicStatus(tab.ActivityStatus)
	running := tab.Ctrl != nil && tab.Ctrl.Running()
	if running {
		if status == "" || status == topicStatusError {
			return topicStatusThinking
		}
		return status
	}
	if status == topicStatusError || status == topicStatusPaused {
		return status
	}
	return ""
}

// migrateLegacySessionsIntoGlobalTopics makes pre-topic desktop history visible
// in the v2 sidebar. Imported v0.x sessions and older desktop sessions are plain
// .jsonl files, sometimes with branch metadata but no topic metadata; the
// history panel can list them, but the project tree cannot. Give each such
// session a deterministic Global topic so every old conversation has a direct
// sidebar entry without guessing a project workspace.
// legacyMigrationMu serializes the lockless load-modify-save of the projects /
// topic-title files: this migration runs from every concurrent buildTabController
// and from ListProjectTree, so without it parallel runs lose each other's appends.
var legacyMigrationMu sync.Mutex

func migrateLegacySessionsIntoGlobalTopics(dir string) []string {
	if strings.TrimSpace(dir) == "" {
		return nil
	}
	legacyMigrationMu.Lock()
	defer legacyMigrationMu.Unlock()
	infos, err := agent.ListSessions(dir)
	if err != nil || len(infos) == 0 {
		return nil
	}
	titles := loadSessionTitles(dir)
	topicTitles := loadTopicTitles("")
	topicSources := loadTopicTitleSources("")
	f := loadProjectsFile()

	var migratedTopicIDs []string
	for _, info := range infos {
		if strings.TrimSpace(info.TopicID) != "" {
			continue
		}
		topicID := legacySessionTopicID(info.Path)
		if topicID == "" {
			continue
		}
		title := strings.TrimSpace(titles[filepath.Base(info.Path)])
		if title == "" {
			title = topicTitleFromText(info.Preview)
		} else if normalized := topicTitleFromText(title); normalized != "" {
			title = normalized
		}
		if title == "" {
			when := info.LastActivityAt
			if when.IsZero() {
				when = info.ModTime
			}
			if when.IsZero() {
				title = "历史会话"
			} else {
				title = "历史会话 " + when.Local().Format("2006-01-02")
			}
		}

		meta, err := agent.EnsureBranchMeta(info.Path)
		if err != nil {
			continue
		}
		// Only adopt genuinely-global, unscoped legacy sessions. A session that
		// already carries a project scope or workspace root is not legacy — never
		// strip its binding into Global.
		if meta.Scope == "project" || strings.TrimSpace(meta.WorkspaceRoot) != "" {
			continue
		}
		meta.Scope = "global"
		meta.WorkspaceRoot = ""
		meta.TopicID = topicID
		meta.TopicTitle = title
		if err := agent.SaveBranchMetaPreserveUpdated(info.Path, meta); err != nil {
			continue
		}
		if strings.TrimSpace(topicTitles[topicID]) == "" {
			topicTitles[topicID] = title
			topicSources[topicID] = topicTitleSourceManual
		}
		migratedTopicIDs = append(migratedTopicIDs, topicID)
	}
	if len(migratedTopicIDs) == 0 {
		return nil
	}
	f.GlobalTopics = uniqueStrings(append(migratedTopicIDs, f.GlobalTopics...))
	_ = saveProjectsFile(f)
	_ = saveTopicTitles("", topicTitles)
	_ = saveTopicTitleSources("", topicSources)
	return migratedTopicIDs
}

func restoreSessionTopicIndex(dir, sessionPath string) error {
	sessionPath = strings.TrimSpace(sessionPath)
	if sessionPath == "" {
		return nil
	}
	if qaEnabled() && (!filepath.IsAbs(sessionPath) || config.ValidateProfileDataPath(sessionPath) != nil || !qaPlainFile(sessionPath)) {
		return fmt.Errorf("invalid QA session path")
	}
	meta, ok, err := agent.LoadBranchMeta(sessionPath)
	if err != nil {
		return err
	}
	if !ok || strings.TrimSpace(meta.TopicID) == "" {
		migrateLegacySessionsIntoGlobalTopics(dir)
		return nil
	}

	topicID := strings.TrimSpace(meta.TopicID)
	scope := strings.TrimSpace(meta.Scope)
	workspaceRoot := strings.TrimSpace(meta.WorkspaceRoot)
	if scope != "global" && scope != "project" {
		if workspaceRoot == "" {
			scope = "global"
		} else {
			scope = "project"
		}
	}
	if qaEnabled() && scope == "project" {
		if err := validateQAWorkspace(meta.WorkspaceRoot); err != nil {
			return err
		}
	}
	if scope == "global" {
		workspaceRoot = ""
	} else {
		workspaceRoot = normalizeProjectRoot(workspaceRoot)
		if workspaceRoot == "" {
			scope = "global"
		}
	}

	title := restoredSessionTopicTitle(dir, sessionPath, meta)
	if title == "" {
		title = defaultTopicTitle
	}
	if err := setTopicTitleWithSource(workspaceRoot, topicID, title, topicTitleSourceManual); err != nil {
		return err
	}

	f := loadProjectsFile()
	if scope == "global" {
		f.GlobalTopics = prependUniqueString(f.GlobalTopics, topicID)
		meta.Scope = "global"
		meta.WorkspaceRoot = ""
	} else {
		found := false
		for i, p := range f.Projects {
			if p.Root != workspaceRoot {
				continue
			}
			f.Projects[i].Topics = prependUniqueString(p.Topics, topicID)
			found = true
			break
		}
		if !found {
			f.Projects = append(f.Projects, desktopProject{
				Root:   workspaceRoot,
				Topics: []string{topicID},
			})
		}
		meta.Scope = "project"
		meta.WorkspaceRoot = workspaceRoot
	}
	meta.TopicID = topicID
	meta.TopicTitle = title
	if err := saveProjectsFile(f); err != nil {
		return err
	}
	return agent.SaveBranchMetaPreserveUpdated(sessionPath, meta)
}

func restoredSessionTopicTitle(dir, sessionPath string, meta agent.BranchMeta) string {
	if title := topicTitleFromText(meta.TopicTitle); title != "" {
		return title
	}
	if title := topicTitleFromText(loadSessionTitles(dir)[filepath.Base(sessionPath)]); title != "" {
		return title
	}
	if s, err := agent.LoadSession(sessionPath); err == nil {
		for _, msg := range s.Messages {
			if msg.Role == provider.RoleUser {
				if title := topicTitleFromText(msg.Content); title != "" {
					return title
				}
			}
		}
	}
	return ""
}

func legacySessionTopicID(path string) string {
	id := agent.BranchID(path)
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(id))
	var b strings.Builder
	b.WriteString("legacy_")
	for _, r := range id {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r):
			b.WriteRune(r)
		case r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	prefix := strings.TrimRight(b.String(), "_")
	if prefix == "legacy" {
		prefix = "legacy_session"
	}
	return prefix + "_" + hex.EncodeToString(sum[:])[:12]
}

// TopicMeta describes a topic for the project tree.
type TopicMeta struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	CreatedAt int64  `json:"createdAt"`
}

// CreateTopic creates a new topic under a project workspace and returns its metadata.
func (a *App) CreateTopic(scope, workspaceRoot, title string) (TopicMeta, error) {
	if scope == scopeAutomation {
		return a.ensureAutomationMainTopic()
	}
	if qaEnabled() && scope != "global" {
		if scope != "project" {
			return TopicMeta{}, fmt.Errorf("invalid QA conversation scope")
		}
		if err := validateQAWorkspace(workspaceRoot); err != nil {
			return TopicMeta{}, err
		}
	}
	trimmedTitle := strings.TrimSpace(title)
	titleSource := topicTitleSourceManual
	if trimmedTitle == "" {
		trimmedTitle = defaultTopicTitle
		titleSource = topicTitleSourceAuto
	}
	topicID := newTopicID()
	createdAt := time.Now().UnixMilli()
	if scope == "global" {
		workspaceRoot = ""
	} else if scope == scopeAutomation {
		workspaceRoot = automationWorkspaceRoot()
	}
	if scope == "project" && workspaceRoot != "" {
		if abs, err := filepath.Abs(workspaceRoot); err == nil {
			workspaceRoot = abs
		}
		if err := addProject(workspaceRoot, ""); qaEnabled() && err != nil {
			return TopicMeta{}, err
		}
	}
	if err := setTopicTitleWithSource(workspaceRoot, topicID, trimmedTitle, titleSource); err != nil {
		return TopicMeta{}, err
	}
	if err := setTopicCreatedAt(workspaceRoot, topicID, createdAt); err != nil {
		return TopicMeta{}, err
	}
	// New topics should appear first in their project/global group so the item
	// just created is immediately visible and selected in the sidebar.
	f := loadProjectsFile()
	if scope == scopeAutomation {
		f.AutomationTopics = prependUniqueString(f.AutomationTopics, topicID)
		_ = saveProjectsFile(f)
	} else if workspaceRoot == "" {
		f.GlobalTopics = prependUniqueString(f.GlobalTopics, topicID)
		_ = saveProjectsFile(f)
	} else {
		for i, p := range f.Projects {
			if p.Root == workspaceRoot {
				f.Projects[i].Topics = prependUniqueString(p.Topics, topicID)
				_ = saveProjectsFile(f)
				break
			}
		}
	}
	a.emitProjectTreeChanged()
	return TopicMeta{ID: topicID, Title: trimmedTitle, CreatedAt: createdAt}, nil
}

// RenameProject updates the sidebar-only display title for a project folder.
// Empty title clears the override and falls back to the folder name.
func (a *App) RenameProject(workspaceRoot, title string) error {
	if err := renameProject(workspaceRoot, title); err != nil {
		return err
	}
	a.emitProjectTreeChanged()
	return nil
}

// SetProjectColor updates the project-level accent color used by project topics
// in the sidebar and tabs. Empty color restores the default accent.
func (a *App) SetProjectColor(workspaceRoot, color string) error {
	if err := setProjectColor(workspaceRoot, color); err != nil {
		return err
	}
	a.emitProjectTreeChanged()
	return nil
}

// ReorderProjects persists the user-defined order of project folders and,
// when present, the virtual Global sidebar section.
func (a *App) ReorderProjects(workspaceRoots []string) error {
	f := loadProjectsFile()
	byRoot := make(map[string]desktopProject, len(f.Projects))
	for _, project := range f.Projects {
		byRoot[project.Root] = project
	}
	seen := make(map[string]bool, len(workspaceRoots))
	next := make([]desktopProject, 0, len(workspaceRoots))
	sidebarOrder := make([]string, 0, len(workspaceRoots))
	hasGlobalOrder := false
	for _, root := range workspaceRoots {
		root = strings.TrimSpace(root)
		if root == desktopGlobalOrderToken {
			if seen[root] {
				return fmt.Errorf("duplicate global section")
			}
			seen[root] = true
			hasGlobalOrder = true
			continue
		}
		root = normalizeProjectRoot(root)
		project, ok := byRoot[root]
		if !ok {
			return fmt.Errorf("project %q not found", root)
		}
		if seen[root] {
			return fmt.Errorf("duplicate project %q", root)
		}
		seen[root] = true
		next = append(next, project)
		sidebarOrder = append(sidebarOrder, root)
	}
	if len(next) != len(f.Projects) {
		return fmt.Errorf("project order length mismatch")
	}
	f.Projects = next
	if hasGlobalOrder {
		sidebarOrder = append(sidebarOrder, desktopGlobalOrderToken)
	}
	f.SidebarOrder = sidebarOrder
	if err := saveProjectsFile(f); err != nil {
		return err
	}
	a.emitProjectTreeChanged()
	return nil
}

// RenameTopic updates a topic's display title.
func (a *App) RenameTopic(topicID, title string) error {
	if isAutomationMainTopic(topicID) {
		return fmt.Errorf("Orca 主对话不能重命名")
	}
	trimmed := strings.TrimSpace(title)
	loc, err := a.resolveTopicLocation(topicID)
	if err != nil {
		return err
	}
	if _, indexed := loadTopicTitles(loc.root)[topicID]; indexed {
		err = setTopicTitle(loc.root, topicID, trimmed)
	} else {
		err = ensureTopicIndexed(loc.scope, loc.root, topicID, trimmed, topicTitleSourceManual)
	}
	if err != nil {
		return err
	}
	a.updateTopicTitles(loc, topicID, trimmed)
	a.emitProjectTreeChanged()
	return nil
}

func (a *App) findTopicLocation(topicID string) (string, string, bool) {
	loc, err := a.resolveTopicLocation(strings.TrimSpace(topicID))
	return loc.scope, loc.root, err == nil
}

func (owner *topicLocation) include(id string, loc topicLocation) error {
	if loc.scope == "" || (owner.scope != "" && !owner.same(loc)) {
		return fmt.Errorf("话题 %q 的工作区归属不明确，无法仅凭话题 ID 操作", id)
	}
	*owner = loc
	return nil
}

func indexedTopicLocation(id string) (topicLocation, error) {
	var owner topicLocation
	f := loadProjectsFile()
	indexed := func(scope, root string, ids []string) error {
		_, titled := loadTopicTitles(root)[id]
		if titled || stringSliceHas(ids, id) {
			return owner.include(id, locationForTopic(scope, root))
		}
		return nil
	}
	if err := indexed("global", "", f.GlobalTopics); err != nil {
		return topicLocation{}, err
	}
	if err := indexed(scopeAutomation, automationWorkspaceRoot(), f.AutomationTopics); err != nil {
		return topicLocation{}, err
	}
	for _, p := range f.Projects {
		if err := indexed("project", p.Root, p.Topics); err != nil {
			return topicLocation{}, err
		}
	}
	return owner, nil
}

// ID-only commands must reconcile the index, open tabs and legacy sidecars
// before taking a snapshot or detaching even one tab.
func (a *App) resolveTopicLocation(id string) (topicLocation, error) {
	owner, err := indexedTopicLocation(id)
	if err != nil {
		return topicLocation{}, err
	}
	a.mu.RLock()
	for _, tab := range a.tabs {
		if tab != nil && tab.TopicID == id {
			if err := owner.include(id, locationForTopic(tab.Scope, tab.WorkspaceRoot)); err != nil {
				a.mu.RUnlock()
				return topicLocation{}, err
			}
		}
	}
	a.mu.RUnlock()
	for _, dir := range a.knownSessionDirs() {
		err := visitTopicSessions(dir, id, func(_ string, _ agent.BranchMeta, loc topicLocation) error {
			return owner.include(id, loc)
		})
		if err != nil {
			return topicLocation{}, err
		}
	}
	if owner.scope == "" {
		return topicLocation{}, fmt.Errorf("topic %q not found", id)
	}
	return owner, nil
}

func (a *App) updateTopicTitles(loc topicLocation, topicID, title string) {
	if strings.TrimSpace(topicID) == "" || strings.TrimSpace(title) == "" {
		return
	}
	a.mu.Lock()
	for _, tab := range a.tabs {
		if tab != nil && tab.TopicID == topicID && loc.same(locationForTopic(tab.Scope, tab.WorkspaceRoot)) {
			tab.TopicTitle = title
		}
	}
	a.mu.Unlock()
	for _, dir := range loc.sessionDirs(topicID) {
		_ = visitTopicSessions(dir, topicID, func(path string, meta agent.BranchMeta, owner topicLocation) error {
			if loc.same(owner) {
				meta.TopicTitle = title
				_ = agent.SaveBranchMetaPreserveUpdated(path, meta)
			}
			return nil
		})
	}
}

func (a *App) setTabActivityStatus(tabID, status string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	tab := a.tabs[tabID]
	if tab == nil {
		return false
	}
	status = normalizeTopicStatus(status)
	if tab.ActivityStatus == status {
		return false
	}
	tab.ActivityStatus = status
	return true
}

func (a *App) emitProjectTreeChanged() {
	a.invalidateSessionInfoCache()
	if a.ctx != nil {
		runtime.EventsEmit(a.ctx, "project-tree:changed")
	}
}

// DeleteTopic removes the topic from the workspace but keeps its session files.
func (a *App) DeleteTopic(topicID string) error {
	if isAutomationMainTopic(topicID) {
		return fmt.Errorf("Orca 主对话不能删除")
	}
	return a.removeTopic(topicID, false)
}

func (loc topicLocation) removeIndex(topicID string) error {
	topicIndexMu.Lock()
	defer topicIndexMu.Unlock()
	f := loadProjectsFile()
	titles := loadTopicTitles(loc.root)
	if _, ok := titles[topicID]; !ok {
		return fmt.Errorf("topic %q not found", topicID)
	}
	delete(titles, topicID)
	if err := saveTopicTitles(loc.root, titles); err != nil {
		return err
	}
	sources := loadTopicTitleSources(loc.root)
	delete(sources, topicID)
	_ = saveTopicTitleSources(loc.root, sources)
	deleteTopicCreatedAt(loc.root, topicID)
	switch loc.scope {
	case "global":
		f.GlobalTopics = removeString(f.GlobalTopics, topicID)
	case scopeAutomation:
		f.AutomationTopics = removeString(f.AutomationTopics, topicID)
	case "project":
		for i, p := range f.Projects {
			if sameHistoryPath(p.Root, loc.root) {
				f.Projects[i].Topics = removeString(p.Topics, topicID)
			}
		}
	}
	return saveProjectsFile(f)
}

// TrashTopic removes a topic from the project tree and moves its saved session
// records into the session trash. Open non-running tabs for the topic are first
// snapshotted and closed so their autosave files can be moved instead of being
// recreated immediately after deletion.
func (a *App) TrashTopic(topicID string) error {
	if isAutomationMainTopic(topicID) {
		return fmt.Errorf("Orca 主对话不能移入回收站")
	}
	return a.removeTopic(topicID, true)
}

func (a *App) removeTopic(topicID string, trash bool) error {
	if strings.TrimSpace(topicID) == "" {
		return fmt.Errorf("topicID is required")
	}
	loc, err := a.resolveTopicLocation(topicID)
	if err != nil {
		return err
	}
	if _, ok := loadTopicTitles(loc.root)[topicID]; !ok {
		return fmt.Errorf("topic %q not found", topicID)
	}
	type topicTab struct {
		id            string
		tab           *WorkspaceTab
		ctrl          *control.Controller
		scope         string
		workspaceRoot string
	}
	var openTabs []topicTab
	a.mu.RLock()
	for _, tab := range a.tabs {
		if tab == nil || tab.TopicID != topicID {
			continue
		}
		if !loc.same(locationForTopic(tab.Scope, tab.WorkspaceRoot)) {
			a.mu.RUnlock()
			return fmt.Errorf("conversation changed during removal; try again")
		}
		if tab.Ctrl != nil && tab.Ctrl.Running() {
			a.mu.RUnlock()
			if trash {
				return fmt.Errorf("can't move a running conversation to trash; stop it first")
			}
			return fmt.Errorf("can't delete a running conversation; stop it first")
		}
		openTabs = append(openTabs, topicTab{
			id:            tab.ID,
			tab:           tab,
			ctrl:          tab.Ctrl,
			scope:         tab.Scope,
			workspaceRoot: tab.WorkspaceRoot,
		})
	}
	a.mu.RUnlock()

	for _, item := range openTabs {
		if item.ctrl != nil {
			if err := item.ctrl.Snapshot(); err != nil {
				return err
			}
		}
	}

	var fallbackScope, fallbackRoot string
	var next *WorkspaceTab
	needsFallback := false
	if len(openTabs) > 0 {
		fallbackScope = openTabs[0].scope
		fallbackRoot = openTabs[0].workspaceRoot
		a.mu.Lock()
		// A controller can finish loading or start a turn during Snapshot.
		// Do not partially detach the group or close a replacement tab.
		matching := 0
		for _, tab := range a.tabs {
			if tab != nil && tab.TopicID == topicID {
				matching++
			}
		}
		for _, item := range openTabs {
			if matching != len(openTabs) || a.tabs[item.id] != item.tab || item.tab.TopicID != topicID ||
				item.tab.Scope != item.scope || item.tab.WorkspaceRoot != item.workspaceRoot || item.tab.Ctrl != item.ctrl ||
				(item.ctrl != nil && item.ctrl.Running()) {
				a.mu.Unlock()
				return fmt.Errorf("conversation changed during removal; try again")
			}
		}
		removedActive := false
		for _, item := range openTabs {
			if a.activeTabID == item.id {
				removedActive = true
			}
			delete(a.tabs, item.id)
			a.removeTabOrderLocked(item.id)
		}
		if removedActive {
			a.setActiveTabLocked("")
			if len(a.tabOrder) > 0 {
				a.setActiveTabLocked(a.tabOrder[0])
				next = a.activeTabLocked()
			}
		}
		needsFallback = len(a.tabs) == 0
		a.saveTabsLocked()
		a.mu.Unlock()
		for _, item := range openTabs {
			a.releaseDetachedTab(item.tab, true)
		}
	}

	if err := a.finishTopicRemoval(loc, topicID, trash); err != nil {
		return err
	}
	a.emitProjectTreeChanged()
	if next != nil {
		// The removal is already committed. Surface a recovery failure on
		// the newly selected tab, not as a failed removal.
		_ = a.activateQABlankTab(next)
	}
	if needsFallback {
		if fallbackScope == "global" {
			fallbackRoot = ""
		}
		_, err := a.EnsureBlankTab(fallbackScope, fallbackRoot)
		if err != nil {
			return err
		}
	}
	if trash || needsFallback {
		a.emitProjectTreeChanged()
	}
	return nil
}

// A restore must not republish the topic between the move and index removal.
// All native close callbacks have finished before entering this section.
func (a *App) finishTopicRemoval(loc topicLocation, topicID string, trash bool) error {
	sessionTrashMu.Lock()
	defer sessionTrashMu.Unlock()
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, tab := range a.tabs {
		if tab != nil && tab.TopicID == topicID {
			return fmt.Errorf("conversation reopened during removal; try again")
		}
	}
	if trash {
		if err := a.trashTopicSessions(loc, topicID); err != nil {
			return err
		}
	}
	return loc.removeIndex(topicID)
}

func (a *App) trashTopicSessions(loc topicLocation, topicID string) error {
	digest, hasPages, err := a.browser.trashMetadata(loc, topicID)
	if err != nil {
		return err
	}
	moved := false
	for _, dir := range loc.sessionDirs(topicID) {
		err := visitTopicSessions(dir, topicID, func(path string, _ agent.BranchMeta, owner topicLocation) error {
			if !loc.same(owner) {
				return nil
			}
			path, key, err := validateSessionPath(dir, path)
			if err != nil {
				return err
			}
			moved = true
			return moveSessionToTrash(dir, path, key, digest)
		})
		if err != nil {
			return err
		}
	}
	if !moved && hasPages {
		return loc.trashBrowserOnly(topicID, digest)
	}
	return nil
}

// ListProjectTree builds the sidebar tree: pinned topics first, then project
// folders, and finally the independent workspace section.
func (a *App) ListProjectTree() []ProjectNode {
	migrateLegacySessionsIntoGlobalTopics(config.SessionDir())
	// The Orca entry is a product-level singleton. Ensure it here as well as at
	// startup so a fresh profile, a repaired projects file, or a direct tree
	// refresh can never render a sidebar without the control conversation.
	_, _ = a.ensureAutomationMainTopic()
	f := loadProjectsFile()
	out := []ProjectNode{}
	type topicSummary struct {
		turns          int
		lastActivityAt int64
		pinned         bool
	}
	topicSummaries := map[string]topicSummary{}
	for _, dir := range a.knownSessionDirs() {
		infos, err := a.cachedSessionInfos(dir)
		if err != nil {
			continue
		}
		for _, info := range infos {
			if strings.TrimSpace(info.TopicID) == "" {
				continue
			}
			key := topicSummaryKey(info.Scope, info.WorkspaceRoot, info.TopicID)
			summary := topicSummaries[key]
			summary.turns += info.Turns
			lastActivityAt := info.LastActivityAt.UnixMilli()
			if lastActivityAt > summary.lastActivityAt {
				summary.lastActivityAt = lastActivityAt
			}
			summary.pinned = summary.pinned || info.Pinned
			topicSummaries[key] = summary
		}
	}
	openTopics := map[string]struct {
		open    bool
		running bool
		draft   bool
		status  string
	}{}
	a.mu.RLock()
	for _, tab := range a.tabs {
		if tab == nil || strings.TrimSpace(tab.TopicID) == "" {
			continue
		}
		key := topicSummaryKey(tab.Scope, tab.WorkspaceRoot, tab.TopicID)
		status := openTopics[key]
		status.open = true
		status.draft = tab.draft
		if tab.Ctrl != nil && tab.Ctrl.Running() {
			status.running = true
		}
		status.status = mergeTopicStatus(status.status, activityStatusForTab(tab))
		openTopics[key] = status
	}
	a.mu.RUnlock()

	var pinnedChildren []ProjectNode
	addPinnedTopic := func(node ProjectNode) {
		if !node.Pinned {
			return
		}
		pinned := node
		pinned.Key = "pinned_" + node.Key
		pinned.Children = nil
		pinnedChildren = append(pinnedChildren, pinned)
	}

	// Orca is a product-level control conversation, not a workspace folder. Keep
	// its stable primary topic above every ordinary project and conversation.
	automationRoot := automationWorkspaceRoot()
	automationTitles := loadTopicTitles(automationRoot)
	automationCreated := loadTopicCreatedAts(automationRoot)
	mainAutomationID := strings.TrimSpace(f.AutomationMainTopicID)
	if mainAutomationID != "" {
		title := strings.TrimSpace(automationTitles[mainAutomationID])
		if title == "" {
			title = "Orca"
		}
		summary := topicSummaries[topicSummaryKey(scopeAutomation, automationRoot, mainAutomationID)]
		status := openTopics[topicSummaryKey(scopeAutomation, automationRoot, mainAutomationID)]
		out = append(out, ProjectNode{
			Key: "orca", Kind: "orca_topic", Label: title, Root: automationRoot,
			TopicID: mainAutomationID, ProjectColor: "#4d8dff", Turns: summary.turns,
			CreatedAt: automationCreated[mainAutomationID], LastActivityAt: summary.lastActivityAt,
			Open: status.open, Running: status.running, Status: status.status, Primary: true,
		})
	}

	globalTitleMap := loadTopicTitles("")
	globalSources := loadTopicTitleSources("")
	globalCreatedMap := loadTopicCreatedAts("")
	if len(globalTitleMap) > 0 || len(f.Projects) == 0 {
		globalTitle := strings.TrimSpace(f.GlobalTitle)
		if globalTitle == "" {
			globalTitle = "独立工作区"
		}
		globalColor := normalizeProjectColor(f.GlobalColor)
		globalTopicIDs := orderedTopicIDs(f.GlobalTopics, globalTitleMap)
		children := make([]ProjectNode, 0, len(globalTopicIDs))
		for _, id := range globalTopicIDs {
			title := globalTitleMap[id]
			summary := topicSummaries[topicSummaryKey("global", "", id)]
			status := openTopics[topicSummaryKey("global", "", id)]
			placeholder := !status.open && title == defaultTopicTitle && globalSources[id] == topicTitleSourceDraft
			if (status.draft || placeholder) && !summary.pinned && summary.turns == 0 && summary.lastActivityAt == 0 {
				continue
			}
			projectPath := (*string)(nil)
			node := ProjectNode{
				Key:            "global_topic_" + id,
				Kind:           "global_topic",
				Label:          title,
				TopicID:        id,
				ProjectColor:   globalColor,
				Turns:          summary.turns,
				CreatedAt:      globalCreatedMap[id],
				LastActivityAt: summary.lastActivityAt,
				Open:           status.open,
				Running:        status.running,
				Status:         status.status,
				Pinned:         summary.pinned,
				ProjectPath:    projectPath,
			}
			children = append(children, node)
			addPinnedTopic(node)
		}
		sort.SliceStable(children, func(i, j int) bool {
			ai := children[i].LastActivityAt
			if ai == 0 {
				ai = children[i].CreatedAt
			}
			aj := children[j].LastActivityAt
			if aj == 0 {
				aj = children[j].CreatedAt
			}
			if ai == aj {
				return children[i].Label < children[j].Label
			}
			return ai > aj
		})
		out = append(out, ProjectNode{
			Key:          "global_folder",
			Kind:         "global_folder",
			Label:        globalTitle,
			Root:         globalWorkspaceRoot(),
			ProjectColor: globalColor,
			Children:     children,
		})
	}

	// Project sections.
	projects := append([]desktopProject(nil), f.Projects...)
	if len(f.SidebarOrder) == 0 {
		sort.SliceStable(projects, func(i, j int) bool {
			latestForProject := func(project desktopProject) int64 {
				latest := int64(0)
				for _, topicID := range project.Topics {
					if summary := topicSummaries[topicSummaryKey("project", project.Root, topicID)]; summary.lastActivityAt > latest {
						latest = summary.lastActivityAt
					}
				}
				return latest
			}
			ai := latestForProject(projects[i])
			aj := latestForProject(projects[j])
			if ai == aj {
				return projectDisplayName(projects[i]) < projectDisplayName(projects[j])
			}
			return ai > aj
		})
	}
	for _, p := range projects {
		title := p.Title
		if title == "" {
			title = workspaceName(p.Root)
		}
		node := ProjectNode{
			Key:  "project_" + p.Root,
			Kind: "project",
			Root: p.Root,
		}

		// Gather topics: explicit topic list + all known topic titles.
		titleMap := loadTopicTitles(p.Root)
		sources := loadTopicTitleSources(p.Root)
		createdMap := loadTopicCreatedAts(p.Root)
		topicIDs := orderedTopicIDs(p.Topics, titleMap)

		children := make([]ProjectNode, 0, len(topicIDs))
		for _, tid := range topicIDs {
			topicTitle := strings.TrimSpace(titleMap[tid])
			if topicTitle == "" {
				topicTitle = topicTitleForTab("project", p.Root, tid)
			}
			summary := topicSummaries[topicSummaryKey("project", p.Root, tid)]
			status := openTopics[topicSummaryKey("project", p.Root, tid)]
			placeholder := !status.open && topicTitle == defaultTopicTitle && sources[tid] == topicTitleSourceDraft
			if (status.draft || placeholder) && !summary.pinned && summary.turns == 0 && summary.lastActivityAt == 0 {
				continue
			}
			projectPath := p.Root
			node := ProjectNode{
				Key:            "topic_" + tid,
				Kind:           "topic",
				Label:          topicTitle,
				Root:           p.Root,
				TopicID:        tid,
				ProjectColor:   p.Color,
				Turns:          summary.turns,
				CreatedAt:      createdMap[tid],
				LastActivityAt: summary.lastActivityAt,
				Open:           status.open,
				Running:        status.running,
				Status:         status.status,
				Pinned:         summary.pinned,
				ProjectPath:    &projectPath,
			}
			children = append(children, node)
			addPinnedTopic(node)
		}
		sort.SliceStable(children, func(i, j int) bool {
			ai := children[i].LastActivityAt
			if ai == 0 {
				ai = children[i].CreatedAt
			}
			aj := children[j].LastActivityAt
			if aj == 0 {
				aj = children[j].CreatedAt
			}
			if ai == aj {
				return children[i].Label < children[j].Label
			}
			return ai > aj
		})
		node.Label = title
		node.ProjectColor = p.Color
		node.Children = children
		out = append(out, node)
	}

	sort.SliceStable(pinnedChildren, func(i, j int) bool {
		if pinnedChildren[i].LastActivityAt == pinnedChildren[j].LastActivityAt {
			return pinnedChildren[i].Label < pinnedChildren[j].Label
		}
		return pinnedChildren[i].LastActivityAt > pinnedChildren[j].LastActivityAt
	})
	if len(pinnedChildren) > 0 {
		out = append([]ProjectNode{{
			Key:      "pinned_folder",
			Kind:     "pinned_folder",
			Label:    "置顶",
			Children: pinnedChildren,
		}}, out...)
	}

	ordered := applyProjectTreeOrder(out, f.SidebarOrder)
	globalIdx := -1
	for i, node := range ordered {
		if node.Kind == "global_folder" {
			globalIdx = i
			break
		}
	}
	if globalIdx >= 0 && globalIdx != len(ordered)-1 {
		global := ordered[globalIdx]
		next := append([]ProjectNode{}, ordered[:globalIdx]...)
		next = append(next, ordered[globalIdx+1:]...)
		next = append(next, global)
		ordered = next
	}
	return ordered
}

// SetTopicPinned toggles the sidebar pin for a conversation topic without
// changing the project/global workspace it belongs to.
func (a *App) SetTopicPinned(topicID string, pinned bool) error {
	topicID = strings.TrimSpace(topicID)
	if topicID == "" {
		return fmt.Errorf("topicID is required")
	}
	loc, err := a.resolveTopicLocation(topicID)
	if err != nil {
		return err
	}
	updated := false

	a.mu.RLock()
	for _, tab := range a.tabs {
		if tab == nil || tab.TopicID != topicID || !loc.same(locationForTopic(tab.Scope, tab.WorkspaceRoot)) {
			continue
		}
		if path := loc.pinnedSession(tab.currentSessionPath(), topicID); path != "" {
			meta, err := agent.EnsureBranchMeta(path)
			if err == nil {
				meta.Pinned = pinned
				_ = agent.SaveBranchMetaPreserveUpdated(path, meta)
				updated = true
			}
		}
	}
	a.mu.RUnlock()

	for _, dir := range loc.sessionDirs(topicID) {
		err := visitTopicSessions(dir, topicID, func(path string, meta agent.BranchMeta, owner topicLocation) error {
			if !loc.same(owner) {
				return nil
			}
			meta.Pinned = pinned
			updated = true
			return agent.SaveBranchMetaPreserveUpdated(path, meta)
		})
		if err != nil {
			return err
		}
	}
	if !updated {
		return fmt.Errorf("topic %q not found", topicID)
	}
	a.emitProjectTreeChanged()
	return nil
}

func topicSummaryKey(scope, workspaceRoot, topicID string) string {
	if scope == "global" {
		return "global::" + topicID
	}
	if scope == scopeAutomation {
		return "automation::" + topicID
	}
	return "project:" + workspaceRoot + ":" + topicID
}

// ContextPanelInfo is the right-side panel's data for one tab.
type ContextPanelInfo struct {
	Composition                     *agent.ContextComposition `json:"composition,omitempty"`
	SessionStats                    agent.SessionStats        `json:"sessionStats"`
	ContextUsedAvailable            bool                      `json:"contextUsedAvailable"`
	ContextUsedSource               string                    `json:"contextUsedSource"`
	UsedTokens                      int                       `json:"usedTokens"`
	WindowTokens                    int                       `json:"windowTokens"`
	WindowConfirmed                 bool                      `json:"windowConfirmed"`
	WindowSource                    string                    `json:"windowSource,omitempty"`
	ModelRef                        string                    `json:"modelRef,omitempty"`
	PromptTokens                    int                       `json:"promptTokens"`
	CompletionTokens                int                       `json:"completionTokens"`
	TotalTokens                     int                       `json:"totalTokens"`
	ReasoningTokens                 int                       `json:"reasoningTokens"`
	ReasoningTokensAvailable        bool                      `json:"reasoningTokensAvailable,omitempty"`
	LastRequestAvailable            bool                      `json:"lastRequestAvailable,omitempty"`
	LastRequestTotalTokens          int                       `json:"lastRequestTotalTokens,omitempty"`
	CacheHitTokens                  int                       `json:"cacheHitTokens"`
	CacheMissTokens                 int                       `json:"cacheMissTokens"`
	SessionPromptTokens             int                       `json:"sessionPromptTokens,omitempty"`
	SessionCompletionTokens         int                       `json:"sessionCompletionTokens,omitempty"`
	SessionReasoningTokens          int                       `json:"sessionReasoningTokens,omitempty"`
	SessionReasoningTokensAvailable bool                      `json:"sessionReasoningTokensAvailable,omitempty"`
	SessionReasoningTokensPartial   bool                      `json:"sessionReasoningTokensPartial,omitempty"`
	SessionCacheHitTokens           int                       `json:"sessionCacheHitTokens,omitempty"`
	SessionCacheMissTokens          int                       `json:"sessionCacheMissTokens,omitempty"`
	RequestCount                    int                       `json:"requestCount"`
	ElapsedMs                       int64                     `json:"elapsedMs"`
	SessionCost                     float64                   `json:"sessionCost"`
	CostAvailable                   bool                      `json:"costAvailable"`
	SessionCurrency                 string                    `json:"sessionCurrency,omitempty"`
	SessionCostUsd                  float64                   `json:"sessionCostUsd,omitempty"`
	Mock                            bool                      `json:"mock,omitempty"`
	ReadFiles                       []readFileRecord          `json:"readFiles"`
	ChangedFiles                    []ChangedFileInfo         `json:"changedFiles"`
}

type ChangedFileInfo struct {
	Path         string   `json:"path"`
	OldPath      string   `json:"oldPath,omitempty"`
	Sources      []string `json:"sources"`
	GitStatus    string   `json:"gitStatus,omitempty"`
	Turns        []int    `json:"turns"`
	LatestPrompt string   `json:"latestPrompt,omitempty"`
	LatestTime   int64    `json:"latestTime,omitempty"`
}

// ContextPanel returns the context usage, read files, and changed files for a
// specific tab.
func (a *App) ContextPanel(tabID string) ContextPanelInfo {
	a.mu.RLock()
	tab, ok := a.tabs[tabID]
	var ctrl *control.Controller
	if ok && tab != nil {
		ctrl = tab.Ctrl
	}
	a.mu.RUnlock()
	if !ok {
		return ContextPanelInfo{ReadFiles: []readFileRecord{}, ChangedFiles: []ChangedFileInfo{}}
	}

	info := ContextPanelInfo{ReadFiles: []readFileRecord{}, ChangedFiles: []ChangedFileInfo{}}
	if ctrl != nil {
		metadata := ctrl.ContextMetadata()
		info.WindowConfirmed = metadata.Confirmed
		info.WindowSource = metadata.Source
		info.ModelRef = metadata.ModelRef
		if messagesHaveConversationContent(ctrl.History()) {
			used, window := ctrl.ContextSnapshot()
			info.UsedTokens = used
			info.WindowTokens = window
		} else {
			_, window := ctrl.ContextSnapshot()
			info.UsedTokens = 0
			info.WindowTokens = window
		}
		// Keep the latest request receipt distinct from context occupancy and session totals.
		if u := ctrl.LastUsage(); u != nil {
			info.LastRequestAvailable = true
			info.PromptTokens = u.PromptTokens
			info.CompletionTokens = u.CompletionTokens
			info.ReasoningTokens = u.ReasoningTokens
			info.ReasoningTokensAvailable = u.ReasoningTokensAvailable || u.ReasoningTokens > 0
			info.LastRequestTotalTokens = usageTotalTokens(u)
			info.CacheHitTokens = u.CacheHitTokens
			info.CacheMissTokens = u.CacheMissTokens
		}
	}
	telemetry := compatibleSessionTelemetry(ctrl, tab.telemetrySnapshot())
	if last, ok := lastUsageTelemetryEvent(telemetry.UsageEvents); ok && !info.LastRequestAvailable {
		info.LastRequestAvailable = true
		info.PromptTokens = last.PromptTokens
		info.CompletionTokens = last.CompletionTokens
		info.ReasoningTokens = last.ReasoningTokens
		info.ReasoningTokensAvailable = last.ReasoningTokensAvailable || last.ReasoningTokens > 0
		info.LastRequestTotalTokens = last.TotalTokens
		info.CacheHitTokens = last.CacheHitTokens
		info.CacheMissTokens = last.CacheMissTokens
	}
	if records := telemetry.ReadFiles; records != nil {
		info.ReadFiles = records
	}
	stats, usage := sessionStatistics(ctrl, telemetry)
	info.SessionStats = stats
	info.Composition = ctrl.ContextComposition("")
	info.UsedTokens, info.ContextUsedAvailable, info.ContextUsedSource = contextUsageView(ctrl, telemetry, info.UsedTokens)
	info.TotalTokens = usage.TotalTokens
	info.SessionPromptTokens = usage.PromptTokens
	info.SessionCompletionTokens = usage.CompletionTokens
	info.SessionReasoningTokens = usage.ReasoningTokens
	info.SessionReasoningTokensAvailable = usage.ReasoningTokensAvailable
	info.SessionReasoningTokensPartial = usage.ReasoningTokensPartial
	info.SessionCacheHitTokens = usage.CacheHitTokens
	info.SessionCacheMissTokens = usage.CacheMissTokens
	info.RequestCount = usage.RequestCount
	info.ElapsedMs = usage.ElapsedMs
	info.SessionCost = usage.SessionCost
	info.CostAvailable = usage.CostAvailable
	info.SessionCurrency = usage.SessionCurrency
	info.SessionCostUsd = usage.SessionCostUsd
	if ctrl != nil {
		pricingAvailable, _ := ctrl.PricingInfo()
		info.CostAvailable = info.CostAvailable && pricingAvailable
	}

	// Gather workspace changes for this tab's root.
	if ctrl != nil && tab.WorkspaceRoot != "" {
		for _, meta := range ctrl.Checkpoints() {
			for _, path := range meta.Paths {
				info.ChangedFiles = append(info.ChangedFiles, ChangedFileInfo{
					Path:         path,
					Sources:      []string{"session"},
					Turns:        []int{meta.Turn},
					LatestPrompt: meta.Prompt,
					LatestTime:   meta.Time.UnixMilli(),
				})
			}
		}
	}

	return info
}

// --- utility ----------------------------------------------------------------

func (a *App) newUniqueTabIDLocked() string {
	for {
		id := newTabID()
		if _, exists := a.tabs[id]; !exists {
			return id
		}
	}
}

func (a *App) restoredTabIDLocked(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return a.newUniqueTabIDLocked()
	}
	if _, exists := a.tabs[id]; exists {
		return a.newUniqueTabIDLocked()
	}
	return id
}

func normalizeTabMode(mode string) string {
	switch mode {
	case "plan", "yolo", "plan-yolo", "yolo-plan":
		if mode == "yolo-plan" {
			return "plan-yolo"
		}
		return mode
	default:
		return "normal"
	}
}

func tabModeFromAxes(plan, autoApproveTools bool) string {
	switch {
	case plan && autoApproveTools:
		return "plan-yolo"
	case plan:
		return "plan"
	case autoApproveTools:
		return "yolo"
	default:
		return "normal"
	}
}

func tabModeHasPlan(mode string) bool {
	switch normalizeTabMode(mode) {
	case "plan", "plan-yolo":
		return true
	default:
		return false
	}
}

func tabModeHasAutoApproveTools(mode string) bool {
	switch normalizeTabMode(mode) {
	case "yolo", "plan-yolo":
		return true
	default:
		return false
	}
}

func currentTabMode(tab *WorkspaceTab) string {
	if tab == nil {
		return "normal"
	}
	if tab.Ctrl != nil {
		return tabModeFromAxes(tab.Ctrl.PlanMode(), tab.Ctrl.AutoApproveTools())
	}
	return normalizeTabMode(tab.mode)
}

func currentTabGoal(tab *WorkspaceTab) string {
	if tab == nil {
		return ""
	}
	if tab.Ctrl != nil {
		return tab.Ctrl.Goal()
	}
	return strings.TrimSpace(tab.goal)
}

func currentTabGoalStatus(tab *WorkspaceTab) string {
	if tab == nil {
		return control.GoalStatusStopped
	}
	if tab.Ctrl != nil {
		return tab.Ctrl.GoalStatus()
	}
	if strings.TrimSpace(tab.goal) != "" {
		return control.GoalStatusRunning
	}
	return control.GoalStatusStopped
}

func currentTabCollaborationMode(tab *WorkspaceTab) string {
	if tab == nil {
		return "normal"
	}
	if tab.Ctrl != nil && tab.Ctrl.PlanMode() {
		return "plan"
	}
	if strings.TrimSpace(currentTabGoal(tab)) != "" && currentTabGoalStatus(tab) == control.GoalStatusRunning {
		return "goal"
	}
	return "normal"
}

func currentTabToolApprovalMode(tab *WorkspaceTab) string {
	if tab == nil {
		return control.ToolApprovalAsk
	}
	if tab.Ctrl != nil {
		return tab.Ctrl.ToolApprovalMode()
	}
	return normalizeToolApprovalMode(tab.toolApprovalMode)
}

func normalizeToolApprovalMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case control.ToolApprovalAuto:
		return control.ToolApprovalAuto
	case control.ToolApprovalYolo, "full", "full-access", "bypass":
		return control.ToolApprovalYolo
	default:
		return control.ToolApprovalAsk
	}
}

func persistedToolApprovalMode(mode string) string {
	switch normalizeToolApprovalMode(mode) {
	case control.ToolApprovalAuto, control.ToolApprovalYolo:
		return normalizeToolApprovalMode(mode)
	default:
		return ""
	}
}

// persistedTabMode is the composer mode saved with a tab so it survives reload
// and app relaunch. plan, yolo, and plan-yolo are remembered (a restored yolo
// tab keeps its status-bar indicator); "normal" is the default and isn't
// persisted. (#3517)
func persistedTabMode(mode string) string {
	switch normalizeTabMode(mode) {
	case "plan", "yolo", "plan-yolo":
		return normalizeTabMode(mode)
	}
	return ""
}

func newTabID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		now := time.Now().UTC()
		return "tab_" + now.Format("20060102150405") + "_" + fmt.Sprintf("%09d", now.Nanosecond())
	}
	return "tab_" + hex.EncodeToString(b[:])
}

func newTopicID() string {
	var b [8]byte
	rand.Read(b[:])
	return "topic_" + time.Now().UTC().Format("20060102-150405") + "_" + hex.EncodeToString(b[:])
}

func globalWorkspaceRoot() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, "."+product.ConfigDirName, "global-workspace")
	}
	return filepath.Join(dir, product.ConfigDirName, "global-workspace")
}

func independentWorkspaceRoot(topicID string) string {
	topicID = strings.TrimSpace(topicID)
	if topicID == "" {
		topicID = "untitled"
	}
	safe := sanitizeSessionComponent(topicID)
	if safe == "" {
		safe = "untitled"
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, "."+product.ConfigDirName, "independent-workspaces", safe, "workspace")
	}
	return filepath.Join(dir, product.ConfigDirName, "independent-workspaces", safe, "workspace")
}

func automationWorkspaceRoot() string {
	root := strings.TrimSpace(config.BotWorkspaceDir())
	if root == "" {
		return ""
	}
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	_ = os.MkdirAll(root, 0o755)
	return root
}

func sanitizeSessionComponent(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return strings.Trim(b.String(), "._-")
}

func ensureIndependentWorkspaceRoot(topicID string) (string, error) {
	root := independentWorkspaceRoot(topicID)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	return root, nil
}

func ensureGlobalWorkspaceRoot() (string, error) {
	root := globalWorkspaceRoot()
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	return root, nil
}

func globalTabWorkspaceRoot() string {
	root, err := ensureGlobalWorkspaceRoot()
	if err != nil {
		return globalWorkspaceRoot()
	}
	return root
}

func loadPinnedTabSession(dir, sessionPath string) (*agent.Session, string, bool) {
	sessionPath = strings.TrimSpace(sessionPath)
	if sessionPath == "" || dir == "" {
		return nil, "", false
	}
	path, ok := validatePinnedSessionPath(dir, sessionPath)
	if !ok {
		path, ok = validatePinnedSessionPath(config.SessionDir(), sessionPath)
	}
	if !ok {
		return nil, "", false
	}
	loaded, err := agent.LoadSession(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, path, true
		}
		return nil, "", false
	}
	return loaded, path, true
}

func validatePinnedSessionPath(dir, sessionPath string) (string, bool) {
	if config.ValidateProfileDataPath(dir) != nil {
		return "", false
	}
	dir = strings.TrimSpace(dir)
	sessionPath = strings.TrimSpace(sessionPath)
	if dir == "" || sessionPath == "" {
		return "", false
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", false
	}
	path := sessionPath
	if !filepath.IsAbs(path) {
		path = filepath.Join(absDir, path)
	}
	absPath, err := filepath.Abs(path)
	if err != nil || filepath.Ext(absPath) != ".jsonl" {
		return "", false
	}
	if config.ValidateProfileDataPath(absPath) != nil {
		return "", false
	}
	rel, err := filepath.Rel(absDir, absPath)
	if err != nil || rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." || filepath.IsAbs(rel) {
		return "", false
	}
	if info, err := os.Lstat(absPath); err == nil && info.IsDir() {
		return "", false
	} else if err != nil && !os.IsNotExist(err) {
		return "", false
	}
	return absPath, true
}

func tabPinnedSessionDir(sessionPath string) string {
	if config.ValidateProfileDataPath(sessionPath) != nil {
		return ""
	}
	sessionPath = strings.TrimSpace(sessionPath)
	if sessionPath == "" {
		return ""
	}
	if !filepath.IsAbs(sessionPath) {
		return ""
	}
	if filepath.Ext(sessionPath) != ".jsonl" {
		return ""
	}
	return filepath.Dir(sessionPath)
}

func saveTabSessionMeta(tab *WorkspaceTab, path string) error {
	if tab == nil || strings.TrimSpace(path) == "" {
		return nil
	}
	m, err := agent.EnsureBranchMeta(path)
	if err != nil {
		return err
	}
	m.Scope = tab.Scope
	m.WorkspaceRoot = tab.WorkspaceRoot
	m.TopicID = tab.TopicID
	m.TopicTitle = tab.TopicTitle
	return agent.SaveBranchMetaPreserveUpdated(path, m)
}

func ensureGlobalTopicSessionInIndependentRoot(topicID, sessionPath string) (string, string, error) {
	topicID = strings.TrimSpace(topicID)
	sessionPath = strings.TrimSpace(sessionPath)
	if topicID == "" || sessionPath == "" {
		return sessionPath, "", nil
	}
	root, err := ensureIndependentWorkspaceRoot(topicID)
	if err != nil {
		return "", "", err
	}
	targetDir := desktopSessionDir(root)
	if filepath.Clean(filepath.Dir(sessionPath)) == filepath.Clean(targetDir) {
		if err := backfillGlobalBranchWorkspace(sessionPath, root, topicID); err != nil {
			return "", "", err
		}
		return sessionPath, targetDir, nil
	}
	loaded, err := agent.LoadSession(sessionPath)
	if err != nil {
		return "", "", err
	}
	targetPath := filepath.Join(targetDir, filepath.Base(sessionPath))
	if _, err := os.Stat(targetPath); err == nil {
		targetPath = agent.NewSessionPath(targetDir, strings.TrimSuffix(filepath.Base(sessionPath), filepath.Ext(sessionPath)))
	} else if !os.IsNotExist(err) {
		return "", "", err
	}
	if err := loaded.Save(targetPath); err != nil {
		return "", "", err
	}
	if meta, ok, err := agent.LoadBranchMeta(sessionPath); err != nil {
		return "", "", err
	} else if ok {
		meta.Scope = "global"
		meta.WorkspaceRoot = root
		meta.TopicID = topicID
		if err := agent.SaveBranchMetaPreserveUpdated(targetPath, meta); err != nil {
			return "", "", err
		}
	} else if err := backfillGlobalBranchWorkspace(targetPath, root, topicID); err != nil {
		return "", "", err
	}
	if err := copyMigratedSessionSidecars(sessionPath, targetPath); err != nil {
		return "", "", err
	}
	if filepath.Clean(filepath.Dir(sessionPath)) == filepath.Clean(desktopSessionDir(automationWorkspaceRoot())) {
		if err := markMigratedSessionBackup(sessionPath); err != nil {
			return "", "", err
		}
	} else if err := backfillGlobalBranchWorkspace(sessionPath, root, topicID); err != nil {
		return "", "", err
	}
	return targetPath, targetDir, nil
}

func copyMigratedSessionSidecars(sourcePath, targetPath string) error {
	sourceDir, targetDir := filepath.Dir(sourcePath), filepath.Dir(targetPath)
	sourceKey, targetKey := filepath.Base(sourcePath), filepath.Base(targetPath)

	if sourceDisplay := loadSessionDisplays(sourceDir)[sourceKey]; sourceDisplay != nil {
		targetDisplays := loadSessionDisplays(targetDir)
		copied := make(map[string]string, len(sourceDisplay))
		for key, value := range sourceDisplay {
			copied[key] = value
		}
		targetDisplays[targetKey] = copied
		if err := saveSessionDisplays(targetDir, targetDisplays); err != nil {
			return err
		}
	}

	if title := strings.TrimSpace(loadSessionTitles(sourceDir)[sourceKey]); title != "" {
		targetTitles := loadSessionTitles(targetDir)
		targetTitles[targetKey] = title
		if err := saveSessionTitles(targetDir, targetTitles); err != nil {
			return err
		}
	}

	const telemetrySuffix = ".telemetry.json"
	if data, err := os.ReadFile(sourcePath + telemetrySuffix); err == nil {
		if err := os.WriteFile(targetPath+telemetrySuffix, data, 0o600); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	return nil
}

func markMigratedSessionBackup(sessionPath string) error {
	meta, err := agent.EnsureBranchMeta(sessionPath)
	if err != nil {
		return err
	}
	meta.Scope = "migration_backup"
	meta.TopicID = ""
	meta.TopicTitle = ""
	return agent.SaveBranchMetaPreserveUpdated(sessionPath, meta)
}

func backfillGlobalBranchWorkspace(sessionPath, workspaceRoot, topicID string) error {
	if strings.TrimSpace(sessionPath) == "" {
		return nil
	}
	meta, err := agent.EnsureBranchMeta(sessionPath)
	if err != nil {
		return err
	}
	meta.Scope = "global"
	meta.WorkspaceRoot = workspaceRoot
	if strings.TrimSpace(meta.TopicID) == "" {
		meta.TopicID = topicID
	}
	return agent.SaveBranchMetaPreserveUpdated(sessionPath, meta)
}

func canonicalTabSessionPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if validPath, _, err := validateSessionPath(config.SessionDir(), path); err == nil {
		return validPath
	}
	return path
}

func (a *App) rememberTabSessionPath(tab *WorkspaceTab, path string) {
	path = canonicalTabSessionPath(path)
	if tab == nil || path == "" {
		return
	}
	a.mu.Lock()
	if current := a.tabs[tab.ID]; current == tab {
		tab.SessionPath = path
		a.saveTabsLocked()
	} else {
		tab.SessionPath = path
	}
	a.mu.Unlock()
}

func (a *App) persistTabSessionPath(tab *WorkspaceTab, path string) {
	path = canonicalTabSessionPath(path)
	if tab == nil || path == "" {
		return
	}
	_ = saveTabSessionMeta(tab, path)
	a.rememberTabSessionPath(tab, path)
}

func (a *App) knownSessionDirs() []string {
	seen := map[string]bool{}
	out := []string{}
	add := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		if abs, err := filepath.Abs(dir); err == nil {
			dir = abs
		}
		if seen[dir] {
			return
		}
		seen[dir] = true
		out = append(out, dir)
	}
	add(config.SessionDir()) // legacy/global sessions from earlier desktop builds
	add(desktopSessionDir(globalWorkspaceRoot()))
	add(desktopSessionDir(automationWorkspaceRoot()))
	projectsFile := loadProjectsFile()
	for _, topicID := range projectsFile.GlobalTopics {
		add(desktopSessionDir(independentWorkspaceRoot(topicID)))
	}
	for _, project := range projectsFile.Projects {
		add(desktopSessionDir(project.Root))
	}
	a.mu.RLock()
	for _, tab := range a.tabs {
		add(tabSessionDir(tab))
	}
	a.mu.RUnlock()
	return out
}

// Topic IDs are local to a workspace. Global topics have their own session
// directory but still share the global title index.
type topicLocation struct {
	scope string
	root  string
}

func locationForTopic(scope, root string) topicLocation {
	return topicLocation{scope, normalizeProjectRoot(topicTitleRoot(scope, root))}
}

func (loc topicLocation) same(other topicLocation) bool {
	return loc.scope == other.scope && sameHistoryPath(loc.root, other.root)
}

func (loc topicLocation) sessionDirs(id string) []string {
	var dirs []string
	switch loc.scope {
	case "global":
		dirs = []string{desktopSessionDir(independentWorkspaceRoot(id)), desktopSessionDir(globalWorkspaceRoot())}
	case "project", scopeAutomation:
		if loc.root == "" {
			return nil
		}
		dirs = []string{desktopSessionDir(loc.root)}
	default:
		return nil
	}
	return uniqueStrings(append(dirs, config.SessionDir()))
}

func (loc topicLocation) acceptsDir(dir, id string) bool {
	for _, candidate := range loc.sessionDirs(id) {
		if sameHistoryPath(candidate, dir) {
			return true
		}
	}
	return false
}

func branchTopicLocation(meta agent.BranchMeta) (topicLocation, bool) {
	id := strings.TrimSpace(meta.TopicID)
	root := strings.TrimSpace(meta.WorkspaceRoot)
	scope := meta.Scope
	if scope == "" {
		scope = "global"
		if root != "" {
			scope = "project"
		}
	}
	switch scope {
	case "project":
		if !filepath.IsAbs(root) {
			return topicLocation{}, false
		}
	case "global":
		if root != "" && !sameHistoryPath(root, independentWorkspaceRoot(id)) && !sameHistoryPath(root, globalWorkspaceRoot()) {
			return topicLocation{}, false
		}
	case scopeAutomation:
		if root != "" && !sameHistoryPath(root, automationWorkspaceRoot()) {
			return topicLocation{}, false
		}
	default:
		return topicLocation{}, false
	}
	return locationForTopic(scope, root), id != "" && id == meta.TopicID
}

func (loc topicLocation) pinnedSession(path, id string) string {
	if path == "" || id == "" {
		return path
	}
	dir := tabPinnedSessionDir(path)
	if dir == "" || !loc.acceptsDir(dir, id) {
		return ""
	}
	if _, ok := validatePinnedSessionPath(dir, path); !ok {
		return ""
	}
	meta, ok, err := agent.LoadBranchMeta(path)
	if err != nil {
		return ""
	}
	if ok && (meta.TopicID != "" || meta.WorkspaceRoot != "" || meta.Scope != "") {
		if meta.TopicID == "" {
			meta.TopicID = id
		}
		owner, valid := branchTopicLocation(meta)
		if !valid || meta.TopicID != id || !loc.same(owner) {
			return ""
		}
	} else if loc.scope != "global" && sameHistoryPath(dir, config.SessionDir()) {
		// An unbound shared transcript cannot establish project ownership.
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			return ""
		}
	}
	return path
}

// Inspect only branch sidecars. A slug collision or a mixed legacy directory
// must not make a foreign transcript a candidate, even if it is newer.
func visitTopicSessions(dir, id string, visit func(string, agent.BranchMeta, topicLocation) error) error {
	if id == "" || dir == "" {
		return nil
	}
	if err := config.ValidateProfileDataPath(dir); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !historyFileName(e.Name()) || !e.Type().IsRegular() {
			continue
		}
		path := filepath.Join(dir, e.Name())
		meta, ok, err := agent.LoadBranchMeta(path)
		if err != nil || !ok || meta.TopicID != id {
			continue
		}
		loc, valid := branchTopicLocation(meta)
		if !valid || !loc.acceptsDir(dir, id) {
			continue
		}
		if err := visit(path, meta, loc); err != nil {
			return err
		}
	}
	return nil
}

func (loc topicLocation) findInDir(dir, id string) string {
	var best string
	var updated time.Time
	_ = visitTopicSessions(dir, id, func(path string, meta agent.BranchMeta, owner topicLocation) error {
		if loc.same(owner) && (best == "" || meta.UpdatedAt.After(updated)) {
			best, updated = path, meta.UpdatedAt
		}
		return nil
	})
	return best
}

func (loc topicLocation) findSession(id string) (string, string) {
	for _, dir := range loc.sessionDirs(id) {
		if path := loc.findInDir(dir, id); path != "" {
			return path, dir
		}
	}
	return "", ""
}

// Callers that only have a directory must not guess among multiple owners.
func findTopicSession(dir, topicID string) string {
	var loc topicLocation
	var updated time.Time
	var best string
	err := visitTopicSessions(dir, topicID, func(path string, meta agent.BranchMeta, owner topicLocation) error {
		if best != "" && !loc.same(owner) {
			return fmt.Errorf("ambiguous topic %q", topicID)
		}
		if best == "" || meta.UpdatedAt.After(updated) {
			best, updated, loc = path, meta.UpdatedAt, owner
		}
		return nil
	})
	if err != nil {
		return ""
	}
	return best
}

func (a *App) findKnownTopicSession(topicID string) (string, string) {
	if isAutomationMainTopic(topicID) {
		return locationForTopic(scopeAutomation, "").findSession(topicID)
	}
	loc, err := a.resolveTopicLocation(topicID)
	if err != nil {
		return "", ""
	}
	return loc.findSession(topicID)
}
