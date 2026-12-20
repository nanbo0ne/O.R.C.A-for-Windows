package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

// Keep a normal, zero-message session in the trash, not a fabricated chat
// turn or a second copy of the browser's URLs. Restoring reuses the existing
// topic index and the original browser storage identity.
func (loc topicLocation) trashBrowserOnly(id, digest string) error {
	dir := loc.sessionDirs(id)[0]
	key := filepath.Base(agent.NewSessionPath(dir, "browser"))
	itemDir, err := newTrashItem(dir, key)
	if err != nil {
		return err
	}
	path := filepath.Join(itemDir, key)
	now := time.Now()
	meta := agent.BranchMeta{
		TopicID: id, TopicTitle: topicTitleForTab(loc.scope, loc.root, id),
		Scope: loc.scope, WorkspaceRoot: loc.root, CreatedAt: now, UpdatedAt: now,
	}
	if err := agent.SaveBranchMeta(path, meta); err != nil {
		return err
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		return err
	}
	return saveTrashMeta(itemDir, key, digest)
}

func (s *browserService) trashMetadata(loc topicLocation, id string) (string, bool, error) {
	if s == nil || id == "" || (loc.scope != "project" && loc.scope != "global") {
		return "", false, nil
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	key := browserStorageKey("", id, loc.scope, loc.root)
	return s.topicMetadataDigest(key, browserProfileKey(key, loc.scope, loc.root))
}

// Caller holds persistMu. Never accept the legacy runtime-owner namespace.
func (s *browserService) topicMetadataDigest(key, profile string) (string, bool, error) {
	path := s.metadataPath(key)
	for _, dir := range []string{s.root, filepath.Dir(path)} {
		info, err := os.Lstat(dir)
		if os.IsNotExist(err) {
			return "", false, nil
		}
		if err != nil || !info.IsDir() || historyLink(info) {
			return "", false, fmt.Errorf("invalid browser metadata directory")
		}
	}
	saved, err := s.readMetadata("", key, profile)
	if err != nil || saved.Version != 2 {
		return "", false, err
	}
	// Hash the exact bytes: a newer writer may add fields unknown to us.
	f, err := os.Open(path)
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	h := sha256.New()
	if n, err := io.Copy(h, io.LimitReader(f, browserMetadataLimit+1)); err != nil || n > browserMetadataLimit {
		return "", false, fmt.Errorf("could not verify browser metadata")
	}
	return fmt.Sprintf("%x", h.Sum(nil)), len(saved.Tabs) != 0, nil
}

// Only an explicit permanent deletion can retire a browser snapshot. Older
// trash items without a binding cannot prove which browser revision they held.
func (a *App) purgeIndexedSession(dir, path string) error {
	sessionTrashMu.Lock()
	defer sessionTrashMu.Unlock()
	if _, _, _, err := validateTrashedSessionPath(dir, path); err != nil {
		return err
	}
	item, err := readTrashMeta(path)
	if err != nil {
		return err
	}
	meta, ok, err := agent.LoadBranchMeta(path)
	if err != nil {
		return err
	}
	if err := purgeTrashedSessionFile(dir, path); err != nil {
		return err
	}
	loc, valid := branchTopicLocation(meta)
	if !ok || !valid || item.BrowserDigest == "" || a.browser == nil ||
		(loc.scope != "project" && loc.scope != "global") || !loc.acceptsDir(dir, meta.TopicID) {
		return nil
	}
	id := meta.TopicID
	if loc.hasSessionReference(id) {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	topicIndexMu.Lock()
	defer topicIndexMu.Unlock()
	key := browserStorageKey("", id, loc.scope, loc.root)
	for _, tab := range a.tabs {
		if tab != nil && tab.TopicID == id && browserStorageKey(tab.ID, id, tab.Scope, tab.WorkspaceRoot) == key {
			return nil
		}
	}
	if loc.hasIndexReference(id, key) {
		return nil
	}
	return a.browser.removeTrashedMetadata(key, browserProfileKey(key, loc.scope, loc.root), item.BrowserDigest)
}

func (loc topicLocation) hasIndexReference(id, key string) bool {
	// Display helpers intentionally treat damaged indexes as empty. That
	// fallback is unsafe for an irreversible last-reference decision.
	var f desktopProjectFile
	if !readTrashIndex(filepath.Join(desktopConfigDir(), desktopProjectsFile), &f) {
		return true
	}
	if loc.scope == "global" {
		if stringSliceHas(f.GlobalTopics, id) {
			return true
		}
	} else {
		known := false
		for _, p := range f.Projects {
			if browserStorageKey("", id, loc.scope, p.Root) != key {
				continue
			}
			// An alias may have a separate session directory but share this
			// browser identity. Do not guess at ownership in that case.
			if !sameHistoryPath(loc.root, p.Root) || stringSliceHas(p.Topics, id) {
				return true
			}
			known = true
		}
		if !known {
			return true
		}
	}
	var titles map[string]string
	if !readTrashIndex(topicTitlesPath(loc.root), &titles) || titles == nil {
		return true
	}
	_, exists := titles[id]
	return exists
}

func readTrashIndex(path string, dst any) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || historyLink(info) || config.ValidateProfileDataPath(path) != nil {
		return false
	}
	b, err := os.ReadFile(path)
	return err == nil && json.Unmarshal(b, dst) == nil
}

func (loc topicLocation) hasSessionReference(id string) bool {
	for _, dir := range loc.sessionDirs(id) {
		for _, trashed := range []bool{false, true} {
			base := dir
			if trashed {
				base = sessionTrashPath(dir)
			}
			entries, err := os.ReadDir(base)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return true
			}
			for _, e := range entries {
				if !historyFileName(e.Name()) {
					continue
				}
				path := filepath.Join(base, e.Name())
				if trashed {
					path = filepath.Join(path, e.Name())
				}
				info, err := os.Lstat(path)
				if err != nil || historyLink(info) || !info.Mode().IsRegular() {
					return true
				}
				meta, ok, err := agent.LoadBranchMeta(path)
				if err != nil {
					return true
				}
				if ok && meta.TopicID == id {
					owner, valid := branchTopicLocation(meta)
					if !valid || loc.same(owner) {
						return true
					}
				}
			}
		}
	}
	return false
}

func (s *browserService) removeTrashedMetadata(key, profile, digest string) error {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	busy := s.clearing[profile]
	for _, owner := range s.owners {
		busy = busy || owner.storageKey == key
	}
	s.mu.Unlock()
	if busy {
		return nil
	}
	path := s.metadataPath(key)
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || historyLink(before) {
		return nil
	}
	current, _, err := s.topicMetadataDigest(key, profile)
	if err != nil || current != digest {
		return nil
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer root.Close()
	name := filepath.Base(path)
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	after, err := f.Stat()
	same := err == nil && os.SameFile(before, after) && singleHistoryFile(f, after)
	f.Close()
	if !same {
		return nil
	}
	return root.Remove(name)
}
