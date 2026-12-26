package boot

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

type codegraphFixtureTransport func(*http.Request) (*http.Response, error)

func (f codegraphFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestCodegraphDownloadConsentRecheckedAtTransport(t *testing.T) {
	isolateConfigHome(t)
	cfg := config.Default()
	save := func(allow bool) {
		t.Helper()
		cfg.Codegraph.AutoInstall = allow
		if err := cfg.SaveTo(config.UserConfigPath()); err != nil {
			t.Fatal(err)
		}
	}
	save(false)
	calls := 0
	// This transport never opens a socket or returns an archive. Revoke
	// between the initial simulated response and its redirect.
	next := codegraphFixtureTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls != 1 {
			t.Fatal("unauthorized network attempt")
		}
		save(false)
		return &http.Response{
			StatusCode: http.StatusFound, Body: http.NoBody, Request: r,
			Header: http.Header{"Location": []string{"https://redirect.invalid/runtime"}},
		}, nil
	})
	client := &http.Client{Transport: codegraphDownloadTransport{
		codegraph: config.CodegraphConfig{Enabled: true, AutoInstall: true}, next: next,
	}}
	const target = "https://fixture.invalid/runtime"
	if _, err := client.Get(target); err == nil || calls != 0 {
		t.Fatal("in-memory settings overrode user opt-out")
	}
	save(true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Do(req); !errors.Is(err, context.Canceled) || calls != 0 {
		t.Fatal("cancelled startup reached the download transport")
	}
	if _, err := client.Get(target); err == nil || calls != 1 {
		t.Fatalf("expected one authorized request and a blocked redirect, got %d", calls)
	}
	if _, err := client.Get("https://mirror.invalid/runtime"); err == nil || calls != 1 {
		t.Fatal("a fallback mirror bypassed revocation")
	}
}

func TestCodegraphPreinstalledWarmWorkspaceWithoutDownload(t *testing.T) {
	isolateConfigHome(t)
	root, bin := t.TempDir(), t.TempDir()
	t.Chdir(root)
	if err := os.Mkdir(filepath.Join(root, ".codegraph"), 0700); err != nil {
		t.Fatal(err)
	}
	helper := writeCodegraphHelper(t, bin)
	if err := os.Rename(helper, filepath.Join(bin, "codegraph"+filepath.Ext(helper))); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("ORCA_CODEGRAPH_CACHE_DIR", t.TempDir())
	cfg := config.Default()
	cfg.DefaultModel = "fixture/model"
	cfg.Providers = []config.ProviderEntry{{
		Name: "fixture", Kind: "openai", Model: "model",
		BaseURL: "https://fixture.invalid/v1", APIKeyEnv: "ORCA_TEST_UNUSED",
	}}
	if err := cfg.SaveTo(config.UserConfigPath()); err != nil {
		t.Fatal(err)
	}
	if cfg.Codegraph.UserAllowsAutoInstall() {
		t.Fatal("fixture should not authorize downloads")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ctrl, err := Build(ctx, Options{WorkspaceRoot: root, RuntimeProfile: RuntimeProfileCoding})
	if err != nil {
		t.Fatal(err)
	}
	defer ctrl.Close()
	for {
		for _, server := range ctrl.Host().Servers() {
			if server.Name == "codegraph" && server.Tools > 0 {
				return
			}
		}
		if failures := ctrl.Host().Failures(); len(failures) != 0 {
			t.Fatalf("fake local launcher failed: %v", failures)
		}
		select {
		case <-ctx.Done():
			t.Fatal("installed CodeGraph never provided local tools")
		case <-time.After(20 * time.Millisecond):
		}
	}
}
