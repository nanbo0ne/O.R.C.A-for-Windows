package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider/openai"
)

const (
	signinFixtureKey = "synthetic-studio-account"
	signinMarker     = "synthetic-owner:"
	signinSharedID   = "other-chat"
	signinFixtureRef = whaleStackProvider + "/" + signinSharedID
	signinSecondRef  = whaleStackProvider + "/fixture/second"
)

func studioSigninApp(t *testing.T) *App {
	t.Helper()
	// studioPreviewFixture runs this code in a disposable child process.
	tmp := os.Getenv("USERPROFILE")
	t.Setenv("APPDATA", tmp)
	t.Setenv("HOME", tmp)
	dir := t.TempDir()
	t.Chdir(dir)
	channel = studioPreviewChannel
	if err := initializeStudioPreviewAt(dir); err != nil {
		t.Fatal(err)
	}
	if !studioPreviewEnabled() || qaEnabled() || !config.IsolatedProfileEnabled() {
		t.Fatal("expected an isolated Studio preview, not portable QA")
	}
	for _, path := range []string{config.UserConfigPath(), credentialsPath(), whaleStackAccountPath()} {
		if rel, err := filepath.Rel(filepath.Join(dir, studioPreviewData), path); err != nil || !filepath.IsLocal(rel) {
			t.Fatal("account state outside Studio-Data")
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("unexpected preexisting state")
		}
	}
	a := &App{tabs: map[string]*WorkspaceTab{}, sessionGate: newSessionExecutionGate(), readyHook: func() {}}
	t.Cleanup(func() {
		for _, tab := range a.tabs {
			if tab.Ctrl != nil {
				tab.Ctrl.Close()
			}
		}
	})
	// Cleanup is LIFO: drain the event sinks before closing controllers and
	// before TempDir removes the portable profile, including on test failure.
	t.Cleanup(func() { waitStudioSigninIdle(t, a) })
	if s := a.WhaleStackStatus(); s.Disabled || s.SignedIn || !a.NeedsOnboarding() || len(a.Models()) != 0 {
		t.Fatal("empty Studio profile should allow sign-in without an existing provider")
	}
	return a
}

func studioDeviceLogin(t *testing.T, a *App, id string) {
	t.Helper()
	// Match the account capsule's start / browser approval / finish sequence.
	var opened string
	a.whaleSignIn.openURL = func(url string) { opened = url }
	a.whaleSignIn.client = &http.Client{Transport: whaleTransport(func(r *http.Request) (*http.Response, error) {
		switch r.Method + " " + r.URL.String() {
		case "POST " + whaleStackOrigin + "/api/app/device":
			return whaleResponse(syntheticDevice), nil
		case "POST " + whaleStackOrigin + "/api/app/device/poll":
			var body struct{ Device string }
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Device != "synthetic-device" || r.Header.Get("Authorization") != "" {
				t.Fatal("wrong device approval request")
			}
			return whaleResponse(`{"status":"approved","name":"Fixture","baseUrl":"` + whaleTestBase + `","apiKey":"` + signinFixtureKey + `"}`), nil
		case "GET " + whaleTestBase + "/models":
			if r.Header.Get("Authorization") != "Bearer "+signinFixtureKey {
				t.Fatal("missing synthetic catalog authorization")
			}
			return whaleResponse(`{"data":[{"id":"` + signinSharedID + `","context_length":32768},{"id":"fixture/second"}]}`), nil
		default:
			t.Fatal("unexpected sign-in request")
			return nil, errors.New("unexpected request")
		}
	})}
	device, err := a.WhaleStackStartSignIn(id)
	if err != nil || opened == "" || opened != device.VerifyURL {
		t.Fatalf("device start: %v", err)
	}
	v, err := a.WhaleStackFinishSignIn(device.Device)
	if err != nil {
		t.Fatalf("device finish: %v", err)
	}
	s := a.WhaleStackStatus()
	if !v.KeySet || v.Name+"/"+v.Default != signinFixtureRef || !s.SignedIn || s.Name != "Fixture" ||
		s.Disabled || len(s.Models) != 2 || a.NeedsOnboarding() {
		t.Fatal("approved account not available in Studio")
	}
	if _, exported := os.LookupEnv(whaleStackKeyEnv); exported {
		t.Fatal("account credential was exported to the environment")
	}
}

