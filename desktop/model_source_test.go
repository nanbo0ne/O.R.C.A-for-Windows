package main

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/boot"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
)

func fixtureModelSources(t *testing.T) *config.Config {
	t.Helper()
	t.Cleanup(func() { publishWhaleCatalog("", "", nil) })
	cfg := &config.Config{DefaultModel: "Orca/lens-main", Providers: []config.ProviderEntry{
		{Name: "Orca", Kind: "openai", BaseURL: "https://custom.invalid/v1", Models: []string{"lens-main", "鲸栈/lens-main", "other/model"}},
		{Name: whaleStackProvider, Kind: "openai", BaseURL: whaleTestBase, Model: "retired", APIKeyEnv: whaleStackKeyEnv},
	}}
	cfg.Providers[0].WithAPIKey("synthetic-custom")
	cfg.Providers[1].WithAPIKey("synthetic-owner")
	cfg.Desktop.ProviderAccess = []string{"Orca", whaleStackProvider}
	return cfg
}

func TestDesktopModelSourceExactLiveRestore(t *testing.T) {
	a := &App{}
	cfg := fixtureModelSources(t)
	publishWhaleCatalog(whaleTestBase, "synthetic-owner", whaleCatalog{
		{ID: "lens-main", Display: "Fixture", Context: 8192, Generation: 1},
		{ID: "other/model", Context: 4096}, {ID: "text-embedding-3"},
	})
	for _, tc := range []struct{ ref, source, model, key string }{
		{"鲸栈/lens-main", "鲸栈", "lens-main", "synthetic-owner"},
		{"鲸栈/Chimera_v1", "鲸栈", "lens-main", "synthetic-owner"},
		{"鲸栈/other/model", "鲸栈", "other/model", "synthetic-owner"},
		{"Orca/lens-main", "Orca", "lens-main", "synthetic-custom"},
		{"Orca/鲸栈/lens-main", "Orca", "鲸栈/lens-main", "synthetic-custom"},
	} {
		p, ok := a.resolveDesktopModel(cfg, tc.ref)
		if !ok || p.Name != tc.source || p.Model != tc.model || p.APIKey() != tc.key {
			t.Errorf("wrong selection for %q", tc.ref)
			continue
		}
		first := *cfg
		ref, err := a.tabModelSelection(&first, tc.ref)
		if err != nil || ref != tc.source+"/"+tc.model {
			t.Errorf("restore %q: %q, %v", tc.ref, ref, err)
		}
		reloaded, _ := a.desktopModelCatalog(cfg)
		bootEntry, ok := reloaded.ResolveModel(ref)
		if !ok || bootEntry.Name != p.Name || bootEntry.BaseURL != p.BaseURL || bootEntry.APIKey() != p.APIKey() {
			t.Errorf("boot disagrees with picker for %q", tc.ref)
		}
	}
	if cfg.Providers[1].Model != "retired" || cfg.Providers[1].ModelContextWindows != nil {
		t.Fatal("runtime overlay modified the source config")
	}
	for _, ref := range []string{"lens-main", "deleted", "missing/lens-main", "鲸栈/retired", "鲸栈/text-embedding-3", "Orca/Chimera_v1"} {
		if got, err := a.tabModelSelection(cfg, ref); got != "" || !errors.Is(err, boot.ErrUnknownModel) {
			t.Errorf("unexpected selection %q for %q", got, ref)
		}
	}
}

