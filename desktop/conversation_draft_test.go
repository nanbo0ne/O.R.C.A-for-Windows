package main

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

func sidebarContainsTopic(a *App, topicID string) bool {
	for _, folder := range a.ListProjectTree() {
		for _, child := range folder.Children {
			if child.TopicID == topicID {
				return true
			}
		}
	}
	return false
}

func TestDraftSurvivesSwitchAndRestoreWithoutPublishing(t *testing.T) {
	for _, scope := range []string{"project", "global"} {
		t.Run(scope, func(t *testing.T) {
			// The fixture closes its controllers during cleanup, before the
			// project directory (which can still have Windows handles) is removed.
			root := t.TempDir()
			a, p := mainConversationFixture(t)
			draft, err := a.EnsureBlankTab(scope, root)
			if err != nil {
				t.Fatal(err)
			}
			if !draft.Draft || sidebarContainsTopic(a, draft.TopicID) {
				t.Fatal("new draft leaked")
			}
			other, err := a.CreateTopic("global", "", "Existing conversation")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.OpenGlobalTab(other.ID); err != nil {
				t.Fatal(err)
			}
			if sidebarContainsTopic(a, draft.TopicID) || !sidebarContainsTopic(a, other.ID) {
				t.Fatal("incorrect sidebar after switch")
			}
			state := loadTabsFile()
			for _, tab := range a.tabs {
				if tab.Ctrl != nil {
					tab.Ctrl.Close()
				}
			}
			a.tabs = map[string]*WorkspaceTab{}
			a.tabOrder = nil
			a.activeTabID = ""
			restoreMainConversationState(t, a, state)
			if !mainConversationTab(t, a, draft.ID).draft || sidebarContainsTopic(a, draft.TopicID) {
				t.Fatal("restart published an empty draft")
			}
			otherDraft, err := a.EnsureBlankTabKeepingDrafts(scope, root, []string{draft.ID})
			if err != nil || otherDraft.ID == draft.ID || !otherDraft.Draft || sidebarContainsTopic(a, otherDraft.TopicID) {
				t.Fatal("new page reused unsent text or became a conversation", err)
			}
			if err := a.CloseTab(otherDraft.ID); err != nil {
				t.Fatal(err)
			}
			reselected, err := a.EnsureBlankTab(scope, root)
			if err != nil || reselected.ID != draft.ID {
				t.Fatalf("draft not reused: %+v %v", reselected, err)
			}
			tab := mainConversationTab(t, a, draft.ID)
			if err := tab.Ctrl.RunTurn(context.Background(), "synthetic first message"); err != nil {
				t.Fatal(err)
			}
			p.next(t)
			waitForAutosaveIdle(t, tab)
			if tab.draft || !sidebarContainsTopic(a, draft.TopicID) {
				t.Fatal("first message not published")
			}
			for _, saved := range loadTabsFile().Tabs {
				if saved.ID == draft.ID && saved.Draft {
					t.Fatal("submitted draft flag not cleared")
				}
			}
		})
	}
}

