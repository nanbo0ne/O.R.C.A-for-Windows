package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

// Old unindexed forks are invisible to the normal legacy-topic migration.
// Only an exact saved pin with a verifiable main-topic parent is recoverable.
// Do not search for orphan transcripts or retag anything in the source tree.
func recoverPinnedAutomationFork(entry *desktopTabEntry, mainID string) error {
	path, id := entry.SessionPath, entry.TopicID
	root := config.BotWorkspaceDir()
	dir := config.ProjectSessionDir(root)
	if path == "" || !sameHistoryPath(filepath.Dir(path), dir) {
		return nil
	}
	invalid := errors.New("cannot verify the original Orca fork; original pin preserved")
	if mainID == "" || id == "" || id == mainID || id != sanitizeSessionComponent(id) ||
		!filepath.IsLocal(id) || !historyFileName(filepath.Base(path)) || filepath.Clean(path) != filepath.FromSlash(path) ||
		!sameHistoryPath(entry.WorkspaceRoot, root) {
		return invalid
	}
	d, err := openHistoryDirectory(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	h := automationHistoryScope{dir: d, workspace: root, topic: mainID}
	f, ok := h.openFile(agent.BranchMetaPath(filepath.Base(path)))
	if !ok {
		return invalid
	}
	raw, err := io.ReadAll(f)
	f.Close()
	var meta agent.BranchMeta
	if err != nil || !decodeHistoryFields(raw, map[string]any{
		"id": &meta.ID, "parent_id": &meta.ParentID, "scope": &meta.Scope,
		"workspace_root": &meta.WorkspaceRoot, "topic_id": &meta.TopicID, "topic_title": &meta.TopicTitle,
		"fork_turn": &meta.ForkTurn, "fork_message_index": &meta.ForkMessageIndex,
		"created_at": &meta.CreatedAt, "updated_at": &meta.UpdatedAt, "name": &meta.Name, "pinned": &meta.Pinned,
	}, true) || meta.TopicID != id || meta.ID != agent.BranchID(path) {
		return invalid
	}
	destRoot := independentWorkspaceRoot(id)
	if meta.Scope == "global" && sameHistoryPath(meta.WorkspaceRoot, destRoot) {
		// Already handled by migrateLegacyAutomationTopicsToGlobal.
		return nil
	}
	parent := meta.ParentID + ".jsonl"
	if meta.Scope != scopeAutomation || !sameHistoryPath(meta.WorkspaceRoot, root) ||
		!historyFileName(parent) || meta.ForkTurn < 0 || meta.ForkMessageIndex < 0 {
		return invalid
	}
	if _, ok := h.metadata(parent); !ok {
		return invalid
	}
	dest := filepath.Join(desktopSessionDir(destRoot), filepath.Base(path))
	if stringSliceHas(loadProjectsFile().GlobalTopics, id) || loadTopicTitle("", id) != "" {
		return errors.New("Orca fork topic already exists; original pin preserved")
	}
	for _, target := range []string{filepath.Dir(destRoot), filepath.Dir(dest)} {
		if _, err := os.Lstat(target); !os.IsNotExist(err) {
			return errors.New("Orca fork destination is occupied; original pin preserved")
		}
	}
	source, ok := h.openFile(filepath.Base(path))
	if !ok {
		return invalid
	}
	defer source.Close()
	s, err := agent.LoadSession(path)
	if err != nil || len(s.Messages) != meta.ForkMessageIndex {
		return invalid
	}
	pinned, pinErr := source.Stat()
	current, statErr := os.Lstat(path)
	if pinErr != nil || statErr != nil || !os.SameFile(pinned, current) || historyLink(current) {
		return invalid
	}
	if meta.TopicTitle == "" {
		meta.TopicTitle = forkTopicTitle(automationMainTopicTitle)
	}
	if err := saveAutomationFork(s, root, dest, meta); err != nil {
		return fmt.Errorf("recover Orca fork (original preserved): %w", err)
	}
	entry.WorkspaceRoot, entry.SessionPath = destRoot, dest
	return nil
}