// The registry is append-only, so install only in the fixture child. Keep the
// real OpenAI wire codec and account receipt wrapper, but never dial a host.
func studioSigninTransport(t *testing.T, relay string, onTitle func()) {
	t.Helper()
	provider.RegisterDecorator(func(c provider.Config, original provider.Provider) provider.Provider {
		account, wrapped := original.(*whaleReceiptProvider)
		c.HTTPClient = &http.Client{Transport: whaleTransport(func(r *http.Request) (*http.Response, error) {
			base, key := relay, studioTestKey
			if c.Name == whaleStackProvider {
				base, key = whaleTestBase, signinFixtureKey
			}
			var req struct {
				Model    string
				Stream   bool
				Messages []struct{ Role, Content string }
			}
			if base == "" || c.BaseURL != base || r.Method != "POST" || r.URL.String() != base+"/chat/completions" ||
				r.Header.Get("Authorization") != "Bearer "+key || wrapped != (c.Name == whaleStackProvider) ||
				(r.Header.Get("X-WhaleStack-Receipt") == "1") != wrapped || (r.Header.Get("Idempotency-Key") != "") != wrapped ||
				json.NewDecoder(r.Body).Decode(&req) != nil || !req.Stream || req.Model != c.Model || len(req.Messages) == 0 {
				t.Error("wrong chat destination, credential, receipt or request")
				return nil, errors.New("invalid synthetic request")
			}
			owner := signinMarker + c.Name + "/" + req.Model + ":"
			last := req.Messages[len(req.Messages)-1]
			// Auto-titles wrap the first turn in another prompt. Check all
			// occurrences, not just the prefix of ordinary user messages.
			for _, m := range req.Messages {
				if strings.Contains(strings.ReplaceAll(m.Content, owner, ""), signinMarker) {
					t.Error("another conversation's input reached this source")
				}
			}
			if last.Role != "user" || !strings.Contains(last.Content, owner) {
				t.Error("missing this conversation's user input")
			}
			w := httptest.NewRecorder()
			reply := "Synthetic title"
			if strings.HasPrefix(last.Content, owner) {
				reply = "reply:" + last.Content
			} else if onTitle != nil {
				onTitle()
			}
			studioLocalDelta(w, fmt.Sprintf(`{"content":%q}`, reply))
			return w.Result(), nil
		})}
		p, err := openai.New(c)
		if err != nil {
			t.Fatal(err)
		}
		if wrapped {
			account.Provider = p
			return account
		}
		return p
	})
}

