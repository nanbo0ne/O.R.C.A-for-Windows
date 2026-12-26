package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

const (
	flowAccount = whaleStackProvider + "/lens-main"
	flowRelay   = "Relay/lens-main"
	flowURL     = "https://relay.invalid/v1"
	flowFirst   = "synthetic-first-message"
)

// Intercept after boot resolves the provider, before any transport. The reply
// identifies the actual binding without recording credentials or message text.
type studioFlowProvider struct{ name, binding string }

func (p studioFlowProvider) Name() string { return p.name }

func (p studioFlowProvider) Stream(_ context.Context, r provider.Request) (<-chan provider.Chunk, error) {
	reply := p.binding
	for _, m := range r.Messages {
		if m.Role == provider.RoleUser && strings.Contains(m.Content, flowFirst) {
			reply += " with history"
			break
		}
	}
	out := make(chan provider.Chunk, 2)
	out <- provider.Chunk{Type: provider.ChunkText, Text: reply}
	out <- provider.Chunk{Type: provider.ChunkDone}
	close(out)
	return out, nil
}

func studioFlowFixture(t *testing.T) (*App, *WorkspaceTab) {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("TMP", tmp)
	t.Setenv("TEMP", tmp)
	t.Setenv(whaleStackKeyEnv, "synthetic-account")
	t.Setenv("STUDIO_FLOW_RELAY_KEY", "synthetic-relay")
	a, _ := mainConversationFixture(t)
	path := config.UserConfigPath()
	cfg := config.LoadForEdit(path)
	cfg.DefaultModel = flowAccount
	cfg.Providers = []config.ProviderEntry{
		{Name: whaleStackProvider, Kind: "openai", Model: "lens-main", BaseURL: whaleTestBase, APIKeyEnv: whaleStackKeyEnv},
		{Name: "Relay", Kind: "openai", Model: "lens-main", BaseURL: flowURL, APIKeyEnv: "STUDIO_FLOW_RELAY_KEY"},
	}
	cfg.Desktop.ProviderAccess = []string{whaleStackProvider, "Relay"}
	if err := cfg.SaveTo(path); err != nil {
		t.Fatal(err)
	}
	publishWhaleCatalog(whaleTestBase, "synthetic-account", whaleCatalog{{ID: "lens-main"}})
	t.Cleanup(func() { publishWhaleCatalog("", "", nil) })
	meta, err := a.EnsureBlankTab("global", "")
	if err != nil {
		t.Fatal(err)
	}
	return a, mainConversationTab(t, a, meta.ID)
}

// The switch API requires an app context. Keep synchronous builds and turns
// outside the Wails event loop, as in mainConversationFixture.
func studioFlowSelect(a *App, tab *WorkspaceTab, ref string) error {
	a.ctx = context.Background()
	defer func() {
		a.ctx = nil
		if tab != nil && tab.sink != nil {
			tab.sink.ctx = nil
		}
	}()
	if tab == nil {
		return a.SetDefaultModel(ref)
	}
	return a.SetModelForTab(tab.ID, ref)
}

func studioFlowRestart(t *testing.T, a *App) {
	t.Helper()
	for _, tab := range a.tabs {
		if ctrl := tab.Ctrl; ctrl != nil {
			ctrl.Retire()
			if !finishRetiredController(t.Context(), ctrl) {
				t.Fatal("could not save synthetic conversation at shutdown")
			}
		}
	}
	a.tabs, a.tabOrder, a.activeTabID = map[string]*WorkspaceTab{}, nil, ""
	a.closedTopicModels, a.recentPrefs = nil, recentConversationPrefs{}
	a.restoreOrBuildTabs()
}

func studioFlowBlockSave(t *testing.T) func() {
	t.Helper()
	// A directory at the snapshot path fails even with elevated permissions.
	path := filepath.Join(desktopConfigDir(), tabsFileName)
	if err := os.Rename(path, path+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".saved", path); err != nil {
			t.Fatal(err)
		}
	}
}

func studioFlowTurn(t *testing.T, tab *WorkspaceTab, text, want string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := tab.Ctrl.RunTurn(ctx, text); err != nil {
		t.Fatal(err)
	}
	waitForAutosaveIdle(t, tab)
	h := tab.Ctrl.History()
	if len(h) == 0 || h[len(h)-1].Role != provider.RoleAssistant {
		t.Fatal("missing synthetic reply")
	}
	if got := h[len(h)-1].Content; got != want+" with history" {
		t.Errorf("stream binding: got %q, want %q with history", got, want)
	}
	if got := tab.Ctrl.ContextMetadata().ModelRef; got != want || tab.model != want {
		t.Errorf("controller=%q tab=%q, want %q", got, tab.model, want)
	}
}

