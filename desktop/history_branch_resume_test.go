package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

func syntheticHistoryBranch(t *testing.T, scope, root, topic, text string) string {
	t.Helper()
	path := agent.NewSessionPath(desktopSessionDir(root), text)
	ctrl := carryingController([]provider.Message{{Role: "user", Content: text}, {Role: "assistant", Content: "reply"}}, path)
	defer ctrl.Close()
	if err := ctrl.Snapshot(); err != nil {
		t.Fatal(err)
	}
	if err := saveTabSessionMeta(&WorkspaceTab{Scope: scope, TopicID: topic, WorkspaceRoot: root}, path); err != nil {
		t.Fatal(err)
	}
	return path
}

func unavailableHistoryBranches(t *testing.T, scope string) (*App, *WorkspaceTab, string) {
	t.Helper()
	// Cleanup closes the controller before removing its Windows workspace.
	root := t.TempDir()
	a, _ := mainConversationFixture(t)
	topic, err := a.CreateTopic(scope, root, "Synthetic branches")
	if err != nil {
		t.Fatal(err)
	}
	if scope == "global" {
		root, err = ensureIndependentWorkspaceRoot(topic.ID)
		if err != nil {
			t.Fatal(err)
		}
	}
	second := syntheticHistoryBranch(t, scope, root, topic.ID, "branch-B")
	first := syntheticHistoryBranch(t, scope, root, topic.ID, "branch-A")
	entry := desktopTabEntry{ID: "offline", Scope: scope, WorkspaceRoot: root, TopicID: topic.ID, SessionPath: first, Model: "missing/synthetic"}
	restoreMainConversationState(t, a, desktopTabsFile{ActiveTab: entry.ID, Tabs: []desktopTabEntry{entry}})
	tab := a.tabByID(entry.ID)
	if tab == nil || !tab.modelUnavailable || tab.Ctrl != nil || !sameHistoryPath(tab.SessionPath, first) {
		t.Fatal("fixture did not start on unavailable branch A")
	}
	return a, tab, second
}

func TestHistoryBranchResumeWithoutModel(t *testing.T) {
	for _, scope := range []string{"project", "global"} {
		t.Run(scope, func(t *testing.T) {
			a, tab, second := unavailableHistoryBranches(t, scope)
			var selected SessionMeta
			for _, row := range a.ListSessions() {
				if sameHistoryPath(row.Path, second) {
					selected = row
				}
			}
			if selected.Scope != scope || selected.TopicID != tab.TopicID {
				t.Fatal("branch B is missing from synthetic history")
			}
			var target TabMeta
			var err error
			if scope == "project" {
				target, err = a.OpenProjectTab(selected.WorkspaceRoot, selected.TopicID)
			} else {
				target, err = a.OpenGlobalTab(selected.TopicID)
			}
			if err != nil || target.ID != tab.ID || target.Scope != scope || target.TopicID != selected.TopicID {
				t.Fatal("history did not resolve the original topic tab", err)
			}
			if got := a.HistoryForTab(target.ID); len(got) != 2 || got[0].Content != "branch-A" {
				t.Fatal("opening just the topic must still show pinned branch A")
			}
			before := make(map[string][]byte)
			for _, path := range []string{tab.SessionPath, second, agent.BranchMetaPath(tab.SessionPath), agent.BranchMetaPath(second)} {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				before[path] = data
			}
			messages, err := a.ResumeSessionForTab(target.ID, selected.Path)
			if err != nil {
				t.Fatal(err)
			}
			if tab.Ctrl != nil || !a.MetaForTab(tab.ID).ModelUnavailable || len(messages) != 2 || messages[0].Content != "branch-B" {
				t.Fatal("selection must show B without starting a controller")
			}
			for path, data := range before {
				if now, err := os.ReadFile(path); err != nil || !bytes.Equal(now, data) {
					t.Fatal("read-only selection changed a branch or its ownership")
				}
			}
			saved := loadTabsFile()
			if len(saved.Tabs) != 1 || !sameHistoryPath(saved.Tabs[0].SessionPath, second) {
				t.Fatal("exact branch B was not persisted")
			}
			a.tabs, a.tabOrder, a.activeTabID = map[string]*WorkspaceTab{}, nil, ""
			restoreMainConversationState(t, a, saved)
			if got := a.HistoryForTab(tab.ID); len(got) != 2 || got[0].Content != "branch-B" {
				t.Fatal("offline restart did not show B")
			}
			a.ctx = context.Background()
			defer func() { a.ctx = nil }()
			if err := a.SetModelForTab(tab.ID, "another-missing/synthetic"); err == nil {
				t.Fatal("unavailable model choice unexpectedly succeeded")
			}
			if got := a.HistoryForTab(tab.ID); len(got) != 2 || got[0].Content != "branch-B" {
				t.Fatal("failed model choice displaced B")
			}
			if err := a.SetModelForTab(tab.ID, "fake/synthetic"); err != nil {
				t.Fatal(err)
			}
			if !sameHistoryPath(mainConversationTab(t, a, tab.ID).Ctrl.SessionPath(), second) {
				t.Fatal("manual model selection continued another branch")
			}
		})
	}
}

