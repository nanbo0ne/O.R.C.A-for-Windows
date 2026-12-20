package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/desktop/browserhost"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// The usual fake does not emit WebView2's initial navigation events.
type restoreBrowserHost struct {
	*browserFake
	afterCreate func(context.Context, string, string) error
}

func (b *restoreBrowserHost) Create(ctx context.Context, profile, id, address string) error {
	if err := b.browserFake.Create(ctx, profile, id, address); err != nil {
		return err
	}
	if b.afterCreate != nil {
		return b.afterCreate(ctx, id, address)
	}
	return nil
}

func restoredBrowserFixture(t *testing.T) (*browserService, *restoreBrowserHost, browserhost.Tab) {
	t.Helper()
	original, fake, _ := browserFixture(t)
	saved := original.state("owner").Tabs[0]
	original.closeOwner("owner")
	host := &restoreBrowserHost{browserFake: fake}
	s := newBrowserService(host, original.root, nil)
	if err := s.register("owner", "project-a"); err != nil {
		t.Fatal(err)
	}
	if st := s.state("owner"); len(st.Tabs) != 1 || st.ActiveTabID != saved.ID || st.PageReady {
		t.Fatalf("expected a lazy restored tab: %+v", st)
	}
	return s, host, saved
}

func TestBrowserClearOwnerClosedDuringCreate(t *testing.T) {
	s, host, saved := restoredBrowserFixture(t)
	approval := s.command(t.Context(), "owner", BrowserCommand{Op: "clear", TabID: saved.ID}).Approval
	if approval == nil {
		t.Fatal("missing clear confirmation")
	}
	created, release := make(chan struct{}), make(chan struct{})
	host.afterCreate = func(ctx context.Context, id, address string) error {
		close(created)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	host.command = func(string, string, string) (string, error) {
		t.Error("clear continued after owner closure")
		return "", errBrowserOwner
	}
	result := make(chan BrowserState, 1)
	go func() {
		result <- s.approve("owner", BrowserCommand{ApprovalID: approval.ID, Allow: true})
	}()
	select {
	case <-created:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("clear never reached native creation")
	}
	closed := make(chan struct{})
	go func() {
		s.closeOwner("owner")
		close(closed)
	}()
	// closeOwner revokes bookkeeping before it waits for the native I/O lock.
	deadline := time.Now().Add(3 * time.Second)
	for {
		s.mu.Lock()
		revoked := s.revoked["owner"] && s.tabs[saved.ID] == nil
		s.mu.Unlock()
		if revoked {
			break
		}
		if time.Now().After(deadline) {
			close(release)
			t.Fatal("owner not revoked during create")
		}
		time.Sleep(time.Millisecond)
	}
	close(release)
	select {
	case st := <-result:
		if st.Error != errBrowserOwner.Error() {
			t.Fatalf("clear did not report revocation: %+v", st)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("clear deadlocked after owner closure")
	}
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("native close blocked after clear")
	}
	if len(host.tabs) != 0 || len(s.clearing) != 0 {
		t.Fatal("native page or clearing flag survived owner close")
	}
}

func TestBrowserRestoredTaskKeepsPageUntilAuthorized(t *testing.T) {
	for _, mode := range []string{"deny-origin", "deny-navigation", "deny-saved", "cancel", "probe-failure", "create-failure", "cancel-create", "saved-url", "explicit-url"} {
		t.Run(mode, func(t *testing.T) {
			s, host, saved := restoredBrowserFixture(t)
			defer s.shutdown()
			input := browserInput()
			input.TabID = saved.ID
			target := saved.URL
			if mode == "explicit-url" || mode == "deny-navigation" || mode == "create-failure" || mode == "cancel-create" {
				target = "https://other.test/approved"
				input.URL = target
			}
			approvals, probes, creates := 0, 0, 0
			createErr := errors.New("synthetic native create failure")
			var initial browserhost.Event
			host.afterCreate = func(ctx context.Context, id, address string) error {
				creates++
				if approvals != 2 || probes != 1 || id != saved.ID || browserhost.TaskIDFromContext(ctx) == "" {
					t.Error("restored page created outside the approved task")
				}
				initial = browserhost.Event{Kind: "loaded", TabID: id, TaskID: browserhost.TaskIDFromContext(ctx), URL: address, Title: "Opened", Generation: 1}
				s.onEvent(initial)
				if mode == "create-failure" || mode == "cancel-create" {
					metadata, err := s.readMetadata("owner", "owner", "project-a")
					if err != nil || len(metadata.Tabs) != 1 || metadata.Tabs[0] != saved {
						t.Errorf("in-flight create overwrote saved metadata: %+v %v", metadata, err)
					}
					if mode == "create-failure" {
						return createErr
					}
					s.command(t.Context(), "owner", BrowserCommand{Op: "takeover", TaskID: initial.TaskID})
				}
				return nil
			}
			s.emit = func(owner string, st BrowserState) {
				if st.Approval == nil {
					return
				}
				approvals++
				if creates != 0 || st.PageReady || !strings.Contains(st.Approval.Reason, target) {
					t.Errorf("wrong page at approval %d: %+v", approvals, st)
				}
				if mode == "cancel" && approvals == 2 {
					s.command(t.Context(), owner, BrowserCommand{Op: "takeover", TaskID: st.TaskID})
					return
				}
				allow := mode != "deny-origin" && (mode != "deny-navigation" && mode != "deny-saved" || approvals != 2)
				s.approve(owner, BrowserCommand{ApprovalID: st.Approval.ID, Allow: allow})
			}
			prov := browserCompleter(func(provider.Request) <-chan provider.Chunk {
				return browserCall("finish", "browser_complete", `{"summary":"opened"}`)
			})
			stream := prov.stream
			prov.stream = func(ctx context.Context, req provider.Request) (<-chan provider.Chunk, error) {
				if len(req.Tools) == 1 && req.Tools[0].Name == "browser_capability_check" {
					probes++
					if approvals != 1 || creates != 0 {
						t.Error("probe was not between origin and navigation consent")
					}
					if mode == "probe-failure" {
						return nil, errors.New("synthetic probe failure")
					}
				}
				return stream(ctx, req)
			}
			_, err := s.run(computerParentTestContext(t), "owner", "resume", input, prov, "fake/model")
			st := s.state("owner")
			if st.Busy || st.Approval != nil || len(st.Tabs) != 1 || st.ActiveTabID != saved.ID {
				t.Fatalf("task left the browser in a bad state: %+v", st)
			}
			if mode == "saved-url" || mode == "explicit-url" {
				if err != nil || !st.PageReady || creates != 1 || approvals != 2 || probes != 1 || host.tabs[saved.ID].URL != target || st.Tabs[0].URL != target {
					t.Fatalf("approved navigation failed: %+v %v", st, err)
				}
				persisted, err := s.readMetadata("owner", "owner", "project-a")
				if err != nil || persisted.Active != saved.ID || len(persisted.Tabs) != 1 || persisted.Tabs[0] != st.Tabs[0] {
					t.Fatalf("approved page was not committed: %+v %v", persisted, err)
				}
				return
			}
			if err == nil || st.PageReady || st.Tabs[0] != saved || len(host.tabs) != 0 || host.observations != 0 {
				t.Fatalf("failed task displaced the saved page: %+v %v", st, err)
			}
			if mode == "create-failure" {
				if !errors.Is(err, createErr) || creates != 1 {
					t.Fatalf("expected a native creation failure: %v", err)
				}
			} else if mode == "cancel-create" {
				if !errors.Is(err, context.Canceled) || creates != 1 || st.TaskState != "taken_over" {
					t.Fatalf("takeover during create: %+v %v", st, err)
				}
			} else if creates != 0 {
				t.Fatal("denied task opened a native tab")
			}
			if mode == "deny-origin" && (approvals != 1 || probes != 0) || mode == "cancel" && st.TaskState != "taken_over" {
				t.Fatalf("unexpected approval flow: prompts=%d probes=%d %+v", approvals, probes, st)
			}
			persisted, err := s.readMetadata("owner", "owner", "project-a")
			if err != nil || persisted.Active != saved.ID || len(persisted.Tabs) != 1 || persisted.Tabs[0] != saved {
				t.Fatalf("recovery metadata changed: %+v %v", persisted, err)
			}
			host.afterCreate = nil
			st = s.command(t.Context(), "owner", BrowserCommand{Op: "select", TabID: saved.ID})
			if st.PageReady || len(host.tabs) != 0 {
				t.Fatal("passive tab selection reopened a page that never received consent")
			}
			nextURL := saved.URL
			if mode == "deny-origin" {
				nextURL = "https://other.test/manual"
			}
			host.afterCreate = func(_ context.Context, id, address string) error {
				if id != saved.ID || address != nextURL {
					t.Fatalf("manual open first contacted a rejected address: %s", address)
				}
				return nil
			}
			st = s.command(t.Context(), "owner", BrowserCommand{Op: "navigate", TabID: saved.ID, Value: nextURL})
			if !st.PageReady || st.Error != "" || host.tabs[saved.ID].URL != nextURL {
				t.Fatalf("manual restore after task failure: %+v", st)
			}
			if initial.TaskID != "" {
				initial.Generation++
				s.onEvent(initial)
				if live := s.state("owner").Tabs[0]; live != saved {
					t.Fatalf("late event from failed creation replaced manual page: %+v", live)
				}
			}
		})
	}
}

func TestBrowserRestoredTaskRequiresTargetOrigin(t *testing.T) {
	s, host, saved := restoredBrowserFixture(t)
	defer s.shutdown()
	autoBrowserConsent(s)
	task, end, err := s.beginTask(computerParentTestContext(t), "owner", "resume", saved.ID, "fake/model")
	if err != nil {
		t.Fatal(err)
	}
	defer end(browserhost.ErrNavigationDenied)
	if err := s.exposeOrigin(task, saved.URL); err != nil {
		t.Fatal(err)
	}
	if err := s.navigateInitial(task, "https://other.test/unapproved"); !errors.Is(err, browserhost.ErrNavigationDenied) {
		t.Fatalf("navigation approval substituted for missing origin consent: %v", err)
	}
	if len(host.tabs) != 0 || task.budget.actions != 0 || s.state("owner").Tabs[0] != saved {
		t.Fatal("unapproved destination changed the restored page")
	}
}

func TestBrowserDeferredPageSurvivesOwnerChangeAndAdjacentClose(t *testing.T) {
	s, host, saved := restoredBrowserFixture(t)
	defer s.shutdown()
	input := browserInput()
	input.TabID = saved.ID
	s.emit = func(owner string, st BrowserState) {
		if st.Approval != nil {
			s.approve(owner, BrowserCommand{ApprovalID: st.Approval.ID, Allow: false})
		}
	}
	prov := browserCompleter(func(provider.Request) <-chan provider.Chunk {
		t.Error("unapproved page was sent to the model")
		return browserCall("finish", "browser_complete", `{"summary":"unexpected"}`)
	})
	if _, err := s.run(computerParentTestContext(t), "owner", "defer", input, prov, "fake/model"); err == nil {
		t.Fatal("declined request accepted")
	}
	s.closeOwner("owner")
	const next = "reopened"
	if err := s.register(next, "project-a", "owner"); err != nil {
		t.Fatal(err)
	}
	st := s.state(next)
	if !st.ManualOpen || st.ActiveTabID == saved.ID || len(st.Tabs) != 1 || st.Tabs[0].URL != saved.URL {
		t.Fatalf("manual-only flag lost after change of native identity: %+v", st)
	}
	pending := st.ActiveTabID
	st = s.command(t.Context(), next, BrowserCommand{Op: "new", Value: "https://other.test/manual"})
	if st.Error != "" || len(st.Tabs) != 2 || st.ManualOpen {
		t.Fatalf("unrelated tab: %+v", st)
	}
	if err := s.present(t.Context(), next, BrowserViewport{TabID: st.ActiveTabID, Width: 500, Height: 400, Scale: 1, Visible: true}); err != nil {
		t.Fatal(err)
	}
	st = s.command(t.Context(), next, BrowserCommand{Op: "close", TabID: st.ActiveTabID})
	if st.ActiveTabID != pending || !st.ManualOpen || st.PageReady || len(host.tabs) != 0 || st.Error != "" {
		t.Fatalf("closing the neighbour reopened a rejected page: %+v", st)
	}
	st = s.command(t.Context(), next, BrowserCommand{Op: "navigate", TabID: pending, Value: saved.URL})
	if st.ManualOpen || !st.PageReady || host.tabs[pending].URL != saved.URL {
		t.Fatalf("explicit navigation failed: %+v", st)
	}
}