func studioSigninTurn(t *testing.T, a *App, tab *WorkspaceTab, ref, marker string) {
	t.Helper()
	if tab.model != ref || tab.Ctrl == nil || tab.Ctrl.ContextMetadata().ModelRef != ref {
		t.Fatalf("wrong conversation binding, expected %q", ref)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	text := signinMarker + ref + ":" + marker
	if err := a.SubmitToTab(tab.ID, text); err != nil {
		t.Fatal(err)
	}
	if err := tab.Ctrl.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	waitStudioSigninIdle(t, a)
	h := tab.Ctrl.History()
	if len(h) == 0 || h[len(h)-1].Role != provider.RoleAssistant || h[len(h)-1].Content != "reply:"+text {
		t.Fatal("expected the synthetic streaming reply in the submitting conversation")
	}
	if err := tab.Ctrl.Snapshot(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(tab.Ctrl.SessionPath()); err != nil || info.Size() == 0 {
		t.Fatal("synthetic session was not persisted")
	}
}

func studioSigninBlank(t *testing.T, a *App, keep ...string) *WorkspaceTab {
	t.Helper()
	meta, err := a.EnsureBlankTabKeepingDrafts("global", "", keep)
	if err != nil {
		t.Fatal(err)
	}
	return mainConversationTab(t, a, meta.ID)
}

// Like mainConversationFixture, use synchronous tab builds without Wails.
// Only selection requires an app context. Finish both selections before any
// submissions so background saves never race a temporary context.
func studioSigninSelect(t *testing.T, a *App, tab *WorkspaceTab, ref string) {
	t.Helper()
	a.ctx = t.Context()
	defer func() { a.ctx = nil }()
	if err := a.SetModelForTab(tab.ID, ref); err != nil {
		t.Fatal(err)
	}
}

func TestStudioSigninFirstRun(t *testing.T) {
	if !studioPreviewFixture(t) {
		return
	}
	a := studioSigninApp(t)
	studioSigninTransport(t, "", nil)
	tab := studioSigninBlank(t, a)
	if !a.MetaForTab(tab.ID).NeedsModel || !errors.Is(a.SubmitToTab(tab.ID, "synthetic offline"), errDesktopModelNotConnected) {
		t.Fatal("unconfigured conversation should require a model")
	}
	a.ctx = t.Context()
	studioDeviceLogin(t, a, "1")
	a.ctx = nil
	if a.MetaForTab(tab.ID).NeedsModel || tab.model != signinFixtureRef || config.LoadForEdit(config.UserConfigPath()).DefaultModel != signinFixtureRef {
		t.Fatal("first approval did not connect the empty tab and next conversation")
	}
	// A new controller must boot from the saved provider even before the
	// startup refresh has repopulated the in-memory catalog.
	publishWhaleCatalog("", "", nil)
	if s := (&App{}).WhaleStackStatus(); !s.SignedIn || s.Name != "Fixture" || len(s.Models) != 2 {
		t.Fatal("missing account identity or models after dropping the catalog cache")
	}
	next := studioSigninBlank(t, a, tab.ID)
	if next.ID == tab.ID || next.model != signinFixtureRef || next.Ctrl.SessionIdentity() == tab.Ctrl.SessionIdentity() {
		t.Fatal("new conversation did not independently inherit the signed-in default")
	}
	studioSigninSelect(t, a, next, signinSecondRef)
	studioSigninTurn(t, a, tab, signinFixtureRef, "first")
	studioSigninTurn(t, a, next, signinSecondRef, "second")
	if v, err := a.WhaleStackRefreshModels(); err != nil || !v.KeySet || len(v.Models) != 2 {
		t.Fatalf("account catalog refresh: %v", err)
	}
	studioSigninTurn(t, a, tab, signinFixtureRef, "first-again")
}

func studioSigninPair(t *testing.T, a *App, onTitle func()) (*WorkspaceTab, *WorkspaceTab, string) {
	t.Helper()
	base := studioLocalServer(t, studioLocalProbe(t, studioTestKey)...)
	studioSigninTransport(t, base+"/v1", onTitle)
	out := a.ConnectGateway(GatewayRequest{RequestID: "fixture", Address: base, Key: studioTestKey, Model: studioTestModel, Enabled: []string{signinSharedID}})
	if out.Code != "" || out.Reference == "" {
		t.Fatalf("synthetic gateway connection: %q", out.Code)
	}
	// Pick the catalog sibling also offered by the account.
	relayRef := strings.TrimSuffix(out.Reference, studioTestModel) + signinSharedID
	if err := a.SetDefaultModel(relayRef); err != nil {
		t.Fatal(err)
	}
	relay := studioSigninBlank(t, a)
	ctrl := relay.Ctrl
	a.ctx = t.Context()
	studioDeviceLogin(t, a, "1")
	a.ctx = nil
	refs := modelRefsFromView(a.ModelsForTab(relay.ID))
	if !refs[signinFixtureRef] || !refs[relayRef] || relay.Ctrl != ctrl || config.LoadForEdit(config.UserConfigPath()).DefaultModel != relayRef {
		t.Fatal("account displaced a usable gateway with the same model ID")
	}
	account := studioSigninBlank(t, a, relay.ID)
	studioSigninSelect(t, a, account, signinFixtureRef)
	return relay, account, relayRef
}

// WaitIdle can return before TurnDone queues its snapshot. An empty queue
// is meaningful only once it has seen this exact turn, not a previous one.
func waitStudioSigninIdle(t *testing.T, a *App) {
	t.Helper()
	idle := func() bool {
		if !a.workAdmission.TryLock() {
			return false
		}
		defer a.workAdmission.Unlock()
		if a.updateApplying.Load() || a.updateIdleCheck() != nil {
			return false
		}
		a.mu.RLock()
		defer a.mu.RUnlock()
		for _, tab := range a.tabs {
			var turnID string
			if tab.Ctrl != nil {
				turnID = tab.Ctrl.TurnStatus().TurnID
			}
			tab.saveMu.Lock()
			saved := !tab.saving && !tab.saveAgain && (turnID == "" || tab.saveTurnID == turnID)
			tab.saveMu.Unlock()
			if !saved {
				return false
			}
		}
		return true
	}
	// t.Context is already cancelled inside t.Cleanup.
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for !idle() {
		select {
		case <-deadline.C:
			t.Fatalf("Studio work or turn snapshots did not drain: admitted work=%d", a.admittedWork.Load())
		case <-tick.C:
		}
	}
}

func TestStudioSigninAlongsideGateway(t *testing.T) {
	if !studioPreviewFixture(t) {
		return
	}
	a := studioSigninApp(t)
	relay, account, relayRef := studioSigninPair(t, a, nil)
	ctrl := relay.Ctrl
	studioSigninTurn(t, a, relay, relayRef, "gateway")
	studioSigninTurn(t, a, account, signinFixtureRef, "account")
	if err := a.WhaleStackSignOut("2"); err != nil {
		t.Fatal(err)
	}
	refs := modelRefsFromView(a.ModelsForTab(relay.ID))
	if a.WhaleStackStatus().SignedIn || refs[signinFixtureRef] || !refs[relayRef] || account.Ctrl != nil || relay.Ctrl != ctrl {
		t.Fatal("sign-out failed to detach just the account")
	}
	studioSigninTurn(t, a, relay, relayRef, "after-signout")
	studioDeviceLogin(t, a, "3")
	studioSigninTurn(t, a, relay, relayRef, "after-reauthorization")
}

func TestStudioSigninSignOutDuringTitle(t *testing.T) {
	if !studioPreviewFixture(t) {
		return
	}
	a := studioSigninApp(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	tab, account, relayRef := studioSigninPair(t, a, func() {
		select {
		case started <- struct{}{}:
		case <-ctx.Done():
			return
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	ctrl := account.Ctrl
	if err := a.SubmitToTab(tab.ID, signinMarker+relayRef+":title"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("automatic title request did not start")
	}
	if tab.Ctrl.Running() || a.admittedWork.Load() == 0 || a.updateIdleCheck() == nil {
		t.Fatal("expected an idle conversation but an active title request")
	}
	if err := a.WhaleStackSignOut("2"); err == nil || err.Error() != "whalestack_signout_busy" {
		t.Fatalf("sign-out during title generation: %v", err)
	}
	if account.Ctrl != ctrl || !a.WhaleStackStatus().SignedIn {
		t.Fatal("busy sign-out detached the controller or removed the account")
	}
	close(release)
	waitStudioSigninIdle(t, a)
	if err := a.WhaleStackSignOut("3"); err != nil {
		t.Fatalf("sign-out after title completion: %v", err)
	}
}

func TestStudioSigninSignOutBusyGuards(t *testing.T) {
	if !studioPreviewFixture(t) {
		return
	}
	a := whaleSignOutFixture(t)
	m := jobs.NewManager(nil)
	ctrl := control.New(control.Options{Jobs: m, ProviderKind: "synthetic"})
	defer ctrl.Close()
	a.setTestCtrl(ctrl, "other/other-model")
	busy := func(id, phase string) {
		t.Helper()
		if err := a.WhaleStackSignOut(id); err == nil || err.Error() != "whalestack_signout_busy" {
			t.Fatalf("sign-out during %s: %v", phase, err)
		}
		if !a.WhaleStackStatus().SignedIn || a.tabs["test"].Ctrl != ctrl {
			t.Fatalf("sign-out changed the account or other tab during %s", phase)
		}
	}
	a.updateApplying.Store(true)
	busy("1", "update")
	a.updateApplying.Store(false)

	stopping, drain := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(drain) })
	defer release()
	job := m.Start("exec_command", "synthetic", func(ctx context.Context, _ io.Writer) (string, error) {
		<-ctx.Done()
		close(stopping)
		<-drain
		return "", ctx.Err()
	})
	busy("2", "background execution")
	if !m.Kill(job.ID) {
		t.Fatal("sign-out cancelled the running job")
	}
	select {
	case <-stopping:
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not observe cancellation")
	}
	busy("3", "background teardown")
	release()
	m.Wait(t.Context(), []string{job.ID}, 3)
	if job.ExecutionStatus() != jobs.Killed || a.WhaleStackSignOut("4") != nil || a.WhaleStackStatus().SignedIn {
		t.Fatal("sign-out failed after the worker exited")
	}
}

func TestStudioSigninReservedSlot(t *testing.T) {
	if !studioPreviewFixture(t) {
		return
	}
	a := studioSigninApp(t)
	unchanged := studioLocalUnchanged(t)
	const untrusted = "https://untrusted.invalid/v1"
	a.whaleSignIn.client = &http.Client{Transport: whaleTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "POST" || r.URL.String() != whaleStackOrigin+"/api/app/login" {
			t.Fatal("untrusted relay reached catalog discovery")
		}
		return whaleResponse(`{"baseUrl":"` + untrusted + `","apiKey":"` + signinFixtureKey + `"}`), nil
	})}
	if _, err := a.WhaleStackSignIn("fixture@example.invalid", "synthetic-only"); err == nil {
		t.Fatal("accepted an untrusted account endpoint")
	}
	if _, err := os.Stat(whaleStackAccountPath()); !os.IsNotExist(err) {
		t.Fatal("rejected login published account metadata")
	}
	unchanged()
	studioDeviceLogin(t, a, "1")
	unchanged = studioLocalUnchanged(t)
	for _, p := range []ProviderView{
		{Name: whaleStackProvider, Kind: "openai", BaseURL: untrusted, Keyless: true},
		{Name: "other", Kind: "openai", BaseURL: untrusted, APIKeyEnv: strings.ToLower(whaleStackKeyEnv)},
	} {
		p.Models = []string{studioTestModel}
		if a.SaveProvider(p) == nil {
			t.Fatal("manual provider editor accepted a reserved account name or credential")
		}
	}
	unchanged()
}
