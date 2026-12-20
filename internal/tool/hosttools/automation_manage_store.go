package hosttools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
)

var (
	errAutomationMissing  = errors.New("automation not found in this workspace")
	errAutomationConflict = errors.New("automation changed or is ambiguous; view it again")
	errAutomationStore    = errors.New("could not read the automation store")
	errAutomationSave     = errors.New("could not save the automation; no changes applied")
)

// Do not call ensureLoadedLocked here: its cold-start path launches scheduled
// work. A cold management call reads a detached snapshot and leaves loaded
// untouched, so normal startup still owns scheduling.
func (a automationAccess) manage(ctx context.Context, p permission.AutomationArgs, edit bool) (string, error) {
	if !sameAutomationWorkspace(a.workDir, a.workDir) {
		return "", errAutomationMissing
	}
	s := a.store
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	disk, err := readAutomationSnapshot(a.path())
	if err != nil {
		return "", err
	}
	current, err := disk.selectLocked(a, p.ID, edit)
	if err != nil {
		return "", err
	}
	if err := disk.encodeRow(); err != nil {
		return "", err
	}
	if edit {
		if disk.revision != p.Revision {
			return "", errAutomationConflict
		}
		next, err := editedAutomation(current, p)
		if err != nil {
			return "", err
		}
		if sameAutomationRecord(current, next) {
			return "", errors.New("automation_edit made no changes")
		}
		if err := disk.save(ctx, next); err != nil {
			return "", err
		}
		if s.loaded {
			// Never mutate a pointer that a previously cancelled worker may hold.
			s.items[p.ID] = &next
		}
		current = next
	}
	b, err := json.MarshalIndent(automationDetail(current, disk.revision), "", "  ")
	return string(b), err
}

func sameAutomationRecord(a, b automationItem) bool {
	left, errA := json.Marshal(a)
	right, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(left, right)
}

type automationSnapshot struct {
	path     string
	original []byte
	rows     []json.RawMessage
	byID     map[string]int
	index    int
	item     automationItem
	fields   map[string]json.RawMessage
	revision string
}

func readAutomationSnapshot(path string) (automationSnapshot, error) {
	snap := automationSnapshot{path: path, index: -1}
	if !filepath.IsAbs(path) {
		return snap, errAutomationStore
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return snap, errAutomationMissing
	}
	if err != nil || !info.Mode().IsRegular() {
		return snap, errAutomationStore
	}
	snap.original, err = os.ReadFile(path)
	if err != nil || !utf8.Valid(snap.original) || json.Unmarshal(snap.original, &snap.rows) != nil {
		return snap, errAutomationStore
	}
	snap.byID = make(map[string]int, len(snap.rows))
	for i, raw := range snap.rows {
		var key struct{ ID string }
		if json.Unmarshal(raw, &key) != nil || !permission.ValidAutomationID(key.ID) {
			continue
		}
		if _, exists := snap.byID[key.ID]; exists {
			snap.byID[key.ID] = -1
		} else {
			snap.byID[key.ID] = i
		}
	}
	return snap, nil
}

// Caller holds a.store.mu. Never infer ownership from a default workspace,
// a parent directory, or an ID alone. Old records without workDir remain
// available through the desktop's separate, user-operated global APIs.
func (s *automationSnapshot) selectLocked(a automationAccess, id string, write bool) (automationItem, error) {
	index, exists := s.byID[id]
	live := a.store.items[id]
	if !exists || a.store.loaded && (live == nil || live.ID != id || !sameAutomationWorkspace(a.workDir, live.WorkDir)) {
		return automationItem{}, errAutomationMissing
	}
	if index < 0 {
		return automationItem{}, errAutomationConflict
	}
	raw := s.rows[index]
	var item automationItem
	if json.Unmarshal(raw, &item) != nil || !sameAutomationWorkspace(a.workDir, item.WorkDir) {
		return automationItem{}, errAutomationMissing
	}
	fields, err := automationRecordFields(raw)
	if err != nil || fields["workDir"] == nil {
		return automationItem{}, errAutomationConflict
	}
	s.index, s.item, s.fields = index, item, fields
	if a.store.loaded {
		// Startup can normalize active jobs; prefer live status on reads.
		// A write must never apply to a stale or reassigned ID.
		if (write || live.Status == "paused") && !sameAutomationRecord(*live, item) {
			return automationItem{}, errAutomationConflict
		}
		return *live, nil
	}
	return item, nil
}

