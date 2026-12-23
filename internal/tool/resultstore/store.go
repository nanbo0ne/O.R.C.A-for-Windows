// Package resultstore retains already-authorized tool output for one Agent.
// Keep the same Store across turns, never across sessions or security
// boundaries. Nothing is written to disk or registered process-wide.
package resultstore

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	inlineBytes    = 32 << 10 // matches the agent's normal tool result threshold
	previewBytes   = 2 << 10  // each end
	maxResultBytes = 8 << 20
	maxStoreBytes  = 16 << 20
	maxResults     = 64
	lifetime       = time.Hour
)

type entry struct {
	ref         string
	text        string
	sourceBytes int
	partial     bool
	normalized  bool
	expires     time.Time
	held        bool
}

// Store is a bounded, in-memory FIFO. Reads do not extend retention.
// The zero value is ready for use. Do not copy it after first use.
type Store struct {
	mu         sync.Mutex
	entries    []entry
	bytes      int
	timer      *time.Timer
	closed     bool
	deliveries int
}

// New creates an empty store. Close it when the Agent is retired.
func New() *Store { return &Store{} }

// Close forgets all references and stops idle cleanup. It is idempotent.
func (s *Store) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.entries = nil
	s.bytes = 0
}

func (s *Store) dropFirst() {
	s.bytes -= len(s.entries[0].text)
	s.entries[0] = entry{} // do not pin the string in the slice backing array
	s.entries = s.entries[1:]
}

func (s *Store) expire(now time.Time) {
	for len(s.entries) != 0 && !now.Before(s.entries[0].expires) {
		s.dropFirst()
	}
}

// One timer per nonempty store also releases results in idle sessions.
// An eviction may make it fire early; always recheck the current oldest.
func (s *Store) schedule() {
	if s.timer != nil || len(s.entries) == 0 {
		return
	}
	s.timer = time.AfterFunc(time.Until(s.entries[0].expires), func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.timer = nil
		s.expire(time.Now())
		s.schedule()
	})
}

// BeginDelivery protects newly retained structured results until this batch
// is assembled. Under pressure refuse new archives; the caller can still
// drain unread process bytes. Close and expiry always take precedence.
func (s *Store) BeginDelivery() func() {
	if s == nil {
		return func() {}
	}
	s.mu.Lock()
	s.deliveries++
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.deliveries--
		if s.deliveries == 0 {
			for i := range s.entries {
				s.entries[i].held = false
			}
		}
	}
}

// Retain stores a complete UTF-8 payload for tools that assemble a paged
// structured response. Never issue a reference to partial JSON.
func (s *Store) Retain(raw string) (ref string, ok bool) {
	if len(raw) > maxResultBytes || !utf8.ValidString(raw) {
		return "", false
	}
	e := s.retain(raw, true)
	return e.ref, e.ref != ""
}

func (s *Store) retain(raw string, structured bool) entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return entry{}
	}
	var token [16]byte
	rand.Read(token[:])
	e := entry{ref: "tr_" + hex.EncodeToString(token[:]), sourceBytes: len(raw)}
	text := prefix(raw, maxResultBytes)
	e.partial = len(text) < len(raw)
	if !utf8.ValidString(text) {
		e.normalized = true
		text = strings.ToValidUTF8(text, "\uFFFD")
		if len(text) > maxResultBytes {
			e.partial = true
			text = prefix(text, maxResultBytes)
		}
	}
	now := time.Now()
	s.expire(now)
	// Budget first, without evicting anything on a failed reservation.
	discard, used := 0, s.bytes
	for len(s.entries)-discard >= maxResults || used+len(text) > maxStoreBytes {
		victim := s.entries[discard]
		if victim.held {
			return entry{}
		}
		used -= len(victim.text)
		discard++
	}
	for range discard {
		s.dropFirst()
	}
	e.held = structured && s.deliveries > 0
	// A short slice can otherwise retain an arbitrarily large original buffer.
	e.text = strings.Clone(text)
	e.expires = now.Add(lifetime)
	s.entries = append(s.entries, e)
	s.bytes += len(text)
	s.schedule()
	return e
}

