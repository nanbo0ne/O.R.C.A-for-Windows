package main

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

func qaEmptyDesktop(t *testing.T) (*App, *WorkspaceTab) {
	t.Helper()
	base := qaFixture(t)
	if err := initializeQAAt(base); err != nil {
		t.Fatal(err)
	}
	tab := &WorkspaceTab{ID: "synthetic", WorkspaceRoot: base, model: "deepseek/deepseek-flash"}
	a := &App{tabs: map[string]*WorkspaceTab{tab.ID: tab}, activeTabID: tab.ID}
	return a, tab
}

func TestQAPortableBlankStartAndManualProvider(t *testing.T) {
	for _, keyless := range []bool{true, false} {
		name := "keyed"
		if keyless {
			name = "keyless"
		}
		t.Run(name, func(t *testing.T) {
			a, tab := qaEmptyDesktop(t)
			if s := a.GetOnboardingState(); a.NeedsOnboarding() || s.HasCloudModel || len(s.Providers) != 0 {
				t.Fatal("QA must not require an account or offer presets")
			}
			v := a.Settings()
			if !v.PortableQA || v.CheckUpdates || v.Bot.Enabled || v.DefaultModel != "" ||
				len(v.Providers)+len(v.OfficialProviders) != 0 || strings.Join(v.ProviderKinds, ",") != "openai" {
				t.Fatal("unexpected empty QA settings")
			}
			a.buildTabController(tab)
			if workspaceNotReadyErr(tab) != errQALocalModel {
				t.Fatal("blank tab should request local setup, not report pending startup")
			}
			if !tab.Ready || tab.StartupErr != "" || tab.Ctrl != nil || tab.model != "" || tab.Label != "" || len(a.ModelsForTab(tab.ID)) != 0 {
				t.Fatal("an inherited default booted a model or left an unready tab")
			}
			p := ProviderView{Name: "qa-local", Kind: "openai", BaseURL: "http://127.0.0.1:12345/v1",
				APIKeyEnv: "QA_LOCAL_API_KEY", Models: []string{"synthetic"}, Keyless: keyless}
			if !keyless {
				// Key is saved before the form submits the provider itself.
				a.ctx, a.readyHook = context.Background(), func() {}
				if err := a.SetProviderKey(p.APIKeyEnv, "qa-only"); err != nil {
					t.Fatal(err)
				}
				a.ctx = nil
				if !tab.Ready || tab.Ctrl != nil {
					t.Fatal("saving a key alone started the controller")
				}
				if _, ok := os.LookupEnv(p.APIKeyEnv); ok {
					t.Fatal("QA credential leaked into process environment")
				}
			}
			if err := a.SaveProvider(p); err != nil {
				t.Fatal(err)
			}
			const want = "qa-local/synthetic"
			v = a.Settings()
			if v.DefaultModel != want || len(v.Providers) != 1 || v.Providers[0].KeySet == keyless || !v.Providers[0].Added {
				t.Fatalf("local provider not retained: default=%q providers=%d", v.DefaultModel, len(v.Providers))
			}
			cfg, err := config.LoadForRoot(tab.WorkspaceRoot)
			if err != nil {
				t.Fatal(err)
			}
			if qaTabModel(cfg, "deepseek/deepseek-flash") != want || qaTabModel(cfg, "") != want {
				t.Fatal("stale default displaced the local model")
			}
			if models := a.ModelsForTab(tab.ID); len(models) != 1 || models[0].Ref != want {
				t.Fatal("manual local model missing from picker")
			}
			if err := qaPrepareModels(cfg, want); err != nil || len(cfg.Providers) != 1 {
				t.Fatalf("controller catalog: %v", err)
			}
			if err := qaPrepareModels(cfg, "deepseek/deepseek-flash"); err != errQALocalModel {
				t.Fatal("controller accepted a legacy preset")
			}
			if !keyless {
				a.ctx = context.Background()
				if err := a.ClearProviderKey(p.APIKeyEnv); err != nil || !tab.Ready || tab.Ctrl != nil || len(a.Models()) != 0 {
					t.Fatalf("credential removal did not return to a blank workspace: %v", err)
				}
			}
		})
	}
}

