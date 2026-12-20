package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

var errAutomationHistoryScope = errors.New("automation history is unavailable for this conversation")

// Unlike the desktop picker, a model query must be bound to a specific
// current segment. Never fall back to the global or working directory.
type automationHistoryScope struct {
	dir       *os.Root
	workspace string
	topic     string
	current   string
	created   time.Time
}

func (t automationHistoryTool) openHistory() (*automationHistoryScope, error) {
	if t.currentPath == nil || t.topicID == "" || strings.TrimSpace(t.topicID) != t.topicID {
		return nil, errAutomationHistoryScope
	}
	current := t.currentPath()
	workspace := config.BotWorkspaceDir()
	dir := config.ProjectSessionDir(workspace)
	if !filepath.IsAbs(workspace) || !filepath.IsAbs(dir) || !filepath.IsAbs(current) ||
		filepath.FromSlash(current) != filepath.Clean(current) || !sameHistoryPath(filepath.Dir(current), dir) ||
		!historyFileName(filepath.Base(current)) {
		return nil, errAutomationHistoryScope
	}
	root, err := openHistoryDirectory(dir)
	if err != nil {
		return nil, errAutomationHistoryScope
	}
	h := &automationHistoryScope{dir: root, workspace: workspace, topic: t.topicID, current: current}
	meta, ok := h.currentMetadata()
	if !ok {
		root.Close()
		return nil, errAutomationHistoryScope
	}
	h.created = meta.CreatedAt
	return h, nil
}

func (h *automationHistoryScope) currentMetadata() (agent.BranchMeta, bool) {
	name := filepath.Base(h.current)
	meta, ok := h.metadata(name)
	if !ok {
		return meta, false
	}
	// A new segment can have metadata before its first saved message.
	if _, err := h.dir.Lstat(name); errors.Is(err, os.ErrNotExist) {
		if meta.CreatedAt.IsZero() {
			meta.CreatedAt = meta.UpdatedAt
		}
		return meta, true
	}
	f, ok := h.openFile(name)
	if !ok {
		return meta, false
	}
	defer f.Close()
	if meta.CreatedAt.IsZero() {
		info, err := f.Stat()
		if err != nil {
			return meta, false
		}
		meta.CreatedAt = info.ModTime()
	}
	return meta, true
}

func (h *automationHistoryScope) stillCurrent(path string) bool {
	if path != h.current {
		return false
	}
	meta, ok := h.currentMetadata()
	return ok && meta.CreatedAt.Equal(h.created)
}

func sameHistoryPath(a, b string) bool {
	rel, err := filepath.Rel(a, b)
	return err == nil && rel == "."
}

func historyFileName(name string) bool {
	return filepath.IsLocal(name) && filepath.Base(name) == name && !strings.ContainsAny(name, ":\\") &&
		strings.EqualFold(filepath.Ext(name), ".jsonl") && agent.BranchID(name) != ""
}

// Pin the configured profile, then each directory below it. OpenRoot alone
// permits a link to a sibling project within the same profile.
func openHistoryDirectory(dir string) (*os.Root, error) {
	profile, err := config.ProfileConfigDir()
	if err != nil || !filepath.IsAbs(profile) || config.ValidateProfileDataPath(dir) != nil {
		return nil, errAutomationHistoryScope
	}
	rel, err := filepath.Rel(profile, dir)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return nil, errAutomationHistoryScope
	}
	root, err := os.OpenRoot(profile)
	if err != nil {
		return nil, err
	}
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		before, err := root.Lstat(part)
		if err != nil || !before.IsDir() || historyLink(before) {
			root.Close()
			return nil, errAutomationHistoryScope
		}
		child, err := root.OpenRoot(part)
		root.Close()
		if err != nil {
			return nil, err
		}
		after, err := child.Stat(".")
		if err != nil || !os.SameFile(before, after) || historyLink(after) {
			child.Close()
			return nil, errAutomationHistoryScope
		}
		root = child
	}
	return root, nil
}

func (h *automationHistoryScope) openFile(name string) (*os.File, bool) {
	before, err := h.dir.Lstat(name)
	if err != nil || !before.Mode().IsRegular() || historyLink(before) {
		return nil, false
	}
	f, err := h.dir.Open(name)
	if err != nil {
		return nil, false
	}
	after, err := f.Stat()
	if err != nil || !os.SameFile(before, after) || !after.Mode().IsRegular() || !singleHistoryFile(f, after) {
		f.Close()
		return nil, false
	}
	return f, true
}