func TestDesktopModelSourceRevocationAndOwner(t *testing.T) {
	a := &App{}
	cfg := fixtureModelSources(t)
	publishWhaleCatalog(whaleTestBase, "synthetic-other", whaleCatalog{{ID: "lens-main"}})
	if _, ok := a.resolveDesktopModel(cfg, "鲸栈/lens-main"); ok {
		t.Fatal("catalog leaked across credentials")
	}
	if p, ok := a.resolveDesktopModel(cfg, "鲸栈/retired"); !ok || p.Name != whaleStackProvider {
		t.Fatal("an unrelated catalog must not erase the stored selection")
	}
	publishWhaleCatalog(whaleTestBase, "synthetic-owner", whaleCatalog{})
	if _, ok := a.resolveDesktopModel(cfg, "鲸栈/retired"); ok {
		t.Fatal("empty authoritative catalog revived a retired model")
	}
	cfg.Providers[1].WithAPIKey("")
	if _, err := a.tabModelSelection(cfg, "鲸栈/retired"); !errors.Is(err, boot.ErrUnknownModel) {
		t.Fatal("signed-out account was usable")
	}
	cfg.Providers[0].WithAPIKey("")
	if p, ok := a.resolveDesktopModel(cfg, "Orca/lens-main"); !ok || p.Name != "Orca" || p.Configured() {
		t.Fatal("a normal provider awaiting setup must remain bound to its source")
	}
	cfg.Providers[0].Keyless = true
	if _, ok := a.resolveDesktopModel(cfg, "Orca/lens-main"); !ok {
		t.Fatal("explicit keyless custom source was hidden")
	}
	cfg.Providers = append(cfg.Providers, config.ProviderEntry{Name: "orca-account-fixture", Kind: accountProviderKind, Model: "lens-main"})
	if _, ok := a.resolveDesktopModel(cfg, "orca-account-fixture/lens-main"); ok {
		t.Fatal("persisted account metadata authorized a signed-out model")
	}
}

func TestDesktopModelSourceProtectedFromCustomEdits(t *testing.T) {
	app := &App{}
	for _, custom := range []ProviderView{
		{Name: whaleStackProvider, Kind: "openai"},
		{Name: "Orca", Kind: "openai", APIKeyEnv: "whalestack_api_key"},
		{Name: "orca-account-fixture", Kind: "openai"},
	} {
		if !reservedAccountProvider(custom) {
			t.Fatal("custom provider can claim account ownership")
		}
		if err := app.SaveProvider(custom); err == nil {
			t.Fatal("saved an account provider through the custom form")
		}
		if _, err := app.FetchProviderModels(custom); err == nil {
			t.Fatal("allowed discovery using a reserved account binding")
		}
	}
	if reservedAccountProvider(ProviderView{Name: "Orca", Kind: "openai", APIKeyEnv: "ORCA_CUSTOM_KEY"}) {
		t.Fatal("unrelated relay was hidden")
	}
}

func TestDesktopModelSourceMissingCatalogDoesNotSelectRelay(t *testing.T) {
	app := &App{}
	cfg := fixtureModelSources(t)
	cfg.Providers[0].Models = append(cfg.Providers[0].Models, "account-only", "beta-only")
	cfg.Providers[1].Models = []string{"lens-main", "account-only"}
	cfg.Providers = append(cfg.Providers, config.ProviderEntry{Name: "orca-account-fixture", Kind: accountProviderKind, Model: "beta-only"})
	publishWhaleCatalog("", "", nil)
	if p, ok := app.resolveDesktopModel(cfg, "鲸栈/lens-main"); !ok || p.Name != whaleStackProvider || p.APIKey() != "synthetic-owner" {
		t.Fatal("cold catalog discarded a bound account")
	}
	for _, state := range []string{"cold", "empty", "signed-out"} {
		switch state {
		case "empty":
			publishWhaleCatalog(whaleTestBase, "synthetic-owner", whaleCatalog{})
		case "signed-out":
			cfg.Providers[1].WithAPIKey("")
		}
		runtime, _ := app.desktopModelCatalog(cfg)
		for _, id := range []string{"lens-main", "account-only", "beta-only"} {
			if _, ok := runtime.ResolveModel(id); ok {
				t.Errorf("%s: bare account ID %q fell through to the relay", state, id)
			}
			if p, ok := app.resolveDesktopModel(cfg, "Orca/"+id); !ok || p.Name != "Orca" {
				t.Errorf("%s: explicit relay selection failed for %q", state, id)
			}
		}
	}
}

func TestDesktopModelSourceRemovalNeverRetargetsHistory(t *testing.T) {
	app := whaleSignOutFixture(t)
	t.Cleanup(func() { publishWhaleCatalog("", "", nil) })
	tab := &WorkspaceTab{ID: "fixture", Scope: "project", WorkspaceRoot: t.TempDir(), model: "other/other-model", SessionPath: "unverified"}
	app.tabs, app.tabOrder = map[string]*WorkspaceTab{tab.ID: tab}, []string{tab.ID}
	if err := app.DeleteProvider("other"); err == nil {
		t.Fatal("retargeted a pinned tab without a controller")
	}
	if _, ok := config.LoadForEdit(config.UserConfigPath()).Provider("other"); !ok || tab.model != "other/other-model" {
		t.Fatal("provider or persisted selector changed on rejected deletion")
	}
}

