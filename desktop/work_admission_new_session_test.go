package main

import (
	"context"
	"io"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
)

func slashNewFixture(t *testing.T, scope string) (*App, *WorkspaceTab, *WorkspaceTab, <-chan sessionRotation) {
	t.Helper()
	app, target, _ := newSessionBrowserFixture(t, scope, false)
	other := &WorkspaceTab{
		ID: "other", Scope: "project", WorkspaceRoot: t.TempDir(), TopicID: "other-topic",
		Ctrl: controllerWithContent(t, filepath.Join(t.TempDir(), "other.jsonl")), Ready: true,
	}
	app.tabs[other.ID] = other
	app.tabOrder = []string{target.ID, other.ID}
	app.recentPrefs.Model = "foreground/model"
	registerSessionBrowser(t, app.browser, target)
	st := app.browser.command(context.Background(), target.ID, BrowserCommand{Op: "new", Value: "https://example.test/original"})
	if st.Error != "" {
		t.Fatal(st.Error)
	}
	changes := make(chan sessionRotation, 4)
	app.sessionRotatedHook = func(change sessionRotation) { changes <- change }
	t.Cleanup(func() { waitSlashNewWork(t, app) })
	return app, target, other, changes
}

func waitSlashNewWork(t *testing.T, app *App) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for app.admittedWork.Load() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("admitted work did not drain: %d", app.admittedWork.Load())
		}
		time.Sleep(time.Millisecond)
	}
}

func TestSlashNewKeepsAdmittedTargetAndFocus(t *testing.T) {
	for _, op := range []string{"implicit-switch", "explicit-background", "display", "steer", "queued", "active"} {
		t.Run(op, func(t *testing.T) {
			scope := "global"
			if op == "display" || op == "queued" {
				scope = "project"
			}
			app, target, other, changes := slashNewFixture(t, scope)
			otherSession := other.Ctrl.SessionIdentity()
			if op != "implicit-switch" && op != "active" {
				app.activeTabID = other.ID
			}
			// Freeze the worker between admission and execution, rather than
			// relying on scheduler timing to move focus or finish a rebuild.
			func() {
				target.runtimeMu.Lock()
				defer target.runtimeMu.Unlock()
				var err error
				switch op {
				case "implicit-switch":
					err = app.Submit(" /new ")
					if err == nil {
						err = app.SetActiveTab(other.ID)
					}
				case "display":
					err = app.SubmitDisplayToTab(target.ID, "new conversation", "/new")
				case "steer":
					app.SteerForTab(target.ID, "/new")
				case "queued":
					gen := app.beginTabRuntimeReconfigure(target)
					err = app.SubmitToTab(target.ID, "/new")
					if target.pendingSubmitCount != 1 {
						t.Fatal("management command not queued during rebuild")
					}
					app.finishTabRuntimeReconfigure(target, gen, true)
				default:
					err = app.SubmitToTab(target.ID, "/new")
				}
				if err != nil {
					t.Fatal(err)
				}
				if app.admittedWork.Load() == 0 {
					t.Fatal("accepted /new exposed an idle gap")
				}
				if release, err := app.acquireUpdateWorkBarrier(); err == nil {
					release(false)
					t.Fatal("installer overtook an admitted /new")
				}
			}()
			waitSlashNewWork(t, app)
			if len(changes) != 1 {
				t.Fatalf("got %d rotation events", len(changes))
			}
			change := <-changes
			next := app.tabs[change.NewTabID]
			if change.OldTabID != target.ID || change.NewTabID == target.ID || next == nil || next.TopicID == target.TopicID ||
				next.Scope != scope || !slices.Equal(app.tabOrder, []string{next.ID, other.ID}) {
				t.Fatal("wrong replacement or order", change)
			}
			wantActive := other.ID
			if op == "active" {
				wantActive = next.ID
			} else if app.recentPrefs.Model != "foreground/model" {
				t.Fatal("background /new overwrote foreground defaults")
			}
			if app.activeTabID != wantActive || loadTabsFile().ActiveTab != wantActive || change.Active != (op == "active") {
				t.Fatal("rotation stole focus or published the wrong selection", change)
			}
			if app.tabs[other.ID] != other || other.Ctrl.SessionIdentity() != otherSession || len(other.Ctrl.History()) == 0 {
				t.Fatal("non-target conversation changed")
			}
			if !app.browser.revoked[target.ID] || app.browser.owners[target.ID] != nil || app.browser.revoked[other.ID] ||
				target.pendingSubmitCount != 0 || len(target.pendingRuntimeSubmits) != 0 {
				t.Fatal("old browser owner or pending work survived target rotation")
			}
			registerSessionBrowser(t, app.browser, next)
			if st := app.browser.state(next.ID); st.Error != "" || len(st.Tabs) != 0 {
				t.Fatal("new owner inherited old pages", st.Error)
			}
		})
	}
}

