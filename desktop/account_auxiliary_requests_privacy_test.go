package main

import (
	"reflect"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

func TestAuxiliaryRequiresConfiguredSource(t *testing.T) {
	app, cfg, p := auxiliaryFixture(t)
	if automaticAuxiliaryAllowed(nil) == nil {
		t.Fatal("missing provider allowed")
	}
	incomplete := config.ProviderEntry{Name: "custom", Kind: "openai", Model: "model"}
	if automaticAuxiliaryAllowed(incomplete.WithAPIKey("synthetic")) == nil {
		t.Fatal("incomplete gateway silently selected an endpoint")
	}
	cfg.Providers[0].APIKeyEnv = "ORCA_SYNTHETIC_UNCONFIGURED"
	if err := cfg.SaveTo(config.UserConfigPath()); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"", " \t"} {
		cfg.Providers[0].WithAPIKey(key)
		if _, err := exactAuxiliaryProvider(cfg, cfg.DefaultModel); err == nil {
			t.Fatal("selected an unconfigured provider")
		}
		if automaticAuxiliaryAllowed(&cfg.Providers[0]) == nil {
			t.Fatal("unconfigured automatic request allowed")
		}
		if _, err := app.generateTopicTitleWithProvider(app.tabs["side"].WorkspaceRoot, "user", "reply", cfg.DefaultModel); err == nil || len(p.requests) != 0 {
			t.Fatal("unconfigured title request reached the provider")
		}
	}
}

func TestAuxiliaryLocalKeylessPreservesExplicitChoice(t *testing.T) {
	for _, tc := range []struct {
		base string
		auto bool
	}{
		{"http://127.0.0.1:1234/v1", true},
		{"http://[::1]:8000/v1", true},
		{"http://192.168.1.10:8080/v1", true},
		{"https://custom.invalid/v1", false},
		{"https://localhost.example.invalid/v1", false},
	} {
		entry := config.ProviderEntry{Name: "custom", Kind: "openai", Model: "model", BaseURL: tc.base, Keyless: true}
		entry.WithAPIKey("synthetic-old-credential")
		cfg := &config.Config{Providers: []config.ProviderEntry{entry}}
		selected, err := exactAuxiliaryProvider(cfg, "custom/model")
		if err != nil || selected == nil || !selected.Keyless || selected.APIKey() != "" ||
			cfg.Providers[0].APIKey() != "" || !reflect.DeepEqual(cfg.Providers[0], entry) {
			t.Fatalf("keyless selection changed the stored provider or inherited a key: %v", err)
		}
		if allowed := automaticAuxiliaryAllowed(selected) == nil; allowed != tc.auto {
			t.Fatalf("%s: automatic permission=%v", tc.base, allowed)
		}
	}
}
