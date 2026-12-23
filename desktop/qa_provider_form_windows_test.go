package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

// Exercise the JSON input used by the two existing settings bindings.
func qaFormInput(t *testing.T, name, base, env, key string, create bool) ProviderView {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"name": name, "kind": "openai", "baseUrl": base, "models": []string{"synthetic"},
		"apiKeyEnv": env, "qaDraft": map[string]any{"key": key, "create": create},
	})
	if err != nil {
		t.Fatal(err)
	}
	var p ProviderView
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func qaFormBackend(t *testing.T, token string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Error("unexpected model discovery path")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != token {
			t.Error("unexpected credential sent to loopback endpoint")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"synthetic"}]}`))
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1"
}

func TestQAFormDraftDiscoveryAndSave(t *testing.T) {
	a, _ := qaEmptyDesktop(t)
	first := qaFormInput(t, "本地甲", qaFormBackend(t, "Bearer synthetic-A"), "CUSTOM_API_KEY", "synthetic-A", true)
	if err := a.SetProviderKey(first.APIKeyEnv, "synthetic-A"); err != nil {
		t.Fatal(err)
	}
	if err := a.SaveProvider(first); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(config.UserCredentialsPath())
	if err != nil {
		t.Fatal(err)
	}
	second := qaFormInput(t, "本地乙", qaFormBackend(t, "Bearer synthetic-B"), "", "synthetic-B", true)
	if models, err := a.FetchProviderModels(second); err != nil || len(models) != 1 {
		t.Fatal("draft discovery failed")
	}
	if after, err := os.ReadFile(config.UserCredentialsPath()); err != nil || !bytes.Equal(before, after) {
		t.Fatal("probe changed the credential file")
	}
	if err := a.SaveProvider(second); err != nil {
		t.Fatal(err)
	}
	view := a.Settings()
	if len(view.Providers) != 2 {
		t.Fatal("lost a provider")
	}
	for _, p := range view.Providers {
		if !p.KeySet || p.Keyless || p.APIKeyEnv == "" || (p.Name == second.Name && p.APIKeyEnv == first.APIKeyEnv) {
			t.Fatal("provider credential identity or authentication mode lost")
		}
		if _, err := a.FetchProviderModels(p); err != nil {
			t.Fatal("could not re-use saved credential")
		}
	}
	raw, err := json.Marshal(view)
	cfg, readErr := os.ReadFile(config.UserConfigPath())
	if err != nil || readErr != nil || bytes.Contains(raw, []byte("synthetic-B")) || bytes.Contains(cfg, []byte("synthetic-B")) {
		t.Fatal("draft leaked into public settings or config")
	}
}

func TestQAFormIndependentGeneratedSlots(t *testing.T) {
	a, _ := qaEmptyDesktop(t)
	for _, name := range []string{"本地甲", "本地乙"} {
		key := map[string]string{"本地甲": "synthetic-A", "本地乙": "synthetic-B"}[name]
		p := qaFormInput(t, name, qaFormBackend(t, "Bearer "+key), "", key, true)
		if err := a.SaveProvider(p); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.LoadForEdit(config.UserConfigPath())
	first, ok1 := cfg.Provider("本地甲")
	second, ok2 := cfg.Provider("本地乙")
	if !ok1 || !ok2 || strings.EqualFold(first.APIKeyEnv, second.APIKeyEnv) ||
		first.APIKey() != "synthetic-A" || second.APIKey() != "synthetic-B" {
		t.Fatal("automatic slots were not isolated after reload")
	}
	for _, saved := range a.Settings().Providers {
		if _, err := a.FetchProviderModels(saved); err != nil {
			t.Fatal("saved provider failed its authenticated probe")
		}
	}
}

func TestQAFormProbeScope(t *testing.T) {
	a, _ := qaEmptyDesktop(t)
	const env = "QA_SHARED_TEST_KEY"
	if err := a.SetProviderKey(env, "synthetic-A"); err != nil {
		t.Fatal(err)
	}
	first := qaFormInput(t, "本地甲", qaFormBackend(t, "Bearer synthetic-A"), env, "", true)
	if err := a.SaveProvider(first); err != nil {
		t.Fatal(err)
	}
	anonymous := qaFormBackend(t, "")
	switched := qaFormInput(t, "本地甲", anonymous, env, "", false)
	if err := a.SaveProvider(switched); err == nil {
		t.Fatal("changed endpoint silently inherited the original credential")
	}
	other := qaFormInput(t, "本地乙", anonymous, env, "", true)
	for _, p := range []ProviderView{switched, other} {
		if _, err := a.FetchProviderModels(p); err != nil {
			t.Fatal("changed destination should probe anonymously")
		}
	}
	shared := qaFormInput(t, "本地乙", qaFormBackend(t, "Bearer synthetic-A"), env, "", true)
	if err := a.SaveProvider(shared); err != nil {
		t.Fatal("explicit shared credential rejected")
	}
	if _, err := a.FetchProviderModels(a.Settings().Providers[1]); err != nil {
		t.Fatal("saved shared credential not used")
	}
}

func TestQAFormKeylessAndRejectedProbe(t *testing.T) {
	a, _ := qaEmptyDesktop(t)
	const env = "QA_SAVED_KEY"
	if err := a.SetProviderKey(env, "synthetic-A"); err != nil {
		t.Fatal(err)
	}
	p := qaFormInput(t, "免密", qaFormBackend(t, ""), env, "", true)
	p.Keyless = true
	if err := a.SaveProvider(p); err != nil {
		t.Fatal(err)
	}
	entry, ok := config.LoadForEdit(config.UserConfigPath()).Provider(p.Name)
	if !ok || !entry.Keyless || entry.APIKey() != "" {
		t.Fatal("keyless chat would reuse an existing credential")
	}
	if _, err := a.FetchProviderModels(a.Settings().Providers[0]); err != nil {
		t.Fatal("keyless catalog refresh failed")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, r.Header.Get("Authorization"), http.StatusUnauthorized)
	}))
	defer srv.Close()
	probe := qaFormInput(t, "新建", srv.URL, env, "rejected-token", true)
	if _, err := a.FetchProviderModels(probe); err == nil || strings.Contains(err.Error(), "rejected-token") {
		t.Fatal("credential echoed through discovery error")
	}
	if key, _ := config.LoadForEdit(config.UserConfigPath()).Env(env); key != "synthetic-A" {
		t.Fatal("rejected probe replaced credential")
	}
}

func TestQAFormRejectedSavePreservesCredentials(t *testing.T) {
	a, _ := qaEmptyDesktop(t)
	const env = "QA_ORIGINAL_KEY"
	if err := a.SetProviderKey(env, "synthetic-A"); err != nil {
		t.Fatal(err)
	}
	p := qaFormInput(t, "本地甲", "http://127.0.0.1:12345/v1", env, "", true)
	if err := a.SaveProvider(p); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(config.UserConfigPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"slash", "duplicate", "models", "injection", "rebuild"} {
		t.Run(mode, func(t *testing.T) {
			change := qaFormInput(t, p.Name, p.BaseURL, env, "synthetic-B", false)
			switch mode {
			case "slash":
				change.Name = "本地/测试"
			case "duplicate":
				change = qaFormInput(t, p.Name, p.BaseURL, env, "synthetic-B", true)
			case "models":
				change.Models = nil
			case "injection":
				change = qaFormInput(t, p.Name, p.BaseURL, env, "new\nEXTRA=injected", false)
			case "rebuild":
				change.Models = []string{"changed"}
				a.ctx, a.activeTabID = context.Background(), ""
			}
			if err := a.SaveProvider(change); err == nil {
				t.Fatal("save unexpectedly succeeded")
			}
			after, err := os.ReadFile(config.UserConfigPath())
			key, _ := config.LoadForEdit(config.UserConfigPath()).Env(env)
			if err != nil || !bytes.Equal(original, after) || key != "synthetic-A" {
				t.Fatal("failed save changed configuration or credential")
			}
		})
	}
}