func TestSlashNewStaleAdmission(t *testing.T) {
	for _, cause := range []string{"rebuild", "replace", "retire", "resume", "requeue", "closing"} {
		t.Run(cause, func(t *testing.T) {
			app, tab, other, changes := slashNewFixture(t, "global")
			app.activeTabID = other.ID
			func() {
				tab.runtimeMu.Lock()
				defer tab.runtimeMu.Unlock()
				if err := app.SubmitToTab(tab.ID, "/new"); err != nil {
					t.Fatal(err)
				}
				switch cause {
				case "rebuild":
					gen := app.beginTabRuntimeReconfigure(tab)
					app.finishTabRuntimeReconfigure(tab, gen, true)
				case "replace":
					tab.Ctrl.Close()
					tab.Ctrl = carryingController(nil, tab.SessionPath)
				case "retire":
					tab.Ctrl.Retire()
				case "resume":
					tab.Ctrl.SetSessionPath(filepath.Join(t.TempDir(), "different.jsonl"))
				case "requeue":
					tab.pendingSubmitEpoch++
				case "closing":
					if err := app.CloseTab(tab.ID); err != nil {
						t.Fatal(err)
					}
				}
			}()
			waitSlashNewWork(t, app)
			if len(changes) != 0 || app.activeTab() != other || app.browser.revoked[other.ID] {
				t.Fatal("stale request rotated a different conversation")
			}
			if cause != "closing" && (app.tabs[tab.ID] != tab || app.browser.revoked[tab.ID]) {
				t.Fatal("stale request replaced an updated runtime")
			}
		})
	}
}

