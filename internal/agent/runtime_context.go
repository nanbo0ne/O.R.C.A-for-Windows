package agent

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// RuntimeContext is a cached serving-slot declaration, never a model-card limit.
type RuntimeContext struct {
	ContextWindow int   `json:"contextWindow"`
	Generation    int64 `json:"generation"`
}

// Endpoints may contain account-specific URL parameters. Persist a
// comparison key, not a copy of the endpoint in every conversation receipt.
func (a *Agent) modelFingerprint(name string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(name+"\x00"+a.providerEndpoint)))
}

func (a *Agent) SetUsageIdentity(identity string) {
	identity = a.modelFingerprint(identity)
	a.usageIdentity.Store(&identity)
}
func (a *Agent) UsageIdentity() string {
	if id := a.usageIdentity.Load(); id != nil {
		return *id
	}
	name := ""
	if a.prov != nil {
		name = a.prov.Name()
	}
	return a.modelFingerprint(name)
}

func (a *Agent) RuntimeContextConfirmed() bool { return a.runtimeState.Load() != nil }

// These latches belong to one conversation and runtime generation. Reset
// them at an idle boundary without changing the configured ratios or usage.
func (a *Agent) resetCompactionState() {
	a.softCompactNoticed = false
	a.autoCompactCooldown = false
	a.compactStuck = false
	a.consecutiveCompacts = 0
	a.compactionBackoffUntil = time.Time{}
}

func (a *Agent) refreshRuntimeContext() {
	if a.runtimeContext == nil {
		return
	}
	next := a.runtimeContext()
	if next.ContextWindow <= 0 {
		return
	} // An absent catalog does not erase a confirmed cached limit.
	previous := a.runtimeState.Load()
	oldWindow := a.ContextWindow()
	if previous == nil || *previous != next {
		a.runtimeState.Store(&next)
		a.resetCompactionState()
		if oldWindow > next.ContextWindow {
			a.sink.Emit(event.Event{Kind: event.Notice, Level: event.LevelWarn, Text: fmt.Sprintf("Runtime context window decreased from %d to %d tokens; previous occupancy is historical. If the provider rejects this context, compact it or start a new session.", oldWindow, next.ContextWindow)})
		}
	}
	a.Session().setRuntimeContext(next)
}

func (s *Session) setRuntimeContext(next RuntimeContext) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.usage.Runtime = next
	if s.usage.ContextTokens != nil {
		r := s.usage.Requests[s.usage.ContextRequestID]
		s.usage.ContextEstimated = r.Usage == nil || r.Usage.PromptTokens <= 0 || r.Runtime != next
	}
}

// ContextOccupancy preserves a historical measurement without calling it current.
func (a *Agent) ContextOccupancy() (int, bool, string) {
	s := a.Session()
	s.mu.RLock()
	if s.usage.ContextTokens != nil {
		n, estimated, runtime := *s.usage.ContextTokens, s.usage.ContextEstimated, s.usage.Runtime
		r := s.usage.Requests[s.usage.ContextRequestID]
		s.mu.RUnlock()
		if r.Usage == nil || r.Usage.PromptTokens <= 0 {
			return n, false, "historical_input_estimate"
		}
		if a.runtimeContext != nil {
			if live := a.runtimeContext(); live.ContextWindow > 0 && live != r.Runtime {
				estimated = true
			}
		}
		if runtime.ContextWindow > 0 && r.Runtime != runtime {
			estimated = true
		}
		if estimated {
			return n, false, "historical_runtime_estimate"
		}
		if r.ModelIdentity != a.UsageIdentity() {
			return n, false, "historical_model_estimate"
		}
		return n, true, "provider_prompt"
	}
	s.mu.RUnlock()
	if u := a.lastUsage.Load(); u != nil && u.PromptTokens > 0 {
		return u.PromptTokens, true, "provider_prompt"
	}
	return 0, false, "awaiting_measurement"
}

func (a *Agent) runtimeContextError(err error) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || a.runtimeState.Load() == nil {
		return err
	}
	if classifyCompactionError(err) != compactionContextTooLarge {
		return err
	}
	return provider.NoRequestReplay(fmt.Errorf("runtime context window is %d tokens; this context no longer fits: compact the conversation or start a new session; history was preserved and the request will not be replayed: %w", a.ContextWindow(), err))
}
