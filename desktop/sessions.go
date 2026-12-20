package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/fileutil"
)

// errActiveSession is returned when a delete targets the session in use.
var errActiveSession = errors.New("can't delete the session you're in — start a new one first")

// sessions.go holds the desktop-only session-management state that the shared
// kernel doesn't model: custom display titles. A session on disk is just a JSONL
// transcript named by timestamp+model, with no title slot — so the history panel
// stores user-chosen names in a sidecar map (basename → title) next to the .jsonl
// files. The preview (first user message) is the default name; a title overrides
// it. Deleting a session also drops its title entry.

const sessionTitlesFile = ".titles.json"
const sessionDisplayFile = ".display.json"
const sessionTrashDir = ".trash"
const sessionTrashMetaFile = ".trash-meta.json"

// Serialize moves, restores and final-reference checks across desktop calls.
var sessionTrashMu sync.Mutex

func sessionTitlesPath(dir string) string  { return filepath.Join(dir, sessionTitlesFile) }
func sessionDisplayPath(dir string) string { return filepath.Join(dir, sessionDisplayFile) }
func sessionTrashPath(dir string) string   { return filepath.Join(dir, sessionTrashDir) }

func desktopSessionDir(root string) string {
	root = strings.TrimSpace(root)
	if root == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return config.SessionDir()
		}
		root = cwd
	}
	if dir := config.ProjectSessionDir(root); dir != "" {
		return dir
	}
	return config.SessionDir()
}

// loadSessionTitles reads the basename→title map (missing/corrupt → empty).
func loadSessionTitles(dir string) map[string]string {
	m := map[string]string{}
	if config.ValidateProfileDataPath(sessionTitlesPath(dir)) != nil {
		return m
	}
	b, err := os.ReadFile(sessionTitlesPath(dir))
	if err != nil {
		return m
	}
	_ = json.Unmarshal(b, &m)
	return m
}

// saveSessionTitles writes the map atomically (temp file + rename).
func saveSessionTitles(dir string, m map[string]string) error {
	if err := config.ValidateProfileDataPath(sessionTitlesPath(dir)); err != nil {
		return err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".titles.*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return err
	}
	return fileutil.ReplaceFile(tmpPath, sessionTitlesPath(dir))
}

// setSessionTitle sets (or, with an empty title, clears) a session's custom name.
func setSessionTitle(dir, sessionPath, title string) error {
	sessionPath, _, err := validateSessionPath(dir, sessionPath)
	if err != nil {
		return err
	}
	m := loadSessionTitles(dir)
	key := filepath.Base(sessionPath)
	if strings.TrimSpace(title) == "" {
		delete(m, key)
	} else {
		m[key] = strings.TrimSpace(title)
	}
	return saveSessionTitles(dir, m)
}

// deleteSessionFile moves a session's .jsonl and file sidecars into the local
// trash. Title/display sidecars stay in place so trash previews and restores can
// preserve the user's labels.
func deleteSessionFile(dir, sessionPath string) error {
	sessionPath, key, err := validateSessionPath(dir, sessionPath)
	if err != nil {
		return err
	}
	return trashSessionArtifacts(dir, sessionPath, key)
}

type trashedSessionMeta struct {
	Key           string `json:"key"`
	DeletedAt     int64  `json:"deletedAt"`
	BrowserDigest string `json:"browserDigest,omitempty"`
}

func trashSessionArtifacts(dir, sessionPath, key string) error {
	sessionTrashMu.Lock()
	defer sessionTrashMu.Unlock()
	return moveSessionToTrash(dir, sessionPath, key, "")
}

func moveSessionToTrash(dir, sessionPath, key, browserDigest string) error {
	if _, err := os.Stat(sessionPath); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	itemDir, err := newTrashItem(dir, key)
	if err != nil {
		return err
	}
	if err := movePathIfExists(sessionPath, filepath.Join(itemDir, key)); err != nil {
		return err
	}
	if err := movePathIfExists(sessionPath+".meta", filepath.Join(itemDir, key+".meta")); err != nil {
		return err
	}
	ckptName := strings.TrimSuffix(key, ".jsonl") + ".ckpt"
	if err := movePathIfExists(strings.TrimSuffix(sessionPath, ".jsonl")+".ckpt", filepath.Join(itemDir, ckptName)); err != nil {
		return err
	}
	if err := trashSubagentArtifacts(dir, sessionPath, itemDir); err != nil {
		return err
	}
	return saveTrashMeta(itemDir, key, browserDigest)
}

