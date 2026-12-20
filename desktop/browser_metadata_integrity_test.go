package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/desktop/browserhost"
)

func metadataTestService(t *testing.T, storage string) (*browserService, *browserFake) {
	t.Helper()
	b := &browserFake{tabs: map[string]browserhost.Tab{}, profiles: map[string]string{}, generation: map[string]uint64{}}
	s := newBrowserService(b, storage, nil)
	t.Cleanup(s.shutdown)
	return s, b
}

func TestBrowserMetadataFullGroupRoundTrip(t *testing.T) {
	root, storage := t.TempDir(), t.TempDir()
	s, _ := metadataTestService(t, storage)
	key := browserStorageKey("old", "topic", "project", root)
	profile := browserProfileKey(key, "project", root)
	if err := s.register("old", profile, key); err != nil {
		t.Fatal(err)
	}
	var want []browserhost.Tab
	for i := 0; i < 32; i++ {
		prefix := fmt.Sprintf("https://example.test/%d?", i)
		tab := browserhost.Tab{ID: browserID(), URL: prefix + strings.Repeat("&", 8192-len(prefix)), Title: strings.Repeat("<", 1024)}
		want = append(want, tab)
		s.tabs[tab.ID] = &browserTab{Tab: tab, owner: "old"}
		s.owners["old"].tabs = append(s.owners["old"].tabs, tab.ID)
	}
	s.owners["old"].active = want[17].ID
	s.saveMetadata("old")
	if err := s.state("old").Error; err != "" {
		t.Fatal(err)
	}
	if info, err := os.Stat(s.metadataPath(key)); err != nil || info.Size() <= 128<<10 || info.Size() > browserMetadataLimit {
		t.Fatalf("unexpected size for full group: %v, %v", info, err)
	}
	s.shutdown()
	reopened, host := metadataTestService(t, storage)
	if !reopened.topicHasPages("", "topic", "project", root) {
		t.Fatal("indexed conversation was treated as blank")
	}
	if err := reopened.register("new", profile, key); err != nil {
		t.Fatal(err)
	}
	got := reopened.state("new")
	if got.Error != "" || len(got.Tabs) != len(want) || len(host.tabs) != 0 {
		t.Fatalf("restore: tabs=%d native=%d error=%s", len(got.Tabs), len(host.tabs), got.Error)
	}
	for i, tab := range got.Tabs {
		if tab.URL != want[i].URL || tab.Title != want[i].Title || tab.ID == want[i].ID || (tab.ID == got.ActiveTabID) != (i == 17) {
			t.Fatalf("tab %d lost content, order, active selection or identity isolation", i)
		}
	}
}

func TestBrowserMetadataInvalidFileIsNotBlankOrOverwritten(t *testing.T) {
	root := t.TempDir()
	tab := &WorkspaceTab{ID: "owner", TopicID: "draft", Scope: "project", WorkspaceRoot: root}
	key := browserStorageKey(tab.ID, tab.TopicID, tab.Scope, root)
	profile := browserProfileKey(key, tab.Scope, root)
	page := browserhost.Tab{ID: browserID(), URL: "https://example.test/page"}
	encode := func(change func(*browserMetadata)) []byte {
		v := browserMetadata{Version: 2, Owner: tab.ID, Profile: profile, StorageKey: key, Active: page.ID, Tabs: []browserhost.Tab{page}}
		if change != nil {
			change(&v)
		}
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	valid := encode(nil)
	for name, data := range map[string][]byte{
		"truncated":              valid[:len(valid)-1],
		"trailing-document":      append(bytes.Clone(valid), '{', '}'),
		"oversized-valid-prefix": append(bytes.Clone(valid), bytes.Repeat([]byte(" "), browserMetadataLimit-len(valid)+1)...),
		"wrong-profile":          encode(func(v *browserMetadata) { v.Profile = "different" }),
		"wrong-key":              encode(func(v *browserMetadata) { v.StorageKey = "different" }),
		"future-version":         encode(func(v *browserMetadata) { v.Version++ }),
		"null-list":              encode(func(v *browserMetadata) { v.Tabs = nil; v.Active = "" }),
		"too-many":               encode(func(v *browserMetadata) { v.Tabs = make([]browserhost.Tab, 33) }),
		"duplicate":              encode(func(v *browserMetadata) { v.Tabs = append(v.Tabs, page) }),
		"bad-id":                 encode(func(v *browserMetadata) { v.Tabs[0].ID = "bad" }),
		"bad-active":             encode(func(v *browserMetadata) { v.Active = browserID() }),
		"bad-second-url": encode(func(v *browserMetadata) {
			v.Tabs = append(v.Tabs, browserhost.Tab{ID: browserID(), URL: "javascript:bad()"})
		}),
	} {
		t.Run(name, func(t *testing.T) {
			s, host := metadataTestService(t, t.TempDir())
			app := &App{browser: s}
			path := s.metadataPath(key)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := s.readMetadata(tab.ID, key, profile); err == nil || !s.topicHasPages("", tab.TopicID, tab.Scope, root) {
				t.Fatal("invalid metadata was treated as a blank indexed conversation")
			}
			if err := s.register(tab.ID, profile, key); err != nil {
				t.Fatal(err)
			}
			if got := s.state(tab.ID); got.Error == "" || len(got.Tabs) != 0 || len(host.tabs) != 0 {
				t.Fatal("restore did not fail explicitly and atomically")
			}
			s.owners[tab.ID].err = ""
			if app.blankTabMatchesTargetLocked(tab, tab.Scope, root) {
				t.Fatal("live conversation was reused after the UI error was cleared")
			}
			s.saveMetadata(tab.ID)
			if s.state(tab.ID).Error == "" {
				t.Fatal("save failed silently")
			}
			s.releaseTabOwner(tab.ID)
			if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, data) {
				t.Fatal("save or close replaced the original metadata", err)
			}
		})
	}
}

