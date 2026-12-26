package main

import (
	"context"
	"errors"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/boot"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

func TestStudioUnconfiguredTabIsUsableWithoutNetwork(t *testing.T) {
	a, probe := mainConversationFixture(t)
	t.Setenv("STUDIO_TEST_UNCONFIGURED", "")
	path := config.UserConfigPath()
	c := config.LoadForEdit(path)
	e, _ := c.Provider("fake")
	e.Keyless, e.APIKeyEnv = false, "STUDIO_TEST_UNCONFIGURED"
	if err := c.SaveTo(path); err != nil {
		t.Fatal(err)
	}
	first, err := a.EnsureBlankTab("global", "")
	if err != nil {
		t.Fatal(err)
	}
	tab := mainConversationTab(t, a, first.ID)
	if !a.MetaForTab(first.ID).NeedsModel || tab.StartupErr != "" || !first.Draft {
		t.Fatal("a fresh unconfigured tab needs a model, not a startup error")
	}
	for _, err := range []error{a.SubmitToTab(tab.ID, "synthetic request"), a.SubmitDisplayToTab(tab.ID, "stub", "synthetic"), tab.Ctrl.RunTurn(context.Background(), "synthetic")} {
		if !errors.Is(err, errDesktopModelNotConnected) && !errors.Is(err, boot.ErrModelNotConnected) {
			t.Fatalf("unconfigured tab admitted a request: %v", err)
		}
	}
	again, err := a.EnsureBlankTab("global", "")
	if err != nil || again.ID != tab.ID || !again.Draft || len(probe.requests) != 0 || len(loadProjectsFile().GlobalTopics) != 0 {
		t.Fatalf("unexpected model request or history: %v", err)
	}
}

func TestStudioDefaultOnlyChangesNextConversation(t *testing.T) {
	a, probe := mainConversationFixture(t)
	path := config.UserConfigPath()
	c := config.LoadForEdit(path)
	entry, _ := c.Provider("fake")
	other := *entry
	other.Name, other.BaseURL = "other", "http://127.0.0.1:1/v1"
	if err := c.UpsertProvider(other); err != nil {
		t.Fatal(err)
	}
	c.Desktop.ProviderAccess = []string{"fake", "other"}
	if err := c.SaveTo(path); err != nil {
		t.Fatal(err)
	}
	first, err := a.EnsureBlankTab("global", "")
	if err != nil {
		t.Fatal(err)
	}
	tab := mainConversationTab(t, a, first.ID)
	ctrl, model := tab.Ctrl, tab.model
	if err := ctrl.RunTurn(context.Background(), "synthetic first turn"); err != nil {
		t.Fatal(err)
	}
	probe.next(t)
	waitForAutosaveIdle(t, tab)
	const ref = "other/synthetic"
	if err := a.SetDefaultModel(ref); err != nil {
		t.Fatal(err)
	}
	if tab.Ctrl != ctrl || tab.model != model || ctrl.Retired() || config.LoadForEdit(path).DefaultModel != ref {
		t.Fatal("default change must not replace or redirect a live conversation")
	}
	a.mu.Lock()
	a.rememberConversationPrefsLocked(tab)
	a.mu.Unlock()
	second, err := a.EnsureBlankTab("global", "")
	if err != nil {
		t.Fatal(err)
	}
	next := mainConversationTab(t, a, second.ID)
	if next.ID == first.ID || next.model != ref || !next.draft || len(probe.requests) != 0 {
		t.Fatalf("new conversation did not follow the explicit default: %q", next.model)
	}
}