func newTrashItem(dir, key string) (string, error) {
	root := sessionTrashPath(dir)
	if !historyFileName(key) || config.ValidateProfileDataPath(root) != nil {
		return "", fmt.Errorf("invalid trash destination")
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	if info, err := os.Lstat(root); err != nil || !info.IsDir() || historyLink(info) {
		return "", fmt.Errorf("invalid trash directory")
	}
	itemDir := filepath.Join(root, key)
	return itemDir, os.Mkdir(itemDir, 0700)
}

func saveTrashMeta(itemDir, key, digest string) error {
	meta := trashedSessionMeta{Key: key, DeletedAt: time.Now().UnixMilli(), BrowserDigest: digest}
	b, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(itemDir, sessionTrashMetaFile), b, 0600)
}

func independentSessionPrefix() string {
	return config.WorkspaceSlug(filepath.Join(desktopConfigDir(), "independent-workspaces")) + "-"
}

// Independent tabs and their GlobalTopics entry disappear on trash. Discover
// only their deterministic session directories, never extending the ordinary
// history (or background cleanup) allowlist.
func (a *App) trashSessionDirs() []string {
	dirs := a.knownSessionDirs()
	base := config.MemoryUserDir()
	if base == "" {
		return dirs
	}
	projects := filepath.Join(base, "projects")
	root, err := openHistoryDirectory(projects)
	if err != nil {
		return dirs
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return dirs
	}
	prefix := independentSessionPrefix()
	seen := make(map[string]bool, len(dirs))
	for _, dir := range dirs {
		seen[dir] = true
	}
	for _, e := range entries {
		name, ok := strings.CutPrefix(e.Name(), prefix)
		if !ok || !e.IsDir() {
			continue
		}
		name, ok = strings.CutSuffix(name, "-workspace")
		if !ok || name == "" || sanitizeSessionComponent(name) != name {
			continue
		}
		dir := desktopSessionDir(independentWorkspaceRoot(name))
		if !sameHistoryPath(dir, filepath.Join(projects, e.Name(), "sessions")) || seen[dir] {
			continue
		}
		trash, err := openHistoryDirectory(sessionTrashPath(dir))
		if err == nil {
			trash.Close()
			dirs = append(dirs, dir)
			seen[dir] = true
		}
	}
	return dirs
}

func listTrashedSessionFiles(dir string) ([]string, error) {
	if err := config.ValidateProfileDataPath(sessionTrashPath(dir)); err != nil {
		return nil, err
	}
	root := sessionTrashPath(dir)
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, nil
		}
		return nil, err
	}
	paths := []string{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		key := e.Name()
		if filepath.Ext(key) != ".jsonl" || filepath.Base(key) != key {
			continue
		}
		path := filepath.Join(root, key, key)
		validPath, _, _, err := validateTrashedSessionPath(dir, path)
		if err != nil {
			continue
		}
		if info, err := os.Stat(validPath); err == nil && !info.IsDir() {
			paths = append(paths, validPath)
		}
	}
	return paths, nil
}

func readTrashMeta(path string) (trashedSessionMeta, error) {
	b, err := os.ReadFile(filepath.Join(filepath.Dir(path), sessionTrashMetaFile))
	if err != nil {
		return trashedSessionMeta{}, err
	}
	var meta trashedSessionMeta
	if err := json.Unmarshal(b, &meta); err != nil || meta.Key != filepath.Base(path) || meta.DeletedAt <= 0 {
		return trashedSessionMeta{}, fmt.Errorf("invalid trash item metadata")
	}
	return meta, nil
}

func trashedSessionInfo(path, title string) (SessionMeta, bool) {
	item, err := readTrashMeta(path)
	if err != nil {
		return SessionMeta{}, false
	}
	infos, err := agent.ListSessions(filepath.Dir(path))
	if err != nil {
		return SessionMeta{}, false
	}
	for _, info := range infos {
		if sameHistoryPath(info.Path, path) {
			return sessionMetaFromInfo(info, title, false, false, item.DeletedAt), true
		}
	}
	// The normal session picker deliberately hides zero-turn conversations.
	meta, ok, err := agent.LoadBranchMeta(path)
	if err != nil || !ok || meta.TopicID == "" {
		return SessionMeta{}, false
	}
	return sessionMetaFromInfo(agent.SessionInfo{
		Path: path, Scope: meta.Scope, WorkspaceRoot: meta.WorkspaceRoot,
		TopicID: meta.TopicID, TopicTitle: meta.TopicTitle,
		CreatedAt: meta.CreatedAt, LastActivityAt: meta.UpdatedAt,
	}, meta.TopicTitle, false, false, item.DeletedAt), true
}

