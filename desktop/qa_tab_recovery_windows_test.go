package main

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

func qaRecoveryProvider() ProviderView {
	return ProviderView{Name: "synthetic", Kind: "openai", BaseURL: "http://127.0.0.1:1/v1",
		APIKeyEnv: "QA_RECOVERY_KEY", Models: []string{"first", "second"}, ContextWindow: 8192}
}

func qaRecoveryApp(t *testing.T, entries ...desktopTabEntry) *App {
	t.Helper()
	qaWriteState(t, tabsFileName, desktopTabsFile{ActiveTab: entries[0].ID, Tabs: entries})
	a := &App{tabs: map[string]*WorkspaceTab{}, readyHook: func() {}}
	a.restoreOrBuildTabs()
	for _, e := range entries {
		tab := a.tabs[e.ID]
		if tab == nil || !tab.Ready || tab.Ctrl != nil || tab.StartupErr != "" {
			t.Fatalf("expected blank QA tab %s after startup", e.ID)
		}
		tab.sink = nil // No Wails runtime in these tests.
	}
	a.ctx = context.Background()
	t.Cleanup(func() {
		for _, tab := range a.tabs {
			if tab.Ctrl != nil {
				tab.Ctrl.Close()
			}
		}
	})
	return a
}

func TestQATabRecoveryAfterMissingKey(t *testing.T) {
	for _, scenario := range []string{"resume", "topic-only", "damaged", "foreign"} {
		t.Run(scenario, func(t *testing.T) {
			setup, _ := qaEmptyDesktop(t)
			p := qaRecoveryProvider()
			if err := setup.SaveProvider(p); err != nil {
				t.Fatal(err)
			}
			root := filepath.Dir(qaProfileRoot)
			dir := desktopSessionDir(root)
			path := agent.NewSessionPath(dir, "original")
			s := agent.NewSession("synthetic")
			s.Add(provider.Message{Role: provider.RoleUser, Content: "original turn"})
			if err := s.Save(path); err != nil {
				t.Fatal(err)
			}
			meta := agent.BranchMeta{Scope: "project", WorkspaceRoot: root, TopicID: "topic"}
			if scenario == "foreign" {
				meta.WorkspaceRoot = filepath.Join(root, "another-project")
			}
			if err := agent.SaveBranchMeta(path, meta); err != nil {
				t.Fatal(err)
			}
			if scenario == "damaged" {
				if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			entry := desktopTabEntry{ID: "a", Scope: "project", WorkspaceRoot: root, TopicID: "topic",
				SessionPath: path, Model: "synthetic/second"}
			if scenario == "topic-only" {
				entry.SessionPath = ""
			}
			a := qaRecoveryApp(t, entry)
			tab := a.tabs[entry.ID]
			if err := a.saveTabsLocked(); err != nil {
				t.Fatal(err)
			}
			saved, err := a.loadQATabs()
			if err != nil || len(saved.Tabs) != 1 || saved.Tabs[0].Model != entry.Model || saved.Tabs[0].SessionPath != entry.SessionPath {
				t.Fatalf("missing key lost the saved selection: %v", err)
			}
			err = a.SetProviderKey(p.APIKeyEnv, "synthetic-key")
			qaUnchanged(t, path, before)
			invalid := scenario == "damaged" || scenario == "foreign"
			if invalid {
				if err == nil || tab.Ctrl != nil || tab.StartupErr == "" || tab.SessionPath != path {
					t.Fatalf("unsafe recovery: err=%v ctrl=%t startup=%q path=%q", err, tab.Ctrl != nil, tab.StartupErr, tab.SessionPath)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				assertQAResumed(t, tab, path, entry.Model)
				if err := tab.Ctrl.Snapshot(); err != nil {
					t.Fatal(err)
				}
				tab.Ctrl.Close()
				tab.Ctrl = nil
			}
			reopened := &App{tabs: map[string]*WorkspaceTab{}}
			reopened.restoreOrBuildTabs()
			tab = reopened.tabs[entry.ID]
			if tab == nil {
				t.Fatal("reopening lost the tab")
			}
			if tab.Ctrl != nil {
				defer tab.Ctrl.Close()
			}
			if invalid {
				qaUnchanged(t, path, before)
				if tab.Ctrl != nil || tab.StartupErr == "" || tab.SessionPath != path {
					t.Fatal("reopening bypassed the recovery failure")
				}
				return
			}
			assertQAResumed(t, tab, path, entry.Model)
		})
	}
}

func assertQAResumed(t *testing.T, tab *WorkspaceTab, path, model string) {
	t.Helper()
	if tab.Ctrl == nil || tab.Ctrl.SessionPath() != path || tab.SessionPath != path || tab.model != model {
		t.Fatalf("lost pinned session: path=%q model=%q", tab.currentSessionPath(), tab.model)
	}
	h := tab.Ctrl.History()
	if len(h) < 2 || h[len(h)-1].Content != "original turn" {
		t.Fatal("original turn was not restored")
	}
}

func TestQATabActivationAfterFirstProvider(t *testing.T) {
	qaEmptyDesktop(t)
	a := qaRecoveryApp(t, desktopTabEntry{ID: "a", Scope: "global", TopicID: "one"},
		desktopTabEntry{ID: "b", Scope: "global", TopicID: "two"},
		desktopTabEntry{ID: "c", Scope: "global", TopicID: "three"},
		desktopTabEntry{ID: "d", Scope: "global", TopicID: "four"})
	p := qaRecoveryProvider()
	p.Keyless = true
	if err := a.SaveProvider(p); err != nil {
		t.Fatal(err)
	}
	first, other := a.tabs["a"], a.tabs["b"]
	if first.Ctrl == nil || other.Ctrl != nil {
		t.Fatal("saving a provider should build only the active tab")
	}
	gen := other.runtimeGeneration
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := a.SetActiveTab("b"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if other.Ctrl == nil || other.runtimeGeneration != gen+1 || other.runtimeReconfiguring || other.model != "synthetic/first" {
		t.Fatalf("activation did not build exactly once: ctrl=%t generation=%d model=%q", other.Ctrl != nil, other.runtimeGeneration, other.model)
	}
	if other.Ctrl == first.Ctrl || other.currentSessionPath() == first.currentSessionPath() {
		t.Fatal("activation reused another tab's session")
	}
	meta, err := a.OpenGlobalTab("three")
	if err != nil || meta.ID != "c" || !meta.Ready || meta.Label == "" || a.tabs["c"].Ctrl == nil {
		t.Fatalf("sidebar did not activate existing blank tab: %v", err)
	}
	if err := a.CloseTab("c"); err != nil || a.activeTabID != "d" || a.tabs["d"].Ctrl == nil {
		t.Fatalf("close did not activate next blank tab: %v", err)
	}
}
