package agent

import (
	"context"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/evidence"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

type sessionUsageSink struct {
	next    event.Sink
	session *Session
}

func (s *sessionUsageSink) Emit(e event.Event) {
	if e.Kind != event.TurnStarted && e.TurnID == "" && e.ParentTurnID == "" {
		s.session.mu.RLock()
		e.ParentTurnID = s.session.activeUsageTurn
		s.session.mu.RUnlock()
	}
	if IsRequestLifecycle(e) {
		e.ChildID = RequestLifecyclePrefix + s.session.ConversationID()
	}
	s.session.RecordUsageEvent(e)
	if IsRequestLifecycle(e) {
		if next, ok := s.next.(interface{ EmitRequestLifecycle(event.Event) }); ok {
			next.EmitRequestLifecycle(e)
		}
		return
	}
	s.next.Emit(e)
}

func (s *sessionUsageSink) EmitRequestLifecycle(e event.Event) { s.Emit(e) }

type requestLifecycleForwarder struct {
	event.Sink
	target     event.Sink
	parentTurn string
}

func (s *requestLifecycleForwarder) EmitRequestLifecycle(e event.Event) {
	if s.parentTurn != "" {
		e.ParentTurnID = s.parentTurn
	}
	if next, ok := s.target.(interface{ EmitRequestLifecycle(event.Event) }); ok {
		next.EmitRequestLifecycle(e)
	}
}

const RequestLifecyclePrefix = "usage-request:"

type usageSessionKey struct{}

func UsageSession(ctx context.Context) *Session {
	s, _ := ctx.Value(usageSessionKey{}).(*Session)
	return s
}
func rootUsageSession(sink event.Sink) *Session {
	var session *Session
	for sink != nil {
		switch s := sink.(type) {
		case *sessionUsageSink:
			session = s.session
			sink = s.next
		case *requestLifecycleForwarder:
			sink = s.target
		default:
			return session
		}
	}
	return session
}

func IsRequestLifecycle(e event.Event) bool {
	return (e.Kind == event.ChildStarted || e.Kind == event.ChildDone) && e.RequestID != ""
}

func (s *sessionUsageSink) RecordReadinessAudit(a evidence.ReadinessAudit) {
	event.RecordReadinessAudit(s.next, a)
}

func (s *sessionUsageSink) RecordRiskReviewAudit(a event.RiskReviewAudit) {
	event.RecordRiskReviewAudit(s.next, a)
}

type requestMeasurement struct {
	request       RequestReceipt
	started       time.Time
	first         time.Time
	ended         time.Time
	completed     bool
	thinkingSince time.Time
	thinking      time.Duration
}

func newRequestMeasurement(id string, context bool) *requestMeasurement {
	return &requestMeasurement{request: RequestReceipt{ID: id, Context: context}, started: time.Now()}
}

func (m *requestMeasurement) observe(c provider.Chunk) {
	m.observeAt(c, time.Now())
}

func (m *requestMeasurement) observeAt(c provider.Chunk, now time.Time) {
	reasoning := c.Type == provider.ChunkReasoning && c.Text != ""
	output := c.Type == provider.ChunkText && c.Text != "" || c.Type == provider.ChunkToolCallStart || c.Type == provider.ChunkToolCall
	if m.first.IsZero() && (reasoning || output) {
		m.first = now
	}
	if reasoning && m.thinkingSince.IsZero() {
		m.thinkingSince = now
	} else if output {
		m.endThinking(now)
	}
	if c.Type == provider.ChunkDone || c.Type == provider.ChunkError {
		m.finishAt(now)
	}
	if c.Type == provider.ChunkDone {
		m.completed = true
	}
	if c.Type == provider.ChunkUsage {
		m.request.Usage = MergeUsage(m.request.Usage, c.Usage)
	}
}

func (m *requestMeasurement) finish() {
	m.finishAt(time.Now())
}

func (m *requestMeasurement) endThinking(now time.Time) {
	if !m.thinkingSince.IsZero() {
		m.thinking += now.Sub(m.thinkingSince)
		m.thinkingSince = time.Time{}
	}
}

func (m *requestMeasurement) finishAt(now time.Time) {
	if m.ended.IsZero() {
		m.endThinking(now)
		m.ended = now
	}
}

func (m *requestMeasurement) receipt() RequestReceipt {
	r := m.request
	m.finish()
	elapsed := float64(m.ended.Sub(m.started)) / float64(time.Millisecond)
	r.DurationMs = &elapsed
	if m.thinking > 0 {
		ms := float64(m.thinking) / float64(time.Millisecond)
		r.ReasoningMs = &ms
	}
	if !m.first.IsZero() {
		ttft := float64(m.first.Sub(m.started)) / float64(time.Millisecond)
		r.TTFTMs = &ttft
		// Subtract before rounding, including when the whole reply was reasoning.
		decode := float64(m.ended.Sub(m.first)) / float64(time.Millisecond)
		if m.completed && decode > 0 {
			r.DecodeMs = &decode
		}
	}
	return r
}

// RequestReceipt contains measurements, never transcript text. Nil measurements
// distinguish missing telemetry from an observed zero.
type RequestReceipt struct {
	Composition     *ContextComposition `json:"composition,omitempty"`
	ID              string              `json:"id"`
	MainTurnID      string              `json:"mainTurnId,omitempty"`
	Usage           *provider.Usage     `json:"usage,omitempty"`
	DurationMs      *float64            `json:"durationMs,omitempty"`
	TTFTMs          *float64            `json:"ttftMs,omitempty"`
	DecodeMs        *float64            `json:"decodeMs,omitempty"`
	ReasoningMs     *float64            `json:"reasoningMs,omitempty"`
	Context         bool                `json:"context,omitempty"`
	HistoryBoundary *int                `json:"historyBoundary,omitempty"`
	Runtime         RuntimeContext      `json:"runtime,omitempty"`
	PromptChars     int                 `json:"promptChars,omitempty"`
	ContextEpoch    uint64              `json:"contextEpoch,omitempty"`
	ModelIdentity   string              `json:"modelIdentity,omitempty"`
}

type sessionUsage struct {
	Requests         map[string]RequestReceipt `json:"requests,omitempty"`
	Order            []string                  `json:"order,omitempty"`
	Turns            map[string]bool           `json:"turns,omitempty"`
	Tools            map[string]int64          `json:"tools,omitempty"`
	Last             *provider.Usage           `json:"last,omitempty"`
	ContextTokens    *int                      `json:"contextTokens,omitempty"`
	ContextRequestID string                    `json:"contextRequestId,omitempty"`
	TurnBoundaries   map[string]int            `json:"turnBoundaries,omitempty"`
	ToolBoundaries   map[string]int            `json:"toolBoundaries,omitempty"`
	HistoryPartial   bool                      `json:"historyPartial,omitempty"`
	Runtime          RuntimeContext            `json:"runtime,omitempty"`
	ContextEstimated bool                      `json:"contextEstimated,omitempty"`
}

type SessionStats struct {
	LatestTurn               *TurnPerformance `json:"latestTurn,omitempty"`
	PromptTokensComplete     bool             `json:"promptTokensComplete"`
	CompletionTokensComplete bool             `json:"completionTokensComplete"`
	TotalTokensComplete      bool             `json:"totalTokensComplete"`
	CacheHitTokensComplete   bool             `json:"cacheHitTokensComplete"`
	PromptTokens             int              `json:"promptTokens"`
	CompletionTokens         int              `json:"completionTokens"`
	TotalTokens              int              `json:"totalTokens"`
	ReasoningTokens          int              `json:"reasoningTokens"`
	ReasoningTokensAvailable bool             `json:"reasoningTokensAvailable"`
	ReasoningTokensPartial   bool             `json:"reasoningTokensPartial"`
	CacheHitTokens           int              `json:"cacheHitTokens"`
	CacheMissTokens          int              `json:"cacheMissTokens"`
	RequestCount             int              `json:"requestCount"`
	UsageRequestCount        int              `json:"usageRequestCount"`
	TurnCount                int              `json:"turnCount"`
	ToolCount                int              `json:"toolCount"`
	ToolDurationMs           int64            `json:"toolDurationMs"`
	ModelDurationMs          float64          `json:"modelDurationMs"`
	AverageTTFTMs            *float64         `json:"averageTTFTMs"`
	OutputTPS                *float64         `json:"outputTPS"`
	TTFTSampleCount          int              `json:"ttftSampleCount"`
	OutputTPSSampleCount     int              `json:"outputTPSSampleCount"`
	ModelDurationSampleCount int              `json:"modelDurationSampleCount"`
	Missing                  []string         `json:"missing"`
}

func copyUsage(u *provider.Usage) *provider.Usage {
	if u == nil {
		return nil
	}
	v := *u
	return &v
}

func copyMeasurement(n *float64) *float64 {
	if n == nil {
		return nil
	}
	v := *n
	return &v
}

// MergeUsage handles cumulative/partial stream receipts without adding the same
// request twice. A zero-only tail must not erase an earlier nonzero measurement.
func MergeUsage(a, b *provider.Usage) *provider.Usage {
	if b == nil {
		return copyUsage(a)
	}
	if a == nil {
		return copyUsage(b)
	}
	u := *a
	u.PromptTokens = max(u.PromptTokens, b.PromptTokens)
	u.CompletionTokens = max(u.CompletionTokens, b.CompletionTokens)
	u.TotalTokens = max(u.TotalTokens, b.TotalTokens)
	u.CacheHitTokens = max(u.CacheHitTokens, b.CacheHitTokens)
	u.CacheMissTokens = max(u.CacheMissTokens, b.CacheMissTokens)
	u.ReasoningTokens = max(u.ReasoningTokens, b.ReasoningTokens)
	u.ReasoningTokensAvailable = u.ReasoningTokensAvailable || b.ReasoningTokensAvailable
	if b.FinishReason != "" {
		u.FinishReason = b.FinishReason
	}
	return &u
}

func (s *Session) RecordRequest(r RequestReceipt) {
	updatesContext := r.Context
	if r.ID == "" {
		return
	} // Cannot safely deduplicate unidentified receipts.
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.usage.Requests == nil {
		s.usage.Requests = map[string]RequestReceipt{}
	}
	old, exists := s.usage.Requests[r.ID]
	if old.Composition != nil {
		r.Composition = old.Composition
	} else if r.Composition != nil {
		c := *r.Composition
		r.Composition = &c
	}
	if old.MainTurnID != "" {
		r.MainTurnID = old.MainTurnID
	}
	if exists && !updatesContext {
		r.Runtime = old.Runtime
		r.PromptChars = old.PromptChars
		r.ContextEpoch = old.ContextEpoch
		r.ModelIdentity = old.ModelIdentity
	}
	if exists {
		r.HistoryBoundary = old.HistoryBoundary
	} else if r.HistoryBoundary == nil {
		s.ensureDisplayLocked()
		n := len(s.display.Entries)
		r.HistoryBoundary = &n
	}
	if !exists {
		s.usage.Order = append(s.usage.Order, r.ID)
	}
	r.Usage = MergeUsage(old.Usage, r.Usage)
	if r.DurationMs == nil {
		r.DurationMs = old.DurationMs
	}
	if r.TTFTMs == nil {
		r.TTFTMs = old.TTFTMs
	}
	if r.DecodeMs == nil {
		r.DecodeMs = old.DecodeMs
	}
	if r.ReasoningMs == nil {
		r.ReasoningMs = old.ReasoningMs
	}
	r.Context = r.Context || old.Context
	r.DurationMs = copyMeasurement(r.DurationMs)
	r.TTFTMs = copyMeasurement(r.TTFTMs)
	r.DecodeMs = copyMeasurement(r.DecodeMs)
	r.ReasoningMs = copyMeasurement(r.ReasoningMs)
	if r.HistoryBoundary != nil {
		n := *r.HistoryBoundary
		r.HistoryBoundary = &n
	}
	s.usage.Requests[r.ID] = r
	if !updatesContext || (exists && old.Context && s.usage.ContextRequestID != r.ID) {
		return
	}
	if s.display != nil && r.PromptChars > 0 && r.ContextEpoch != s.display.ContextEpoch {
		return // An in-flight receipt from before a rewrite is still billable, not current.
	}
	if usageHasTokens(r.Usage) {
		s.usage.Last = copyUsage(r.Usage)
	} else if r.DurationMs == nil {
		return
	}
	s.usage.ContextRequestID = r.ID
	if r.Usage == nil || r.Usage.PromptTokens <= 0 {
		// Missing input cannot measure a new window. Keep the prior value
		// solely as a labeled historical reading until a new input arrives.
		s.usage.ContextEstimated = s.usage.ContextTokens != nil
		return
	}
	n := r.Usage.PromptTokens
	s.usage.ContextTokens = &n
	s.usage.ContextEstimated = s.usage.Runtime.ContextWindow > 0 && r.Runtime != s.usage.Runtime
}

func (s *Session) RecordUsageEvent(e event.Event) {
	if IsRequestLifecycle(e) {
		s.RecordRequest(RequestReceipt{ID: e.RequestID, Usage: e.Usage})
		return
	}
	switch e.Kind {
	case event.Usage:
		r := RequestReceipt{ID: e.RequestID, Usage: e.Usage}
		if e.ParentTurnID != "" {
			s.mu.Lock()
			s.ensureDisplayLocked()
			n, ok := s.usage.TurnBoundaries[e.ParentTurnID]
			if !ok {
				n = len(s.display.Entries) + 1
			}
			s.mu.Unlock()
			r.HistoryBoundary = &n
		}
		s.RecordRequest(r)
	case event.TurnStarted:
		if e.TurnID != "" {
			s.mu.Lock()
			s.activeUsageTurn = e.TurnID
			if s.usage.Turns == nil {
				s.usage.Turns = map[string]bool{}
			}
			if s.usage.TurnBoundaries == nil {
				s.usage.TurnBoundaries = map[string]int{}
			}
			if !s.usage.Turns[e.TurnID] {
				s.ensureDisplayLocked()
				s.usage.TurnBoundaries[e.TurnID] = len(s.display.Entries) + 1
			}
			s.usage.Turns[e.TurnID] = true
			s.mu.Unlock()
		}
	case event.ToolResult:
		if e.Tool.ID != "" {
			s.mu.Lock()
			if s.usage.Tools == nil {
				s.usage.Tools = map[string]int64{}
			}
			if _, ok := s.usage.Tools[e.Tool.ID]; !ok {
				if s.usage.ToolBoundaries == nil {
					s.usage.ToolBoundaries = map[string]int{}
				}
				s.ensureDisplayLocked()
				s.usage.ToolBoundaries[e.Tool.ID] = len(s.display.Entries)
				s.usage.Tools[e.Tool.ID] = max(0, e.Tool.DurationMs)
			}
			s.mu.Unlock()
		}
	}
}

func (s *Session) LastUsage() *provider.Usage {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return copyUsage(s.usage.Last)
}
func (s *Session) ContextUsage() (int, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.usage.ContextTokens == nil {
		return 0, false
	}
	return *s.usage.ContextTokens, !s.usage.ContextEstimated
}

// UsageStatsWithReceipts unions legacy receipts in a detached view, never in the live session.
func (s *Session) UsageStatsWithReceipts(receipts []RequestReceipt) SessionStats {
	s.mu.RLock()
	view := &Session{usage: s.cloneUsageLocked()}
	s.mu.RUnlock()
	for _, r := range receipts {
		view.RecordRequest(r)
	}
	return view.UsageStats()
}

func (s *Session) UsageStats() SessionStats {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v := SessionStats{RequestCount: len(s.usage.Requests), TurnCount: len(s.usage.Turns), ToolCount: len(s.usage.Tools), Missing: []string{}}
	v.LatestTurn = s.usage.latestPerformance()
	var ttft, decode float64
	var output, reasoningKnown, promptKnown, completionKnown, cacheKnown, totalKnown int
	// Sum fractional timings in receipt order so clones and reloads agree bit for bit.
	for _, id := range s.usage.Order {
		r := s.usage.Requests[id]
		if r.DurationMs != nil {
			v.ModelDurationMs += *r.DurationMs
			v.ModelDurationSampleCount++
		}
		if r.TTFTMs != nil {
			ttft += *r.TTFTMs
			v.TTFTSampleCount++
		}
		u := r.Usage
		if u != nil && (u.ReasoningTokensAvailable || u.ReasoningTokens > 0) {
			reasoningKnown++
		}
		if !usageHasTokens(u) {
			if u != nil && u.ReasoningTokensAvailable {
				v.UsageRequestCount++
			}
			continue
		}
		v.UsageRequestCount++
		if u.TotalTokens > 0 || u.PromptTokens > 0 && u.CompletionTokens > 0 {
			totalKnown++
		}
		if u.PromptTokens > 0 {
			promptKnown++
		}
		if u.CompletionTokens > 0 {
			completionKnown++
		}
		if u.PromptTokens > 0 && u.CacheHitTokens >= 0 && u.CacheMissTokens >= 0 && u.CacheHitTokens+u.CacheMissTokens == u.PromptTokens {
			cacheKnown++
		}
		v.PromptTokens += u.PromptTokens
		v.CompletionTokens += u.CompletionTokens
		total := max(u.TotalTokens, u.PromptTokens+u.CompletionTokens)
		v.TotalTokens += total
		v.ReasoningTokens += u.ReasoningTokens
		v.CacheHitTokens += u.CacheHitTokens
		v.CacheMissTokens += u.CacheMissTokens
		if r.DecodeMs != nil && *r.DecodeMs > 0 && u.CompletionTokens > 0 {
			decode += *r.DecodeMs
			output += u.CompletionTokens
			v.OutputTPSSampleCount++
		}
	}
	for _, ms := range s.usage.Tools {
		v.ToolDurationMs += ms
	}
	v.ReasoningTokensAvailable = reasoningKnown > 0
	v.PromptTokensComplete = v.RequestCount > 0 && promptKnown == v.RequestCount && !s.usage.HistoryPartial
	v.CompletionTokensComplete = v.RequestCount > 0 && completionKnown == v.RequestCount && !s.usage.HistoryPartial
	v.TotalTokensComplete = v.RequestCount > 0 && totalKnown == v.RequestCount && !s.usage.HistoryPartial
	v.CacheHitTokensComplete = v.RequestCount > 0 && cacheKnown == v.RequestCount && !s.usage.HistoryPartial
	v.ReasoningTokensPartial = reasoningKnown < v.RequestCount
	if s.usage.HistoryPartial {
		v.ReasoningTokensPartial = true
		v.Missing = append(v.Missing, "historicalRequestBoundary", "usage", "promptTokens", "completionTokens", "totalTokens", "requestCount", "turnCount", "toolCount", "toolDurationMs")
	}
	if v.TTFTSampleCount > 0 {
		n := ttft / float64(v.TTFTSampleCount)
		v.AverageTTFTMs = &n
	}
	if decode > 0 {
		n := float64(output) * 1000 / decode
		v.OutputTPS = &n
	}
	if v.UsageRequestCount < v.RequestCount {
		v.Missing = append(v.Missing, "usage")
	}
	if totalKnown < v.RequestCount {
		v.Missing = append(v.Missing, "totalTokens")
	}
	if promptKnown < v.RequestCount {
		v.Missing = append(v.Missing, "promptTokens")
	}
	if completionKnown < v.RequestCount {
		v.Missing = append(v.Missing, "completionTokens")
	}
	if cacheKnown < v.RequestCount {
		v.Missing = append(v.Missing, "cacheHitTokens")
	}
	if reasoningKnown < v.RequestCount {
		v.Missing = append(v.Missing, "reasoningTokens")
	}
	if v.TTFTSampleCount < v.RequestCount || v.RequestCount == 0 {
		v.Missing = append(v.Missing, "averageTTFTMs")
	}
	if v.OutputTPSSampleCount < v.RequestCount || v.RequestCount == 0 {
		v.Missing = append(v.Missing, "outputTPS")
	}
	if v.ModelDurationSampleCount < v.RequestCount || v.RequestCount == 0 {
		v.Missing = append(v.Missing, "modelDurationMs")
	}
	return v
}

// cloneUsageLocked detaches all mutable containers for atomic save/rebuild.
func (s *Session) cloneUsageLocked() sessionUsage {
	u := s.usage
	u.Requests = make(map[string]RequestReceipt, len(s.usage.Requests))
	for k, v := range s.usage.Requests {
		v.Usage = copyUsage(v.Usage)
		v.DurationMs = copyMeasurement(v.DurationMs)
		v.TTFTMs = copyMeasurement(v.TTFTMs)
		v.DecodeMs = copyMeasurement(v.DecodeMs)
		v.ReasoningMs = copyMeasurement(v.ReasoningMs)
		if v.HistoryBoundary != nil {
			n := *v.HistoryBoundary
			v.HistoryBoundary = &n
		}
		u.Requests[k] = v
	}
	u.Order = append([]string(nil), u.Order...)
	u.Turns = make(map[string]bool, len(s.usage.Turns))
	for k, v := range s.usage.Turns {
		u.Turns[k] = v
	}
	u.Tools = make(map[string]int64, len(s.usage.Tools))
	for k, v := range s.usage.Tools {
		u.Tools[k] = v
	}
	u.TurnBoundaries = make(map[string]int, len(s.usage.TurnBoundaries))
	for k, v := range s.usage.TurnBoundaries {
		u.TurnBoundaries[k] = v
	}
	u.ToolBoundaries = make(map[string]int, len(s.usage.ToolBoundaries))
	for k, v := range s.usage.ToolBoundaries {
		u.ToolBoundaries[k] = v
	}
	u.Last = copyUsage(u.Last)
	if u.ContextTokens != nil {
		n := *u.ContextTokens
		u.ContextTokens = &n
	}
	return u
}

// prefixUsageLocked follows the archived display boundary, not the compactable
// model message count. Legacy receipts without a boundary cannot be assigned
// to a truncated prefix; complete-tip copies retain them unchanged.
func (s *Session) prefixUsageLocked(end int, complete bool) sessionUsage {
	u := s.cloneUsageLocked()
	if complete {
		return u
	}
	u.Order = nil
	for id, r := range u.Requests {
		if r.HistoryBoundary == nil {
			u.HistoryPartial = true
		}
		if r.HistoryBoundary == nil || *r.HistoryBoundary > end {
			delete(u.Requests, id)
		}
	}
	for _, id := range s.usage.Order {
		if _, ok := u.Requests[id]; ok {
			u.Order = append(u.Order, id)
		}
	}
	for id := range u.Turns {
		if _, ok := u.TurnBoundaries[id]; !ok {
			u.HistoryPartial = true
		}
		if n, ok := u.TurnBoundaries[id]; !ok || n > end {
			delete(u.Turns, id)
			delete(u.TurnBoundaries, id)
		}
	}
	for id := range u.Tools {
		if _, ok := u.ToolBoundaries[id]; !ok {
			u.HistoryPartial = true
		}
		if n, ok := u.ToolBoundaries[id]; !ok || n > end {
			delete(u.Tools, id)
			delete(u.ToolBoundaries, id)
		}
	}
	u.Last = nil
	u.ContextTokens = nil
	u.ContextRequestID = ""
	for _, id := range u.Order {
		r := u.Requests[id]
		if r.Context && usageHasTokens(r.Usage) {
			u.Last = copyUsage(r.Usage)
			u.ContextRequestID = id
		}
	}
	// A historical fork changes the active context. A surviving last receipt is
	// diagnostic history, not a fresh measurement of the fork's current window.
	return u
}