func restoreTrashedSessionFile(dir, path string) error {
	trashPath, key, itemDir, err := validateTrashedSessionPath(dir, path)
	if err != nil {
		return err
	}
	if _, err := trashArtifacts(itemDir, key); err != nil {
		return err
	}
	target := filepath.Join(dir, key)
	if _, err := os.Stat(target); err == nil {
		return fmt.Errorf("session already exists: %s", key)
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := checkRestoreSubagentConflicts(dir, itemDir); err != nil {
		return err
	}
	if err := movePathIfExists(trashPath, target); err != nil {
		return err
	}
	if err := movePathIfExists(trashPath+".meta", target+".meta"); err != nil {
		return err
	}
	ckptName := strings.TrimSuffix(key, ".jsonl") + ".ckpt"
	if err := movePathIfExists(filepath.Join(itemDir, ckptName), filepath.Join(dir, ckptName)); err != nil {
		return err
	}
	if err := restoreSubagentArtifacts(dir, itemDir); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(itemDir, "subagents")); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Remove(filepath.Join(itemDir, sessionTrashMetaFile)); err != nil {
		return err
	}
	return os.Remove(itemDir)
}

// Never recursively remove a directory supplied by a caller. Only enumerate
// the files that moveSessionToTrash can put in this particular item.
func trashArtifacts(itemDir, key string) ([]string, error) {
	entries, err := os.ReadDir(itemDir)
	if err != nil {
		return nil, err
	}
	checkpoints := agent.BranchID(key) + ".ckpt"
	var files []string
	for _, entry := range entries {
		name := entry.Name()
		switch name {
		case key, key + ".meta", sessionTrashMetaFile:
			continue // Already validated; remove these last.
		case "subagents", checkpoints:
		default:
			return nil, fmt.Errorf("unrecognized trash artifact: %s", name)
		}
		if info, err := entry.Info(); err != nil || !info.IsDir() || historyLink(info) {
			return nil, fmt.Errorf("invalid trash artifact directory")
		}
		owned := map[string]bool{}
		if name == "subagents" {
			agents, err := agent.ListSubagentsByParent(itemDir, agent.BranchID(key))
			if err != nil {
				return nil, err
			}
			for _, a := range agents {
				owned[filepath.Base(a.SessionPath)] = true
				owned[filepath.Base(a.MetaPath)] = true
			}
		}
		children, err := os.ReadDir(filepath.Join(itemDir, name))
		if err != nil {
			return nil, err
		}
		for _, child := range children {
			info, err := child.Info()
			valid := owned[child.Name()]
			if name == checkpoints {
				turn, jsonFile := strings.CutSuffix(child.Name(), ".json")
				_, parseErr := strconv.ParseUint(strings.TrimPrefix(turn, "turn-"), 10, 64)
				valid = jsonFile && parseErr == nil
			}
			if err != nil || !info.Mode().IsRegular() || historyLink(info) || !valid {
				return nil, fmt.Errorf("invalid trash attachment")
			}
			files = append(files, filepath.Join(name, child.Name()))
		}
		files = append(files, name)
	}
	return append(files, key+".meta", key, sessionTrashMetaFile), nil
}

func purgeTrashedSessionFile(dir, path string) error {
	_, key, itemDir, err := validateTrashedSessionPath(dir, path)
	if err != nil {
		return err
	}
	files, err := trashArtifacts(itemDir, key)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(itemDir)
	if err != nil {
		return err
	}
	for _, name := range files {
		if err := root.Remove(name); err != nil && !os.IsNotExist(err) {
			root.Close()
			return err
		}
	}
	root.Close()
	if err := os.Remove(itemDir); err != nil {
		return err
	}
	if _, err := os.Lstat(filepath.Join(dir, key)); !os.IsNotExist(err) {
		return nil // A newer live session owns the basename now.
	}
	m := loadSessionTitles(dir)
	if _, ok := m[key]; ok {
		delete(m, key)
		if err := saveSessionTitles(dir, m); err != nil {
			return err
		}
	}
	if dm := loadSessionDisplays(dir); dm[key] != nil {
		delete(dm, key)
		if err := saveSessionDisplays(dir, dm); err != nil {
			return err
		}
	}
	return nil
}