func TestDesktopModelSourcePickerMatchesRuntime(t *testing.T) {
	a := whaleSignOutFixture(t)
	t.Cleanup(func() { publishWhaleCatalog("", "", nil) })
	root := t.TempDir()
	cfg := config.LoadForEdit(config.UserConfigPath())
	cfg.Providers = append(cfg.Providers, config.ProviderEntry{
		Name: "Orca", Kind: "openai", BaseURL: "https://custom.invalid/v1", Model: "lens-main", Keyless: true,
	})
	if err := cfg.SaveTo(config.UserConfigPath()); err != nil {
		t.Fatal(err)
	}
	a.tabs = map[string]*WorkspaceTab{"fixture": {ID: "fixture", WorkspaceRoot: root, model: "鲸栈/Chimera_v1"}}
	publishWhaleCatalog(whaleTestBase, "synthetic-whale", whaleCatalog{
		{ID: "lens-main", Generation: 5, Display: "Fixture", Context: 12345},
	})
	got := a.ModelsForTab("fixture")
	seen := map[string]bool{}
	for _, m := range got {
		seen[m.Ref] = true
		if m.Current != (m.Ref == "鲸栈/lens-main") {
			t.Errorf("wrong current marker for %q", m.Ref)
		}
		if m.Ref == "鲸栈/lens-main" && (m.ContextWindow != 12345 || m.DisplayName != "Fixture") {
			t.Fatal("lost live metadata")
		}
		if m.Ref == "Orca/lens-main" && m.DisplayName != "" {
			t.Fatal("custom model borrowed account metadata")
		}
	}
	if !seen["鲸栈/lens-main"] || !seen["Orca/lens-main"] || seen["鲸栈/model"] {
		t.Fatal("picker disagrees with the exact runtime catalog")
	}
}

func TestDesktopModelSourceRecoverPinnedOnlyOnUserSelection(t *testing.T) {
	t.Run("explicit replacement", func(t *testing.T) { checkModelSourceRecovery(t, "鲸栈/lens-main", "fake/synthetic") })
	t.Run("same source restored", func(t *testing.T) { checkModelSourceRecovery(t, "returned/synthetic", "returned/synthetic") })
}

func checkModelSourceRecovery(t *testing.T, original, selected string) {
	app, probe := libraryFixture(t)
	root := t.TempDir()
	const topic = "fixture-topic"
	pin := trashTestSession(t, desktopSessionDir(root), root, topic, "original")
	tab := app.createTabEntryWithID("project", root, topic, "fixture-tab")
	tab.model, tab.SessionPath = original, pin
	app.tabs[tab.ID], app.tabOrder, app.activeTabID = tab, []string{tab.ID}, tab.ID
	app.buildTabController(tab)
	if tab.Ctrl != nil || !tab.modelUnavailable || tab.StartupErr != boot.ErrUnknownModel.Error() ||
		tab.model != original || tab.SessionPath != pin || len(probe.requests) != 0 {
		t.Fatal("missing source silently changed the pinned conversation")
	}
	if err := app.rebuild(); !errors.Is(err, boot.ErrUnknownModel) || tab.Ctrl != nil || tab.SessionPath != pin {
		t.Fatal("settings rebuild must not route the transcript through the default")
	}
	if original == selected {
		cfg := config.LoadForEdit(config.UserConfigPath())
		restored := cfg.Providers[0]
		restored.Name = "returned"
		cfg.Providers = append(cfg.Providers, restored)
		if err := cfg.SaveTo(config.UserConfigPath()); err != nil {
			t.Fatal(err)
		}
	}
	if err := app.SetModelForTab(tab.ID, selected); err != nil {
		t.Fatal(err)
	}
	if tab.Ctrl == nil || tab.Ctrl.SessionPath() != pin || tab.StartupErr != "" || tab.modelUnavailable || tab.model != selected {
		t.Fatal("explicit selection did not restore the pinned conversation")
	}
	history := tab.Ctrl.History()
	if len(history) != 1 || history[0].Content != "original" || len(probe.requests) != 0 {
		t.Fatal("restoring a conversation changed or sent its history")
	}
}