func TestDraftUpgradeDistinguishesAutoPlaceholderFromHistory(t *testing.T) {
	for _, kind := range []string{"legacy", "manual", "sent"} {
		t.Run(kind, func(t *testing.T) {
			a, _ := mainConversationFixture(t)
			title := ""
			if kind == "manual" {
				title = "Intentionally named"
			}
			meta, err := a.CreateTopic("global", "", title)
			if err != nil {
				t.Fatal(err)
			}
			entry := desktopTabEntry{ID: "upgrade", Scope: "global", TopicID: meta.ID, Model: "fake/synthetic"}
			root, err := ensureIndependentWorkspaceRoot(meta.ID)
			if err != nil {
				t.Fatal(err)
			}
			entry.WorkspaceRoot = root
			entry.SessionPath = agent.NewSessionPath(desktopSessionDir(root), "fake/synthetic")
			if kind == "sent" {
				c := controllerWithContent(t, entry.SessionPath)
				if err := c.Snapshot(); err != nil {
					t.Fatal(err)
				}
				c.Close()
				entry.Draft = true // persisted layout predates a successful snapshot
			}
			if err := saveTabSessionMeta(&WorkspaceTab{TopicID: entry.TopicID, Scope: entry.Scope, WorkspaceRoot: root, TopicTitle: meta.Title}, entry.SessionPath); err != nil {
				t.Fatal(err)
			}
			restoreMainConversationState(t, a, desktopTabsFile{ActiveTab: entry.ID, Tabs: []desktopTabEntry{entry}})
			tab := mainConversationTab(t, a, entry.ID)
			wantDraft := kind == "legacy"
			if tab.draft != wantDraft || sidebarContainsTopic(a, meta.ID) == wantDraft {
				t.Fatalf("draft=%v visible=%v", tab.draft, sidebarContainsTopic(a, meta.ID))
			}
			if kind == "sent" && len(a.HistoryForTab(tab.ID)) == 0 {
				t.Fatal("lost original history")
			}
			if kind == "manual" && tab.TopicTitle != title {
				t.Fatal("renamed existing conversation")
			}
			if !wantDraft && a.blankTabMatchesTargetLocked(tab, "global", root) {
				t.Fatal("a real topic was treated as a new draft")
			}
		})
	}
}

func TestDraftReusesLegacyKeyWithoutPublishingOnClose(t *testing.T) {
	for _, scope := range []string{"project", "global"} {
		t.Run(scope, func(t *testing.T) {
			root := t.TempDir()
			a, _ := mainConversationFixture(t)
			other, err := a.CreateTopic("global", "", "Keep me")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.OpenGlobalTab(other.ID); err != nil {
				t.Fatal(err)
			}
			old, err := a.CreateTopic(scope, root, "")
			if err != nil {
				t.Fatal(err)
			}
			var tab TabMeta
			if scope == "global" {
				entry := desktopTabEntry{ID: "upgrade", Scope: scope, TopicID: old.ID, Model: "fake/synthetic"}
				entry.WorkspaceRoot, err = ensureIndependentWorkspaceRoot(old.ID)
				if err != nil {
					t.Fatal(err)
				}
				restoreMainConversationState(t, a, desktopTabsFile{ActiveTab: entry.ID, Tabs: []desktopTabEntry{entry}})
				tab = a.tabMeta(mainConversationTab(t, a, entry.ID), true)
				if _, err := a.OpenGlobalTab(other.ID); err != nil {
					t.Fatal(err)
				}
			} else {
				tab, err = a.EnsureBlankTab(scope, root)
				if err != nil {
					t.Fatal(err)
				}
			}
			if tab.TopicID != old.ID || !tab.Draft || sidebarContainsTopic(a, old.ID) {
				t.Fatalf("legacy placeholder reopened as history: %+v", tab)
			}
			if err := a.CloseTab(tab.ID); err != nil {
				t.Fatal(err)
			}
			for _, app := range []*App{a, NewApp()} {
				if sidebarContainsTopic(app, old.ID) || !sidebarContainsTopic(app, other.ID) {
					t.Fatal("legacy placeholder resurfaced or manually named topic lost")
				}
			}
			if scope == "project" {
				again, err := a.EnsureBlankTab(scope, root)
				if err != nil || again.TopicID != old.ID || !again.Draft {
					t.Fatal("closed draft not reusable", err)
				}
				if _, err := a.SwitchWorkspaceKeepingDrafts(root, []string{again.ID}); err != nil {
					t.Fatal(err)
				}
				if a.activeTabID == again.ID || !a.activeTabLocked().draft || sidebarContainsTopic(a, old.ID) {
					t.Fatal("folder selection replaced a protected composer draft")
				}
			}
		})
	}
}

