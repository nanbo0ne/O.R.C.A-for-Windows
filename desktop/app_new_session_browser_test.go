package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
)

// Keep the actual desktop tab lifecycle, but stop controller builds at config
// parsing, before boot can initialize a provider, plugin or native service.
func newSessionBrowserFixture(t *testing.T, scope string, history bool) (*App, *WorkspaceTab, *browserFake) {
	t.Helper()
	home := isolateDesktopUserDirs(t)
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "Local"))
	t.Chdir(home)
	path := config.UserConfigPath()
	for _, target := range []string{path, desktopConfigDir(), config.SessionDir(), independentWorkspaceRoot("check")} {
		if rel, err := filepath.Rel(home, target); err != nil || !filepath.IsLocal(rel) {
			t.Fatalf("test path is not isolated: %q", target)
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("[invalid-test-config"), 0600); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if _, err := config.LoadForRoot(root); err == nil {
		t.Fatal("fixture must block provider initialization")
	}
	s, host := metadataTestService(t, t.TempDir())
	app := &App{tabs: map[string]*WorkspaceTab{}, browser: s}
	tab, err := app.newBlankTabLocked(scope, root)
	if err != nil {
		t.Fatal(err)
	}
	if history {
		if err := ensureTopicIndexed(scope, tab.WorkspaceRoot, tab.TopicID, tab.TopicTitle, topicTitleSourceAuto); err != nil {
			t.Fatal(err)
		}
		tab.draft = false
	}
	tab.SessionPath = filepath.Join(t.TempDir(), "synthetic.jsonl")
	if history {
		tab.Ctrl = controllerWithContent(t, tab.SessionPath)
	} else {
		tab.Ctrl = carryingController(nil, tab.SessionPath)
	}
	tab.Ready = true
	tab.model = "fake/model"
	tab.mode = "plan"
	tab.toolApprovalMode = control.ToolApprovalAuto
	tab.askWorkflow, tab.stepThinking = true, true
	tab.goal = "previous goal"
	tab.Ctrl.SetToolApprovalMode(control.ToolApprovalAuto)
	if err := saveTabSessionMeta(tab, tab.SessionPath); err != nil {
		t.Fatal(err)
	}
	app.tabs[tab.ID], app.activeTabID = tab, tab.ID
	app.tabOrder = []string{tab.ID}
	t.Cleanup(func() {
		for _, current := range app.tabs {
			if current.Ctrl != nil {
				current.Ctrl.Close()
			}
		}
	})
	return app, tab, host
}

func registerSessionBrowser(t *testing.T, s *browserService, tab *WorkspaceTab) (string, string) {
	t.Helper()
	key := browserStorageKey(tab.ID, tab.TopicID, tab.Scope, tab.WorkspaceRoot)
	profile := browserProfileKey(key, tab.Scope, tab.WorkspaceRoot)
	if err := s.register(tab.ID, profile, key); err != nil {
		t.Fatal(err)
	}
	return key, profile
}

func TestNewSessionBrowserMetadataProtection(t *testing.T) {
	for _, scope := range []string{"global", "project"} {
		t.Run(scope, func(t *testing.T) {
			app, old, _ := newSessionBrowserFixture(t, scope, false)
			s := app.browser
			key := browserStorageKey(old.ID, old.TopicID, scope, old.WorkspaceRoot)
			path := s.metadataPath(key)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			broken := []byte("{")
			if err := os.WriteFile(path, broken, 0600); err != nil {
				t.Fatal(err)
			}
			if err := app.NewSession(); err != nil {
				t.Fatal(err)
			}
			if app.activeTabID == old.ID || app.activeTab().TopicID == old.TopicID {
				t.Fatal("unloaded damaged browser topic was treated as blank")
			}
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, broken) {
				t.Fatal("damaged metadata was replaced", err)
			}
		})
	}
}

