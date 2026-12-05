package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
)

func whaleSignOutFixture(t *testing.T) *App {
	t.Helper()
	isolateDesktopUserDirs(t)
	t.Setenv(whaleStackKeyEnv, "synthetic-whale")
	t.Setenv("OTHER_SIGNOUT_TEST_KEY", "synthetic-other")
	cfg := config.Default()
	cfg.Providers = []config.ProviderEntry{
		{Name: whaleStackProvider, Kind: "openai", BaseURL: "https://whale.invalid/v1", Model: "model", APIKeyEnv: whaleStackKeyEnv},
		{Name: "other", Kind: "openai", BaseURL: "https://other.invalid/v1", Model: "other-model", APIKeyEnv: "OTHER_SIGNOUT_TEST_KEY"},
	}
	cfg.DefaultModel = whaleStackProvider + "/model"
	cfg.Desktop.ProviderAccess = []string{whaleStackProvider, "other"}
	if err := cfg.SaveTo(config.UserConfigPath()); err != nil {
		t.Fatal(err)
	}
	if err := upsertDotEnv(whaleStackKeyEnv, "synthetic-whale"); err != nil {
		t.Fatal(err)
	}
	if err := upsertDotEnv("OTHER_SIGNOUT_TEST_KEY", "synthetic-other"); err != nil {
		t.Fatal(err)
	}
	rememberWhaleStackAccount(whaleStackLogin{Email: "synthetic@example.invalid"})
	publishWhaleCatalog("https://whale.invalid/v1", "synthetic-whale", whaleCatalog{{ID: "model"}})
	return &App{}
}