func TestHistoryBranchResumeRejectsInvalidSelection(t *testing.T) {
	a, tab, second := unavailableHistoryBranches(t, "project")
	first := tab.SessionPath
	reject := func(path string) {
		t.Helper()
		if messages, err := a.ResumeSessionForTab(tab.ID, path); err == nil || len(messages) != 0 {
			t.Fatal("invalid selection was accepted")
		}
		if tab.SessionPath != first || tab.Ctrl != nil {
			t.Fatal("failed selection displaced branch A")
		}
	}
	reject("")
	reject(filepath.Base(second))
	reject(syntheticHistoryBranch(t, tab.Scope, tab.WorkspaceRoot, newTopicID(), "foreign-topic"))
	reject(syntheticHistoryBranch(t, tab.Scope, t.TempDir(), tab.TopicID, "foreign-workspace"))
	mismatch := syntheticHistoryBranch(t, tab.Scope, tab.WorkspaceRoot, tab.TopicID, "same-dir")
	if err := saveTabSessionMeta(&WorkspaceTab{Scope: tab.Scope, WorkspaceRoot: t.TempDir(), TopicID: tab.TopicID}, mismatch); err != nil {
		t.Fatal(err)
	}
	reject(mismatch)
	other := syntheticHistoryBranch(t, tab.Scope, tab.WorkspaceRoot, tab.TopicID, "invalid")
	if err := os.WriteFile(other, []byte("not json"), 0600); err != nil {
		t.Fatal(err)
	}
	reject(other)
	if err := os.Remove(other); err != nil {
		t.Fatal(err)
	}
	reject(other)
	unbound := syntheticHistoryBranch(t, tab.Scope, tab.WorkspaceRoot, tab.TopicID, "unbound")
	if err := os.Remove(agent.BranchMetaPath(unbound)); err != nil {
		t.Fatal(err)
	}
	reject(unbound)
	tab.ReadOnly = true
	reject(second)
	tab.ReadOnly = false
	tab.Scope = scopeAutomation
	reject(second)
	tab.Scope = "project"
	tab.Ready = false
	reject(second)
	tab.Ready = true
	tab.closing = true
	reject(second)
	tab.closing = false
	tab.runtimeReconfiguring = true
	reject(second)
	tab.runtimeReconfiguring = false
	tab.pendingSubmitCount = 1
	reject(second)
	tab.pendingSubmitCount = 0
	tab.modelUnavailable = false
	reject(second)
	tab.modelUnavailable = true
	a.modelMigrationErr = "synthetic persistence failure"
	reject(second)
	if got := loadTabsFile().Tabs; len(got) != 1 || !sameHistoryPath(got[0].SessionPath, first) {
		t.Fatal("rejected selection changed the saved branch")
	}
}

func TestHistoryBranchResumeRejectsSharedFiles(t *testing.T) {
	for _, kind := range []string{"transcript", "metadata"} {
		t.Run(kind, func(t *testing.T) {
			a, tab, second := unavailableHistoryBranches(t, "project")
			first, path := tab.SessionPath, second
			if kind == "metadata" {
				path = agent.BranchMetaPath(second)
			}
			if err := os.Link(path, path+".alias"); err != nil {
				t.Skip("hard links unavailable on this test volume")
			}
			if _, err := a.ResumeSessionForTab(tab.ID, second); err == nil || tab.SessionPath != first {
				t.Fatal("accepted a multiply linked branch file")
			}
		})
	}
}

func TestHistoryBranchResumeSaveConflict(t *testing.T) {
	a, tab, second := unavailableHistoryBranches(t, "project")
	first := tab.SessionPath
	path := filepath.Join(desktopConfigDir(), tabsFileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	a.modelMigrationSnapshot = &desktopModelSnapshot{raw: raw}
	// Simulate a concurrent writer after the desktop captured its snapshot.
	newer := append(bytes.Clone(raw), '\n')
	if err := os.WriteFile(path, newer, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := a.ResumeSessionForTab(tab.ID, second)
	if err == nil || a.modelMigrationErr == "" || len(got) != 0 || tab.SessionPath != first {
		t.Fatal("failed save did not roll back the in-memory pin")
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(newer, after) {
		t.Fatal("failed save overwrote concurrent state")
	}
	if got := a.HistoryForTab(tab.ID); len(got) != 2 || got[0].Content != "branch-A" {
		t.Fatal("failed save changed the recovered transcript")
	}
}
