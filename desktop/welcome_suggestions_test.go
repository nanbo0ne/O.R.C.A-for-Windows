package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

func TestWelcomeStaticExamplesIgnoreHistoryAndConfiguredProviders(t *testing.T) {
	for _, ref := range []string{"", "removed/model", "deepseek-web-beta/web"} {
		t.Run("bot="+ref, func(t *testing.T) {
			app, cfg, p := auxiliaryFixture(t)
			cfg.Bot.Model = ref
			if err := cfg.SaveTo(config.UserConfigPath()); err != nil {
				t.Fatal(err)
			}
			const cached = `{"schema":2,"prompts":["one","two","three","four"],"generatedAt":1}`
			path := filepath.Join(desktopConfigDir(), "welcome-suggestions.json")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(cached), 0600); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() {
				app.runWelcomeSuggestionScheduler()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("welcome scheduler stayed active")
			}
			if prompts := app.GetWelcomeSuggestions(); prompts == nil || len(prompts) != 0 || len(p.requests) != 0 {
				t.Fatal("welcome page did not use the static examples exclusively")
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != cached {
				t.Fatal("legacy cache was modified")
			}
		})
	}
}
