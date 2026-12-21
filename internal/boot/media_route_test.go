package boot

import (
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/modelmeta"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider/openai"
)

func mediaRouteConfig() *config.Config {
	return &config.Config{
		DefaultModel: "relay/ordinary",
		Providers: []config.ProviderEntry{
			{Name: "relay", Kind: "openai", BaseURL: "https://relay.invalid/v1", Keyless: true,
				Models: []string{"ordinary", "text", "vision", "deepseek-v4-pro", "absent/vision", "embedding"}},
			{Name: "deepseek", Kind: "openai", BaseURL: "https://api.deepseek.com/v1", Keyless: true,
				Models: []string{"deepseek-v4-pro", "deepseek-flash"}},
			{Name: "custom", Kind: "openai", BaseURL: "https://custom.invalid", Keyless: true,
				Models: []string{"known", "unknown", "text"}},
		},
	}
}

func TestMediaRoutePolicy(t *testing.T) {
	const pro, flash = "deepseek/deepseek-v4-pro", "deepseek/deepseek-flash"
	for _, tc := range []struct {
		name, base, role, want, state, reason string
	}{
		{"unknown stays current", "relay/ordinary", "", "relay/ordinary", "unknown", ""},
		{"bare current model", "ordinary", "", "relay/ordinary", "unknown", ""},
		{"same name is not official", "relay/deepseek-v4-pro", "", "relay/deepseek-v4-pro", "unknown", ""},
		{"current supported", "relay/vision", "", "relay/vision", "supported", ""},
		{"explicit same provider", "relay/text", "relay/vision", "relay/vision", "supported", ""},
		{"explicit cross provider", "relay/ordinary", "custom/known", "custom/known", "supported", ""},
		{"explicit unknown elsewhere", pro, "custom/unknown", "", "", "unconfirmed"},
		{"explicit text wins over fallback", pro, "custom/text", "", "", "text-only"},
		{"official fallback beats stale cache", pro, "", flash, "supported", ""},
		{"official role canonical alias", "relay/ordinary", "deepseek/deepseek-v4-flash", flash, "supported", ""},
		{"explicit text-only role", "relay/vision", pro, "", "", "text-only"},
		{"no implicit cross provider", "relay/text", "", "", "", "same-provider"},
		{"missing role resembles bare model", pro, "absent/vision", "", "", "provider/model"},
		{"missing parent resembles bare model", "absent/vision", "", "", "", "current chat model"},
		{"unqualified role", pro, "vision", "", "", "provider/model"},
		{"non-chat role", pro, "relay/embedding", "", "", "provider/model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := mediaRouteConfig()
			cfg.Agent.SubagentModels = map[string]string{config.VisionSubagentRole: tc.role, "task": "custom/known"}
			store := &modelmeta.Store{Items: map[string]modelmeta.Metadata{}}
			for ref, status := range map[string]string{
				pro: "supported", flash: "unsupported", "relay/vision": "supported",
				"relay/text": "unsupported", "custom/text": "unsupported", "custom/known": "supported",
			} {
				entry, ok := cfg.ResolveModel(ref)
				if !ok {
					t.Fatalf("fixture has no %s", ref)
				}
				store.Items[modelmeta.Key(entry)] = modelmeta.Metadata{Vision: status}
			}
			got, err := resolveMediaRoute(cfg, store, tc.base)
			if tc.reason != "" {
				if err == nil || !strings.Contains(err.Error(), tc.reason) || got.Model != "" {
					t.Fatalf("unexpected route %+v, err=%v", got, err)
				}
				return
			}
			want, ok := cfg.ResolveModel(tc.want)
			if !ok || err != nil || got.Model != tc.want || got.Endpoint != want.BaseURL || got.Capability != tc.state {
				t.Fatalf("route=%+v, err=%v", got, err)
			}
			if (got.FallbackFrom != "") != (tc.base == pro && tc.role == "") || (got.FallbackFrom != "" && got.FallbackFrom != pro) {
				t.Fatalf("wrong fallback provenance: %+v", got)
			}
		})
	}
}