// Bind the revision to every persisted field, including source metadata
// unknown to this version of the desktop. Formatting and row order can vary.
func (s *automationSnapshot) encodeRow() error {
	row, err := json.Marshal(s.fields)
	if err != nil {
		return errAutomationStore
	}
	s.rows[s.index] = row
	s.revision = fmt.Sprintf("%x", sha256.Sum256(row))
	return nil
}

// A field with a case alias could override a newly written canonical field
// on the next json.Unmarshal. Do not rewrite such a record.
func automationRecordFields(raw json.RawMessage) (map[string]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if first, _ := d.Token(); first != json.Delim('{') {
		return nil, errAutomationConflict
	}
	fields := make(map[string]json.RawMessage)
	seen := make(map[string]bool)
	for d.More() {
		token, _ := d.Token()
		key, _ := token.(string)
		lower := strings.ToLower(key)
		var v json.RawMessage
		if seen[lower] || d.Decode(&v) != nil {
			return nil, errAutomationConflict
		}
		switch lower {
		case "id", "status", "label", "interval_seconds", "daily_time", "weekly_day", "weekly_time":
			if key != lower {
				return nil, errAutomationConflict
			}
		case "workdir", "nextrunat":
			if key != "workDir" && key != "nextRunAt" {
				return nil, errAutomationConflict
			}
		case "work_dir":
			return nil, errAutomationConflict
		}
		seen[lower] = true
		fields[key] = v
	}
	return fields, nil
}

func (s *automationSnapshot) save(ctx context.Context, next automationItem) error {
	// Retain unrecognized metadata and other workspaces' records verbatim as
	// JSON values. Do not serialize a stale in-memory copy of the whole store.
	if next.Label != s.item.Label {
		s.fields["label"], _ = json.Marshal(next.Label)
	}
	if next.IntervalSeconds != s.item.IntervalSeconds {
		s.fields["interval_seconds"], _ = json.Marshal(next.IntervalSeconds)
	}
	if next.DailyTime != s.item.DailyTime {
		s.fields["daily_time"], _ = json.Marshal(next.DailyTime)
	}
	if next.WeeklyDay != s.item.WeeklyDay {
		s.fields["weekly_day"], _ = json.Marshal(next.WeeklyDay)
	}
	if next.WeeklyTime != s.item.WeeklyTime {
		s.fields["weekly_time"], _ = json.Marshal(next.WeeklyTime)
	}
	return s.commit(ctx, next)
}

func (s *automationSnapshot) commit(ctx context.Context, next automationItem) error {
	if err := s.encodeRow(); err != nil {
		return err
	}
	var roundTrip automationItem
	if json.Unmarshal(s.rows[s.index], &roundTrip) != nil || !sameAutomationRecord(roundTrip, next) {
		return errAutomationSave
	}
	data, err := json.MarshalIndent(s.rows, "", "  ")
	if err != nil {
		return errAutomationSave
	}
	return replaceAutomationSnapshot(ctx, s.path, s.original, data)
}

// A failed overwrite must leave the old file and the live registry intact.
// Never fall back to a truncating write if Windows refuses the rename.
func replaceAutomationSnapshot(ctx context.Context, path string, before, after []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".automation-edit-*")
	if err != nil {
		return errAutomationSave
	}
	name := tmp.Name()
	defer func() {
		if name != "" {
			_ = os.Remove(name)
		}
	}()
	if _, err = tmp.Write(after); err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err != nil || closeErr != nil {
		return errAutomationSave
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o222 == 0 {
		return errAutomationSave
	}
	current, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(current, before) {
		return errAutomationConflict
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return errAutomationSave
	}
	name = ""
	return nil
}
