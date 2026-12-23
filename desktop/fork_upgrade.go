package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// Controller.ForkSession snapshots the parent and creates a sibling in its
// session directory. Neither write belongs in the fixed automation workspace.
func (a *App) forkAutomationPrefix(parent *WorkspaceTab, state tabReplacement, root string, turn int, child *WorkspaceTab) error {
	ctrl := state.ctrl
	if !sameHistoryPath(root, config.BotWorkspaceDir()) || !sameHistoryPath(filepath.Dir(state.path), ctrl.SessionDir()) ||
		!historyFileName(filepath.Base(state.path)) || !ctrl.CheckpointHasBoundary(turn) {
		return fmt.Errorf("fork unavailable for turn %d", turn)
	}
	snapshot := ctrl.SessionWithContext(ctrl.History())
	boundary, err := forkCheckpointBoundary(ctrl, state.path, turn, snapshot.ContextEpoch())
	if err != nil {
		return err
	}
	if boundary < 0 || boundary > len(snapshot.Messages) || snapshot.ConversationID() != state.session {
		return errors.New("fork checkpoint no longer matches the conversation")
	}
	prefix := snapshot.ClonePrefix(boundary)
	if err := a.validateTabReplacement(parent, state); err != nil {
		return err
	}
	meta := agent.BranchMeta{
		TopicID: child.TopicID, TopicTitle: child.TopicTitle,
		ParentID: agent.BranchID(state.path), ForkTurn: turn, ForkMessageIndex: boundary,
	}
	child.WorkspaceRoot = independentWorkspaceRoot(meta.TopicID)
	child.SessionPath = agent.NewSessionPath(desktopSessionDir(child.WorkspaceRoot), ctrl.Label())
	return saveAutomationFork(prefix, root, child.SessionPath, meta)
}

// CheckpointHasBoundary checks the live epoch but the picker doesn't expose
// the index. Read only the selected checkpoint and match its live timestamp.
func forkCheckpointBoundary(ctrl *control.Controller, path string, turn int, epoch uint64) (int, error) {
	dir, err := openHistoryDirectory(strings.TrimSuffix(path, ".jsonl") + ".ckpt")
	if err != nil {
		return 0, err
	}
	defer dir.Close()
	scope := automationHistoryScope{dir: dir}
	file, ok := scope.openFile(fmt.Sprintf("turn-%d.json", turn))
	if !ok {
		return 0, errors.New("fork checkpoint unavailable")
	}
	defer file.Close()
	var cp struct {
		Turn         int
		Time         time.Time
		MsgIndex     *int
		ContextEpoch uint64
	}
	if err := json.NewDecoder(file).Decode(&cp); err != nil {
		return 0, err
	}
	for _, live := range ctrl.Checkpoints() {
		if live.Turn == turn && cp.Turn == turn && cp.Time.Equal(live.Time) && cp.ContextEpoch == epoch && cp.MsgIndex != nil {
			return *cp.MsgIndex, nil
		}
	}
	return 0, errors.New("fork checkpoint changed; reopen the conversation and try again")
}

func saveAutomationFork(s *agent.Session, sourceRoot, path string, meta agent.BranchMeta) error {
	// Clear the entire host slot in both histories, keeping indexes stable.
	// Resume supplies the ordinary controller's own prompt, if it has one.
	if len(s.Messages) > 0 && s.Messages[0].Role == provider.RoleSystem {
		s.Replace(withFreshSystemPrompt(s.Messages, ""))
	}
	// A failed preflight must not reserve the destination. A later restart
	// can then recover the same pin after a missing attachment is restored.
	checked := make(map[string]bool)
	var invalid bool
	s.RelocateImages(func(ref string) string {
		if !invalid && !checked[ref] {
			invalid = !ownedForkAttachment(sourceRoot, ref)
			checked[ref] = true
		}
		return ref
	})
	if invalid {
		return errors.New("cannot verify the original Orca fork attachment")
	}
	root := independentWorkspaceRoot(meta.TopicID)
	if !sameHistoryPath(filepath.Dir(path), config.ProjectSessionDir(root)) {
		return errors.New("independent fork session directory unavailable")
	}
	if err := createForkDirectory(root); err != nil {
		return err
	}
	if err := createForkDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	if err := copyForkAttachments(s, sourceRoot, root); err != nil {
		return err
	}
	if err := s.SaveSnapshot(path); err != nil {
		return err
	}
	meta.Scope, meta.WorkspaceRoot = "global", root
	if err := agent.SaveBranchMetaPreserveUpdated(path, meta); err != nil {
		return err
	}
	// A portable tab without a configured provider won't reach controller
	// installation, so publish the independent topic before opening the tab.
	return ensureTopicIndexed("global", root, meta.TopicID, meta.TopicTitle, topicTitleSourceManual)
}

// Create only fresh destinations, via an unredirected parent inside the
// profile. A junction to a sibling workspace must never receive a fork.
func createForkDirectory(dir string) error {
	parent := filepath.Dir(dir)
	if _, err := os.Lstat(parent); os.IsNotExist(err) && parent != dir {
		if err := createForkDirectory(parent); err != nil && !os.IsExist(err) {
			return err
		}
	}
	d, err := openHistoryDirectory(parent)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Mkdir(filepath.Base(dir), 0700)
}

func copyForkAttachments(s *agent.Session, sourceRoot, root string) error {
	copied := map[string]string{}
	var attachmentErr error
	s.RelocateImages(func(path string) string {
		if attachmentErr != nil {
			return path
		}
		if next, ok := copied[path]; ok {
			return next
		}
		next, err := control.CopyWorkspaceImage(path, sourceRoot, root)
		if err != nil {
			attachmentErr = fmt.Errorf("copy fork attachment %s: %w", path, err)
			return path
		}
		copied[path] = next
		return next
	})
	return attachmentErr
}

// A persisted image path is not authority to import arbitrary files on
// startup. Only accept the flat attachment namespace, including its old name.
func ownedForkAttachment(root, path string) bool {
	rel := filepath.FromSlash(path)
	if !filepath.IsLocal(rel) || filepath.Clean(rel) != rel || strings.ContainsAny(filepath.Base(rel), ":\\") {
		return false
	}
	dir := filepath.Dir(rel)
	if dir != filepath.Join(".orca", "attachments") && dir != filepath.Join(".deepseek-orca", "attachments") {
		return false
	}
	d, err := openHistoryDirectory(filepath.Join(root, dir))
	if err != nil {
		return false
	}
	defer d.Close()
	scope := automationHistoryScope{dir: d}
	f, ok := scope.openFile(filepath.Base(rel))
	if !ok {
		return false
	}
	f.Close()
	return true
}