func TestMediaRouteRejectsUnsafeFallback(t *testing.T) {
	for _, endpoint := range []string{
		"http://api.deepseek.com", "https://proxy.api.deepseek.com",
		"https://api.deepseek.com:443", "https://api.deepseek.com/v1/proxy",
		"https://api.deepseek.com/v1?key=synthetic", "https://synthetic@api.deepseek.com",
	} {
		cfg := mediaRouteConfig()
		cfg.Providers[1].BaseURL = endpoint
		pro, _ := cfg.ResolveModel("deepseek/deepseek-v4-pro")
		store := &modelmeta.Store{Items: map[string]modelmeta.Metadata{
			modelmeta.Key(pro): {Vision: modelmeta.CapabilityUnsupported},
		}}
		if _, err := resolveMediaRoute(cfg, store, "deepseek/deepseek-v4-pro"); err == nil || strings.Contains(err.Error(), "synthetic") {
			t.Fatalf("unsafe fallback or leaked endpoint: %s, err=%v", endpoint, err)
		}
	}
	for _, mode := range []string{"not configured", "not listed", "not accessible"} {
		t.Run(mode, func(t *testing.T) {
			cfg := mediaRouteConfig()
			base := "deepseek/deepseek-v4-pro"
			switch mode {
			case "not configured":
				cfg.Providers[1].Keyless = false
			case "not listed":
				cfg.Providers[1].Models = []string{"deepseek-v4-pro"}
			case "not accessible":
				cfg.Desktop.ProviderAccess = []string{"mimo-api"}
				base = cfg.DefaultModel
				cfg.Agent.SubagentModels = map[string]string{config.VisionSubagentRole: "deepseek/deepseek-flash"}
			}
			if got, err := resolveMediaRoute(cfg, &modelmeta.Store{}, base); err == nil || got.Model != "" {
				t.Fatalf("route=%+v err=%v", got, err)
			}
		})
	}
}

func TestMediaRouteVersionedSlotDoesNotInheritVision(t *testing.T) {
	cfg := mediaRouteConfig()
	entry := config.ProviderEntry{Name: "media-test-slot", BaseURL: "https://slot.invalid", Kind: "openai", Model: "lens-main", Keyless: true}
	cfg.Providers = append(cfg.Providers, entry)
	store := &modelmeta.Store{Items: map[string]modelmeta.Metadata{
		modelmeta.Key(&entry): {Vision: modelmeta.CapabilitySupported},
	}}
	openai.PublishReasoning(entry.Name, entry.BaseURL, "", map[string]openai.CatalogReasoning{"lens-main": {Generation: 7}})
	t.Cleanup(func() { openai.PublishReasoning(entry.Name, entry.BaseURL, "", nil) })
	ref := modelmeta.ModelRef(&entry)
	got, err := resolveMediaRoute(cfg, store, ref)
	if err != nil || got.Model != ref || got.Generation != 7 || got.Capability != modelmeta.CapabilityUnknown {
		t.Fatalf("live slot inherited stale vision: %+v, err=%v", got, err)
	}
	cfg.Agent.SubagentModels = map[string]string{config.VisionSubagentRole: ref}
	if _, err := resolveMediaRoute(cfg, store, cfg.DefaultModel); err == nil {
		t.Fatal("used stale metadata to authorize a different provider")
	}
	for _, allowed := range []bool{true, false} {
		openai.PublishReasoning(entry.Name, entry.BaseURL, "", map[string]openai.CatalogReasoning{
			entry.Model: {Generation: 8, Vision: &allowed},
		})
		got, err := resolveMediaRoute(cfg, store, cfg.DefaultModel)
		if allowed && (err != nil || got.Generation != 8 || got.Capability != "supported") {
			t.Fatalf("live support lost: %+v, %v", got, err)
		}
		if !allowed && (err == nil || !strings.Contains(err.Error(), "text-only")) {
			t.Fatalf("live rejection lost: %+v, %v", got, err)
		}
	}
}
