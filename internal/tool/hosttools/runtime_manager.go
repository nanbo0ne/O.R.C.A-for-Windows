package hosttools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

const (
	maxInterpreters = 8
	maxREPLInput    = 1 << 20
)

func replSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{
		"code":{"type":"string","description":"Code to run. May be omitted for reset only."},
		"vars":{"type":"object","additionalProperties":{"type":"string"},"description":"Merge string values into vars before execution."},
		"reset":{"type":"boolean","description":"Discard this session's interpreter before executing code."},
		"timeout_seconds":{"type":"integer","minimum":1,"maximum":600,"default":120}
	},"additionalProperties":false}`)
}

type replInput struct {
	Code           string            `json:"code"`
	Vars           map[string]string `json:"vars,omitempty"`
	Reset          bool              `json:"reset,omitempty"`
	TimeoutSeconds int               `json:"timeout_seconds,omitempty"`
}

type runtimeScope struct {
	session, permission string
	owner               *RuntimeManager
	generation          uint64
	gate                agent.Gate
}
type scopeKey struct{}

// WithRuntimeScope supplies trusted host identities, never model-supplied tool
// arguments. Use a new permission generation for each policy change.
func WithRuntimeScope(ctx context.Context, session, permission string) context.Context {
	scope, _ := ctx.Value(scopeKey{}).(runtimeScope)
	scope.session, scope.permission = session, permission
	return context.WithValue(ctx, scopeKey{}, scope)
}

// BindContext matches agent.RuntimeTools.BindContext. The upstream Check is
// authoritative; the gate here is only an identity, never a second approval.
// A policy change in place must still call Reset to retire existing workers.
func (m *RuntimeManager) BindContext(ctx context.Context, name string, gate agent.Gate) context.Context {
	if name != "python_repl_exec" && name != "node_repl_exec" {
		return ctx
	}
	scope, _ := ctx.Value(scopeKey{}).(runtimeScope)
	m.mu.Lock()
	scope.generation = m.generation
	m.mu.Unlock()
	scope.owner, scope.gate = m, gate
	return context.WithValue(ctx, scopeKey{}, scope)
}

func (s runtimeScope) sameAuthority(other runtimeScope) bool {
	// Function and map backed gates have no comparable identity. Reusing
	// their state would be ambiguous, so fail closed for these callers.
	return s.owner == other.owner && s.permission == other.permission &&
		(s.gate == nil || reflect.ValueOf(s.gate).Comparable()) &&
		(other.gate == nil || reflect.ValueOf(other.gate).Comparable()) &&
		s.gate == other.gate
}

type interpreterKey struct{ session, language string }

type interpreterSlot struct {
	scope   runtimeScope
	busy    chan struct{}
	stopped chan struct{}
	process *replProcess // accessed only while holding busy

	// Protected by RuntimeManager.mu, including queued callers.
	users    int
	lastUsed time.Time
	timer    *time.Timer
}

// RuntimeManager owns one workspace's interpreters. Without an explicit scope,
// the agent parent session is used; an unscoped caller owns the manager's
// default session. Do not share such a manager between unrelated callers.
type RuntimeManager struct {
	workDir    string
	rootOnce   sync.Once
	rootInfo   os.FileInfo
	mu         sync.Mutex
	slots      map[interpreterKey]*interpreterSlot
	closed     bool
	generation uint64
	idle       time.Duration
}

func NewRuntimeManager(workDir string) *RuntimeManager {
	return &RuntimeManager{workDir: workDir, slots: make(map[interpreterKey]*interpreterSlot), idle: 15 * time.Minute}
}

func newRuntimeManager(workDir string) *RuntimeManager { return NewRuntimeManager(workDir) }

// RuntimeManagerFromTools returns the manager already owned by Tools, or nil
// when the runtime library is disabled. This avoids registering a second pair.
func RuntimeManagerFromTools(items []tool.Tool) *RuntimeManager {
	for _, item := range items {
		switch repl := item.(type) {
		case nodeRepl:
			return repl.rt
		case pythonRepl:
			return repl.rt
		}
	}
	return nil
}

// Tools returns the existing writer tools backed by this manager.
func (m *RuntimeManager) Tools() []tool.Tool {
	return []tool.Tool{nodeRepl{rt: m}, pythonRepl{rt: m}}
}

// Reset cancels active and queued calls, including both languages. Call on a
// permission boundary even if no further tool calls are expected.
func (m *RuntimeManager) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.generation++
	for key := range m.slots {
		m.remove(key)
	}
}

// Close permanently stops this manager. It is safe to call more than once.
func (m *RuntimeManager) Close() error {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.Reset()
	return nil
}

func (s *interpreterSlot) discard() {
	if s.process != nil {
		s.process.close()
		s.process = nil
	}
}

// remove holds m.mu. Callers release busy before reacquiring m.mu.
func (m *RuntimeManager) remove(key interpreterKey) {
	s := m.slots[key]
	delete(m.slots, key)
	if s.timer != nil {
		s.timer.Stop()
	}
	close(s.stopped)
	s.busy <- struct{}{}
	s.discard()
	<-s.busy
}

func (m *RuntimeManager) reserve(ctx context.Context, key interpreterKey, scope runtimeScope, input replInput) (*interpreterSlot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, errors.New("REPL runtime is closed")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if scope.owner != nil && (scope.owner != m || scope.generation != m.generation) {
		return nil, context.Canceled
	}
	for k, s := range m.slots {
		if k.session == key.session && (!s.scope.sameAuthority(scope) || input.Reset && k == key) {
			m.remove(k)
		}
	}
	if input.Reset && strings.TrimSpace(input.Code) == "" && len(input.Vars) == 0 {
		return nil, nil
	}
	s := m.slots[key]
	if s == nil {
		if len(m.slots) >= maxInterpreters {
			var oldest interpreterKey
			var idle *interpreterSlot
			for k, candidate := range m.slots {
				if candidate.users == 0 && (idle == nil || candidate.lastUsed.Before(idle.lastUsed)) {
					oldest, idle = k, candidate
				}
			}
			if idle == nil {
				return nil, errors.New("all REPL interpreters are busy")
			}
			m.remove(oldest)
		}
		s = &interpreterSlot{scope: scope, busy: make(chan struct{}, 1), stopped: make(chan struct{})}
		m.slots[key] = s
	}
	if s.timer != nil {
		s.timer.Stop()
	}
	if s.users >= 32 {
		return nil, errors.New("REPL queue is full")
	}
	s.users++
	return s, nil
}

func (m *RuntimeManager) release(key interpreterKey, s *interpreterSlot) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s.users--
	if m.slots[key] != s || s.users != 0 {
		return
	}
	if s.process == nil {
		m.remove(key)
		return
	}
	s.lastUsed = time.Now()
	s.timer = time.AfterFunc(m.idle, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.slots[key] == s && s.users == 0 && time.Since(s.lastUsed) >= m.idle {
			m.remove(key)
		}
	})
}

// The driver changes back to its original resolved path on every submission.
// Check both a retargeted workspace link and a new directory at the same path.
func (m *RuntimeManager) sameWorkspace(driverRoot string) bool {
	abs, err := filepath.Abs(m.workDir)
	if err != nil || !localAbsolute(abs) {
		return false
	}
	root, err := filepath.EvalSymlinks(abs)
	if err != nil || root != driverRoot || !localAbsolute(root) {
		return false
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return false
	}
	m.rootOnce.Do(func() {
		// On Windows Stat(path) can look up the file ID lazily. Capture it
		// from a handle now, without keeping the directory locked.
		if dir, err := os.Open(root); err == nil {
			m.rootInfo, _ = dir.Stat()
			dir.Close()
		}
	})
	return m.rootInfo != nil && os.SameFile(m.rootInfo, info)
}

func (m *RuntimeManager) execute(ctx context.Context, language string, raw json.RawMessage) (string, error) {
	if len(raw) > maxREPLInput {
		return "", errors.New("REPL input exceeds 1 MiB")
	}
	var input replInput
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		return "", err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return "", errors.New("expected exactly one REPL input")
	}
	if !input.Reset && strings.TrimSpace(input.Code) == "" && len(input.Vars) == 0 {
		return "", errors.New("code or reset is required")
	}
	if input.TimeoutSeconds < 0 || input.TimeoutSeconds > 600 {
		return "", errors.New("timeout_seconds must be between 1 and 600")
	}
	if input.TimeoutSeconds == 0 {
		input.TimeoutSeconds = 120
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(input.TimeoutSeconds)*time.Second)
	defer cancel()
	scope, _ := ctx.Value(scopeKey{}).(runtimeScope)
	if scope.session == "" {
		scope.session = agent.ParentSession(ctx)
	}
	key := interpreterKey{scope.session, language}
	s, err := m.reserve(ctx, key, scope, input)
	if err != nil {
		return "", err
	}
	if s == nil {
		return "Interpreter reset.", nil
	}
	defer m.release(key, s)
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-s.stopped:
		return "", context.Canceled
	case s.busy <- struct{}{}:
	}
	defer func() { <-s.busy }()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	select {
	case <-s.stopped:
		return "", context.Canceled
	default:
	}
	if s.process != nil && s.process.exited() {
		s.discard()
	}
	if s.process == nil {
		s.process, err = startREPL(ctx, m.workDir, language)
		if err != nil {
			return "", err
		}
	}
	if !m.sameWorkspace(s.process.root) {
		s.discard()
		return "", errors.New("REPL workspace changed or unavailable; reopen the workspace before submitting code")
	}
	out, err := s.process.run(ctx, s.stopped, input)
	if err != nil {
		// Never replay a failed submission: it may already have mutated files.
		s.discard()
		if errors.Is(err, context.DeadlineExceeded) {
			return out.stdout, fmt.Errorf("%s timed out; interpreter reset: %w", language, err)
		}
		return out.stdout, fmt.Errorf("%s interpreter reset: %w", language, err)
	}
	if out.retire {
		// Keep the slot locked until the entire old process tree is reaped.
		// This submission already ran, so don't turn success into a retry.
		s.discard()
		const notice = "interpreter reset: pending background work; await or join it before returning"
		text, err := out.result(language)
		if err != nil {
			return text, fmt.Errorf("%w; %s", err, notice)
		}
		return text + "\n[" + notice + "]", nil
	}
	return out.result(language)
}
