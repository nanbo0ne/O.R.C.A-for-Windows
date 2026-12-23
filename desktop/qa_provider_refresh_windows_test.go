package main

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

func qaRefreshPin(t *testing.T, scope, topic, root string) desktopTabEntry {
	t.Helper()
	path := agent.NewSessionPath(desktopSessionDir(root), "pinned")
	s := agent.NewSession("synthetic")
	s.Add(provider.Message{Role: provider.RoleUser, Content: "original turn"})
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	if err := agent.SaveBranchMeta(path, agent.BranchMeta{Scope: scope, TopicID: topic, WorkspaceRoot: root}); err != nil {
		t.Fatal(err)
	}
	return desktopTabEntry{ID: "background", Scope: scope, TopicID: topic, WorkspaceRoot: root, SessionPath: path,
		Model: "synthetic/second"}
}

func qaRefreshPair(t *testing.T) (*App, ProviderView, desktopTabEntry) {
	t.Helper()
	setup, _ := qaEmptyDesktop(t)
	p := qaRecoveryProvider()
	if err := setup.SaveProvider(p); err != nil {
		t.Fatal(err)
	}
	const topic = "second-topic"
	entry := qaRefreshPin(t, "global", topic, independentWorkspaceRoot(topic))
	a := qaRecoveryApp(t, desktopTabEntry{ID: "front", Scope: "global", TopicID: "first-topic"}, entry)
	p.QADraft = &QAProviderDraft{Key: "synthetic-original"}
	if err := a.SaveProvider(p); err != nil {
		t.Fatal(err)
	}
	if err := a.SetActiveTab(entry.ID); err != nil {
		t.Fatal(err)
	}
	assertQAResumed(t, a.tabs[entry.ID], entry.SessionPath, entry.Model)
	if err := a.SetActiveTab("front"); err != nil {
		t.Fatal(err)
	}
	p.QADraft = &QAProviderDraft{Key: "synthetic-replacement"}
	return a, p, entry
}

