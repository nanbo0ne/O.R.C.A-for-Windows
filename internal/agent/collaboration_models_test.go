package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

func TestCollaborationConfiguredChatModelsOnly(t *testing.T) {
	cfg := &config.Config{Providers: []config.ProviderEntry{
		{Name: "alpha", Kind: "anthropic", Models: []string{"writer", "writer", "tts-1", "text-embedding-small", "https://private-model.invalid?token=private-secret"}},
		{Name: "local", Kind: "openai", BaseURL: "https://private-endpoint.invalid", APIKeyEnv: "SYNTHETIC_PRIVATE_KEY", ModelsURL: "https://private-catalog.invalid", Models: []string{"chat", "org/another", "speech-to-text"}, SupportedEfforts: []string{"low", "high"}},
		{Name: "deepseek", Kind: "openai", Models: []string{"private-disallowed"}},
	}}
	cfg.Desktop.ProviderAccess = []string{"mimo-api"}
	if _, allowed := cfg.ResolveModel("deepseek/private-disallowed"); allowed {
		t.Fatal("invalid test setup: disallowed provider resolved")
	}
	prov := &mockProvider{name: "unused"}
	f := newCollaborationFixture(t, prov, cfg)
	f.owner.resolveProvider = func(string, string) (provider.Provider, *provider.Pricing, int, error) {
		t.Fatal("catalog should not instantiate providers")
		return nil, nil, 0, nil
	}
	cfg.Providers[1].Models[0] = "private-after-construction"
	var choices []subagentModelChoice
	for offset := 0; ; {
		out := f.call(f.ctx, "models", "list_subagent_models", fmt.Sprintf(`{"limit":1,"offset":%d}`, offset))
		var page struct {
			Items []subagentModelChoice `json:"items"`
			Next  int                   `json:"next_offset"`
		}
		if out.errMsg != "" || json.Unmarshal([]byte(out.output), &page) != nil || len(page.Items) != 1 || strings.Contains(strings.ToLower(out.output), "private") {
			t.Fatalf("bad model page: %+v", out)
		}
		choices = append(choices, page.Items[0])
		if page.Next == 0 {
			break
		}
		if page.Next != offset+1 || page.Next > 3 {
			t.Fatal("invalid offset")
		}
		offset = page.Next
	}
	if len(choices) != 3 || choices[0].Model != "local/chat" || !choices[0].Default ||
		strings.Join(choices[0].Efforts, ",") != "auto,low,high" || choices[1].Model != "alpha/writer" || choices[2].Model != "local/org/another" {
		t.Fatalf("unusable model choices: %+v", choices)
	}
	if len(prov.requests) > 0 {
		t.Fatal("model call issued")
	}
	f.gate.deny["list_subagent_models"] = true
	if outcome := f.call(f.ctx, "deny", "list_subagent_models", "{}"); !outcome.blocked {
		t.Fatal("model catalog bypassed gate")
	}
}

func TestCollaborationModelWithoutResolverAndHeadlessTask(t *testing.T) {
	cfg := &config.Config{Providers: []config.ProviderEntry{{Name: "local", Models: []string{"chat", "other"}}}}
	f := newCollaborationFixture(t, &mockProvider{name: "local", chunks: collaborationAnswer("headless-ok")}, cfg)
	f.owner.resolveProvider = nil
	catalog := newListSubagentModels(f.owner, cfg)
	if len(catalog.choices) != 1 || !catalog.choices[0].Default || len(catalog.choices[0].Efforts) != 0 {
		t.Fatalf("advertised unsupported overrides: %v", catalog.choices)
	}
	ctx, end := WithParentTurn(context.Background())
	defer end()
	result := f.call(ctx, "headless", "task", `{"prompt":"temporary","tools":["read_file"]}`)
	if result.errMsg != "" || result.output != "headless-ok" {
		t.Fatalf("headless path changed: %+v", result)
	}
	if list := f.call(ctx, "check", "list_agents", "{}"); list.errMsg == "" {
		t.Fatal("roster without an owner")
	}
	f.owner.mu.Lock()
	defer f.owner.mu.Unlock()
	if len(f.owner.turns) != 0 {
		t.Fatal("ephemeral task retained")
	}
}

func TestCollaborationModelLimitKeepsValidJSON(t *testing.T) {
	payload := strings.Repeat("<", 1024)
	entries := make([]string, 32)
	for i := range entries {
		entries[i] = payload
	}
	raw, err := collaborationPage(context.Background(), collaborationQuery{Limit: 32}, entries)
	var page struct {
		Items []string `json:"items"`
		Next  int      `json:"next_offset"`
	}
	if err != nil || json.Unmarshal([]byte(raw), &page) != nil || len(raw) > maxToolOutputBytes || page.Next == 0 || page.Next != len(page.Items) {
		t.Fatalf("invalid bounded page, len=%d err=%v", len(raw), err)
	}
}
