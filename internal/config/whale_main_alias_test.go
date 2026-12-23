package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWhaleAccountCredentialScopedToRelay(t *testing.T) {
	t.Setenv(WhaleStackKeyEnv, "")
	if err := os.Unsetenv(WhaleStackKeyEnv); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("WHALESTACK_API_KEY=project-shadow\nCUSTOM_FIXTURE_KEY=custom\n"), 0600); err != nil {
		t.Fatal(err)
	}
	env := loadDotEnvForRoot(root)
	if env[WhaleStackKeyEnv] == "project-shadow" || env["CUSTOM_FIXTURE_KEY"] != "custom" {
		t.Fatal("project credentials crossed account boundaries")
	}
	t.Setenv(WhaleStackKeyEnv, "synthetic-owner")
	p := ProviderEntry{Name: WhaleStackProvider, Kind: "openai", BaseURL: "https://router.aichat.diy/v1", APIKeyEnv: WhaleStackKeyEnv}
	if p.APIKey() != "synthetic-owner" {
		t.Fatal("trusted account lost its binding")
	}
	for _, bad := range []string{"https://router.aichat.diy.invalid/v1", "https://x@router.aichat.diy/v1", "http://router.aichat.diy/v1", "https://router.aichat.diy/v1?extra", "https://router.aichat.diy/v1/%2e%2e"} {
		p.BaseURL = bad
		if p.APIKey() != "" {
			t.Error("untrusted endpoint received account credentials")
		}
	}
}

func TestWhaleAccountProjectCopyCannotReplaceLogin(t *testing.T) {
	home := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "XDG_CONFIG_HOME"} {
		t.Setenv(key, home)
	}
	t.Setenv(WhaleStackKeyEnv, "synthetic-owner")
	user := UserConfigPath()
	project := filepath.Join(t.TempDir(), "project.toml")
	if err := os.MkdirAll(filepath.Dir(user), 0700); err != nil {
		t.Fatal(err)
	}
	const account = `[[providers]]
name = "鲸栈"
kind = "openai"
base_url = "https://router.aichat.diy/v1"
api_key_env = "WHALESTACK_API_KEY"
`
	if err := os.WriteFile(project, []byte(account+"model = \"obsolete\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	providers, err := mergeTOMLProviders([]string{project}, nil)
	if err != nil || len(providers) != 0 {
		t.Fatal("a project supplied an account without a user binding")
	}
	if err := os.WriteFile(user, []byte(account+"model = \"lens-main\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	providers, err = mergeTOMLProviders([]string{user, project}, nil)
	if err != nil || len(providers) != 1 || providers[0].Model != "lens-main" {
		t.Fatal("stale project catalog replaced the active account")
	}
}

func TestExactModelSourceConflicts(t *testing.T) {
	const relay = "https://router.aichat.diy/v1"
	account := ProviderEntry{Name: WhaleStackProvider, Kind: "openai", BaseURL: relay, APIKeyEnv: WhaleStackKeyEnv, Model: "lens-main"}
	account.WithAPIKey("synthetic-account")
	custom := ProviderEntry{Name: "Orca", Kind: "openai", BaseURL: "https://fixture.invalid/v1", Models: []string{
		"lens-main", "鲸栈/lens-main", "鲸栈/missing", "deleted/lens-main", "org/sub/model",
	}}
	custom.WithAPIKey("synthetic-custom")
	for _, providers := range [][]ProviderEntry{{account, custom}, {custom, account}} {
		c := Config{DefaultModel: "Orca/lens-main", Providers: providers}
		c.Desktop.ProviderAccess = []string{"Orca", WhaleStackProvider}
		for ref, want := range map[string]string{
			"鲸栈/lens-main": "鲸栈/lens-main", "鲸栈/Chimera_v1": "鲸栈/lens-main",
			"Orca/lens-main": "Orca/lens-main", "Orca/鲸栈/lens-main": "Orca/鲸栈/lens-main",
			"Orca/org/sub/model": "Orca/org/sub/model",
		} {
			got, fallback, ok := c.ResolveModelWithFallback(ref)
			if !ok || fallback || got != want {
				t.Errorf("resolve %q = %q, fallback=%v, ok=%v", ref, got, fallback, ok)
			}
		}
		for _, ref := range []string{"lens-main", "deleted/lens-main", "鲸栈/missing", "missing", "Orca/Chimera_v1", "鲸栈/"} {
			if got, fallback, ok := c.ResolveModelWithFallback(ref); ok || fallback || got != "" {
				t.Errorf("unexpected source for %q: %q", ref, got)
			}
		}
		for _, ref := range []string{"deleted/lens-main", "鲸栈/missing"} {
			if _, ok := c.ResolveModel(ref); ok {
				t.Errorf("qualified ref %q was reinterpreted as a bare ID", ref)
			}
		}
	}
	account.Models = []string{"lens-main", "Chimera_v1"}
	c := Config{Providers: []ProviderEntry{account, custom}}
	if p, ok := c.ResolveModel("鲸栈/Chimera_v1"); !ok || p.Model != "Chimera_v1" {
		t.Fatal("alias replaced a still published exact model")
	}
	c.Providers = []ProviderEntry{custom}
	if _, ok := c.ResolveModel("鲸栈/lens-main"); ok {
		t.Fatal("absent account was captured by a custom gateway")
	}
}

func TestAccountSourceCannotBeImpersonated(t *testing.T) {
	const relay = "https://router.aichat.diy/v1"
	for _, p := range []ProviderEntry{
		{Name: WhaleStackProvider, Kind: "openai", BaseURL: "https://custom.invalid/v1", APIKeyEnv: WhaleStackKeyEnv},
		{Name: WhaleStackProvider, Kind: "openai", BaseURL: relay, APIKeyEnv: "OTHER_KEY"},
		{Name: WhaleStackProvider, Kind: "openai", BaseURL: relay, APIKeyEnv: WhaleStackKeyEnv, ModelsURL: "https://custom.invalid/models"},
		{Name: "Orca", Kind: "openai", BaseURL: "https://custom.invalid/v1", APIKeyEnv: "whalestack_api_key"},
		{Name: "orca-account-fixture", Kind: "openai", BaseURL: "https://custom.invalid/v1"},
	} {
		p.Model = "lens-main"
		p.WithAPIKey("synthetic")
		c := Config{Providers: []ProviderEntry{p}}
		if _, ok := c.ResolveModel(p.Name + "/lens-main"); ok || p.Configured() {
			t.Errorf("untrusted account selector was usable: %q", p.Name)
		}
	}
}

func TestWhaleSavedMainRef(t *testing.T) {
	c := Config{Providers: []ProviderEntry{{Name: "鲸栈", Kind: "openai", BaseURL: "https://router.aichat.diy/v1", Model: "lens-main", APIKeyEnv: "WHALESTACK_API_KEY"}, {Name: "custom", Model: "lens-main"}}}
	if e, ok := c.ResolveModel("鲸栈/Chimera_v1"); !ok || e.Model != "lens-main" || e.Name != "鲸栈" {
		t.Fatal("lost old local selection")
	}
	if _, ok := c.ResolveModel("custom/Chimera_v1"); ok {
		t.Fatal("rewrote another provider")
	}
}
