package config

import (
	"errors"
	"testing"
)

func TestUpsertProviderRejectsUnpublishableConfig(t *testing.T) {
	sentinel := errors.New("synthetic load error")
	c := &Config{loadErr: sentinel}
	if err := c.UpsertProvider(ProviderEntry{Name: "new", Kind: "openai", BaseURL: "http://127.0.0.1:8123", Model: "fixture"}); !errors.Is(err, sentinel) || len(c.Providers) != 0 {
		t.Fatal("provider staged despite an unreadable configuration")
	}
}

func TestManualProviderKeyScope(t *testing.T) {
	t.Run("advanced", func(t *testing.T) { checkStudioKeyOwner(t, (*ProviderEntry).NewManualAPIKeyEnv) })
	t.Run("gateway", func(t *testing.T) { checkStudioKeyOwner(t, (*ProviderEntry).NewGatewayAPIKeyEnv) })
}

func checkStudioKeyOwner(t *testing.T, slot func(*ProviderEntry) string) {
	p := ProviderEntry{Name: "manual", Kind: "openai", BaseURL: "http://127.0.0.1:8012/v1", Model: "fixture"}
	p.APIKeyEnv = slot(&p)
	p.env = map[string]string{p.APIKeyEnv: "synthetic-manual"}
	if p.APIKey() != "synthetic-manual" || slot(&p) == p.APIKeyEnv {
		t.Fatal("manual slots must resolve for their owner and rotate independently")
	}
	for _, change := range []func(*ProviderEntry){
		func(e *ProviderEntry) { e.Name += "-other" },
		func(e *ProviderEntry) { e.Kind = "anthropic" },
		func(e *ProviderEntry) { e.BaseURL += "/other" },
		func(e *ProviderEntry) { e.ModelsURL = e.BaseURL + "/models" },
		func(e *ProviderEntry) { e.BalanceURL = e.BaseURL + "/balance" },
	} {
		changed := p
		change(&changed)
		if changed.Configured() || changed.APIKey() != "" {
			t.Fatal("a copied credential escaped its authorized source")
		}
	}
	cfg := Config{env: p.env}
	if _, exists := cfg.Environment()[p.APIKeyEnv]; exists {
		t.Fatal("private slot exported to a subprocess")
	}
	t.Setenv(p.APIKeyEnv, "ambient")
	if _, exists := cfg.Environment()[p.APIKeyEnv]; exists || p.APIKey() != "synthetic-manual" {
		t.Fatal("private slot inherited an ambient override")
	}
}

func TestKeylessProviderIgnoresEveryCredential(t *testing.T) {
	const slot = "ORCA_FIXTURE_STALE_KEY"
	t.Setenv(slot, "synthetic-host")
	entry := ProviderEntry{Name: "fixture", Kind: "openai", Keyless: true, APIKeyEnv: slot}
	if !entry.Configured() || entry.APIKey() != "" {
		t.Fatal("keyless entry inherited a host credential")
	}
	entry.WithAPIKey("synthetic-runtime")
	if !entry.Configured() || entry.APIKey() != "" {
		t.Fatal("an override must not silently enable authentication")
	}
	var missing *ProviderEntry
	if missing.Configured() || missing.APIKey() != "" {
		t.Fatal("missing source was treated as configured")
	}
}

// TestProviderConfigured verifies Configured tracks whether the api_key_env
// resolves to a non-empty value — the same key check Validate enforces at build
// time, so model pickers can filter on it.
func TestProviderConfigured(t *testing.T) {
	t.Setenv("DEEPSEEK_ORCA_TEST_KEY", "secret")
	t.Setenv("DEEPSEEK_ORCA_TEST_EMPTY", "")

	cases := []struct {
		name string
		p    ProviderEntry
		want bool
	}{
		{"key set", ProviderEntry{APIKeyEnv: "DEEPSEEK_ORCA_TEST_KEY"}, true},
		{"key env empty", ProviderEntry{APIKeyEnv: "DEEPSEEK_ORCA_TEST_EMPTY"}, false},
		{"key env unset", ProviderEntry{APIKeyEnv: "DEEPSEEK_ORCA_TEST_MISSING"}, false},
		{"no api_key_env", ProviderEntry{}, false},
	}
	for _, c := range cases {
		if got := c.p.Configured(); got != c.want {
			t.Errorf("%s: Configured() = %v, want %v", c.name, got, c.want)
		}
	}
}