func TestDraftRetriesFailedIndexOnSaveAndClose(t *testing.T) {
	for _, retry := range []string{"autosave", "close"} {
		t.Run(retry, func(t *testing.T) {
			root := t.TempDir()
			a, provider := mainConversationFixture(t)
			if _, err := a.EnsureBlankTab("global", ""); err != nil {
				t.Fatal(err)
			}
			draft, err := a.EnsureBlankTab("project", root)
			if err != nil {
				t.Fatal(err)
			}
			tab := mainConversationTab(t, a, draft.ID)
			path := topicTitlesPath(root)
			if err := os.MkdirAll(path, 0700); err != nil {
				t.Fatal(err)
			}
			if err := tab.Ctrl.RunTurn(context.Background(), "synthetic index failure"); err != nil {
				t.Fatal(err)
			}
			provider.next(t)
			waitForAutosaveIdle(t, tab)
			if !tab.draft || !tab.Ctrl.HasConversationContent() {
				t.Fatal("failed index write was not retryable")
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if retry == "autosave" {
				a.scheduleTabSnapshot(tab.ID)
				waitForAutosaveIdle(t, tab)
			} else if err := a.CloseTab(tab.ID); err != nil {
				t.Fatal(err)
			}
			if tab.draft || !sidebarContainsTopic(a, tab.TopicID) || !sidebarContainsTopic(NewApp(), tab.TopicID) {
				t.Fatal("a saved conversation is missing from the index")
			}
		})
	}
}

func TestUnavailableModelPreservesOriginalHistoryUntilExplicitChoice(t *testing.T) {
	for _, scope := range []string{"global", "project"} {
		t.Run(scope, func(t *testing.T) {
			a, _ := mainConversationFixture(t)
			root := t.TempDir()
			topic, err := a.CreateTopic(scope, root, "Offline history")
			if err != nil {
				t.Fatal(err)
			}
			if scope == "global" {
				root, err = ensureIndependentWorkspaceRoot(topic.ID)
				if err != nil {
					t.Fatal(err)
				}
			}
			const first = "offline original branch"
			makePath := func(model, content string) string {
				path := agent.NewSessionPath(desktopSessionDir(root), model)
				c := carryingController([]provider.Message{{Role: "user", Content: content}, {Role: "assistant", Content: "synthetic reply"}}, path)
				if err := c.Snapshot(); err != nil {
					t.Fatal(err)
				}
				c.Close()
				if err := saveTabSessionMeta(&WorkspaceTab{Scope: scope, TopicID: topic.ID, WorkspaceRoot: root}, path); err != nil {
					t.Fatal(err)
				}
				return path
			}
			id := "offline-test"
			path := makePath("old-model", first)
			other := makePath("other-model", "not the pinned branch")
			if path == other {
				t.Fatal("fixture paths must differ")
			}
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			entry := desktopTabEntry{Scope: scope, TopicID: topic.ID, WorkspaceRoot: root, ID: id, SessionPath: path, Model: "missing-account/synthetic"}
			restoreMainConversationState(t, a, desktopTabsFile{ActiveTab: id, Tabs: []desktopTabEntry{entry}})
			meta := a.MetaForTab(id)
			if !meta.ModelUnavailable || meta.Label != entry.Model || !meta.Ready || a.tabByID(id).Ctrl != nil {
				t.Fatalf("expected recoverable unavailable model, got %+v", meta)
			}
			check := func() {
				t.Helper()
				msgs := a.HistoryForTab(id)
				if len(msgs) != 2 || !strings.Contains(msgs[0].Content, first) {
					t.Fatalf("pinned branch not displayed: %+v", msgs)
				}
			}
			check()
			invalid := entry
			invalid.TopicID = "foreign-topic"
			if _, _, err := recoverDesktopConversation(invalid); err == nil || len(recoveredHistory(invalid)) != 0 {
				t.Fatal("foreign pin was accepted")
			}
			a.ctx = context.Background()
			defer func() { a.ctx = nil }()
			if err := a.SetModelForTab(id, "other-unavailable/synthetic"); err == nil {
				t.Fatal("unknown choice should fail")
			}
			check()
			if err := a.SetModelForTab(id, "fake/synthetic"); err != nil {
				t.Fatal(err)
			}
			tab := mainConversationTab(t, a, id)
			if tab.model != "fake/synthetic" || a.MetaForTab(id).ModelUnavailable || !sameHistoryPath(path, tab.Ctrl.SessionPath()) {
				t.Fatal("did not recover original branch with requested model")
			}
			check()
			after, err := os.ReadFile(path)
			if err != nil || string(original) != string(after) {
				t.Fatal("recovery rewrote history")
			}
		})
	}
}
