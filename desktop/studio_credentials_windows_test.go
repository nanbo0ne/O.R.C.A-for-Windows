package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/boot"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/gatewayconnect"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

const manualModelID = "vendor/manual:7b"

func TestStudioManualOfficialSlotIsolation(t *testing.T) {
	if !studioLocalProfile(t) {
		return
	}
	a := &App{}
	for _, name := range []string{"deepseek", "mimo-api", "mimo-token-plan"} {
		preset, ok := config.ProviderPresetByID(name)
		if !ok {
			t.Fatal("fixture template missing")
		}
		legacy := preset.Entry.APIKeyEnv
		if err := upsertDotEnv(legacy, "synthetic-existing"); err != nil {
			t.Fatal(err)
		}
		if err := a.AddOfficialProviderAccess(name, studioTestKey); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		view := studioSavedView(t, a, name)
		if !view.KeySet || !config.IsManualProviderKey(view.APIKeyEnv) || studioProviderProbeKey(view) != studioTestKey {
			t.Fatal("official provider did not retain its isolated slot")
		}
		if err := a.ClearProviderKey(view.APIKeyEnv); err != nil {
			t.Fatal(err)
		}
		cfg := config.LoadForEdit(config.UserConfigPath())
		if got, _ := cfg.Env(legacy); got != "synthetic-existing" || studioSavedView(t, a, name).KeySet {
			t.Fatal("clearing an official slot changed the legacy credential")
		}
	}
}

func TestStudioManualNeverPromotes(t *testing.T) {
	if !studioLocalProfile(t) {
		return
	}
	const slot = "STUDIO_AMBIENT_FIXTURE"
	t.Setenv(slot, "synthetic-host-only")
	unchanged := studioLocalUnchanged(t)
	promoteProviderKeysToCredentials(&config.Config{Providers: []config.ProviderEntry{{APIKeyEnv: slot}}})
	unchanged()
	if err := upsertDotEnv(slot, "synthetic-profile-only"); err != nil {
		t.Fatal(err)
	}
	promoteProviderKeysToCredentials(&config.Config{Providers: []config.ProviderEntry{{APIKeyEnv: slot}}})
	if value, _ := config.LoadForEdit(config.UserConfigPath()).Env(slot); value != "synthetic-profile-only" || os.Getenv(slot) != "synthetic-host-only" {
		t.Fatal("host and profile credential scopes were mixed")
	}
}

func TestStudioManualSaveRollback(t *testing.T) {
	if !studioLocalProfile(t) {
		return
	}
	p := ProviderView{Name: "manual", Kind: "openai", BaseURL: studioLocalServer(t) + "/v1",
		Models: []string{manualModelID}, StudioDraft: &StudioProviderDraft{Create: true, Key: studioTestKey}}
	a := &App{ctx: t.Context()} // no active tab: force a failure after publication
	for _, before := range [][]byte{nil, {}, []byte("# fixture\r\nOTHER=synthetic\r\n\r\n")} {
		if before != nil {
			if err := os.WriteFile(credentialsPath(), before, 0600); err != nil {
				t.Fatal(err)
			}
		}
		unchanged := studioLocalUnchanged(t)
		if err := a.SaveProvider(p); err != errStudioSave {
			t.Fatal("expected rebuild failure and a clean rollback")
		}
		unchanged()
	}
	if err := os.WriteFile(config.UserConfigPath(), []byte("invalid = ["), 0600); err != nil {
		t.Fatal(err)
	}
	unchanged := studioLocalUnchanged(t)
	if err := (&App{}).SaveProvider(p); err != errStudioSave {
		t.Fatal("saved over unreadable configuration")
	}
	unchanged()
}