// PreviewAvailable checks whether a Truncate preview still refers to a
// complete result after allowing for an upcoming batch of FIFO insertions.
// This is a snapshot, not a pin. It never renews a result's lifetime.
func (s *Store) PreviewAvailable(preview string, pendingBytes, pendingResults int) bool {
	if pendingBytes < 0 || pendingBytes > maxStoreBytes || pendingResults < 0 || pendingResults >= maxResults {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire(time.Now())
	for i := len(s.entries) - 1; i >= 0; i-- {
		e := s.entries[i]
		pendingBytes += len(e.text)
		pendingResults++
		if pendingBytes > maxStoreBytes || pendingResults > maxResults {
			break
		}
		if e.partial || e.normalized || len(e.text) <= inlineBytes {
			continue
		}
		// Exclude both user-controlled ends. Only the host-generated
		// middle may establish a reference; do not parse notice wording.
		middle, ok := strings.CutPrefix(preview, prefix(e.text, previewBytes))
		if !ok {
			continue
		}
		tail := e.text[len(e.text)-previewBytes:]
		for !utf8.RuneStart(tail[0]) {
			tail = tail[1:]
		}
		middle, ok = strings.CutSuffix(middle, tail)
		if ok && strings.Contains(middle, e.ref) {
			return true
		}
	}
	return false
}

// Truncate returns the model-facing text and a separate one-line notice.
// Pass only final, permitted output (including any error detail), never
// unfiltered arguments, blocked calls or pre-redaction output.
func (s *Store) Truncate(raw string) (body, notice string) {
	body, notice, _ = s.TrackedPreview(raw)
	return body, notice
}

// LiveRefs is an expiry-checked snapshot. It cannot be used to read a result,
// pin it, or extend its lifetime.
func (s *Store) LiveRefs() map[string]bool {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire(time.Now())
	active := make(map[string]bool, len(s.entries))
	for _, e := range s.entries {
		active[e.ref] = true
	}
	return active
}

// TrackedPreview also returns the exact host-issued reference, independent
// of arbitrary content in either end of the preview.
func (s *Store) TrackedPreview(raw string) (body, notice, ref string) {
	if len(raw) <= inlineBytes {
		return raw, "", ""
	}
	head := prefix(raw, previewBytes)
	tail := raw[len(raw)-previewBytes:]
	for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
		tail = tail[1:]
	}
	omitted := len(raw) - len(head) - len(tail)
	notice = fmt.Sprintf("tool output truncated: %d of %d bytes elided", omitted, len(raw))
	hint := "result unavailable; use a narrower read-only query if possible; do not repeat side effects"
	if e := s.retain(raw, false); e.ref != "" {
		ref = e.ref
		start := len(head)
		if e.normalized {
			start = 0
			notice += "; invalid UTF-8 replaced"
		}
		if e.partial {
			notice += fmt.Sprintf("; only the first %d UTF-8 bytes retained", len(e.text))
		}
		hint = fmt.Sprintf("read_tool_result {\"ref\":%q,\"offset\":%d}", e.ref, start)
	}
	return strings.ToValidUTF8(head, "\uFFFD") + "\n\n[" + notice + "; " + hint + "]\n\n" +
		strings.ToValidUTF8(tail, "\uFFFD"), notice, ref
}

// ErrorSummary bounds the separate first-line status used by events and
// loop detection. It deliberately does not contain the random reference.
func ErrorSummary(message string) string {
	line, _, _ := strings.Cut(message, "\n")
	const limit = 1024
	summary := strings.ToValidUTF8(prefix(line, limit), "\uFFFD")
	if len(line) > limit || len(summary) > limit {
		return prefix(summary, limit-3) + "..."
	}
	return strings.Clone(summary)
}

// prefix rounds a byte limit down to a UTF-8 boundary. Bound backtracking
// too: malformed binary output can contain long runs of continuation bytes.
func prefix(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	end := limit
	for end > 0 && limit-end < utf8.UTFMax-1 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end]
}
