package jobs

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"sync"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
)

// Scope is a capability for one conversation, not a turn. A tool may keep the
// handle across a Reset, but never follows the Manager into the next scope.
type Scope struct {
	manager  *Manager
	root     context.Context
	cancel   context.CancelFunc
	closed   chan struct{} // Reset, unlike Stop, invalidates even completed results
	emitting sync.WaitGroup
}

func newScope(m *Manager) *Scope {
	root, cancel := context.WithCancel(context.Background())
	return &Scope{manager: m, root: root, cancel: cancel, closed: make(chan struct{})}
}

func newPrefix() string { return rand.Text()[:16] + "-" }

func (m *Manager) scope() *Scope {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.current
}

// Reset retires the old conversation before a new one is published. Call only
// at a session boundary, never at turn end. Do not call from an event sink:
// Reset drains already admitted emissions, but does not wait for job teardown.
// Stop remains final and job IDs are never reused by this Manager.
func (m *Manager) Reset() {
	m.resetMu.Lock()
	defer m.resetMu.Unlock()
	m.mu.Lock()
	old := m.current
	close(old.closed)
	m.current = newScope(m)
	// SetSessionPath and Resume bind a controller through Reset. Namespace
	// persisted IDs across rebuilds and restarts; unbound managers keep their
	// original short IDs. Subsequent resets keep the monotonically rising seq.
	if m.idPrefix == "" {
		m.idPrefix = newPrefix()
	}
	if m.stopped {
		m.current.cancel()
	}
	m.jobs = map[string]*Job{}
	m.order = nil
	m.completed = nil
	m.retained, m.retainedBytes = nil, 0
	m.mu.Unlock()

	old.cancel()
	old.emitting.Wait()
}

func (s *Scope) retired() bool {
	select {
	case <-s.closed:
		return true
	default:
		return false
	}
}

// Start admits a job only while this exact scope is current. On error run was
// not called, so the caller still owns any resources it prepared.
func (s *Scope) Start(kind, label string, run func(context.Context, io.Writer) (string, error)) (*Job, error) {
	j := s.manager.start(s, kind, label, run)
	if j == nil {
		return nil, errors.New("background job session is closed")
	}
	return j, nil
}

// EmitTo forwards a visible background event only while its conversation is
// current. Reset waits for any already admitted calls to finish.
func (s *Scope) EmitTo(sink event.Sink, e event.Event) {
	// Register under the same lock as Reset, but never hold it across Emit:
	// sinks may query the manager while updating the status bar.
	m := s.manager
	m.mu.Lock()
	if m.current != s {
		m.mu.Unlock()
		return
	}
	s.emitting.Add(1)
	m.mu.Unlock()
	defer s.emitting.Done()
	sink.Emit(e)
}

type ctxKey struct{}

// WithManager captures the current conversation, not the turn's cancellation.
func WithManager(ctx context.Context, m *Manager) context.Context {
	var s *Scope
	if m != nil {
		s = m.scope()
	}
	return context.WithValue(ctx, ctxKey{}, s)
}

// ScopeFromContext returns a pinned handle for background job tools.
func ScopeFromContext(ctx context.Context) (*Scope, bool) {
	s, _ := ctx.Value(ctxKey{}).(*Scope)
	if s == nil || s.retired() {
		return nil, false
	}
	return s, true
}

// FromContext preserves manager identity for callers using it as a scope key.
// Tools that operate on jobs should use ScopeFromContext instead.
func FromContext(ctx context.Context) (*Manager, bool) {
	s, ok := ScopeFromContext(ctx)
	if !ok {
		return nil, false
	}
	return s.manager, true
}
