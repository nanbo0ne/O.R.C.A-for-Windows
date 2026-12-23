package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
)

// A missing provider must not make a transcript depend on the lifetime of its
// controller. Both the offline view and a later model selection use this pin.
// Never replace an invalid pin with a different branch, even in the same topic.
func recoverDesktopConversation(entry desktopTabEntry) (*agent.Session, string, error) {
	if qaEnabled() {
		return qaRecoverSession(entry)
	}
	loc := locationForTopic(entry.Scope, entry.WorkspaceRoot)
	if entry.SessionPath == "" && entry.TopicID != "" {
		entry.SessionPath, _ = loc.findSession(entry.TopicID)
	}
	if entry.SessionPath == "" {
		return nil, "", nil
	}
	if entry.TopicID == "" || loc.pinnedSession(entry.SessionPath, entry.TopicID) == "" {
		return nil, "", errors.New("cannot verify the original conversation; its history was not changed")
	}
	// A newly created draft can own a path before the first snapshot exists.
	if info, err := os.Lstat(entry.SessionPath); err == nil && !info.Mode().IsRegular() {
		return nil, "", errors.New("the conversation is not a regular file")
	}
	session, path, ok := loadPinnedTabSession(filepath.Dir(entry.SessionPath), entry.SessionPath)
	if !ok {
		return nil, "", errors.New("cannot open the original conversation; its history was not changed")
	}
	return session, path, nil
}

func (tab *WorkspaceTab) canSelectOfflineBranchLocked() bool {
	return tab.Ctrl == nil && tab.Ready && tab.modelUnavailable && tab.StartupErr != "" &&
		!tab.qaAwaitingModel && !tab.draft && tab.TopicID != "" && (tab.Scope == "global" || tab.Scope == "project")
}

// A new selection needs positive ownership, unlike recovery of a pre-existing
// pin which also accepts unsaved drafts and some legacy unbound sessions.
func readSelectedHistoryBranch(entry desktopTabEntry) ([]HistoryMessage, error) {
	invalid := errors.New("cannot verify the selected history branch")
	path := entry.SessionPath
	dir, name := filepath.Dir(path), filepath.Base(path)
	loc, valid := branchTopicLocation(agent.BranchMeta{Scope: entry.Scope, WorkspaceRoot: entry.WorkspaceRoot, TopicID: entry.TopicID})
	if !valid || !filepath.IsAbs(path) || filepath.Clean(path) != path || !historyFileName(name) || !loc.acceptsDir(dir, entry.TopicID) {
		return nil, invalid
	}
	if qaEnabled() && validateQATab(entry) != nil {
		return nil, invalid
	}
	if checked, _, err := validateSessionPath(dir, path); err != nil || checked != path {
		return nil, invalid
	}
	root, err := openHistoryDirectory(dir)
	if err != nil {
		return nil, invalid
	}
	defer root.Close()
	h := automationHistoryScope{dir: root}
	sidecar, ok := h.openFile(agent.BranchMetaPath(name))
	if !ok {
		return nil, invalid
	}
	defer sidecar.Close()
	metaInfo, err := sidecar.Stat()
	if err != nil {
		return nil, invalid
	}
	raw, err := io.ReadAll(sidecar)
	var meta agent.BranchMeta
	if err != nil || !decodeHistoryFields(raw, map[string]any{
		"id": &meta.ID, "scope": &meta.Scope, "workspace_root": &meta.WorkspaceRoot, "topic_id": &meta.TopicID,
	}, true) || meta.TopicID != entry.TopicID || meta.ID != agent.BranchID(path) {
		return nil, invalid
	}
	owner, valid := branchTopicLocation(meta)
	if !valid || !loc.same(owner) {
		return nil, invalid
	}
	file, ok := h.openFile(name)
	if !ok {
		return nil, invalid
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, invalid
	}
	session, loaded, err := recoverDesktopConversation(entry)
	if err != nil || session == nil || loaded != path {
		return nil, invalid
	}
	messages := displayRecoveredHistory(session, path)
	// The normal recovery loader opens by path. Reject a replacement of
	// either validated file while it was loading, before returning any rows.
	unchanged := func(name string, f *os.File, before os.FileInfo) bool {
		now, err := os.Lstat(name)
		return err == nil && !historyLink(now) && os.SameFile(before, now) && singleHistoryFile(f, now) &&
			before.Size() == now.Size() && before.ModTime().Equal(now.ModTime())
	}
	if !unchanged(path, file, info) || !unchanged(agent.BranchMetaPath(path), sidecar, metaInfo) {
		return nil, invalid
	}
	return messages, nil
}

func recoveredHistory(entry desktopTabEntry) []HistoryMessage {
	session, path, err := recoverDesktopConversation(entry)
	if err != nil || session == nil {
		return []HistoryMessage{}
	}
	return displayRecoveredHistory(session, path)
}

func displayRecoveredHistory(session *agent.Session, path string) []HistoryMessage {
	telemetry := loadTelemetry(path + ".telemetry.json")
	return displayHistoryMessages(session.DisplaySnapshot(), sessionDisplayResolver(filepath.Dir(path), path), telemetry.Turns, telemetry.RuntimeSwitches)
}
