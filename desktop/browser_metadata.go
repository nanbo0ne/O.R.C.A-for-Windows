package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/desktop/browserhost"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/fileutil"
)

const (
	browserMetadataErrorPrefix     = "Could not save browser tab metadata: "
	browserMetadataLoadErrorPrefix = "Could not load browser tab metadata: "
	// 32 tabs with 8192-byte URLs and 1024-byte titles, including worst-case
	// six-byte JSON escapes, plus the remaining fields and envelope.
	browserMetadataLimit = 2 << 20
)

type browserMetadata struct {
	Version    int               `json:"version"`
	Owner      string            `json:"owner"`
	StorageKey string            `json:"storageKey,omitempty"`
	Profile    string            `json:"profile"`
	Active     string            `json:"activeTabId"`
	Tabs       []browserhost.Tab `json:"tabs"`
	ManualOpen map[string]bool   `json:"manualOpen,omitempty"`
}

func (s *browserService) metadataPath(storageKey string) string {
	hash := sha256.Sum256([]byte(storageKey))
	return filepath.Join(s.root, "tab-metadata", hex.EncodeToString(hash[:])+".json")
}

// A conversation with only browser tabs still contains user work. Check both
// live and closed topics before treating it as a reusable empty chat.
func (s *browserService) topicHasPages(owner, topicID, scope, root string) bool {
	if s == nil || (owner == "" && topicID == "") {
		return false
	}
	key := browserStorageKey(owner, topicID, scope, root)
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	for id, o := range s.owners {
		if (owner != "" && owner == id) || key == o.storageKey {
			if len(o.tabs) != 0 || strings.HasPrefix(o.err, browserMetadataLoadErrorPrefix) ||
				strings.HasPrefix(o.err, browserMetadataErrorPrefix) {
				s.mu.Unlock()
				return true
			}
			break
		}
	}
	s.mu.Unlock()
	// A transient browser error can replace the restore warning. Only an
	// absent or verified empty file is safe to reuse, even for a live owner.
	saved, err := s.readMetadata(owner, key, browserProfileKey(key, scope, root))
	return err != nil || len(saved.Tabs) > 0
}

func (s *browserService) readMetadata(owner, key, profile string) (browserMetadata, error) {
	path := s.metadataPath(key)
	if err := browserhost.ValidateManagedPath(path); err != nil {
		return browserMetadata{}, err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return browserMetadata{}, nil
	}
	if err != nil {
		return browserMetadata{}, err
	}
	if !info.Mode().IsRegular() {
		return browserMetadata{}, errors.New("not a regular metadata file")
	}
	f, err := os.Open(path)
	if err != nil {
		return browserMetadata{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, browserMetadataLimit+1))
	if err != nil {
		return browserMetadata{}, err
	}
	if len(data) > browserMetadataLimit {
		return browserMetadata{}, fmt.Errorf("metadata exceeds %d bytes", browserMetadataLimit)
	}
	var saved browserMetadata
	if !utf8.Valid(data) || json.Unmarshal(data, &saved) != nil {
		return browserMetadata{}, errors.New("invalid metadata JSON")
	}
	if err := saved.validate(owner, key, profile); err != nil {
		return browserMetadata{}, err
	}
	return saved, nil
}

func (v browserMetadata) validate(owner, key, profile string) error {
	legacy := v.Version == 1 && v.Owner == owner && key == owner
	current := v.Version == 2 && v.StorageKey == key
	if v.Owner == "" || v.Profile != profile || (!legacy && !current) {
		return errors.New("metadata version or conversation identity mismatch")
	}
	if v.Tabs == nil || len(v.Tabs) > 32 {
		return errors.New("invalid metadata tab list (maximum 32)")
	}
	seen := make(map[string]bool, len(v.Tabs))
	for i, tab := range v.Tabs {
		if id, err := hex.DecodeString(tab.ID); err != nil || len(id) != 16 || seen[tab.ID] {
			return fmt.Errorf("invalid or duplicate ID for tab %d", i+1)
		}
		seen[tab.ID] = true
		if _, _, err := browserURL(tab.URL); err != nil || !utf8.ValidString(tab.URL) {
			return fmt.Errorf("invalid URL for tab %d", i+1)
		}
	}
	if v.Active != "" && !seen[v.Active] {
		return errors.New("active tab missing from metadata")
	}
	for id := range v.ManualOpen {
		if !seen[id] {
			return errors.New("manual tab missing from metadata")
		}
	}
	return nil
}

