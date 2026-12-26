package agent

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/fileutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/promptprofile"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// The first message carries optional display metadata. Keeping both histories
// in the same atomic file prevents a crash from committing only one of them.
// Legacy JSONL readers still see ordinary provider messages on every line.
type savedMessage struct {
	provider.Message
	Display *displayState `json:"_orca_display,omitempty"`
	Usage   *sessionUsage `json:"_orca_usage,omitempty"`
}

type sessionVersion struct {
	path string
	sum  [sha256.Size]byte
}

// Serialize the check and rename across independent controllers, not just
// goroutines sharing a Session. Encoding the snapshot stays outside this lock.
var sessionPublishMu sync.Mutex

var ErrSessionConflict = errors.New("session changed on disk; original preserved")

type sessionRecoveryError struct {
	path string
	err  error
}

func (e *sessionRecoveryError) Error() string {
	return fmt.Sprintf("save session: original preserved; complete recovery copy at %s: %v", e.path, e.err)
}

func (e *sessionRecoveryError) Unwrap() error { return e.err }

// SessionConflictRecoveryPath distinguishes a fully written, synced snapshot
// from a bare version conflict (e.g. a stale attempt to clear a session).
func SessionConflictRecoveryPath(err error) string {
	var recovery *sessionRecoveryError
	if errors.As(err, &recovery) && errors.Is(recovery.err, ErrSessionConflict) {
		return recovery.path
	}
	return ""
}

func (s *Session) version() sessionVersion {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.disk
}

func (s *Session) SameDiskVersion(other *Session) bool {
	v := s.version()
	return v.path != "" && v == other.version()
}

func (s *Session) WasSavedAt(path string) bool {
	return s.version().path == filepath.Clean(path)
}

// BindCarriedSnapshot handles legacy History -> empty Session.Replace rebuilds.
// Only try at controller construction: retrying at save time could adopt a file
// created or edited after the rebuild. A mismatch leaves SaveSnapshot's normal
// conflict and recovery-copy path intact.
func (s *Session) BindCarriedSnapshot(path string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	carried := s.carried
	s.carried = false
	s.mu.Unlock()
	if !carried || path == "" {
		return
	}
	loaded, err := LoadSession(path)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.disk.path != "" || s.display != nil || !reflect.DeepEqual(s.usage, sessionUsage{}) ||
		!reflect.DeepEqual(s.Messages, loaded.Messages) {
		return
	}
	// Adopt the complete persisted timeline, including archived display rows,
	// instead of regenerating it from the reduced model context.
	s.disk, s.display, s.usage = loaded.disk, loaded.display, loaded.usage
}

// WithCurrentFile guards destructive rotation against a stale controller.
func (s *Session) WithCurrentFile(path string, fn func(string) error) error {
	if path == "" {
		return nil
	}
	if err := config.ValidateProfileDataPath(path); err != nil {
		return err
	}
	sessionPublishMu.Lock()
	defer sessionPublishMu.Unlock()
	if err := s.version().validate(path); err != nil {
		return err
	}
	return fn(path)
}