func TestNewSessionBrowserFailedRotationKeepsOwner(t *testing.T) {
	for _, cause := range []string{"pending", "read-only", "rebuilding", "snapshot", "layout"} {
		t.Run(cause, func(t *testing.T) {
			app, old, host := newSessionBrowserFixture(t, "global", true)
			s := app.browser
			registerSessionBrowser(t, s, old)
			page := s.command(context.Background(), old.ID, BrowserCommand{Op: "new"})
			if page.Error != "" {
				t.Fatal(page.Error)
			}
			switch cause {
			case "pending":
				old.pendingSubmitCount = 1
			case "read-only":
				old.ReadOnly = true
			case "rebuilding":
				old.runtimeReconfiguring = true
			case "snapshot":
				old.Ctrl.SetSessionPath(filepath.Join(t.TempDir(), "invalid", "synthetic.jsonl"))
				if err := os.WriteFile(filepath.Dir(old.Ctrl.SessionPath()), []byte("blocked"), 0600); err != nil {
					t.Fatal(err)
				}
			case "layout":
				app.modelMigrationErr = "synthetic layout failure"
			}
			if err := app.NewSession(); err == nil {
				t.Fatal("unsafe rotation succeeded")
			}
			if app.activeTab() != old || !slices.Equal(app.tabOrder, []string{old.ID}) || s.revoked[old.ID] ||
				s.state(old.ID).ActiveTabID != page.ActiveTabID || len(host.tabs) != 1 {
				t.Fatal("failed rotation detached the original tab or browser")
			}
			if !slices.Equal(loadProjectsFile().GlobalTopics, []string{old.TopicID}) {
				t.Fatal("failed rotation leaked an indexed empty topic")
			}
		})
	}
}

func TestNewSessionBrowserChooserKeepsExistingOwner(t *testing.T) {
	for _, scope := range []string{"global", "project"} {
		t.Run(scope, func(t *testing.T) {
			app, old, _ := newSessionBrowserFixture(t, scope, false)
			s := app.browser
			registerSessionBrowser(t, s, old)
			if err := app.NewSession(); err != nil || app.activeTab() != old || s.revoked[old.ID] {
				t.Fatal("empty browser registration alone should not rotate a blank transcript", err)
			}
			page := s.command(context.Background(), old.ID, BrowserCommand{Op: "new", Value: "https://example.test/original"})
			if page.Error != "" {
				t.Fatal(page.Error)
			}
			meta, err := app.EnsureBlankTab(scope, old.WorkspaceRoot)
			if err != nil {
				t.Fatal(err)
			}
			if meta.ID == old.ID || meta.TopicID == old.TopicID || !meta.Active || meta.ID != app.activeTabID ||
				meta.ID != loadTabsFile().ActiveTab || app.tabs[old.ID] != old || s.revoked[old.ID] || s.state(old.ID).ActiveTabID != page.ActiveTabID {
				t.Fatal("chooser reused browser-only work, released the old owner or returned a stale active ID")
			}
			if (meta.WorkspaceRoot == old.WorkspaceRoot) != (scope == "project") {
				t.Fatal("incorrect new workspace scope")
			}
			registerSessionBrowser(t, s, app.activeTab())
			if len(s.state(meta.ID).Tabs) != 0 {
				t.Fatal("newly selected conversation inherited another owner's pages")
			}
			if err := app.CloseTab(old.ID); err != nil {
				t.Fatal(err)
			}
			// Occupy the second draft in either scope; it now owns browser work.
			if state := s.command(context.Background(), meta.ID, BrowserCommand{Op: "new"}); state.Error != "" {
				t.Fatal(state.Error)
			}
			other, err := app.EnsureBlankTab(scope, old.WorkspaceRoot)
			if err != nil || other.TopicID == old.TopicID || other.ID == meta.ID || other.ID != app.activeTabID {
				t.Fatal("chooser reused a closed browser-only topic or stale owner", err)
			}
		})
	}
}