func movePathIfExists(src, dst string) error {
	if _, err := os.Stat(src); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.Rename(src, dst)
}

func trashSubagentArtifacts(dir, sessionPath, itemDir string) error {
	artifacts, err := agent.ListSubagentsByParent(dir, agent.BranchID(sessionPath))
	if err != nil {
		return err
	}
	trashSubagentDir := filepath.Join(itemDir, "subagents")
	for _, artifact := range artifacts {
		if err := movePathIfExists(artifact.SessionPath, filepath.Join(trashSubagentDir, filepath.Base(artifact.SessionPath))); err != nil {
			return err
		}
		if err := movePathIfExists(artifact.MetaPath, filepath.Join(trashSubagentDir, filepath.Base(artifact.MetaPath))); err != nil {
			return err
		}
	}
	return nil
}

func checkRestoreSubagentConflicts(dir, itemDir string) error {
	trashSubagentDir := filepath.Join(itemDir, "subagents")
	entries, err := os.ReadDir(trashSubagentDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		target := filepath.Join(dir, "subagents", entry.Name())
		if _, err := os.Stat(target); err == nil {
			return fmt.Errorf("subagent artifact already exists: %s", entry.Name())
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func restoreSubagentArtifacts(dir, itemDir string) error {
	trashSubagentDir := filepath.Join(itemDir, "subagents")
	entries, err := os.ReadDir(trashSubagentDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if err := movePathIfExists(filepath.Join(trashSubagentDir, entry.Name()), filepath.Join(dir, "subagents", entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

func validateSessionPath(dir, sessionPath string) (string, string, error) {
	if strings.TrimSpace(sessionPath) == "" {
		return "", "", fmt.Errorf("empty session path")
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", "", err
	}
	path := sessionPath
	if !filepath.IsAbs(path) {
		path = filepath.Join(absDir, path)
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", "", err
	}
	if err := config.ValidateProfileDataPath(absPath); err != nil {
		return "", "", err
	}
	if filepath.Ext(absPath) != ".jsonl" {
		return "", "", fmt.Errorf("not a session file: %s", sessionPath)
	}
	rel, err := filepath.Rel(absDir, absPath)
	if err != nil || rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." || filepath.IsAbs(rel) {
		return "", "", fmt.Errorf("session path outside session dir: %s", sessionPath)
	}
	if info, err := os.Lstat(absPath); err == nil {
		if info.IsDir() {
			return "", "", fmt.Errorf("not a session file: %s", sessionPath)
		}
		realDir, dirErr := filepath.EvalSymlinks(absDir)
		if dirErr != nil {
			realDir = absDir
		}
		realPath, err := filepath.EvalSymlinks(absPath)
		if err != nil {
			// Some managed Windows environments deny symlink inspection even for
			// ordinary files. The lexical containment check above still applies;
			// keep the path usable when the OS refuses this optional probe.
			if errors.Is(err, os.ErrPermission) {
				realPath = absPath
			} else {
				return "", "", err
			}
		}
		rel, err := filepath.Rel(realDir, realPath)
		if err != nil || rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." || filepath.IsAbs(rel) {
			return "", "", fmt.Errorf("session path escapes session dir: %s", sessionPath)
		}
	} else if !os.IsNotExist(err) {
		return "", "", err
	}
	return absPath, filepath.Base(absPath), nil
}

func validateTrashedSessionPath(dir, sessionPath string) (string, string, string, error) {
	if err := config.ValidateProfileDataPath(sessionTrashPath(dir)); err != nil {
		return "", "", "", err
	}
	if strings.TrimSpace(sessionPath) == "" {
		return "", "", "", fmt.Errorf("empty session path")
	}
	root, err := filepath.Abs(sessionTrashPath(dir))
	if err != nil {
		return "", "", "", err
	}
	path := sessionPath
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", "", "", err
	}
	if filepath.Ext(absPath) != ".jsonl" {
		return "", "", "", fmt.Errorf("not a session file: %s", sessionPath)
	}
	if err := config.ValidateProfileDataPath(absPath); err != nil {
		return "", "", "", err
	}
	rel, err := filepath.Rel(root, absPath)
	if err != nil || rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." || filepath.IsAbs(rel) {
		return "", "", "", fmt.Errorf("session path outside trash dir: %s", sessionPath)
	}
	parts := strings.Split(rel, string(filepath.Separator))
	if len(parts) != 2 || parts[0] != parts[1] {
		return "", "", "", fmt.Errorf("invalid trash session path: %s", sessionPath)
	}
	if !historyFileName(parts[1]) {
		return "", "", "", fmt.Errorf("invalid trash item name")
	}
	for _, parent := range []string{dir, root, filepath.Dir(absPath)} {
		info, err := os.Lstat(parent)
		if err != nil || !info.IsDir() || historyLink(info) {
			return "", "", "", fmt.Errorf("invalid trash directory")
		}
	}
	for _, file := range []string{absPath, filepath.Join(filepath.Dir(absPath), sessionTrashMetaFile), agent.BranchMetaPath(absPath)} {
		info, err := os.Lstat(file)
		if os.IsNotExist(err) && file == agent.BranchMetaPath(absPath) {
			continue // Legacy transcripts can have no branch sidecar.
		}
		if err != nil || !info.Mode().IsRegular() || historyLink(info) {
			return "", "", "", fmt.Errorf("invalid trash artifact")
		}
	}
	if _, err := readTrashMeta(absPath); err != nil {
		return "", "", "", err
	}
	meta, ok, err := agent.LoadBranchMeta(absPath)
	if err != nil {
		return "", "", "", err
	}
	if strings.HasPrefix(filepath.Base(filepath.Dir(dir)), independentSessionPrefix()) &&
		(!ok || meta.Scope != "global" || meta.TopicID == "" || !sameHistoryPath(dir, desktopSessionDir(independentWorkspaceRoot(meta.TopicID)))) {
		return "", "", "", fmt.Errorf("independent trash item lacks a matching global topic")
	}
	if ok && meta.TopicID != "" {
		owner, valid := branchTopicLocation(meta)
		if !valid || !owner.acceptsDir(dir, meta.TopicID) {
			return "", "", "", fmt.Errorf("trash item does not belong to its session directory")
		}
	}
	return absPath, filepath.Base(absPath), filepath.Dir(absPath), nil
}

type sessionDisplayMap map[string]map[string]string

func messageDisplayKey(content string) string {
	sum := sha256.Sum256([]byte(content))
	return fmt.Sprintf("%x", sum[:])
}

func loadSessionDisplays(dir string) sessionDisplayMap {
	if config.ValidateProfileDataPath(sessionDisplayPath(dir)) != nil {
		return sessionDisplayMap{}
	}
	m := sessionDisplayMap{}
	b, err := os.ReadFile(sessionDisplayPath(dir))
	if err != nil {
		return m
	}
	_ = json.Unmarshal(b, &m)
	return m
}

func saveSessionDisplays(dir string, m sessionDisplayMap) error {
	if err := config.ValidateProfileDataPath(sessionDisplayPath(dir)); err != nil {
		return err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".display.*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return err
	}
	return fileutil.ReplaceFile(tmpPath, sessionDisplayPath(dir))
}

func recordSessionDisplay(dir, sessionPath, content, display string) error {
	if strings.TrimSpace(sessionPath) == "" || content == display || strings.TrimSpace(display) == "" {
		return nil
	}
	m := loadSessionDisplays(dir)
	key := filepath.Base(sessionPath)
	if m[key] == nil {
		m[key] = map[string]string{}
	}
	m[key][messageDisplayKey(content)] = display
	return saveSessionDisplays(dir, m)
}

// sessionDisplayResolver loads the sidecar once and returns a per-message
// resolver, so a transcript of N messages doesn't re-read .display.json N times.
func sessionDisplayResolver(dir, sessionPath string) func(content string) string {
	byHash := loadSessionDisplays(dir)[filepath.Base(sessionPath)]
	return func(content string) string {
		if byHash != nil {
			if display := byHash[messageDisplayKey(content)]; strings.TrimSpace(display) != "" {
				return display
			}
		}
		return control.StripComposePrefixes(content)
	}
}

func resolveSessionDisplay(dir, sessionPath, content string) string {
	return sessionDisplayResolver(dir, sessionPath)(content)
}
