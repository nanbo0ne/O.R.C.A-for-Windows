package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/desktop/browserhost"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

type browserSurfaceProbe struct {
	browserhost.Backend
	onShow func() error
}

func (b browserSurfaceProbe) Present(ctx context.Context, v browserhost.Viewport) error {
	if err := b.Backend.Present(ctx, v); err != nil || !v.Visible {
		return err
	}
	return b.onShow()
}

func TestBrowserVisibilityRequiresNativeAcknowledgement(t *testing.T) {
	for _, mode := range []string{"failed", "owner changed", "success"} {
		t.Run(mode, func(t *testing.T) {
			s, host, id := browserFixture(t)
			v := BrowserViewport{TabID: id, Visible: true, Width: 640, Height: 480, Scale: 1}
			failed := errors.New("frame unavailable")
			s.host = browserSurfaceProbe{host, func() error {
				s.mu.Lock()
				appeared := s.owners["owner"].viewport.Visible
				s.mu.Unlock()
				if appeared {
					t.Error("published frame before native acknowledgement")
				}
				switch mode {
				case "failed":
					return failed
				case "owner changed":
					s.switchOwner("owner", "other")
				}
				return nil
			}}
			err := s.present(t.Context(), "owner", v)
			if mode == "success" {
				if err != nil || s.shownOwner != "owner" || !s.owners["owner"].viewport.Visible || !host.view.Visible {
					t.Fatal("confirmed page not visible", err)
				}
				return
			}
			if err == nil || (mode == "failed" && !errors.Is(err, failed)) {
				t.Fatal("native failure or owner change not propagated", err)
			}
			if host.view.Visible || s.shownOwner != "" || s.owners["owner"].viewport.Visible {
				t.Fatal("unconfirmed surface left active")
			}
			if mode == "failed" {
				s.host = host
				if err := s.present(t.Context(), "owner", v); err != nil || s.shownOwner != "owner" || !host.view.Visible {
					t.Fatal("re-present failed", err)
				}
			}
		})
	}
}