func TestSlashNewProtectsBackgroundWork(t *testing.T) {
	app, tab, _, changes := slashNewFixture(t, "global")
	manager := jobs.NewManager(event.Discard)
	tab.Ctrl.Close()
	tab.Ctrl = control.New(control.Options{Jobs: manager, Sink: event.Discard})
	started := make(chan context.Context, 1)
	defer func() {
		manager.Stop()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := manager.WaitStopped(ctx); err != nil {
			t.Error(err)
		}
	}()
	func() {
		tab.runtimeMu.Lock()
		defer tab.runtimeMu.Unlock()
		if err := app.SubmitToTab(tab.ID, "/new"); err != nil {
			t.Fatal(err)
		}
		manager.Start("fixture", "synthetic", func(ctx context.Context, _ io.Writer) (string, error) {
			started <- ctx
			<-ctx.Done()
			return "", ctx.Err()
		})
	}()
	waitSlashNewWork(t, app)
	select {
	case ctx := <-started:
		if ctx.Err() != nil || len(changes) != 0 || app.activeTab() != tab || app.browser.revoked[tab.ID] {
			t.Fatal("delayed /new interrupted a live background job")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("synthetic job did not start")
	}
}

func TestSlashNewQueuedCancellationAndSuccessor(t *testing.T) {
	for _, cancel := range []bool{true, false} {
		app, tab, _, changes := slashNewFixture(t, "project")
		runner := &admissionBlockingRunner{started: make(chan context.Context, 1), release: make(chan struct{})}
		tab.Ctrl.Close()
		tab.Ctrl = control.New(control.Options{Runner: runner, Sink: event.Discard})
		gen := app.beginTabRuntimeReconfigure(tab)
		if err := app.SubmitToTab(tab.ID, "/new"); err != nil {
			t.Fatal(err)
		}
		if cancel {
			if ack := app.RequestCancelTab(tab.ID); !ack.Accepted {
				t.Fatal("could not cancel queued /new")
			}
		} else if err := app.SubmitToTab(tab.ID, "ordinary work"); err != nil {
			t.Fatal(err)
		}
		app.finishTabRuntimeReconfigure(tab, gen, true)
		waitSlashNewWork(t, app)
		if !cancel {
			select {
			case <-runner.started:
				close(runner.release)
				waitNotRunning(t, tab.Ctrl)
			case <-time.After(3 * time.Second):
				t.Fatal("queued user input disappeared after /new")
			}
		}
		if len(changes) != 0 || app.activeTab() != tab || tab.pendingSubmitCount != 0 || app.browser.revoked[tab.ID] {
			t.Fatal("cancelled or competing rotation altered queue or owner")
		}
	}
}

func TestSlashNewProjectTranscriptInPlace(t *testing.T) {
	app, tab, _ := newSessionBrowserFixture(t, "project", true)
	changes := make(chan sessionRotation, 1)
	app.sessionRotatedHook = func(change sessionRotation) { changes <- change }
	if err := app.SubmitToTab(tab.ID, "/new"); err != nil {
		t.Fatal(err)
	}
	waitSlashNewWork(t, app)
	if app.activeTab() != tab || messagesHaveConversationContent(tab.Ctrl.History()) || app.browser.revoked[tab.ID] {
		t.Fatal("ordinary project transcript should reset without replacing its owner")
	}
	if len(changes) != 1 || <-changes != (sessionRotation{OldTabID: tab.ID, NewTabID: tab.ID, Active: true}) {
		t.Fatal("missing in-place session reset event")
	}
}

func TestSlashNewOnlyMatchesActualInput(t *testing.T) {
	app, tab, _, changes := slashNewFixture(t, "global")
	runner := &admissionBlockingRunner{started: make(chan context.Context, 1), release: make(chan struct{})}
	tab.Ctrl.Close()
	tab.Ctrl = control.New(control.Options{Runner: runner, Sink: event.Discard})
	if err := app.SubmitDisplayToTab(tab.ID, "/new", "ordinary synthetic input"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-time.After(3 * time.Second):
		t.Fatal("display text was incorrectly interpreted as /new")
	}
	if err := app.SubmitToTab(tab.ID, "/new"); err != nil {
		t.Fatal(err)
	}
	close(runner.release)
	waitNotRunning(t, tab.Ctrl)
	waitSlashNewWork(t, app)
	if len(changes) != 0 || app.activeTab() != tab || app.browser.revoked[tab.ID] {
		t.Fatal("a request made during an active turn was replayed after completion")
	}
}

func TestSlashNewDoesNotLoseLaterTurn(t *testing.T) {
	for _, state := range []string{"running", "already-finished"} {
		t.Run(state, func(t *testing.T) {
			app, tab, _, changes := slashNewFixture(t, "global")
			runner := &admissionBlockingRunner{started: make(chan context.Context, 1), release: make(chan struct{})}
			tab.Ctrl.Close()
			tab.Ctrl = control.New(control.Options{Runner: runner, Sink: event.Discard})
			func() {
				tab.runtimeMu.Lock()
				defer tab.runtimeMu.Unlock()
				if err := app.SubmitToTab(tab.ID, "/new"); err != nil {
					t.Fatal(err)
				}
				if err := app.SubmitToTab(tab.ID, "synthetic turn"); err != nil {
					t.Fatal(err)
				}
				select {
				case <-runner.started:
				case <-time.After(3 * time.Second):
					t.Fatal("ordinary submission did not start")
				}
				if state == "already-finished" {
					close(runner.release)
					waitNotRunning(t, tab.Ctrl)
				}
			}()
			waitSlashNewWork(t, app)
			if len(changes) != 0 || app.activeTab() != tab || app.browser.revoked[tab.ID] {
				t.Fatal("delayed /new replaced the target after a subsequent turn")
			}
			if state == "running" {
				if !tab.Ctrl.Running() {
					t.Fatal("delayed /new cancelled an admitted turn")
				}
				close(runner.release)
				waitNotRunning(t, tab.Ctrl)
			}
		})
	}
}
