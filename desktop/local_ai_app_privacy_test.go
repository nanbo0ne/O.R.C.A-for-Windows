package main

import (
	"context"
	"errors"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/boot"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
)

func TestDesktopControllerBootNeverInitiatesModelProbe(t *testing.T) {
	for _, base := range []string{"", "https://catalog.invalid/v1", "http://127.0.0.1:8000/v1", "http://192.168.1.5:1234/v1"} {
		for _, inherited := range []bool{false, true} {
			entry := config.ProviderEntry{Name: "custom", Kind: "openai", Model: "synthetic", BaseURL: base, Keyless: base != ""}
			opts := boot.Options{Model: "custom/synthetic", RuntimeProviders: []config.ProviderEntry{entry}, ProbeMissingContext: inherited}
			stop := errors.New("synthetic build stopped")
			app := &App{}
			_, err := app.buildControllerWith(context.Background(), opts, func(_ context.Context, got boot.Options) (*control.Controller, error) {
				if got.ProbeMissingContext || got.Model != opts.Model || len(got.RuntimeProviders) != 1 || got.RuntimeProviders[0].BaseURL != base {
					t.Fatal("startup enabled model discovery or changed the selected endpoint")
				}
				return nil, stop
			})
			if err != stop || app.localAI != nil {
				t.Fatal("unexpected controller or managed runtime startup")
			}
		}
	}
}