func TestWhaleStackSignOutLocalOnlyAndIdempotent(t *testing.T) {
	a := whaleSignOutFixture(t)
	session := filepath.Join(filepath.Dir(config.UserConfigPath()), "synthetic-session.jsonl")
	const body = "synthetic history must survive"
	if err := os.WriteFile(session, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	ctrl := control.New(control.Options{})
	a.setTestCtrl(ctrl, whaleStackProvider+"/model")
	attempt := a.beginWhaleSignIn("1")
	if err := a.WhaleStackSignOut("2"); err != nil {
		t.Fatal(err)
	}
	if attempt.ctx.Err() == nil || a.whaleSignIn.current != nil {
		t.Fatal("pending login survived")
	}
	if a.tabs["test"].Ctrl != nil {
		t.Fatal("old credential controller survived")
	}
	cfg := config.LoadForEdit(config.UserConfigPath())
	p, ok := cfg.Provider(whaleStackProvider)
	if !ok || p.APIKeyEnv != "" || p.BaseURL != "" || p.Model != "model" || cfg.DefaultModel != whaleStackProvider+"/model" {
		t.Fatal("lost model settings or kept credential binding")
	}
	if other, ok := cfg.Provider("other"); !ok || other.APIKeyEnv != "OTHER_SIGNOUT_TEST_KEY" {
		t.Fatal("other provider changed")
	}
	data, err := os.ReadFile(credentialsPath())
	if err != nil || strings.Contains(string(data), whaleStackKeyEnv+"=") || !strings.Contains(string(data), "OTHER_SIGNOUT_TEST_KEY=synthetic-other") {
		t.Fatal("incorrect credential cleanup")
	}
	if _, err := os.Stat(whaleStackAccountPath()); !os.IsNotExist(err) {
		t.Fatal("account indicator survived")
	}
	if got, err := os.ReadFile(session); err != nil || string(got) != body {
		t.Fatal("session was modified")
	}
	if loadedWhaleCatalog("https://whale.invalid/v1", "synthetic-whale") != nil {
		t.Fatal("catalog survived")
	}
	if a.WhaleStackStatus().SignedIn {
		t.Fatal("still signed in")
	}
	if err := a.WhaleStackSignOut("2"); err != nil {
		t.Fatalf("second sign-out: %v", err)
	}
}

func TestWhaleStackSignOutRefusesRunningOldAccount(t *testing.T) {
	a := whaleSignOutFixture(t)
	runner := &admissionBlockingRunner{started: make(chan context.Context, 1), release: make(chan struct{})}
	ctrl := control.New(control.Options{Runner: runner})
	defer ctrl.Close()
	a.setTestCtrl(ctrl, whaleStackProvider+"/model")
	ctrl.Submit("synthetic old-account request")
	<-runner.started
	if err := a.WhaleStackSignOut("2"); err == nil || err.Error() != "whalestack_signout_busy" {
		t.Fatalf("running account switched: %v", err)
	}
	if !ctrl.Running() || !a.WhaleStackStatus().SignedIn {
		t.Fatal("running task/account was cancelled")
	}
	close(runner.release)
}

func TestWhaleStackSignOutStorageFailureIsNotSuccess(t *testing.T) {
	a := whaleSignOutFixture(t)
	if err := os.Remove(whaleStackAccountPath()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(whaleStackAccountPath(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(whaleStackAccountPath(), "owned-fixture"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.WhaleStackSignOut("2"); err == nil || err.Error() != "whalestack_signout_storage" {
		t.Fatalf("cleanup failure hidden: %v", err)
	}
	if a.WhaleStackStatus().SignedIn {
		t.Fatal("partial cleanup left runnable account")
	}
}

func TestWhaleStackSignOutRejectsBusyAndCancelsPending(t *testing.T) {
	for _, kind := range []string{"admitted", "queued", "side-chat"} {
		t.Run(kind, func(t *testing.T) {
			a := whaleSignOutFixture(t)
			attempt := a.beginWhaleSignIn("1")
			switch kind {
			case "admitted":
				a.admittedWork.Add(1)
			case "queued":
				a.tabs = map[string]*WorkspaceTab{"test": {pendingRuntimeSubmits: []pendingRuntimeSubmit{{input: "synthetic"}}}}
			case "side-chat":
				a.sideChatCancels = map[string]sideChatCancel{"test": {}}
			}
			if err := a.WhaleStackSignOut("2"); err == nil || err.Error() != "whalestack_signout_busy" {
				t.Fatalf("busy accepted: %v", err)
			}
			if attempt.ctx.Err() == nil {
				t.Fatal("pending login not cancelled")
			}
			if !a.WhaleStackStatus().SignedIn {
				t.Fatal("busy sign-out removed active account")
			}
		})
	}
}

func TestWhaleStackSignOutSerializesWithLoginCommit(t *testing.T) {
	a := whaleSignOutFixture(t)
	a.whaleSignIn.mu.Lock()
	done := make(chan error, 1)
	go func() { done <- a.WhaleStackSignOut("2") }()
	select {
	case err := <-done:
		t.Fatalf("bypassed login mutex: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	a.whaleSignIn.mu.Unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestWhaleStackSignOutLateCatalogCannotRestoreAccount(t *testing.T) {
	a := whaleSignOutFixture(t)
	old := a.beginWhaleSignIn("1")
	if err := a.WhaleStackSignOut("2"); err != nil {
		t.Fatal(err)
	}
	client := a.whaleSignInClient()
	client.Transport = whaleTransport(func(*http.Request) (*http.Response, error) { return whaleResponse(`{"data":[{"id":"model"}]}`), nil })
	if _, err := a.completeWhaleStackSignIn(old, client, whaleStackLogin{BaseURL: "https://whale.invalid/v1", APIKey: "synthetic-old"}); err == nil {
		t.Fatal("old login restored")
	}
	if a.WhaleStackStatus().SignedIn {
		t.Fatal("old account restored")
	}
}

func TestWhaleStackSignOutRejectsDelayedStart(t *testing.T) {
	a := whaleSignOutFixture(t)
	if err := a.WhaleStackSignOut("10"); err != nil {
		t.Fatal(err)
	}
	old := a.beginWhaleSignIn("9")
	if old.ctx.Err() == nil {
		t.Fatal("pre-signout start survived")
	}
	next := a.beginWhaleSignIn("11")
	defer a.endWhaleSignIn(next)
	if next.ctx.Err() != nil {
		t.Fatal("new sign-in was blocked")
	}
}

func TestWhaleStackSignOutPreservesSharedCredential(t *testing.T) {
	a := whaleSignOutFixture(t)
	cfg := config.LoadForEdit(config.UserConfigPath())
	other, _ := cfg.Provider("other")
	other.APIKeyEnv = whaleStackKeyEnv
	if err := cfg.SaveTo(config.UserConfigPath()); err != nil {
		t.Fatal(err)
	}
	if err := a.WhaleStackSignOut("2"); err == nil {
		t.Fatal("deleted another provider's shared credential")
	}
	if os.Getenv(whaleStackKeyEnv) != "synthetic-whale" {
		t.Fatal("shared credential changed")
	}
}

func TestWhaleStackSignOutStaleRequestCannotCancelNewLogin(t *testing.T) {
	a := whaleSignOutFixture(t)
	newer := a.beginWhaleSignIn("20")
	defer a.endWhaleSignIn(newer)
	if err := a.WhaleStackSignOut("19"); err == nil || err.Error() != "whalestack_signout_stale" {
		t.Fatalf("stale signout accepted: %v", err)
	}
	if newer.ctx.Err() != nil || !a.WhaleStackStatus().SignedIn {
		t.Fatal("stale signout changed newer identity")
	}
}