// Do not let encoding/json silently resolve duplicate ownership fields or
// turn a malformed filter into an unfiltered search. Metadata can carry
// additional fields from newer versions; tool arguments cannot.
func decodeHistoryFields(raw []byte, fields map[string]any, metadata bool) bool {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if first, _ := d.Token(); first != json.Delim('{') {
		return false
	}
	for d.More() {
		token, _ := d.Token()
		key, _ := token.(string)
		dst, known := fields[strings.ToLower(key)]
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return false
		}
		if !known && metadata {
			continue
		}
		if dst == nil || key != strings.ToLower(key) || string(value) == "null" || json.Unmarshal(value, dst) != nil {
			return false
		}
		fields[key] = nil
	}
	return true
}

func (h *automationHistoryScope) metadata(name string) (agent.BranchMeta, bool) {
	var m agent.BranchMeta
	f, ok := h.openFile(agent.BranchMetaPath(name))
	if !ok {
		return m, false
	}
	defer f.Close()
	raw, err := io.ReadAll(f)
	if err != nil || !decodeHistoryFields(raw, map[string]any{
		"id": &m.ID, "scope": &m.Scope, "workspace_root": &m.WorkspaceRoot,
		"topic_id": &m.TopicID, "created_at": &m.CreatedAt, "updated_at": &m.UpdatedAt,
	}, true) {
		return m, false
	}
	// Session directory slugs are not unique. Both desktop and bot writers
	// have stored the root since the automation scope was introduced.
	return m, m.Scope == scopeAutomation && m.TopicID == h.topic &&
		(m.ID == "" || (filepath.Base(m.ID) == m.ID && sameHistoryPath(m.ID, agent.BranchID(name)))) &&
		filepath.IsAbs(m.WorkspaceRoot) && sameHistoryPath(m.WorkspaceRoot, h.workspace) &&
		strings.TrimRight(filepath.FromSlash(m.WorkspaceRoot), string(filepath.Separator)) == filepath.Clean(m.WorkspaceRoot)
}

func (h *automationHistoryScope) earlierSegments(ctx context.Context) ([]automationSegment, error) {
	d, err := h.dir.Open(".")
	if err != nil {
		return nil, errAutomationHistoryScope
	}
	entries, err := d.ReadDir(-1)
	d.Close()
	if err != nil {
		return nil, errAutomationHistoryScope
	}
	var segments []automationSegment
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := entry.Name()
		if !entry.Type().IsRegular() || !historyFileName(name) || sameHistoryPath(name, filepath.Base(h.current)) {
			continue
		}
		meta, ok := h.metadata(name)
		if !ok {
			continue
		}
		info, err := h.dir.Lstat(name)
		if err != nil || !info.Mode().IsRegular() || historyLink(info) {
			continue
		}
		if meta.CreatedAt.IsZero() {
			meta.CreatedAt = info.ModTime()
		}
		if !h.created.IsZero() && meta.CreatedAt.After(h.created) {
			continue
		}
		if meta.UpdatedAt.IsZero() {
			meta.UpdatedAt = info.ModTime()
		}
		segments = append(segments, automationSegment{Path: name, CreatedAt: meta.CreatedAt, UpdatedAt: meta.UpdatedAt, info: info})
	}
	sortAutomationSegments(segments)
	return segments, nil
}

func (s automationSegment) unchanged(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && os.SameFile(s.info, info) && s.info.Size() == info.Size() &&
		s.info.ModTime().Equal(info.ModTime()) && singleHistoryFile(f, info)
}

// Decode from the verified handle, not a path reopened by LoadSession.
// Legacy messages have no display state; current files carry it on row one.
func (h *automationHistoryScope) messages(ctx context.Context, segment automationSegment) []provider.Message {
	f, ok := h.openFile(segment.Path)
	if !ok {
		return nil
	}
	defer f.Close()
	before, ok := h.metadata(segment.Path)
	if !ok || !segment.unchanged(f) || (!before.CreatedAt.IsZero() && !before.CreatedAt.Equal(segment.CreatedAt)) {
		return nil
	}
	var messages []provider.Message
	expected := -1
	dec := json.NewDecoder(f)
	for {
		if ctx.Err() != nil {
			return nil
		}
		var row struct {
			provider.Message
			Display *struct {
				Version    int      `json:"version"`
				ContextIDs []string `json:"contextIds"`
			} `json:"_orca_display"`
		}
		if err := dec.Decode(&row); err == io.EOF {
			break
		} else if err != nil {
			return nil
		}
		if len(messages) == 0 && row.Display != nil {
			if row.Display.Version != 1 {
				return nil
			}
			expected = len(row.Display.ContextIDs)
		}
		messages = append(messages, row.Message)
	}
	if expected >= 0 && expected != len(messages) {
		return nil
	}
	after, ok := h.metadata(segment.Path)
	if !ok || !after.CreatedAt.Equal(before.CreatedAt) || !segment.unchanged(f) {
		return nil
	}
	return messages
}