func TestQAPortableNoRemoteBindings(t *testing.T) {
	a, _ := qaEmptyDesktop(t)
	for name, call := range map[string]func() error{
		"bot settings":    func() error { return a.SetBotSettings(BotSettingsView{Enabled: true}) },
		"bot secret":      func() error { return a.SetBotSecret("QA_BOT_SECRET", "test") },
		"bot clear":       func() error { return a.ClearBotSecret("QA_BOT_SECRET") },
		"bot install":     func() error { _, err := a.StartBotConnectionInstall("", ""); return err },
		"bot poll":        func() error { _, err := a.PollBotConnectionInstall(""); return err },
		"bot connect":     func() error { _, err := a.ConnectQQBot(QQBotConnectRequest{}); return err },
		"bot diagnose":    func() error { _, err := a.DiagnoseBotConnection(""); return err },
		"bot test":        func() error { _, err := a.TestBotConnection("", ""); return err },
		"updates":         func() error { return a.SetDesktopCheckUpdates(true) },
		"legacy":          func() error { return a.ConnectKey("") },
		"official":        func() error { return a.AddOfficialProviderAccess("deepseek", "") },
		"preset":          func() error { _, err := a.ConnectProviderPreset("openai", ""); return err },
		"account sign in": func() error { _, err := a.WhaleStackSignIn("", ""); return err },
		"device start":    func() error { _, err := a.WhaleStackStartSignIn(""); return err },
		"device reopen":   func() error { return a.WhaleStackReopenSignIn("") },
		"device finish":   func() error { _, err := a.WhaleStackFinishSignIn(""); return err },
		"refresh":         func() error { _, err := a.WhaleStackRefreshModels(); return err },
		"wallet":          func() error { _, err := a.whaleWalletIdentity(); return err },
		"platform env":    func() error { return a.SetProviderKey("APPDATA", "test") },
		"injection":       func() error { return a.SetProviderKey("QA_KEY", "test\nOTHER=test") },
	} {
		if err := call(); err != errQARestricted {
			t.Errorf("%s: %v", name, err)
		}
	}
	a.startOrcaAccount()
	a.whaleStackRefreshOnStartup()
	if !a.WhaleStackStatus().Disabled || a.OrcaAccountRefreshModels() == nil || a.OrcaAccountLogin() == nil {
		t.Fatal("account bridge still available")
	}
	cfg := config.Default()
	if _, err := exactAuxiliaryProvider(cfg, cfg.DefaultModel); err != errQALocalModel {
		t.Fatal("legacy auxiliary model accepted")
	}
	if err := automaticAuxiliaryAllowed(&cfg.Providers[0]); err != errQALocalModel {
		t.Fatal("legacy credential probe accepted")
	}
	cfg.Bot.Enabled = false
	a.startDesktopBotGateway(cfg)
	a.restartDesktopBotGatewayWhenIdle()
	a.startDesktopBotGatewayOnStartup()
	if status, err := a.GetBotRuntimeStatus(); err != nil || status.Status != "disabled" || cfg.Bot.Enabled || a.botGateway != nil {
		t.Fatal("bot runtime enabled")
	}
	for _, path := range []string{config.UserConfigPath(), config.UserCredentialsPath()} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("disabled binding wrote profile data")
		}
	}
}

func TestQAPortableLocalEndpoints(t *testing.T) {
	a, _ := qaEmptyDesktop(t)
	for _, host := range []string{"localhost", "127.0.0.1", "[::1]", "192.168.0.2", "10.0.0.5", "[fd00::1]"} {
		if !qaLocalURL("http://" + host + ":12345/v1") {
			t.Errorf("rejected local host %q", host)
		}
	}
	for _, p := range []ProviderView{
		{Kind: "openai", BaseURL: "https://api.openai.com/v1"},
		{Kind: "openai", BaseURL: "http://127.0.0.1", ModelsURL: "https://example.invalid/models"},
		{Kind: "openai", BaseURL: "http://localhost@example.invalid"},
		{Kind: "openai", BaseURL: "http://localhost", BuiltIn: true},
		{Kind: "openai", BaseURL: "http://localhost", APIKeyEnv: "PATH"},
		{Kind: "openai", BaseURL: "http://localhost", Name: whaleStackProvider},
		{Kind: "deepseek", BaseURL: "http://localhost"},
	} {
		if qaLocalView(p) {
			t.Fatal("unsafe model endpoint accepted")
		}
		if err := a.SaveProvider(p); err != errQALocalModel {
			t.Errorf("unexpected save result: %v", err)
		}
		if _, err := a.FetchProviderModels(p); err != errQALocalModel {
			t.Errorf("unexpected discovery result: %v", err)
		}
	}
}