func (v sessionVersion) validate(path string) error {
	bound := v.path == filepath.Clean(path)
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		if bound {
			return ErrSessionConflict
		}
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	if !bound {
		return ErrSessionConflict
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if [sha256.Size]byte(h.Sum(nil)) != v.sum {
		return ErrSessionConflict
	}
	return nil
}

// Save atomically persists model context and visible conversation together.
func (s *Session) Save(path string) error {
	return s.save(path, false)
}

// SaveSnapshot also protects a newly allocated, previously absent path from
// an intervening creator. Explicit Save-as operations can choose a new target.
func (s *Session) SaveSnapshot(path string) error {
	return s.save(path, true)
}

func (s *Session) save(path string, snapshot bool) error {
	if err := config.ValidateProfileDataPath(path); err != nil {
		return err
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	if path == "" {
		return fmt.Errorf("empty session path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create session dir: %w", err)
	}
	// Write to a sibling tmp file then rename, so a crash mid-write can't
	// leave a partial JSONL that won't reload.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".session.*.tmp")
	if err != nil {
		return fmt.Errorf("create session tmp: %w", err)
	}
	tmpPath := tmp.Name()
	h := sha256.New()
	enc := json.NewEncoder(io.MultiWriter(tmp, h))
	s.mu.Lock()
	s.ensureDisplayLocked()
	msgs := append([]provider.Message(nil), s.Messages...)
	display := *s.display
	display.Entries = append([]DisplayEntry(nil), s.display.Entries...)
	display.ContextIDs = append([]string(nil), s.display.ContextIDs...)
	usage := s.cloneUsageLocked()
	s.mu.Unlock()
	for i, m := range msgs {
		record := savedMessage{Message: m}
		if i == 0 {
			record.Display = &display
			record.Usage = &usage
		}
		if err := enc.Encode(record); err != nil {
			tmp.Close()
			os.Remove(tmpPath)
			return fmt.Errorf("encode message: %w", err)
		}
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return err
	}
	// A failed rename must not fall back to truncating the only good copy.
	// Both files are siblings; report filter-driver/permission failures intact.
	base := s.version()
	var check func() error
	if snapshot || base.path == filepath.Clean(path) {
		check = func() error { return base.validate(path) }
	}
	sessionPublishMu.Lock()
	defer sessionPublishMu.Unlock()
	if err := fileutil.RenameReplaceChecked(tmpPath, path, check); err != nil {
		return &sessionRecoveryError{path: tmpPath, err: err}
	}
	s.mu.Lock()
	s.disk = sessionVersion{filepath.Clean(path), [sha256.Size]byte(h.Sum(nil))}
	s.mu.Unlock()
	return nil
}

// LoadSession reads a JSONL file written by Save into a fresh Session value.
// Missing files surface as os.IsNotExist so callers can fall through to a
// new session.
func LoadSession(path string) (*Session, error) {
	if err := config.ValidateProfileDataPath(path); err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	s := &Session{}
	// Decode a stream of JSON values rather than scanning lines: a single
	// message (e.g. a multi-MiB bash output) can exceed any line-buffer cap, and
	// Save's json.Encoder has no such limit — a Scanner here made sessions that
	// saved fine fail to reload.
	h := sha256.New()
	dec := json.NewDecoder(io.TeeReader(f, h))
	for {
		var m savedMessage
		if err := dec.Decode(&m); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("decode %s: %w", path, err)
		}
		if len(s.Messages) == 0 && m.Usage != nil {
			s.usage = *m.Usage
			s.usage.restoreReceiptOrder()
		}
		if len(s.Messages) == 0 && m.Display != nil {
			if m.Display.Version != 1 {
				return nil, fmt.Errorf("unsupported display history version %d", m.Display.Version)
			}
			s.display = m.Display
		}
		s.Messages = append(s.Messages, m.Message)
	}
	if s.display != nil && len(s.display.ContextIDs) != len(s.Messages) {
		return nil, fmt.Errorf("display history/context length mismatch")
	}
	s.disk = sessionVersion{filepath.Clean(path), [sha256.Size]byte(h.Sum(nil))}
	return s, nil
}

// Keep the recorded order authoritative, but account for each stored receipt
// exactly once even if the index is incomplete. Preserve the known latest ID.
func (u *sessionUsage) restoreReceiptOrder() {
	seen := make(map[string]bool, len(u.Requests))
	order := u.Order[:0]
	for _, id := range u.Order {
		if _, ok := u.Requests[id]; ok && !seen[id] {
			seen[id] = true
			order = append(order, id)
		}
	}
	var missing []string
	for id := range u.Requests {
		if !seen[id] {
			missing = append(missing, id)
		}
	}
	sort.Strings(missing)
	u.Order = append(missing, order...)
}

// SessionInfo summarises a saved session for the --resume picker: where it is on
// disk, when it was created/last active, the first user message as a preview, and
// a rough turn count.
type SessionInfo struct {
	Path           string
	CreatedAt      time.Time
	LastActivityAt time.Time
	ModTime        time.Time // compatibility alias for LastActivityAt
	Preview        string
	Turns          int
	Scope          string
	WorkspaceRoot  string
	TopicID        string
	TopicTitle     string
	Pinned         bool
}

// ListSessions returns every *.jsonl session under dir, most-recently-active
// first, each with a preview line so the picker can show something the user
// recognises. A missing directory is not an error — it just means there's
// nothing to resume yet.
func ListSessions(dir string) ([]SessionInfo, error) {
	if err := config.ValidateProfileDataPath(dir); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []SessionInfo
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".jsonl" {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		full := filepath.Join(dir, e.Name())
		preview, turns := previewSession(full)
		if turns == 0 {
			// Skip sessions that have never had user interaction — they are
			// empty conversations that should not appear in the history panel
			// or the resume picker.
			continue
		}
		createdAt := info.ModTime()
		lastActivityAt := info.ModTime()
		scope := "global"
		workspaceRoot := ""
		topicID := ""
		topicTitle := ""
		pinned := false
		if meta, ok, err := LoadBranchMeta(full); err == nil && ok {
			if !meta.CreatedAt.IsZero() {
				createdAt = meta.CreatedAt
			}
			if !meta.UpdatedAt.IsZero() {
				lastActivityAt = meta.UpdatedAt
			}
			scope = meta.DefaultScope()
			workspaceRoot = meta.WorkspaceRoot
			topicID = meta.TopicID
			topicTitle = meta.TopicTitle
			pinned = meta.Pinned
		}
		out = append(out, SessionInfo{
			Path:           full,
			CreatedAt:      createdAt,
			LastActivityAt: lastActivityAt,
			ModTime:        lastActivityAt,
			Preview:        preview,
			Turns:          turns,
			Scope:          scope,
			WorkspaceRoot:  workspaceRoot,
			TopicID:        topicID,
			TopicTitle:     topicTitle,
			Pinned:         pinned,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].LastActivityAt.Equal(out[j].LastActivityAt) {
			return out[i].Path < out[j].Path
		}
		return out[i].LastActivityAt.After(out[j].LastActivityAt)
	})
	return out, nil
}

// previewSession returns the first user message (truncated) and the number of
// user-role messages so the picker can show "5 turns · 'help me debug the…'".
// Errors are swallowed — a malformed file just shows up with an empty preview.
func previewSession(path string) (string, int) {
	if config.ValidateProfileDataPath(path) != nil {
		return "", 0
	}
	f, err := os.Open(path)
	if err != nil {
		return "", 0
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	first := ""
	turns := 0
	for {
		var record savedMessage
		if err := dec.Decode(&record); err != nil {
			break // EOF or a malformed tail — return the preview gathered so far
		}
		if record.Display != nil {
			for _, e := range record.Display.Entries {
				m := e.Message
				if e.Kind != "message" || m.Role != provider.RoleUser {
					continue
				}
				if _, steer := SteerDisplayText(m.Content); steer {
					continue
				}
				turns++
				if first == "" {
					first = strings.TrimSpace(e.DisplayText)
					if first == "" {
						first = previewUserText(m.Content)
					}
					if r := []rune(first); len(r) > 80 {
						first = string(r[:77]) + "…"
					}
				}
			}
			return first, turns
		}
		m := record.Message
		if m.Role == provider.RoleUser {
			turns++
			if first == "" {
				s := previewUserText(m.Content)
				if r := []rune(s); len(r) > 80 {
					s = string(r[:77]) + "…"
				}
				first = s
			}
		}
	}
	return first, turns
}

func previewUserText(content string) string {
	text := promptprofile.StripLegacyBlocks(HandoffTask(content))
	if strings.HasPrefix(text, "[Plan 模式：") {
		if _, rest, ok := strings.Cut(text, "]\n\n"); ok {
			text = promptprofile.StripLegacyBlocks(rest)
		}
	}
	return strings.TrimSpace(text)
}

// ContinueSessionPath returns where a conversation carried into a rebuilt
// controller (model switch, config change) should keep auto-saving: its existing
// file when it has one, so the continued session stays a single file instead of
// the old one being orphaned as an identical duplicate (#2807). A session with no
// file yet gets a fresh path; "" when persistence is disabled.
func ContinueSessionPath(prevPath, dir, model string) string {
	if prevPath != "" {
		return prevPath
	}
	if dir == "" {
		return ""
	}
	return NewSessionPath(dir, model)
}

// A timestamp, separator and .jsonl take 32 bytes. Keep the basename within
// 128 bytes so checkpoint, metadata and telemetry suffixes fit as well.
const sessionHintBytes = 96

func sessionModelHint(model string) string {
	if model == "" {
		return "session"
	}
	hint := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '-'
		}
		return r
	}, model)
	hint = strings.Trim(hint, " .")
	if hint == "" {
		hint = "session"
	} else if sessionDeviceName(hint) {
		hint = "_" + hint
	}
	if hint == model && len(hint) <= sessionHintBytes {
		return hint
	}

	// A lossy replacement or truncation must not give unrelated model IDs
	// the same hint (e.g. vendor/model, vendor:model and vendor-model).
	sum := sha256.Sum256([]byte(model))
	suffix := fmt.Sprintf("-%x", sum[:8])
	if end := sessionHintBytes - len(suffix); len(hint) > end {
		for !utf8.RuneStart(hint[end]) {
			end--
		}
		hint = hint[:end]
	}
	return hint + suffix
}

// Windows reserves device stems even with an extension or a superscript
// port number. Apply the same rule on all hosts for portable sessions.
func sessionDeviceName(name string) bool {
	stem, _, _ := strings.Cut(name, ".")
	stem = strings.ToUpper(strings.TrimRight(stem, " "))
	switch stem {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	if strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT") {
		port := stem[3:]
		return utf8.RuneCountInString(port) == 1 && strings.Contains("0123456789\u00b9\u00b2\u00b3", port)
	}
	return false
}

var sessionPathClock struct {
	sync.Mutex
	last int64
}

// NewSessionPath names only fresh sessions. Preserve the existing UTC layout
// while distinguishing allocations within one system clock tick.
func NewSessionPath(dir, model string) string {
	sessionPathClock.Lock()
	stamp := max(time.Now().UnixNano(), sessionPathClock.last+1)
	sessionPathClock.last = stamp
	sessionPathClock.Unlock()
	prefix := time.Unix(0, stamp).UTC().Format("20060102-150405.000000000")
	return filepath.Join(dir, prefix+"-"+sessionModelHint(model)+".jsonl")
}
