package config

import (
	"fmt"
	"testing"

	"github.com/BurntSushi/toml"
)

func backgroundConsentProfile(t *testing.T) (string, string) {
	t.Helper()
	if err := SetIsolatedProfileHome(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SetIsolatedProfileHome("") })
	return UserConfigPath(), t.TempDir()
}

func TestBackgroundConsentDefaultsAndUnrelatedSave(t *testing.T) {
	for _, cfg := range []*Config{nil, {}, Default()} {
		if cfg.DesktopAssistantAutoMemoryEnabled() || !cfg.DesktopAssistantMemoryRecallEnabled() {
			t.Fatal("missing settings should allow recall but not background model requests")
		}
	}
	for _, tc := range []struct {
		name, body                 string
		auto, recall, local, fetch bool
	}{
		{"new", "", false, true, true, false},
		{"upgrade", "language='zh'", false, true, true, false},
		{"opt-out", "[desktop]\nassistant_auto_memory_enabled=false\nassistant_memory_recall_enabled=false\n[codegraph]\nenabled=false\nauto_install=false", false, false, false, false},
		{"opt-in", "[desktop]\nassistant_auto_memory_enabled=true\nassistant_memory_recall_enabled=false\n[codegraph]\nenabled=true\nauto_install=true", true, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, root := backgroundConsentProfile(t)
			if tc.body != "" {
				if err := writeConfigFile(path, tc.body+"\n"); err != nil {
					t.Fatal(err)
				}
			}
			cfg := LoadForEdit(path)
			cfg.Desktop.Language = "en"
			if err := cfg.SaveTo(path); err != nil {
				t.Fatal(err)
			}
			// Check persisted keys independently of the runtime getters: desktop
			// background work reads the user file directly.
			var disk Config
			if _, err := toml.DecodeFile(path, &disk); err != nil {
				t.Fatal(err)
			}
			if disk.Desktop.AssistantAutoMemory == nil || *disk.Desktop.AssistantAutoMemory != tc.auto || disk.Codegraph.AutoInstall != tc.fetch {
				t.Fatal("persisted grants changed after an unrelated settings save")
			}
			reloaded, err := LoadForRoot(root)
			if err != nil {
				t.Fatal(err)
			}
			if reloaded.DesktopAssistantAutoMemoryEnabled() != tc.auto || reloaded.DesktopAssistantMemoryRecallEnabled() != tc.recall ||
				reloaded.Codegraph.Enabled != tc.local || reloaded.Codegraph.UserAllowsAutoInstall() != tc.fetch {
				t.Fatal("background consent was not independent of local functionality")
			}
		})
	}
}

func TestBackgroundConsentProjectCannotGrantOrSeedUserOptIns(t *testing.T) {
	user, root := backgroundConsentProfile(t)
	project := ProjectConfigPath(root)
	if err := writeConfigFile(project, "[desktop]\nassistant_auto_memory_enabled=true\n[codegraph]\nenabled=true\nauto_install=true\npath='synthetic-launcher'\n"); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		cfg, err := LoadForRoot(root)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.DesktopAssistantAutoMemoryEnabled() || cfg.Codegraph.AutoInstall || cfg.Codegraph.UserAllowsAutoInstall() {
			t.Fatal("workspace granted background work")
		}
		if !cfg.Codegraph.Enabled || cfg.Codegraph.Path != "synthetic-launcher" {
			t.Fatal("workspace lost its local launcher")
		}
	}
	check()
	seed := LoadForEdit(project)
	if err := seed.SaveTo(user); err != nil {
		t.Fatal(err)
	}
	check()
	if err := seed.SetDesktopAssistantAutoMemory(true); err != nil {
		t.Fatal(err)
	}
	if err := seed.SaveTo(user); err != nil {
		t.Fatal(err)
	}
	saved := LoadForEdit(user)
	if !saved.DesktopAssistantAutoMemoryEnabled() || saved.Codegraph.AutoInstall {
		t.Fatal("explicit user memory opt-in should grant only memory")
	}
}

func TestBackgroundConsentFormerRenderedDefaultsAreNotGrants(t *testing.T) {
	for _, version := range []int{10, 11, 12} {
		t.Run(fmt.Sprintf("version%d", version), func(t *testing.T) {
			checkFormerRenderedDefaults(t, version)
		})
	}
}

