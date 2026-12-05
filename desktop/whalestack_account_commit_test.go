package main

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

func TestWhaleFirstSignInPersistsUsableProviderWithoutOverridingOtherSource(t *testing.T) {
	for _, tc := range []struct {
		label       string
		otherKey    string
		wantDefault string
	}{
		{"first-account-after-skip", "", "鲸栈/lens-main"},
		{"configured-provider", "synthetic-existing", "fixture/old"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			isolateDesktopUserDirs(t)
			t.Setenv(whaleStackKeyEnv, "")
			t.Setenv("ORCA_FIXTURE_KEY", tc.otherKey)
			path := config.UserConfigPath()
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			initial := "default_model = \"fixture/old\"\n[[providers]]\nname = \"fixture\"\nkind = \"openai\"\nbase_url = \"https://example.invalid/v1\"\napi_key_env = \"ORCA_FIXTURE_KEY\"\nmodel = \"old\"\n"
			if err := os.WriteFile(path, []byte(initial), 0600); err != nil {
				t.Fatal(err)
			}
			a := NewApp()
			owner := a.beginWhaleSignIn("1")
			defer a.endWhaleSignIn(owner)
			client := &http.Client{Transport: whaleTransport(func(r *http.Request) (*http.Response, error) {
				if r.Header.Get("Authorization") != "Bearer test-synthetic" {
					t.Fatal("catalog credential missing")
				}
				return whaleResponse(`{"data":[{"id":"lens-main","display_name":"Test local weight","context_length":32768}]}`), nil
			})}
			_, err := a.completeWhaleStackSignIn(owner, client, whaleStackLogin{Name: "test-user", Email: "fixture@example.invalid", APIKey: "test-synthetic", BaseURL: "https://example.invalid/v1"})
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := config.LoadForRoot(filepath.Dir(path))
			if err != nil {
				t.Fatal(err)
			}
			if cfg.DefaultModel != tc.wantDefault {
				t.Fatalf("default = %q, want %q", cfg.DefaultModel, tc.wantDefault)
			}
			e, ok := cfg.ResolveModel("鲸栈/lens-main")
			if !ok || e.APIKey() != "test-synthetic" || e.ModelContextWindows["lens-main"] != 32768 {
				t.Fatal("account model not usable")
			}
			if tc.otherKey != "" {
				p, ok := cfg.ResolveModel("fixture/old")
				if !ok || p.APIKey() != tc.otherKey {
					t.Fatal("previous source hidden or overwritten")
				}
			}
			if s := a.WhaleStackStatus(); !s.SignedIn || s.Name != "test-user" || len(s.Models) != 1 || s.Models[0] != "Test local weight" {
				t.Fatal("account identity/catalog not committed")
			}
		})
	}
}

func TestWhaleBlankTabWithAllocatedPathIsNotASavedTranscript(t *testing.T) {
	p := filepath.Join(t.TempDir(), "topic.jsonl")
	system := []provider.Message{{Role: provider.RoleSystem, Content: "synthetic"}}
	if !unusedAccountTab(carryingController(system, p)) {
		t.Fatal("newly allocated empty topic must select the account model")
	}
	if unusedAccountTab(carryingController(append(system, provider.Message{Role: provider.RoleUser, Content: "prior message"}), p)) {
		t.Fatal("must not move in-memory conversation to another provider")
	}
	if err := os.WriteFile(p, []byte("synthetic saved transcript"), 0600); err != nil {
		t.Fatal(err)
	}
	if unusedAccountTab(carryingController(system, p)) {
		t.Fatal("saved transcript must stay on its own provider")
	}
}

func TestWhaleRefreshCannotRepublishAfterSignOutOrRelogin(t *testing.T) {
	for _, relogin := range []bool{false, true} {
		t.Run(map[bool]string{false: "sign-out", true: "same-key-new-login"}[relogin], func(t *testing.T) {
			a := whaleSignOutFixture(t)
			entered, resume := make(chan struct{}), make(chan struct{})
			a.whaleSignIn.client = &http.Client{Transport: whaleTransport(func(*http.Request) (*http.Response, error) {
				close(entered)
				<-resume
				return whaleResponse(`{"data":[{"id":"obsolete"}]}`), nil
			})}
			outcome := make(chan error, 1)
			go func() { _, err := a.WhaleStackRefreshModels(); outcome <- err }()
			defer func() {
				select {
				case <-resume:
				default:
					close(resume)
				}
			}()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("refresh did not reach relay")
			}
			if err := a.WhaleStackSignOut("2"); err != nil {
				t.Fatal(err)
			}
			if relogin {
				attempt := a.beginWhaleSignIn("3")
				client := &http.Client{Transport: whaleTransport(func(*http.Request) (*http.Response, error) {
					return whaleResponse(`{"data":[{"id":"fresh","display_name":"Current weight"}]}`), nil
				})}
				_, err := a.completeWhaleStackSignIn(attempt, client, whaleStackLogin{Name: "current-qa", APIKey: "synthetic-whale", BaseURL: "https://whale.invalid/v1"})
				a.endWhaleSignIn(attempt)
				if err != nil {
					t.Fatal(err)
				}
			}
			close(resume)
			select {
			case err := <-outcome:
				if err == nil {
					t.Fatal("late refresh accepted")
				}
			case <-time.After(3 * time.Second):
				t.Fatal("late refresh stuck")
			}
			status := a.WhaleStackStatus()
			if status.SignedIn != relogin || (relogin && (status.Name != "current-qa" || len(status.Models) != 1 || status.Models[0] != "Current weight")) {
				t.Fatalf("account/catalog changed after late reply: %+v", status)
			}
			cfg := config.LoadForEdit(config.UserConfigPath())
			if entry, ok := cfg.Provider(whaleStackProvider); !ok || entry.HasModel("obsolete") {
				t.Fatal("late models persisted")
			}
		})
	}
}

func TestWhaleRefreshStoresMetadataAndRemovesUnavailableModels(t *testing.T) {
	a := whaleSignOutFixture(t)
	body := `{"data":[{"id":"model","context_length":8192}]}`
	a.whaleSignIn.client = &http.Client{Transport: whaleTransport(func(*http.Request) (*http.Response, error) {
		return whaleResponse(body), nil
	})}
	view, err := a.WhaleStackRefreshModels()
	if err != nil || view.ModelContextWindows["model"] != 8192 || !view.KeySet {
		t.Fatal("metadata-only refresh failed", err)
	}
	body = `{"data":[]}`
	if _, err := a.WhaleStackRefreshModels(); err != nil {
		t.Fatal(err)
	}
	cfg := config.LoadForEdit(config.UserConfigPath())
	entry, ok := cfg.Provider(whaleStackProvider)
	if !ok || entry.HasModel("model") || len(entry.ModelContextWindows) != 0 || entry.APIKey() == "" {
		t.Fatal("empty catalog did not retire model while retaining credential")
	}
}