func TestBrowserMetadataIndexedBlankRequiresVerifiedEmpty(t *testing.T) {
	isolateDesktopUserDirs(t)
	root := t.TempDir()
	s, _ := metadataTestService(t, t.TempDir())
	app := &App{browser: s}
	topic, err := app.CreateTopic("project", root, "")
	if err != nil {
		t.Fatal(err)
	}
	key := browserStorageKey("", topic.ID, "project", root)
	if app.indexedBlankTopicIDLocked("project", root) != topic.ID {
		t.Fatal("missing metadata blocked a genuinely empty topic")
	}
	if err := s.register("draft", browserProfileKey(key, "project", root), key); err != nil {
		t.Fatal(err)
	}
	s.releaseTabOwner("draft")
	if app.indexedBlankTopicIDLocked("project", root) != topic.ID {
		t.Fatal("verified empty list blocked a genuinely empty topic")
	}
	path := s.metadataPath(key)
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := app.indexedBlankTopicIDLocked("project", root); got != "" {
		t.Fatal("indexed lookup returned a topic with corrupt metadata", got)
	}
	unreadable := s.metadataPath(browserStorageKey("", "blocked", "project", root))
	if err := os.Mkdir(unreadable, 0700); err != nil {
		t.Fatal(err)
	}
	if !s.topicHasPages("", "blocked", "project", root) {
		t.Fatal("non-regular metadata was mistaken for an absent file")
	}
}

func TestBrowserMetadataWriteLimitAndLegacyIdentity(t *testing.T) {
	s, _, id := browserFixture(t)
	path := s.metadataPath("owner")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var v browserMetadata
	if err := json.Unmarshal(before, &v); err != nil {
		t.Fatal(err)
	}
	v.Tabs[0].Title = strings.Repeat("x", browserMetadataLimit)
	if err := s.writeMetadata(v); err == nil {
		t.Fatal("writer accepted metadata beyond the reader's capacity")
	}
	delete(s.tabs, id)
	s.saveMetadata("owner")
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, before) || s.state("owner").Error == "" {
		t.Fatal("invalid snapshot damaged last good file or failed silently", err)
	}
	v.Version, v.StorageKey, v.Tabs[0].Title = 1, "", "legacy"
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, bytes.Repeat([]byte(" "), browserMetadataLimit-len(data))...)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := s.readMetadata("owner", "owner", v.Profile); err != nil || got.Active != id {
		t.Fatal("valid legacy metadata at the exact byte limit was rejected", err)
	}
	if _, err := s.readMetadata("other", "owner", v.Profile); err == nil {
		t.Fatal("another owner was allowed to restore legacy metadata")
	}
}
