package config

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

func TestToolLibraryDesktopWire(t *testing.T) {
	// Neither omitted false values nor a second spelling of a key is safe
	// for the desktop's full-object setter.
	keys := []string{
		"threadManagementEnabled", "webSearchEnabled", "replRuntimeEnabled",
		"documentToolsEnabled", "hostSystemToolsEnabled", "conversationSearchEnabled",
		"proactiveToolUseEnabled",
	}
	for mask := range 1 << len(keys) {
		flags := make(map[string]bool, len(keys))
		for i, key := range keys {
			flags[key] = mask&(1<<i) != 0
		}
		payload, err := json.Marshal(flags)
		if err != nil {
			t.Fatal(err)
		}
		settings := DefaultToolLibrarySettings()
		if err := json.Unmarshal(payload, &settings); err != nil {
			t.Fatal(err)
		}
		want := ToolLibraryConfig{
			ThreadManagementEnabled:   flags["threadManagementEnabled"],
			WebSearchEnabled:          flags["webSearchEnabled"],
			REPLRuntimeEnabled:        flags["replRuntimeEnabled"],
			DocumentToolsEnabled:      flags["documentToolsEnabled"],
			HostSystemToolsEnabled:    flags["hostSystemToolsEnabled"],
			ConversationSearchEnabled: flags["conversationSearchEnabled"],
			ProactiveToolUseEnabled:   flags["proactiveToolUseEnabled"],
		}
		if settings != want {
			t.Fatalf("mask %d: decoded %+v, want %+v", mask, settings, want)
		}
		out, err := json.Marshal(NormalizeToolLibrarySettings(settings))
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]bool
		if err := json.Unmarshal(out, &got); err != nil || !maps.Equal(got, flags) {
			t.Fatalf("mask %d: desktop received %s, want %s: %v", mask, out, payload, err)
		}
	}
}

func TestToolLibrarySaveAndWorkspaceReadback(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "XDG_CONFIG_HOME"} {
		t.Setenv(key, dir)
	}
	user := filepath.Join(dir, "user.toml")
	project := filepath.Join(dir, "project.toml")
	const legacy = "[tools]\nenabled = ['ls', 'read_file', 'bash']\n[tool_library]\nhost_system_tools_enabled = false\n"
	cfg := Default()
	if _, err := toml.Decode(legacy, cfg); err != nil {
		t.Fatal(err)
	}
	before := DefaultToolLibrarySettings()
	before.HostSystemToolsEnabled = false
	if cfg.ToolLibrary != before {
		t.Fatalf("legacy false or omitted defaults lost: %+v", cfg.ToolLibrary)
	}
	allowlist := []string{"ls", "read_file", "bash"}
	for _, settings := range []ToolLibraryConfig{{}, DefaultToolLibrarySettings(), before} {
		cfg.ToolLibrary = NormalizeToolLibrarySettings(settings)
		if err := cfg.SaveToScope(user, RenderScopeUser); err != nil {
			t.Fatal(err)
		}
		reloaded := Default()
		if err := mergeFile(reloaded, user); err != nil {
			t.Fatal(err)
		}
		if reloaded.ToolLibrary != settings || !slices.Equal(reloaded.Tools.Enabled, allowlist) {
			t.Fatalf("readback %+v, want %+v; allowlist %v", reloaded.ToolLibrary, settings, reloaded.Tools.Enabled)
		}
		cfg = reloaded
	}
	if err := os.WriteFile(project, []byte("[tool_library]\nproactive_tool_use_enabled = false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := mergeFile(cfg, project); err != nil {
		t.Fatal(err)
	}
	before.ProactiveToolUseEnabled = false
	if cfg.ToolLibrary != before || !slices.Equal(cfg.Tools.Enabled, allowlist) {
		t.Fatalf("unexpected project override: %+v, allowlist %v", cfg.ToolLibrary, cfg.Tools.Enabled)
	}
}

func TestToolLibraryProactiveGuidance(t *testing.T) {
	for name, policy := range map[string]func(ToolLibraryConfig) string{
		"assistant-and-orca": BuildWorkToolRoutingPolicy,
		"coding":             BuildActiveToolRoutingPolicy,
	} {
		t.Run(name, func(t *testing.T) {
			settings := DefaultToolLibrarySettings()
			settings.REPLRuntimeEnabled = false
			settings.HostSystemToolsEnabled = false
			on := policy(settings)
			settings.ProactiveToolUseEnabled = false
			off := policy(settings)
			if strings.Count(on, "Be evidence-first") != 1 || strings.Contains(off, "Be evidence-first") ||
				strings.Replace(on, proactiveToolGuidance+"\n", "", 1) != off {
				t.Fatal("proactive flag must only toggle the evidence-first guidance")
			}
			if !strings.Contains(off, "document_extract") || !strings.Contains(off, "If a tool fails") ||
				!strings.Contains(off, "correct the cause") || !strings.Contains(off, "Never retry a denied action") ||
				strings.Contains(on, "python_repl_exec") || strings.Contains(on, "host_command") {
				t.Fatal("tool routing disagrees with enabled groups")
			}
			if name == "assistant-and-orca" && (strings.Contains(on, "bash") || !strings.Contains(off, "validate every written artifact")) {
				t.Fatal("Work must keep delivery verification without advertising bash")
			}
		})
	}
}