// Restoring metadata never starts a browser or makes a network request.
func (s *browserService) restoreMetadataLocked(owner string) {
	o := s.owners[owner]
	saved, err := s.readMetadata(owner, o.storageKey, o.profile)
	if err != nil {
		o.err = browserMetadataLoadErrorPrefix + boundedComputerText(err.Error(), 256)
		return
	}
	for _, tab := range saved.Tabs {
		active := tab.ID == saved.Active
		manual := saved.ManualOpen[tab.ID]
		if saved.Owner != owner || s.tabs[tab.ID] != nil {
			// Native events are addressed by tab ID, so never reuse a closed
			// owner's native identity when its topic opens in a new runtime tab.
			tab.ID = browserID()
		}
		tab.Title = boundedComputerText(tab.Title, 1024)
		tab.Loading = false
		tab.Error = ""
		tab.CanGoBack = false
		tab.CanGoForward = false
		tab.Zoom = 1
		s.tabs[tab.ID] = &browserTab{Tab: tab, owner: owner, manualOpen: manual}
		o.tabs = append(o.tabs, tab.ID)
		if active {
			o.active = tab.ID
		}
	}
	if o.active == "" && len(o.tabs) > 0 {
		o.active = o.tabs[0]
	}
}

func (s *browserService) saveMetadata(owner string) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	o := s.owners[owner]
	if o == nil || s.clearing[o.profile] || strings.HasPrefix(o.err, browserMetadataLoadErrorPrefix) {
		s.mu.Unlock()
		return
	}
	v := browserMetadata{Version: 2, Owner: owner, StorageKey: o.storageKey, Profile: o.profile, Active: o.active, Tabs: []browserhost.Tab{}}
	for _, id := range o.tabs {
		t := s.tabs[id]
		if t == nil || t.owner != owner {
			s.mu.Unlock()
			s.metadataFailure(owner, errors.New("incomplete browser tab state"))
			return
		}
		page := t.committedPage()
		if t.manualOpen {
			if v.ManualOpen == nil {
				v.ManualOpen = make(map[string]bool)
			}
			v.ManualOpen[id] = true
		}
		v.Tabs = append(v.Tabs, browserhost.Tab{ID: id, URL: page.URL, Title: boundedComputerText(page.Title, 1024), Zoom: 1})
	}
	s.mu.Unlock()
	if err := s.writeMetadata(v); err != nil {
		s.metadataFailure(owner, err)
		return
	}
	s.mu.Lock()
	if o := s.owners[owner]; o != nil && strings.HasPrefix(o.err, browserMetadataErrorPrefix) {
		o.err = ""
	}
	s.mu.Unlock()
}

// Caller holds persistMu. Never replace an unreadable or foreign file with a
// fresh snapshot, even if a subsequent command cleared the owner's error.
func (s *browserService) writeMetadata(v browserMetadata) error {
	if err := v.validate(v.Owner, v.StorageKey, v.Profile); err != nil {
		return err
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(data) > browserMetadataLimit {
		return fmt.Errorf("metadata exceeds %d bytes", browserMetadataLimit)
	}
	path := s.metadataPath(v.StorageKey)
	if err := browserhost.ValidateManagedPath(path); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if err := browserhost.ValidateManagedPath(path); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".browser-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if browserhost.ValidateManagedPath(tmp) == nil {
			_ = os.Remove(tmp)
		}
	}()
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if _, err := s.readMetadata(v.Owner, v.StorageKey, v.Profile); err != nil {
		return fmt.Errorf("existing metadata preserved: %w", err)
	}
	if err := browserhost.ValidateManagedPath(path); err != nil {
		return err
	}
	return fileutil.RenameReplace(tmp, path)
}

func (s *browserService) metadataFailure(owner string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o := s.owners[owner]; o != nil {
		o.err = browserMetadataErrorPrefix + boundedComputerText(strings.TrimSpace(err.Error()), 256)
	}
}