func TestBrowserFirstRevealFollowsOnlyFoldedForeground(t *testing.T) {
	for _, mode := range []string{"folded", "visible", "background"} {
		t.Run(mode, func(t *testing.T) {
			s, _, controlled := browserFixture(t)
			ctx := t.Context()
			st := s.command(ctx, "owner", BrowserCommand{Op: "new", Value: "https://example.test/selected"})
			chosen := st.ActiveTabID
			if chosen == controlled || st.Error != "" {
				t.Fatal(st)
			}
			if err := s.present(ctx, "owner", BrowserViewport{TabID: chosen, Visible: true, Scale: 1, Width: 560, Height: 600}); err != nil {
				t.Fatal(err)
			}
			if mode == "folded" {
				if err := s.present(ctx, "owner", BrowserViewport{TabID: chosen}); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "background" {
				if err := s.register("next", "project-b"); err != nil {
					t.Fatal(err)
				}
				s.switchOwner("owner", "next")
				s.hideBackground("owner")
			}
			_, end, err := s.beginTask(computerParentTestContext(t), "owner", "start", controlled, "fake/model")
			if err != nil {
				t.Fatal(err)
			}
			defer end(nil)
			want := chosen
			if mode == "folded" {
				want = controlled
			}
			if actual := s.state("owner"); actual.ActiveTabID != want || actual.ControlledTabID != controlled {
				t.Fatalf("selected %s, want %s, controlled %s", actual.ActiveTabID, want, actual.ControlledTabID)
			}
			if mode != "background" {
				s.command(ctx, "owner", BrowserCommand{Op: "select", TabID: chosen})
				s.notify("owner")
				if s.state("owner").ActiveTabID != chosen {
					t.Fatal("a subsequent update took back the manually chosen tab")
				}
			}
		})
	}
}

func TestBrowserFailedTurnDoesNotPoisonNextTurnOrTab(t *testing.T) {
	s, _, id := browserFixture(t)
	ctx := computerParentTestContext(t)
	_, end, err := s.beginTask(ctx, "owner", "first", id, "fake/model")
	if err != nil {
		t.Fatal(err)
	}
	end(context.Canceled)
	if _, _, err = s.beginTask(ctx, "owner", "retry", id, "fake/model"); !errors.Is(err, errBrowserStopped) {
		t.Fatal("same turn reopened", err)
	}
	task, finish, err := s.beginTask(computerParentTestContext(t), "owner", "next", id, "fake/model")
	if err != nil {
		t.Fatal("new parent inherited stopped budget", err)
	}
	defer finish(nil)
	if _, err = s.observe(task); err != nil {
		t.Fatal("tab was poisoned", err)
	}
}

func TestBrowserViewingTabsDoesNotTakeOverAgent(t *testing.T) {
	s, _, id := browserFixture(t)
	other := s.command(context.Background(), "owner", BrowserCommand{Op: "new", Value: "https://example.test/second"}).ActiveTabID
	task, end, err := s.beginTask(computerParentTestContext(t), "owner", "task", id, "fake/model")
	if err != nil {
		t.Fatal(err)
	}
	defer end(nil)
	o, err := s.observe(task)
	if err != nil {
		t.Fatal(err)
	}
	state := s.command(context.Background(), "owner", BrowserCommand{Op: "select", TabID: other})
	if state.Error != "" || state.ActiveTabID != other || state.ControlledTabID != id || !state.Busy {
		t.Fatal(state)
	}
	if err = s.current(task, o); err != nil {
		t.Fatal("view selection revoked control", err)
	}
	if err = s.present(context.Background(), "owner", BrowserViewport{TabID: other, Visible: false}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.observe(task); err != nil {
		t.Fatal("fold stopped task", err)
	}
	if st := s.command(context.Background(), "owner", BrowserCommand{Op: "navigate", TabID: id, Value: "https://example.test/not-allowed"}); st.Error == "" {
		t.Fatal("manual mutation bypassed lease")
	}
}

func TestBrowserAgentSwitchTabKeepsUserSelectionAndConsent(t *testing.T) {
	s, _, id := browserFixture(t)
	other := s.command(context.Background(), "owner", BrowserCommand{Op: "new", Value: "https://example.test/second"}).ActiveTabID
	autoBrowserConsent(s)
	task, end, err := s.beginTask(computerParentTestContext(t), "owner", "task", other, "fake/model")
	if err != nil {
		t.Fatal(err)
	}
	defer end(nil)
	o, _ := s.observe(task)
	if err = s.execute(task, "switch", o, browserhost.Action{Kind: "tab", TabID: id}); err != nil {
		t.Fatal(err)
	}
	if task.tab != id || s.state("owner").ActiveTabID != other || len(task.consents) == 0 {
		t.Fatal("lost tab separation or consent")
	}
	o, _ = s.observe(task)
	if err = s.execute(task, "foreign", o, browserhost.Action{Kind: "tab", TabID: "foreign"}); !errors.Is(err, errBrowserOwner) {
		t.Fatal("foreign tab admitted", err)
	}
}

func TestBrowserViewportRestoredBeforeScopeEnds(t *testing.T) {
	s, b, id := browserFixture(t)
	autoBrowserConsent(s)
	var restored bool
	b.command = func(tab, op, value string) (string, error) {
		if op == "viewport-restore" {
			restored = tab == id
		}
		return "", nil
	}
	p := browserCompleter(func(provider.Request) <-chan provider.Chunk {
		if b.actions == 0 {
			return browserCall("resize", "browser_action", `{"kind":"viewport","width":800,"height":600}`)
		}
		return browserCall("done", "browser_complete", `{"summary":"done"}`)
	})
	if _, err := s.run(computerParentTestContext(t), "owner", "task", browserInput(), p, "fake/model"); err != nil {
		t.Fatal(err)
	}
	if !restored {
		t.Fatal("viewport leaked into next task")
	}
}

func TestBrowserDragValidation(t *testing.T) {
	o := browserObserved{Observation: browserhost.Observation{ViewportWidth: 640, ViewportHeight: 480, ScreenshotWidth: 1280, ScreenshotHeight: 960, Screenshot: []byte("fixture"), Elements: []browserhost.Element{{ID: "canvas", Role: "canvas"}}}}
	a, err := browserAction(`{"kind":"drag","x":100,"y":100,"toX":600,"toY":400}`, o, true)
	if err != nil || a.X != 50 || a.ToX != 300 {
		t.Fatal(a, err)
	}
	for _, raw := range []string{`{"kind":"drag","elementId":"canvas","toX":10,"toY":10}`, `{"kind":"drag","x":10,"y":10,"toX":1280,"toY":10}`, `{"kind":"viewport","width":800}`, `{"kind":"drag","elementId":"canvas","toElementId":"unknown"}`} {
		if _, err = browserAction(raw, o, true); err == nil {
			t.Fatal("unsafe action admitted", raw)
		}
	}
}

func TestBrowserNativeFailureKeepsDiagnosticCause(t *testing.T) {
	s, b, id := browserFixture(t)
	autoBrowserConsent(s)
	b.execute = func(ctx context.Context) error {
		s.onEvent(browserhost.Event{TabID: id, Kind: "error", Error: "synthetic native failure"})
		return ctx.Err()
	}
	p := browserCompleter(func(provider.Request) <-chan provider.Chunk {
		return browserCall("action", "browser_action", `{"kind":"wait"}`)
	})
	_, err := s.run(computerParentTestContext(t), "owner", "task", browserInput(), p, "fake/model")
	if err == nil || !strings.Contains(err.Error(), "synthetic native failure") || !strings.Contains(s.state("owner").Error, "synthetic native failure") {
		t.Fatal("native cause replaced by cancellation", err)
	}
}

func TestBrowserCancelCleansTransfersOnEveryVisitedTab(t *testing.T) {
	s, b, id := browserFixture(t)
	other := s.command(context.Background(), "owner", BrowserCommand{Op: "new", Value: "https://example.test/second"}).ActiveTabID
	autoBrowserConsent(s)
	cleaned := map[string]int{}
	b.command = func(tab, op, value string) (string, error) {
		if op == "download-cancel-pending" || op == "upload-cancel-pending" {
			cleaned[tab]++
		}
		return "", nil
	}
	step := 0
	p := browserCompleter(func(provider.Request) <-chan provider.Chunk {
		step++
		if step == 1 {
			return browserCall("switch", "browser_action", `{"kind":"tab","tabId":"`+other+`"}`)
		}
		return browserCall("stop", "browser_escalate", `{"reason":"synthetic stop"}`)
	})
	input := browserInput()
	input.TabID = id
	if _, err := s.run(computerParentTestContext(t), "owner", "task", input, p, "fake/model"); err == nil {
		t.Fatal("escalation succeeded")
	}
	if cleaned[id] != 2 || cleaned[other] != 2 {
		t.Fatal("abandoned transfers after switching tabs", cleaned)
	}
}

func TestBrowserUnconfirmedViewportStillRestores(t *testing.T) {
	s, b, _ := browserFixture(t)
	autoBrowserConsent(s)
	restored := false
	b.command = func(_, op, _ string) (string, error) {
		if op == "viewport-restore" {
			restored = true
		}
		return "", nil
	}
	b.execute = func(context.Context) error { return errors.New("synthetic uncertain resize") }
	p := browserCompleter(func(provider.Request) <-chan provider.Chunk {
		return browserCall("resize", "browser_action", `{"kind":"viewport","width":800,"height":600}`)
	})
	if _, err := s.run(computerParentTestContext(t), "owner", "task", browserInput(), p, "fake/model"); err == nil || !restored {
		t.Fatal("failed resize not restored", err)
	}
}