func checkFormerRenderedDefaults(t *testing.T, version int) {
	t.Helper()
	user, root := backgroundConsentProfile(t)
	old := fmt.Sprintf("# O.R.C.A configuration.\r\nconfig_version = %d\r\n", version) +
		"[desktop]\r\nassistant_auto_memory_enabled = true   # desktop: assistant mode silently updates profile memories when leaving a conversation\r\n" +
		"assistant_memory_recall_enabled = true\r\n[codegraph]\r\nenabled = true\r\n" +
		"auto_install = true   # fetch the runtime when CodeGraph is enabled but missing\r\n"
	if err := writeConfigFile(user, old); err != nil {
		t.Fatal(err)
	}
	stale := CodegraphConfig{Enabled: true, AutoInstall: true}
	for _, action := range []string{"upgrade", "unrelated-save", "explicit-opt-in"} {
		if action != "upgrade" {
			edit := LoadForEdit(user)
			edit.Desktop.Language = "en"
			if action == "explicit-opt-in" {
				if err := edit.SetDesktopAssistantAutoMemory(true); err != nil {
					t.Fatal(err)
				}
				edit.Codegraph.AutoInstall = true
			}
			if err := edit.SaveTo(user); err != nil {
				t.Fatal(err)
			}
		}
		want := action == "explicit-opt-in"
		cfg, err := LoadForRoot(root)
		if err != nil {
			t.Fatal(err)
		}
		if UserAllowsAssistantAutoMemory() != want || stale.UserAllowsAutoInstall() != want ||
			cfg.DesktopAssistantAutoMemoryEnabled() != want || cfg.Codegraph.AutoInstall != want ||
			!cfg.Codegraph.Enabled || !cfg.DesktopAssistantMemoryRecallEnabled() {
			t.Fatalf("%s: memory=%v download=%v local=%v recall=%v", action, cfg.DesktopAssistantAutoMemoryEnabled(), cfg.Codegraph.AutoInstall, cfg.Codegraph.Enabled, cfg.DesktopAssistantMemoryRecallEnabled())
		}
	}
}

func TestCodegraphAutoInstallRechecksUserAndProjectVeto(t *testing.T) {
	user, root := backgroundConsentProfile(t)
	cg := CodegraphConfig{Enabled: true, AutoInstall: true}
	if cg.UserAllowsAutoInstall() {
		t.Fatal("an in-memory opt-in without a user file authorized a download")
	}
	if err := writeConfigFile(user, "[codegraph]\nauto_install=true\n[desktop]\nassistant_auto_memory_enabled=true\n"); err != nil {
		t.Fatal(err)
	}
	if !cg.UserAllowsAutoInstall() {
		t.Fatal("explicit user opt-in unavailable")
	}
	project := ProjectConfigPath(root)
	if err := LoadForEdit(project).SaveTo(project); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadForRoot(root)
	if err != nil || !cfg.Codegraph.UserAllowsAutoInstall() || !cfg.DesktopAssistantAutoMemoryEnabled() {
		t.Fatalf("saving an unconfigured project overrode user preferences: %v", err)
	}
	if err := writeConfigFile(project, "[codegraph]\nauto_install=false\n[desktop]\nassistant_auto_memory_enabled=false\n"); err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadForRoot(root)
	if err != nil || cfg.DesktopAssistantAutoMemoryEnabled() || cfg.Codegraph.UserAllowsAutoInstall() {
		t.Fatalf("project opt-outs were ignored: %v", err)
	}
	if err := LoadForEdit(project).SaveTo(project); err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadForRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Codegraph.UserAllowsAutoInstall() {
		t.Fatal("ignored project opt-out")
	}
	for _, body := range []string{"auto_install=false", "auto_install=true\nenabled=false", "auto_install=true\ninvalid="} {
		if err := writeConfigFile(user, "[codegraph]\n"+body+"\n"); err != nil {
			t.Fatal(err)
		}
		if cg.UserAllowsAutoInstall() {
			t.Fatal("stale download grant survived revocation or unreadable config")
		}
	}
}
