package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/boot"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// Inspect the actual schemas delivered to the in-memory provider, including
// the broker installed after host tools. Never execute a conversation tool.
func TestConversationHistoryToolContracts(t *testing.T) {
	for _, tc := range []struct {
		name, mode, allowlist  string
		disabled, search, read bool
	}{
		{"coding", promptModeCoding, "[]", false, true, true},
		{"assistant", promptModeAssistant, "[]", false, true, true},
		{"orca", promptModeOrca, "[]", false, true, true},
		{"disabled", promptModeOrca, "[]", true, false, false},
		{"broker-only", promptModeOrca, "['conversation_read']", false, false, false},
		{"search-only", promptModeAssistant, "['conversation_search']", false, true, false},
		{"reader-only", promptModeCoding, "['conversation_history_read']", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, probe := libraryFixture(t)
			root, dir := t.TempDir(), t.TempDir()
			topic := "synthetic-topic"
			if tc.mode == promptModeOrca {
				main, err := a.ensureAutomationMainTopic()
				if err != nil {
					t.Fatal(err)
				}
				topic, root = main.ID, automationWorkspaceRoot()
			}
			synthetic := fmt.Sprintf("[tools]\nenabled = %s\n[tool_library]\nconversation_search_enabled = %t\nrepl_runtime_enabled = false\ndocument_tools_enabled = true\n", tc.allowlist, !tc.disabled)
			if err := os.WriteFile(filepath.Join(root, "deepseek-orca.toml"), []byte(synthetic), 0600); err != nil {
				t.Fatal(err)
			}
			tab := &WorkspaceTab{ID: "synthetic", TopicID: topic, WorkspaceRoot: root, Scope: "project", Ready: true, promptMode: tc.mode, model: "fake/synthetic"}
			if tc.mode == promptModeOrca {
				tab.Scope = scopeAutomation
			}
			a.tabs[tab.ID] = tab
			built, err := a.prepareTabController(tab, boot.Options{Model: tab.model, SessionDir: dir})
			if err != nil {
				t.Fatal(err)
			}
			built.ctrl.SetSessionPath(filepath.Join(dir, "synthetic.jsonl"))
			a.mu.Lock()
			built.installLocked(tab)
			a.mu.Unlock()
			tab.Ctrl.Send("synthetic schema check")
			req := probe.next(t)
			waitLibraryIdle(t, tab.Ctrl)
			for _, want := range []struct {
				name, key string
				enabled   bool
			}{
				{"conversation_search", "query", tc.search},
				{"conversation_history_read", "locator", tc.read},
				{"conversation_read", "conversation_id", tc.mode == promptModeOrca},
			} {
				count := 0
				for _, spec := range req.Tools {
					if spec.Name != want.name {
						continue
					}
					count++
					var schema struct {
						Required   []string
						Properties map[string]json.RawMessage
					}
					if err := json.Unmarshal(spec.Parameters, &schema); err != nil || !slices.Contains(schema.Required, want.key) || schema.Properties[want.key] == nil {
						t.Errorf("%s must require %q: %s", want.name, want.key, spec.Parameters)
					}
					if (want.key == "locator" && schema.Properties["conversation_id"] != nil) || (want.key == "conversation_id" && schema.Properties["locator"] != nil) {
						t.Errorf("%s mixed broker and local history arguments", want.name)
					}
				}
				if count > 1 || (count == 1) != want.enabled {
					t.Errorf("%s registered %d times; enabled=%v", want.name, count, want.enabled)
				}
			}
			if libraryHas(req, "python_repl_exec") || !libraryHas(req, "document_extract") {
				t.Fatal("expected documents without Python")
			}
			var system strings.Builder
			for _, msg := range req.Messages {
				if msg.Role != provider.RoleSystem {
					continue
				}
				system.WriteString(msg.Content)
			}
			prompt := system.String()
			if tc.search && tc.read && (!strings.Contains(prompt, "conversation_search") || !strings.Contains(prompt, "conversation_history_read") || !strings.Contains(prompt, "locator")) {
				t.Error("missing search-to-locator instructions")
			}
			if strings.Contains(prompt, "python_repl_exec") || (!tc.read && strings.Contains(prompt, "conversation_history_read")) ||
				(!tc.search && strings.Contains(prompt, "conversation_search")) || (tc.mode != promptModeOrca && strings.Contains(prompt, "conversation_read")) {
				t.Error("system prompt recommended an absent tool")
			}
		})
	}
}