func TestDesktopModelSourceRecoveryTelemetry(t *testing.T) {
	for _, route := range []string{"SetModelForTab", "settings", "foreign-session"} {
		t.Run(route, func(t *testing.T) {
			a, probe := libraryFixture(t)
			root := t.TempDir()
			tab := a.createTabEntryWithID("project", root, "history", "recover")
			tab.sink = &tabEventSink{app: a, tabID: tab.ID}
			tab.model = "returned/synthetic"
			tab.SessionPath = agent.NewSessionPath(desktopSessionDir(root), tab.model)
			a.tabs[tab.ID], a.tabOrder, a.activeTabID = tab, []string{tab.ID}, tab.ID
			old := controllerWithContent(t, tab.SessionPath)
			id := old.SessionIdentity()
			if err := old.Snapshot(); err != nil {
				t.Fatal(err)
			}
			old.Close()
			if err := saveTabSessionMeta(tab, tab.SessionPath); err != nil {
				t.Fatal(err)
			}
			path := tab.SessionPath + ".telemetry.json"
			before := tabTelemetrySnapshot{
				SessionID:       id,
				ReadFiles:       []readFileRecord{{Path: "prior.go", Turn: 1}},
				Usage:           sessionUsageStats{RequestCount: 1, TotalTokens: 75},
				UsageEvents:     []usageTelemetryEvent{{TurnID: "prior", RequestID: "receipt", TotalTokens: 75}},
				Turns:           []turnTelemetryRecord{{TurnID: "prior", State: event.TurnStateFinished}},
				RuntimeSwitches: []RuntimeSwitchRecord{{ID: "done", Phase: RuntimeSwitchCompleted}, {ID: "pending", Phase: RuntimeSwitchBuilding}},
				RiskReviews:     []event.RiskReviewAudit{{Result: "synthetic"}},
			}
			if route == "foreign-session" {
				before.SessionID = "unrelated"
			}
			if err := saveTelemetry(path, before); err != nil {
				t.Fatal(err)
			}
			a.buildTabController(tab)
			if tab.Ctrl != nil || !tab.modelUnavailable {
				t.Fatal("expected a missing model before recovery")
			}
			if tab.sink.ctx != a.ctx {
				t.Error("failed boot left the event sink detached")
			}
			if route == "SetModelForTab" {
				// A tab created before the early binding fix can still be detached.
				tab.sink.ctx = nil
			}
			if route == "settings" {
				cfg := config.LoadForEdit(config.UserConfigPath())
				restored := cfg.Providers[0]
				restored.Name = "returned"
				cfg.Providers = append(cfg.Providers, restored)
				if err := cfg.SaveTo(config.UserConfigPath()); err != nil {
					t.Fatal(err)
				}
				if err := a.rebuild(); err != nil {
					t.Fatal(err)
				}
			} else if err := a.SetModelForTab(tab.ID, "fake/synthetic"); err != nil {
				t.Fatal(err)
			}
			if tab.Ctrl == nil || tab.Ctrl.SessionIdentity() != id || len(probe.requests) != 0 {
				t.Fatal("recovery changed the session or submitted history")
			}
			if tab.sink.ctx != a.ctx {
				t.Error("model recovery left the event sink detached")
			}
			if route == "foreign-session" {
				if got := tab.telemetrySnapshot(); len(got.Turns) != 0 || len(got.RuntimeSwitches) != 0 || got.Usage.TotalTokens != 0 {
					t.Fatal("recovery imported telemetry for another session")
				}
				return
			}
			if got := loadTelemetry(path); len(got.RuntimeSwitches) != 2 || got.RuntimeSwitches[1].Phase != RuntimeSwitchInterrupted {
				t.Error("unfinished switch was not reconciled during recovery")
			}
			// Keep the real controller and sink but omit the Wails frontend.
			a.ctx, tab.sink.ctx = nil, nil
			if err := a.SubmitToTab(tab.ID, "synthetic next turn"); err != nil {
				t.Fatal(err)
			}
			probe.next(t)
			waitLibraryIdle(t, tab.Ctrl)
			waitForFile(t, path, `"outcome": "success"`)
			waitForAutosaveIdle(t, tab)
			got := loadTelemetry(path)
			if got.SessionID != id || len(got.Turns) < 2 || got.Turns[0].TurnID != "prior" ||
				got.Turns[len(got.Turns)-1].TurnID != tab.Ctrl.TurnStatus().TurnID ||
				len(got.ReadFiles) == 0 || got.ReadFiles[0].Path != "prior.go" ||
				got.Usage.TotalTokens < 75 || len(got.UsageEvents) == 0 || got.UsageEvents[0].RequestID != "receipt" ||
				len(got.RuntimeSwitches) != 2 || got.RuntimeSwitches[0].Phase != RuntimeSwitchCompleted ||
				len(got.RiskReviews) == 0 || got.RiskReviews[0].Result != "synthetic" {
				t.Fatal("next turn replaced the original telemetry instead of extending it")
			}
		})
	}
}