func TestQAProviderRefreshPinnedBackground(t *testing.T) {
	a, p, entry := qaRefreshPair(t)
	front, back := a.tabs["front"], a.tabs[entry.ID]
	for _, change := range []string{"form", "key", "legacy", "models"} {
		oldFront, oldBack := front.Ctrl, back.Ctrl
		var err error
		switch change {
		case "form":
			p.BaseURL = "http://127.0.0.1:2/v1"
			err = a.SaveProvider(p)
		case "key":
			err = a.SetProviderKey(p.APIKeyEnv, "synthetic-rotated")
		case "legacy":
			p.QADraft = nil
			p.ContextWindow *= 2
			err = a.SaveProvider(p)
		case "models":
			err = a.UpdateProviderModels(p.Name, []string{"first", "second", "third"}, "first")
		}
		if err != nil {
			t.Fatalf("%s: %v", change, err)
		}
		if !oldFront.Retired() || !oldBack.Retired() || front.Ctrl == nil || front.Ctrl == oldFront ||
			back.Ctrl != nil || !back.qaAwaitingModel || back.SessionPath != entry.SessionPath || back.model != entry.Model {
			t.Fatalf("%s: old controller survived or background pin was lost", change)
		}
		if err := a.SetActiveTab(entry.ID); err != nil {
			t.Fatal(err)
		}
		assertQAResumed(t, back, entry.SessionPath, entry.Model)
		if back.Ctrl == oldBack || back.Ctrl.Retired() {
			t.Fatalf("%s: activation reused retired controller", change)
		}
		cfg, err := config.LoadForRoot(back.WorkspaceRoot)
		if err != nil {
			t.Fatal(err)
		}
		model, ok := cfg.ResolveModel(back.model)
		wantKey := "synthetic-rotated"
		if change == "form" {
			wantKey = "synthetic-replacement"
		}
		if !ok || model.BaseURL != p.BaseURL || model.APIKey() != wantKey {
			t.Fatalf("%s: wrong local provider after activation", change)
		}
		if err := a.SetActiveTab("front"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestQAProviderRefreshBusyIsAtomic(t *testing.T) {
	a, p, entry := qaRefreshPair(t)
	p.BaseURL = "http://127.0.0.1:2/v1"
	back := a.tabs[entry.ID]
	old := back.Ctrl
	before, err := os.ReadFile(config.UserConfigPath())
	if err != nil {
		t.Fatal(err)
	}
	credentials, err := os.ReadFile(config.UserCredentialsPath())
	if err != nil {
		t.Fatal(err)
	}
	check := func(err error) {
		t.Helper()
		if !errors.Is(err, errQAProviderBusy) || back.Ctrl != old || old.Retired() {
			t.Fatalf("busy change did not leave original controller intact: %v", err)
		}
		qaUnchanged(t, config.UserConfigPath(), before)
		qaUnchanged(t, config.UserCredentialsPath(), credentials)
	}
	back.pendingSubmitCount = 1
	check(a.SaveProvider(p))
	check(a.SetProviderKey(p.APIKeyEnv, "synthetic-changed"))
	check(a.ClearProviderKey(p.APIKeyEnv))
	back.pendingSubmitCount = 0
	back.submitMu.Lock()
	check(a.SaveProvider(p))
	back.submitMu.Unlock()
	back.runtimeMu.Lock()
	check(a.SaveProvider(p))
	back.runtimeMu.Unlock()
	release, err := old.BeginPermissionUpdate()
	if err != nil {
		t.Fatal(err)
	}
	defer release(nil)
	check(a.SaveProvider(p))
}

func TestQAProviderRefreshRunningAdmission(t *testing.T) {
	a, _ := qaEmptyDesktop(t)
	p := qaRecoveryProvider()
	p.Keyless = true
	if err := a.SaveProvider(p); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(config.UserConfigPath())
	if err != nil {
		t.Fatal(err)
	}
	p.BaseURL = "http://127.0.0.1:2/v1"
	back := &WorkspaceTab{ID: "busy", model: "synthetic/first"}
	a.tabs[back.ID] = back
	stop := errors.New("synthetic lease refused")
	// Exercise Running without creating a model, runner or executor.
	back.Ctrl = control.New(control.Options{TurnLease: func(context.Context, string) (func(), error) {
		if !back.Ctrl.Running() || !errors.Is(a.SaveProvider(p), errQAProviderBusy) {
			t.Fatal("running background turn did not block the edit")
		}
		return nil, stop
	}})
	defer back.Ctrl.Close()
	if err := back.Ctrl.RunTurn(t.Context(), "synthetic"); !errors.Is(err, stop) {
		t.Fatalf("lease barrier: %v", err)
	}
	qaUnchanged(t, config.UserConfigPath(), before)
}

func TestQAProviderRefreshRemoval(t *testing.T) {
	a, p, entry := qaRefreshPair(t)
	other := qaRecoveryProvider()
	other.Name, other.Keyless, other.APIKeyEnv = "alternate", true, ""
	if err := a.SaveProvider(other); err != nil {
		t.Fatal(err)
	}
	if err := a.SetActiveTab(entry.ID); err != nil {
		t.Fatal(err)
	}
	old := a.tabs[entry.ID].Ctrl
	if err := a.SetActiveTab("front"); err != nil {
		t.Fatal(err)
	}
	if err := a.RemoveProviderAccess(p.Name); err != nil {
		t.Fatal(err)
	}
	if !old.Retired() || a.tabs[entry.ID].Ctrl != nil {
		t.Fatal("deleted provider retained a live controller")
	}
	if err := a.SetActiveTab(entry.ID); err != nil {
		t.Fatal(err)
	}
	assertQAResumed(t, a.tabs[entry.ID], entry.SessionPath, "alternate/first")
}

func TestQAProviderRefreshNoCrossProviderFallback(t *testing.T) {
	a, p, entry := qaRefreshPair(t)
	other := qaRecoveryProvider()
	other.Name, other.Keyless, other.APIKeyEnv = "alternate", true, ""
	if err := a.SaveProvider(other); err != nil {
		t.Fatal(err)
	}
	if err := a.SetActiveTab(entry.ID); err != nil {
		t.Fatal(err)
	}
	back := a.tabs[entry.ID]
	old := back.Ctrl
	if err := a.ClearProviderKey(p.APIKeyEnv); err != nil {
		t.Fatal(err)
	}
	if !old.Retired() || back.Ctrl != nil || !back.qaAwaitingModel || back.model != entry.Model || back.SessionPath != entry.SessionPath {
		t.Fatal("credential loss switched the explicit provider or lost its session")
	}
	if models := a.ModelsForTab(entry.ID); len(models) != 2 || models[0].Ref != "alternate/first" {
		t.Fatal("the keyless alternative should remain selectable")
	}
	if err := a.SetProviderKey(p.APIKeyEnv, "synthetic-restored"); err != nil {
		t.Fatal(err)
	}
	assertQAResumed(t, back, entry.SessionPath, entry.Model)
}

func qaRefreshAutomation(t *testing.T) (*App, desktopTabEntry) {
	t.Helper()
	qaEmptyDesktop(t)
	const topic = "automation-topic"
	qaWriteState(t, desktopProjectsFile, desktopProjectFile{AutomationMainTopicID: topic, AutomationTopics: []string{topic}})
	entry := qaRefreshPin(t, scopeAutomation, topic, automationWorkspaceRoot())
	a := qaRecoveryApp(t, desktopTabEntry{ID: "front", Scope: "global", TopicID: "one"}, entry)
	p := qaRecoveryProvider()
	p.Keyless, p.APIKeyEnv = true, ""
	if err := a.SaveProvider(p); err != nil {
		t.Fatal(err)
	}
	back := a.tabs[entry.ID]
	if back.Scope != scopeAutomation || back.Ctrl != nil || back.ReadOnly {
		t.Fatal("expected a blank, writable background automation tab")
	}
	return a, entry
}

func TestQAProviderRefreshBackgroundAutomation(t *testing.T) {
	a, entry := qaRefreshAutomation(t)
	back := a.tabs[entry.ID]
	front := a.tabs["front"].Ctrl
	if err := a.SetAutomationModel(entry.Model); err != nil {
		t.Fatal(err)
	}
	if back.qaAwaitingModel || a.activeTabID != "front" || a.tabs["front"].Ctrl != front {
		t.Fatal("automation switch changed the foreground or left automation waiting")
	}
	assertQAResumed(t, back, entry.SessionPath, entry.Model)
}

func TestQAProviderRefreshDamagedAutomation(t *testing.T) {
	a, entry := qaRefreshAutomation(t)
	corrupt := []byte("{")
	if err := os.WriteFile(entry.SessionPath, corrupt, 0600); err != nil {
		t.Fatal(err)
	}
	back := a.tabs[entry.ID]
	if err := a.SetAutomationModel(entry.Model); err == nil || back.Ctrl != nil || back.StartupErr == "" ||
		back.SessionPath != entry.SessionPath || back.runtimeReconfiguring {
		t.Fatal("damaged automation pin was silently replaced or left reconfiguring")
	}
	qaUnchanged(t, entry.SessionPath, corrupt)
}

func TestQAProviderRefreshManualModel(t *testing.T) {
	for _, tc := range []struct{ name, scope, request, want string }{
		{"same", "global", "synthetic/second", "synthetic/second"},
		{"switch", "project", "synthetic/first", "synthetic/first"},
		{"provider-name", "global", "synthetic", "synthetic/first"},
		{"damaged", "global", "synthetic/first", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setup, initial := qaEmptyDesktop(t)
			p := qaRecoveryProvider()
			if err := setup.SaveProvider(p); err != nil {
				t.Fatal(err)
			}
			const topic = "manual-topic"
			root := initial.WorkspaceRoot
			if tc.scope == "global" {
				root = independentWorkspaceRoot(topic)
			}
			entry := qaRefreshPin(t, tc.scope, topic, root)
			a := qaRecoveryApp(t, desktopTabEntry{ID: "front", Scope: "global", TopicID: "one"}, entry)
			p.Keyless, p.APIKeyEnv = true, ""
			if err := a.SaveProvider(p); err != nil {
				t.Fatal(err)
			}
			front, back := a.tabs["front"].Ctrl, a.tabs[entry.ID]
			if back.Ctrl != nil || !back.qaAwaitingModel || back.model != entry.Model {
				t.Fatal("expected a waiting tab with its original model")
			}
			if err := a.setModelForTab(entry.ID, "synthetic/first", true); err != nil || back.Ctrl != nil {
				t.Fatal("automatic empty-tab selection must not restore a saved conversation")
			}
			corrupt := []byte("{")
			if tc.want == "" {
				if err := os.WriteFile(entry.SessionPath, corrupt, 0600); err != nil {
					t.Fatal(err)
				}
			}
			err := a.SetModelForTab(entry.ID, tc.request)
			if a.activeTabID != "front" || a.tabs["front"].Ctrl != front || back.runtimeReconfiguring {
				t.Fatal("manual selection changed the foreground or left the tab reconfiguring")
			}
			if tc.want == "" {
				if err == nil || back.Ctrl != nil || back.SessionPath != entry.SessionPath || back.model != entry.Model {
					t.Fatal("manual selection replaced a damaged pin")
				}
				qaUnchanged(t, entry.SessionPath, corrupt)
				return
			}
			if err != nil || back.qaAwaitingModel || !back.Ready || back.StartupErr != "" {
				t.Fatalf("manual selection did not restore the waiting tab: %v", err)
			}
			assertQAResumed(t, back, entry.SessionPath, tc.want)
		})
	}
}

func TestQAProviderRefreshManualAlternate(t *testing.T) {
	setup, _ := qaEmptyDesktop(t)
	p := qaRecoveryProvider()
	if err := setup.SaveProvider(p); err != nil {
		t.Fatal(err)
	}
	const topic = "manual-alternate"
	entry := qaRefreshPin(t, "global", topic, independentWorkspaceRoot(topic))
	a := qaRecoveryApp(t, entry)
	p.Name, p.Keyless, p.APIKeyEnv = "alternate", true, ""
	if err := a.SaveProvider(p); err != nil {
		t.Fatal(err)
	}
	tab := a.tabs[entry.ID]
	if tab.Ctrl != nil || tab.model != entry.Model || !tab.qaAwaitingModel {
		t.Fatal("the alternate provider was selected without a manual choice")
	}
	if err := a.SetModel("alternate/first"); err != nil {
		t.Fatal(err)
	}
	assertQAResumed(t, tab, entry.SessionPath, "alternate/first")
}

func TestStableManualSameModelWithoutController(t *testing.T) {
	if qaEnabled() {
		t.Skip("ordinary desktop only")
	}
	t.Chdir(isolateDesktopUserDirs(t))
	tab := &WorkspaceTab{ID: "blank", Scope: "global", model: "synthetic/second"}
	a := &App{ctx: context.Background(), tabs: map[string]*WorkspaceTab{tab.ID: tab}}
	if err := a.SetModelForTab(tab.ID, tab.model); err != nil || tab.Ctrl != nil || tab.runtimeGeneration != 0 {
		t.Fatalf("ordinary desktop same-model selection was not a no-op: %v", err)
	}
}