func TestNewSessionBrowserProjectAliasAndIsolation(t *testing.T) {
	app, old, _ := newSessionBrowserFixture(t, "project", false)
	s := app.browser
	key, profile := registerSessionBrowser(t, s, old)
	alias := strings.ToUpper(old.WorkspaceRoot)
	if runtime.GOOS != "windows" {
		alias = filepath.Join(t.TempDir(), "alias")
		if err := os.Symlink(old.WorkspaceRoot, alias); err != nil {
			t.Skip(err)
		}
	}
	if alias == old.WorkspaceRoot {
		t.Fatal("fixture did not create an alias")
	}
	blank, err := app.EnsureBlankTab("project", alias)
	if err != nil || blank.ID != old.ID || blank.WorkspaceRoot != old.WorkspaceRoot {
		t.Fatal("alias did not select the original empty workspace", err)
	}
	if page := s.command(context.Background(), old.ID, BrowserCommand{Op: "new"}); page.Error != "" {
		t.Fatal(page.Error)
	}
	same, err := app.OpenProjectTab(alias, " "+old.TopicID+" ")
	if err != nil || same.ID != old.ID || len(app.tabs) != 1 || len(loadProjectsFile().Projects) != 1 {
		t.Fatal("history alias created another owner or project entry", err)
	}
	other, err := app.OpenProjectTab(t.TempDir(), old.TopicID)
	if err != nil || other.ID == old.ID {
		t.Fatal("different project was merged", err)
	}
	otherKey, otherProfile := registerSessionBrowser(t, s, app.activeTab())
	if otherKey == key || otherProfile == profile || len(s.state(other.ID).Tabs) != 0 {
		t.Fatal("other project inherited browser storage or pages")
	}
}

func TestNewSessionBrowserChooserLayoutFailure(t *testing.T) {
	app, old, _ := newSessionBrowserFixture(t, "project", false)
	s := app.browser
	registerSessionBrowser(t, s, old)
	if st := s.command(context.Background(), old.ID, BrowserCommand{Op: "new"}); st.Error != "" {
		t.Fatal(st.Error)
	}
	app.modelMigrationErr = "synthetic layout failure"
	if _, err := app.EnsureBlankTab("project", old.WorkspaceRoot); err == nil {
		t.Fatal("chooser returned a tab it could not persist")
	}
	projects := loadProjectsFile().Projects
	if app.activeTab() != old || len(app.tabs) != 1 || !slices.Equal(app.tabOrder, []string{old.ID}) ||
		len(projects) != 1 || len(projects[0].Topics) != 0 || s.revoked[old.ID] {
		t.Fatal("failed chooser left a partial tab, index or owner change")
	}
}

