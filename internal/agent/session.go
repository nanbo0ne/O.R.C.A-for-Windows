// Package agent wires a Provider, a tool Registry, and a Session into the
// harness loop that drives a coding task to completion.
package agent

import (
	"sync"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// Session holds the conversation history for one task. The run loop (one turn at
// a time) is the only writer, but a frontend can read History/Save from another
// goroutine while a turn appends, so mu guards Messages. Direct Messages reads on
// the run-loop goroutine stay lock-free (serial with its own writes); cross-
// goroutine access goes through Snapshot.
type Session struct {
	mu              sync.RWMutex
	saveMu          sync.Mutex
	disk            sessionVersion // protected by mu; inherited by same-path rebuilds
	carried         bool           // message-only rebuild, awaiting initial controller binding
	Messages        []provider.Message
	rewriteVersion  int    // bumped each time the log is rewritten (compact/fold)
	historyRevision uint64 // in-memory invalidation for parked turns, including same-size edits
	display         *displayState
	usage           sessionUsage
	activeUsageTurn string
}

// NewSession initializes a session with an optional system prompt.
func NewSession(system string) *Session {
	s := &Session{}
	if system != "" {
		s.Messages = append(s.Messages, provider.Message{Role: provider.RoleSystem, Content: system})
	}
	return s
}

// Add appends a message.
func (s *Session) Add(m provider.Message) string {
	return s.AddWithDisplay(m, "")
}

// AddWithDisplay keeps attachment display references out of the model input.
func (s *Session) AddWithDisplay(m provider.Message, display string) string {
	return s.addMessage(m, display, false)
}

func (s *Session) addMessage(m provider.Message, display string, composed bool) string {
	m.Files = cloneFileSnapshots(m.Files)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addMessageLocked(m, display, composed)
}

func (s *Session) addMessageLocked(m provider.Message, display string, composed bool) string {
	s.ensureDisplayLocked()
	s.Messages = append(s.Messages, m)
	s.appendDisplayLocked(m)
	entry := &s.display.Entries[len(s.display.Entries)-1]
	entry.DisplayText, entry.Composed = display, composed
	return s.display.ContextIDs[len(s.display.ContextIDs)-1]
}

// AddToolResult stores the real outcome only in the display timeline, not in
// the model protocol. Updating both under one lock keeps autosave consistent.
func (s *Session) AddToolResult(m provider.Message, status, toolError string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureDisplayLocked()
	s.Messages = append(s.Messages, m)
	s.appendDisplayLocked(m)
	e := &s.display.Entries[len(s.display.Entries)-1]
	e.ToolStatus, e.ToolError = status, toolError
}

// Replace swaps the whole message log — used by compaction, which rewrites the
// middle of the history.
func (s *Session) Replace(msgs []provider.Message) {
	msgs = cloneMessageFileSnapshots(msgs)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.carried = len(msgs) > 0 && len(s.Messages) == 0 && s.display == nil && s.disk.path == ""
	s.historyRevision++
	s.ensureDisplayLocked()
	// Same-size edits (for example removing an internal goal marker) update
	// their original display entries without discarding archived conversation.
	if len(msgs) == len(s.Messages) {
		byID := make(map[string]int, len(s.display.Entries))
		for i, e := range s.display.Entries {
			byID[e.ID] = i
		}
		for i, m := range msgs {
			if j, ok := byID[s.display.ContextIDs[i]]; ok && s.display.Entries[j].Kind == "message" {
				s.display.Entries[j].Message = m
			}
		}
	} else {
		s.display = nil
		s.usage.ContextTokens = nil
		s.usage.ContextRequestID = ""
	}
	s.Messages = msgs
}

// Snapshot returns a copy of the messages, safe to read from another goroutine
// while a turn appends. Frontends (History, Save) use it instead of touching the
// live slice.
func (s *Session) Snapshot() []provider.Message {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneMessageFileSnapshots(s.Messages)
}

// RewriteVersion returns the current rewrite version.
func (s *Session) RewriteVersion() int { s.mu.RLock(); defer s.mu.RUnlock(); return s.rewriteVersion }

// IncrementRewrite bumps the rewrite version by 1.
func (s *Session) IncrementRewrite() { s.mu.Lock(); defer s.mu.Unlock(); s.rewriteVersion++ }

// HasContent returns true when the session carries at least one user,
// assistant, or tool message — i.e. more than just a system prompt. An
// "empty" conversation that has never been used should not be persisted.
func (s *Session) HasContent() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, m := range s.Messages {
		if m.Role != provider.RoleSystem {
			return true
		}
	}
	return false
}
