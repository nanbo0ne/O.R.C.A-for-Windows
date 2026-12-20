package boot

import (
	"slices"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

func TestMCPSessionFilterBeforeTierSelection(t *testing.T) {
	off := false
	cfg := &config.Config{Plugins: []config.PluginEntry{
		{Name: "one", Tier: "eager"}, {Name: "two", Tier: "lazy"}, {Name: "three"},
		{Name: "one-more", Tier: "eager"}, {Name: "allowed-lazy", Tier: "lazy"}, {Name: "allowed-background"},
		{Name: "manual", AutoStart: &off},
	}}
	opts := Options{DisabledMCP: map[string]bool{"one": true, "two": true, "three": true}}
	eager, lazy, bg := partitionByTier(opts.autoStartPlugins(cfg))
	for want, got := range map[string][]config.PluginEntry{"one-more": eager, "allowed-lazy": lazy, "allowed-background": bg} {
		if len(got) != 1 || got[0].Name != want {
			t.Fatalf("expected only %s, got %v", want, got)
		}
	}
	var fresh []string
	for _, p := range (Options{}).autoStartPlugins(cfg) {
		fresh = append(fresh, p.Name)
	}
	if !slices.Equal(fresh, []string{"one", "two", "three", "one-more", "allowed-lazy", "allowed-background"}) || len(cfg.Plugins) != 7 {
		t.Fatalf("session filter mutated configuration or changed default startup: %v", fresh)
	}
}