func TestNewSessionBrowserOwnerRotationAndReopen(t *testing.T) {
	for _, tc := range []struct {
		name, scope   string
		history, page bool
	}{
		{"global-browser-only", "global", false, true},
		{"global-history-and-page", "global", true, true},
		{"global-registered-empty-browser", "global", true, false},
		{"project-browser-only", "project", false, true},
		{"project-history-and-page", "project", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, old, host := newSessionBrowserFixture(t, tc.scope, tc.history)
			s := app.browser
			app.tabs["left"] = &WorkspaceTab{ID: "left", Scope: "global", TopicID: "left"}
			app.tabs["right"] = &WorkspaceTab{ID: "right", Scope: "global", TopicID: "right"}
			app.tabOrder = []string{"left", old.ID, "right"}
			oldKey, oldProfile := registerSessionBrowser(t, s, old)
			wantHistory := app.HistoryForTab(old.ID)
			const url = "https://example.test/synthetic"
			var pageID string
			if tc.page {
				state := s.command(context.Background(), old.ID, BrowserCommand{Op: "new", Value: url})
				if state.Error != "" {
					t.Fatal(state.Error)
				}
				pageID = state.ActiveTabID
				if err := s.present(context.Background(), old.ID, BrowserViewport{TabID: pageID, Visible: true, Width: 480, Height: 360, Scale: 1}); err != nil {
					t.Fatal(err)
				}
			}
			s.host = &tabCleanupHost{browserFake: host, check: func(event string) {
				if !app.mu.TryLock() {
					t.Errorf("App.mu held during %s", event)
					return
				}
				defer app.mu.Unlock()
				if app.tabs[old.ID] != nil || app.activeTabID == old.ID {
					t.Errorf("old tab still active during %s", event)
				}
			}}
			if err := app.NewSession(); err != nil {
				t.Fatal(err)
			}
			next := app.activeTab()
			if next == nil || next == old || next.ID == old.ID || next.TopicID == old.TopicID || next.Scope != old.Scope ||
				next.sink == old.sink || next.sink.tabID != next.ID || old.sink.tabID != old.ID || next.SessionPath != "" {
				t.Fatal("new topic reused runtime, sink, transcript or topic identity")
			}
			if next.model != old.model || next.toolApprovalMode != control.ToolApprovalAuto || next.mode != "normal" ||
				next.askWorkflow || next.stepThinking || next.goal != "" {
				t.Fatal("preference inheritance or temporary-mode reset failed")
			}
			if tc.scope == "global" {
				if next.WorkspaceRoot == old.WorkspaceRoot || next.WorkspaceRoot != independentWorkspaceRoot(next.TopicID) {
					t.Fatal("independent workspace was reused")
				}
			} else if next.WorkspaceRoot != old.WorkspaceRoot {
				t.Fatal("project root changed")
			}
			layout := loadTabsFile()
			if !slices.Equal(app.tabOrder, []string{"left", next.ID, "right"}) || layout.ActiveTab != next.ID ||
				len(layout.Tabs) != 3 || layout.Tabs[1].ID != next.ID || layout.Tabs[1].TopicID != next.TopicID || layout.Tabs[1].SessionPath != "" {
				t.Fatal("new tab order, active ID or topic was not persisted")
			}
			if host.view.Visible || len(host.tabs) != 0 || s.owners[old.ID] != nil || !s.revoked[old.ID] {
				t.Fatal("old owner survived session rotation")
			}
			if err := s.register(old.ID, oldProfile, oldKey); !errors.Is(err, errBrowserStopped) {
				t.Fatal("stale owner reattached", err)
			}
			newKey, newProfile := registerSessionBrowser(t, s, next)
			if newKey == oldKey || (newProfile == oldProfile) != (tc.scope == "project") || len(s.state(next.ID).Tabs) != 0 {
				t.Fatal("new topic inherited pages or crossed a profile boundary")
			}
			if tc.history {
				if _, err := os.Stat(old.SessionPath); err != nil {
					t.Fatal("old transcript not snapshotted", err)
				}
			}
			var reopened TabMeta
			var err error
			if tc.scope == "global" {
				reopened, err = app.OpenGlobalTab(old.TopicID)
			} else {
				reopened, err = app.OpenProjectTab(old.WorkspaceRoot, old.TopicID)
			}
			if err != nil || reopened.ID == old.ID || reopened.ID == next.ID || reopened.ID != app.activeTabID {
				t.Fatal("failed to reopen the old topic with a fresh owner", err)
			}
			key, profile := registerSessionBrowser(t, s, app.activeTab())
			state := s.state(reopened.ID)
			if key != oldKey || profile != oldProfile || state.Error != "" || len(host.tabs) != 0 {
				t.Fatal("old storage identity or lazy restore lost", state.Error)
			}
			if tc.page && (len(state.Tabs) != 1 || state.Tabs[0].URL != url || state.ActiveTabID == pageID) {
				t.Fatal("restored page lost its URL or reused a native ID")
			}
			if tc.history {
				// Mirror the history drawer: select the original topic, then
				// target that exact tab even if focus has changed in the interim.
				target := app.activeTab()
				target.Ctrl = control.New(control.Options{
					Executor:   agent.New(nil, nil, agent.NewSession(""), agent.Options{}, event.Discard),
					SessionDir: filepath.Dir(old.SessionPath), Sink: event.Discard,
				})
				target.Ready, target.StartupErr = true, ""
				if err := app.SetActiveTab(next.ID); err != nil {
					t.Fatal(err)
				}
				messages, err := app.ResumeSessionForTab(reopened.ID, old.SessionPath)
				if err != nil || len(wantHistory) == 0 || !slices.EqualFunc(messages, wantHistory, func(a, b HistoryMessage) bool {
					return a.Role == b.Role && a.Content == b.Content
				}) {
					t.Fatalf("restored history differs: got %d, want %d, err=%v", len(messages), len(wantHistory), err)
				}
				if target.Ctrl.SessionPath() != old.SessionPath ||
					app.activeTabID != next.ID || next.SessionPath != "" || len(s.state(next.ID).Tabs) != 0 ||
					s.state(target.ID).ActiveTabID != state.ActiveTabID {
					t.Fatal("resume targeted the wrong transcript or browser")
				}
			}
		})
	}
}