func TestStudioManualProbeFailureIsPrivate(t *testing.T) {
	if !studioLocalProfile(t) {
		return
	}
	a := &App{}
	other := studioLocalServer(t)
	unsafe := ProviderView{Name: "unsafe", Kind: "openai", BaseURL: other + "/v1/" + studioTestKey,
		Models: []string{manualModelID}, StudioDraft: &StudioProviderDraft{Create: true, Key: studioTestKey}}
	if _, err := a.FetchProviderModels(unsafe); err == nil || a.SaveProvider(unsafe) == nil {
		t.Fatal("an address containing the secret was accepted")
	}
	unsafe.BaseURL = other + "/v1"
	unsafe.Models = []string{"model-" + studioTestKey}
	if err := a.SaveProvider(unsafe); err == nil {
		t.Fatal("a model ID containing the secret was accepted")
	}
	for _, reply := range []http.HandlerFunc{
		func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, studioTestEcho+" "+r.Header.Get("Authorization"), http.StatusUnauthorized)
		},
		func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"data":[{"id":"%s"}]}`, r.Header.Get("Authorization"))
		},
		func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other+"/v1/models", http.StatusTemporaryRedirect)
		},
	} {
		base := studioLocalServer(t, studioLocalStep{studioListRoute, studioTestKey, reply})
		p := ProviderView{Name: "manual", Kind: "openai", BaseURL: base + "/v1",
			StudioDraft: &StudioProviderDraft{Create: true, Key: studioTestKey}}
		unchanged := studioLocalUnchanged(t)
		ids, err := a.FetchProviderModels(p)
		if len(ids) != 0 || err == nil {
			t.Fatal("unsafe discovery succeeded")
		}
		studioLocalPrivate(t, err.Error())
		unchanged()
	}
}

func studioManualChat(t *testing.T, key string) studioLocalStep {
	return studioLocalStep{studioChatRoute, key, func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Model string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != manualModelID {
			t.Error("manual model did not reach the request")
		}
		studioLocalDelta(w, `{"content":"fixture"}`)
	}}
}

func sendStudioManual(t *testing.T, name, key string) {
	t.Helper()
	cfg, err := config.LoadForRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := cfg.ResolveExactModel(name + "/" + manualModelID)
	if !ok || !entry.Configured() || entry.APIKey() != key || entry.Keyless != (key == "") {
		t.Fatal("saved provider did not survive runtime reload")
	}
	if _, ok := cfg.Environment()[entry.APIKeyEnv]; ok {
		t.Fatal("child environment inherited a credential")
	}
	if _, ok := os.LookupEnv(entry.APIKeyEnv); ok {
		t.Fatal("process inherited a credential")
	}
	client, err := boot.NewProvider(entry)
	if err != nil {
		t.Fatal(err)
	}
	chunks, err := client.Stream(t.Context(), provider.Request{
		Messages: []provider.Message{{Role: provider.RoleUser, Content: "synthetic request"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for chunk := range chunks {
		if chunk.Type == provider.ChunkError {
			t.Fatal(chunk.Err)
		}
	}
}

func studioSavedView(t *testing.T, a *App, name string) ProviderView {
	t.Helper()
	settings := a.Settings()
	studioLocalPrivate(t, settings)
	for _, p := range settings.Providers {
		if p.Name == name {
			if p.StudioDraft != nil || p.QADraft != nil {
				t.Fatal("input draft escaped into Settings")
			}
			return p
		}
	}
	t.Fatal("provider missing from Settings")
	return ProviderView{}
}

func TestStableSavedGatewayRefresh(t *testing.T) {
	isolateDesktopUserDirs(t)
	if studioPreviewEnabled() || qaEnabled() {
		t.Fatal("stable path required")
	}
	base := studioLocalServer(t, studioLocalList(studioTestKey)) + "/v1"
	a := &App{}
	ref, err := a.saveStudioModel(gatewayconnect.Check{BaseURL: base, Model: studioTestModel}, studioTestKey, true)
	if err != nil {
		t.Fatal(err)
	}
	name, _, _ := strings.Cut(ref, "/")
	restarted := &App{}
	saved := studioSavedView(t, restarted, name)
	ids, err := restarted.FetchProviderModels(saved)
	if err != nil || !slices.Contains(ids, studioTestModel) {
		t.Fatalf("saved gateway refresh: %v", err)
	}
	saved.BaseURL += "/other"
	if _, err := restarted.FetchProviderModels(saved); err == nil {
		t.Fatal("reused credential on a changed endpoint")
	}
}

func TestStudioManualProviderRoundTrip(t *testing.T) {
	if !studioLocalProfile(t) {
		return
	}
	a := &App{}
	base := studioLocalServer(t, studioLocalList(studioTestKey), studioLocalList(studioTestKey),
		studioManualChat(t, studioTestKey), studioLocalList(""), studioManualChat(t, "")) + "/v1"
	p := ProviderView{Name: "manual", Kind: "openai", BaseURL: base, Models: []string{manualModelID}}
	if err := json.Unmarshal([]byte(`{"studioDraft":{"create":true,"key":"`+studioTestKey+`"}}`), &p); err != nil {
		t.Fatal(err)
	}
	studioLocalPrivate(t, p)
	unchanged := studioLocalUnchanged(t)
	ids, err := a.FetchProviderModels(p)
	if err != nil || !slices.Contains(ids, studioTestModel) {
		t.Fatalf("new provider discovery failed: %v", err)
	}
	unchanged()
	p.Models = append(p.Models, ids...)
	if err := a.SaveProvider(p); err != nil {
		t.Fatal(err)
	}
	saved := studioSavedView(t, a, p.Name)
	if !saved.KeySet || saved.Keyless || !config.IsManualProviderKey(saved.APIKeyEnv) || saved.Default != manualModelID {
		t.Fatal("saved provider lost its authorization or manual selection")
	}
	if upsertDotEnv(strings.ToLower(saved.APIKeyEnv), "synthetic-replacement") == nil {
		t.Fatal("generic credential write replaced a private slot")
	}
	if _, err := a.FetchProviderModels(saved); err != nil {
		t.Fatal(err)
	}
	sendStudioManual(t, saved.Name, studioTestKey)
	saved.Keyless = true
	if err := a.SaveProvider(saved); err != nil {
		t.Fatal(err)
	}
	saved = studioSavedView(t, a, p.Name)
	if saved.KeySet || !saved.Keyless || saved.APIKeyEnv != "" {
		t.Fatal("keyless provider retained authentication")
	}
	if _, err := a.FetchProviderModels(saved); err != nil {
		t.Fatal(err)
	}
	sendStudioManual(t, saved.Name, "")
	for _, path := range studioLocalStatePaths() {
		if path != credentialsPath() {
			data, _ := os.ReadFile(path)
			if bytes.Contains(data, []byte(studioTestKey)) {
				t.Fatal("secret persisted outside credentials")
			}
		}
	}
}

func TestStudioManualLegacyOwnership(t *testing.T) {
	if !studioLocalProfile(t) {
		return
	}
	const slot, fresh = "LEGACY_FIXTURE_KEY", "synthetic-rotation"
	a := &App{}
	base := studioLocalServer(t, studioLocalList(studioTestKey), studioManualChat(t, studioTestKey)) + "/v1"
	newBase := studioLocalServer(t, studioLocalList(fresh), studioManualChat(t, fresh)) + "/v1"
	c := config.Default()
	for _, name := range []string{"legacy", "shared"} {
		if err := c.UpsertProvider(config.ProviderEntry{Name: name, Kind: "openai", BaseURL: base,
			APIKeyEnv: slot, Model: manualModelID}); err != nil {
			t.Fatal(err)
		}
		addProviderAccess(c, name)
	}
	if err := c.SaveTo(config.UserConfigPath()); err != nil {
		t.Fatal(err)
	}
	if err := upsertDotEnv(slot, studioTestKey); err != nil {
		t.Fatal(err)
	}
	if _, exists := os.LookupEnv(slot); exists {
		t.Fatal("legacy slot exported to process")
	}
	p := studioSavedView(t, a, "legacy")
	p.ContextWindow = 17000
	p.StudioDraft = &StudioProviderDraft{}
	if err := a.SaveProvider(p); err != nil {
		t.Fatal(err)
	}
	if _, err := a.FetchProviderModels(p); err != nil {
		t.Fatal(err)
	}
	unchanged := studioLocalUnchanged(t)
	for _, edit := range []func(*ProviderView){
		func(v *ProviderView) { v.BaseURL = newBase },
		func(v *ProviderView) { v.ModelsURL = newBase + "/models" },
		func(v *ProviderView) { v.BalanceURL = newBase + "/balance" },
		func(v *ProviderView) { v.Kind = "anthropic" },
		func(v *ProviderView) { v.APIKeyEnv = strings.ToLower(slot) },
		func(v *ProviderView) { v.APIKeyEnv = "PATH" },
		func(v *ProviderView) { v.APIKeyEnv = "" },
		func(v *ProviderView) { v.Name = "borrower"; v.StudioDraft = nil },
		func(v *ProviderView) { v.Name = "copy"; v.StudioDraft = &StudioProviderDraft{Create: true, Key: fresh} },
		func(v *ProviderView) { v.StudioDraft = &StudioProviderDraft{Create: true, Key: fresh} },
		func(v *ProviderView) { v.StudioDraft = &StudioProviderDraft{Key: "synthetic\nEXTRA=unused"} },
	} {
		bad := p
		edit(&bad)
		if _, err := a.FetchProviderModels(bad); err == nil || a.SaveProvider(bad) == nil {
			t.Fatal("accepted an unauthorized source change")
		}
	}
	if a.SetProviderKey(slot, fresh) == nil || a.ClearProviderKey(slot) == nil {
		t.Fatal("slot-only API changed a provider")
	}
	unchanged()
	p.BaseURL = newBase
	p.StudioDraft = &StudioProviderDraft{Key: fresh}
	if _, err := a.FetchProviderModels(p); err != nil {
		t.Fatal(err)
	}
	unchanged()
	if err := a.SaveProvider(p); err != nil {
		t.Fatal(err)
	}
	if studioSavedView(t, a, p.Name).APIKeyEnv == slot {
		t.Fatal("new endpoint retained shared slot")
	}
	sendStudioManual(t, p.Name, fresh)
	sendStudioManual(t, "shared", studioTestKey)
}