func TestDesktopModelSourceRestoreJoinsStartupCatalog(t *testing.T) {
	app := whaleSignOutFixture(t)
	t.Cleanup(func() { publishWhaleCatalog("", "", nil) })
	cfg := config.LoadForEdit(config.UserConfigPath())
	entered, release := make(chan struct{}), make(chan struct{})
	app.whaleSignIn.client = &http.Client{Transport: whaleTransport(func(*http.Request) (*http.Response, error) {
		close(entered)
		<-release
		return whaleResponse(`{"data":[{"id":"lens-main"}]}`), nil
	})}
	refreshed := app.whaleStackRefreshOnStartup()
	app.whaleSignIn.mu.Lock()
	registered := app.whaleSignIn.startupCatalog
	app.whaleSignIn.mu.Unlock()
	if refreshed == nil || registered != refreshed {
		t.Error("catalog must be registered before tab restoration starts")
	}
	<-entered
	result := make(chan string, 1)
	go func() {
		model, _ := app.startupTabModel(cfg, "鲸栈/lens-main")
		result <- model
	}()
	select {
	case <-result:
		t.Error("failed the original selection before the startup catalog arrived")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	<-refreshed
	if !t.Failed() && <-result != "鲸栈/lens-main" {
		t.Fatal("did not recover the original source after refresh")
	}
	cfg.DefaultModel = "鲸栈/lens-main"
	if got, err := app.startupTabModel(cfg, ""); err != nil || got != cfg.DefaultModel {
		t.Fatal("new tab did not resolve its account default", got, err)
	}
}

func TestDesktopAccountLoginRefusesCustomSourceConflict(t *testing.T) {
	for _, collision := range []string{"name", "credential"} {
		t.Run(collision, func(t *testing.T) {
			isolateDesktopUserDirs(t)
			t.Setenv(whaleStackKeyEnv, "synthetic-existing")
			cfg := config.Default()
			p := config.ProviderEntry{Name: "Orca", Kind: "openai", BaseURL: "https://custom.invalid/v1", Model: "lens-main", APIKeyEnv: "SYNTHETIC_RELAY"}
			if collision == "name" {
				p.Name = whaleStackProvider
			} else {
				p.APIKeyEnv = "whalestack_api_key"
			}
			cfg.Providers = []config.ProviderEntry{p}
			if err := cfg.SaveTo(config.UserConfigPath()); err != nil {
				t.Fatal(err)
			}
			a := &App{}
			attempt := a.beginWhaleSignIn("1")
			defer a.endWhaleSignIn(attempt)
			client := &http.Client{Transport: whaleTransport(func(*http.Request) (*http.Response, error) {
				return whaleResponse(`{"data":[{"id":"lens-main"}]}`), nil
			})}
			if _, err := a.completeWhaleStackSignIn(attempt, client, whaleStackLogin{BaseURL: whaleTestBase, APIKey: "synthetic-new"}); err == nil {
				t.Fatal("conflicting account binding was saved")
			}
			after := config.LoadForEdit(config.UserConfigPath())
			if got, ok := after.Provider(p.Name); !ok || got.APIKeyEnv != p.APIKeyEnv || got.BaseURL != p.BaseURL {
				t.Fatal("custom source was changed")
			}
		})
	}
}