func TestStudioUserFlow(t *testing.T) {
	// Decorators are process-wide and append-only. Limit the stub to this
	// serial test and pass through unchanged after the last subtest.
	var active atomic.Bool
	active.Store(true)
	t.Cleanup(func() { active.Store(false) })
	provider.RegisterDecorator(func(c provider.Config, original provider.Provider) provider.Provider {
		if !active.Load() {
			return original
		}
		binding := "unexpected synthetic binding"
		switch {
		case c.Name == whaleStackProvider && c.BaseURL == whaleTestBase && c.APIKey == "synthetic-account":
			binding = c.Name + "/" + c.Model
		case c.Name == "Relay" && c.BaseURL == flowURL && c.APIKey == "synthetic-relay":
			binding = c.Name + "/" + c.Model
		}
		return studioFlowProvider{c.Name, binding}
	})

	t.Run("explicit_switch_and_restart", func(t *testing.T) {
		a, tab := studioFlowFixture(t)
		studioFlowTurn(t, tab, flowFirst, flowAccount)
		path, id := tab.Ctrl.SessionPath(), tab.Ctrl.SessionIdentity()
		if err := studioFlowSelect(a, nil, flowAccount); err != nil {
			t.Fatal(err)
		}
		if err := studioFlowSelect(a, tab, flowRelay); err != nil {
			t.Fatal(err)
		}
		studioFlowTurn(t, tab, "synthetic second", flowRelay)
		studioFlowRestart(t, a)
		restored := mainConversationTab(t, a, tab.ID)
		if restored.Ctrl.SessionIdentity() != id || !sameHistoryPath(restored.Ctrl.SessionPath(), path) {
			t.Fatal("switch or restart lost the session identity")
		}
		studioFlowTurn(t, restored, "synthetic third", flowRelay)
		next, err := a.EnsureBlankTab("global", "")
		if err != nil {
			t.Fatal(err)
		}
		studioFlowTurn(t, mainConversationTab(t, a, next.ID), flowFirst, flowAccount)
	})

	t.Run("closed_history_after_default_change", func(t *testing.T) {
		a, tab := studioFlowFixture(t)
		studioFlowTurn(t, tab, flowFirst, flowAccount)
		id := tab.Ctrl.SessionIdentity()
		if err := studioFlowSelect(a, nil, flowRelay); err != nil {
			t.Fatal(err)
		}
		next, err := a.EnsureBlankTab("global", "")
		if err != nil {
			t.Fatal(err)
		}
		if mainConversationTab(t, a, next.ID).model != flowRelay {
			t.Fatal("new draft did not inherit the relay default")
		}
		if err := a.CloseTab(tab.ID); err != nil {
			t.Fatal(err)
		}
		meta, err := a.OpenGlobalTab(tab.TopicID)
		if err != nil {
			t.Fatal(err)
		}
		reopened := mainConversationTab(t, a, meta.ID)
		if reopened.Ctrl.SessionIdentity() != id {
			t.Fatal("did not reopen the original history")
		}
		studioFlowTurn(t, reopened, "synthetic continuation", flowAccount)
	})

	t.Run("relay_history_after_new_and_restart", func(t *testing.T) {
		a, tab := studioFlowFixture(t)
		studioFlowTurn(t, tab, flowFirst, flowAccount)
		if err := studioFlowSelect(a, nil, flowAccount); err != nil {
			t.Fatal(err)
		}
		if err := studioFlowSelect(a, tab, flowRelay); err != nil {
			t.Fatal(err)
		}
		// No turn on the new source yet: the filename still hints at the old one.
		if err := a.NewSession(); err != nil {
			t.Fatal(err)
		}
		studioFlowRestart(t, a)
		if a.activeTab() == nil || a.activeTab().model != flowAccount {
			t.Fatal("new draft lost the account default")
		}
		meta, err := a.OpenGlobalTab(tab.TopicID)
		if err != nil {
			t.Fatal(err)
		}
		studioFlowTurn(t, mainConversationTab(t, a, meta.ID), "synthetic continuation", flowRelay)
	})

	t.Run("closed_account_history_after_signout", func(t *testing.T) {
		a, tab := studioFlowFixture(t)
		studioFlowTurn(t, tab, flowFirst, flowAccount)
		if err := studioFlowSelect(a, nil, flowRelay); err != nil {
			t.Fatal(err)
		}
		if _, err := a.EnsureBlankTab("global", ""); err != nil {
			t.Fatal(err)
		}
		if err := a.CloseTab(tab.ID); err != nil {
			t.Fatal(err)
		}
		if err := a.WhaleStackSignOut("1"); err != nil {
			t.Fatal(err)
		}
		meta, err := a.OpenGlobalTab(tab.TopicID)
		if err != nil {
			t.Fatal(err)
		}
		offline := a.tabByID(meta.ID)
		if offline == nil || offline.Ctrl != nil || offline.model != flowAccount || len(a.HistoryForTab(meta.ID)) == 0 {
			t.Fatal("signed-out history must remain readable without a relay controller")
		}
		restore := studioFlowBlockSave(t)
		if err := studioFlowSelect(a, offline, flowRelay); err == nil || offline.Ctrl != nil || offline.model != flowAccount {
			t.Fatal("unsaved recovery must leave the original source offline")
		}
		restore()
		if err := studioFlowSelect(a, offline, flowRelay); err != nil {
			t.Fatal(err)
		}
		studioFlowTurn(t, mainConversationTab(t, a, meta.ID), "synthetic opt-in", flowRelay)
	})

	t.Run("project_scoped_closed_history", func(t *testing.T) {
		a, _ := studioFlowFixture(t)
		if err := studioFlowSelect(a, nil, flowAccount); err != nil {
			t.Fatal(err)
		}
		open := func(root string) *WorkspaceTab {
			t.Helper()
			meta, err := a.OpenProjectTab(root, "shared-topic-id")
			if err != nil {
				t.Fatal(err)
			}
			return mainConversationTab(t, a, meta.ID)
		}
		root := t.TempDir()
		first := open(root)
		if err := studioFlowSelect(a, first, flowRelay); err != nil {
			t.Fatal(err)
		}
		studioFlowTurn(t, first, flowFirst, flowRelay)
		if err := a.CloseTab(first.ID); err != nil {
			t.Fatal(err)
		}
		second := open(t.TempDir())
		studioFlowTurn(t, second, flowFirst, flowAccount)
		if err := a.CloseTab(second.ID); err != nil {
			t.Fatal(err)
		}
		studioFlowTurn(t, open(root), "synthetic continuation", flowRelay)
	})

	t.Run("concurrent_tab_edit", func(t *testing.T) {
		a, tab := studioFlowFixture(t)
		studioFlowTurn(t, tab, flowFirst, flowAccount)
		studioFlowRestart(t, a)
		tab = mainConversationTab(t, a, tab.ID)
		path := filepath.Join(desktopConfigDir(), tabsFileName)
		const changed = `{"tabs":[],"external":"synthetic"}`
		if err := atomicDesktopModelState(path, []byte(changed)); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := studioFlowSelect(a, tab, flowRelay); err == nil || tab.model != flowAccount {
				t.Fatal("switch ignored an external snapshot change")
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != changed {
				t.Fatal("switch overwrote a concurrent edit")
			}
		}
	})

	t.Run("switch_persistence_failure", func(t *testing.T) {
		a, tab := studioFlowFixture(t)
		studioFlowTurn(t, tab, flowFirst, flowAccount)
		studioFlowRestart(t, a)
		tab = mainConversationTab(t, a, tab.ID)
		if a.modelMigrationSnapshot == nil {
			t.Fatal("missing restart snapshot protection")
		}
		ctrl, prefs := tab.Ctrl, a.recentPrefs
		restore := studioFlowBlockSave(t)
		if err := studioFlowSelect(a, tab, flowRelay); err == nil {
			t.Error("switch reported success despite an unwritable tab snapshot")
		}
		if tab.Ctrl != ctrl || ctrl.Retired() || a.recentPrefs != prefs || a.MetaForTab(tab.ID).StartupErr != "" {
			t.Fatal("failed save replaced the active controller or recent preferences")
		}
		if tab.model != flowAccount || tab.Ctrl.ContextMetadata().ModelRef != flowAccount {
			t.Error("failed save left the conversation on an unpersisted provider")
		}
		restore()
		studioFlowTurn(t, tab, "synthetic original", flowAccount)
		if err := studioFlowSelect(a, tab, flowRelay); err != nil {
			t.Fatal(err)
		}
		studioFlowTurn(t, tab, "synthetic retry", flowRelay)
	})
}
