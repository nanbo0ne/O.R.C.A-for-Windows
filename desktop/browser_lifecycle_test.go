package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/desktop/browserhost"
)

func TestBrowserStatusRedactsPrivateReceipts(t *testing.T) {
	state := BrowserState{
		TaskState: "succeeded", TaskID: "test-job", ActiveTabID: "first",
		Tabs:     []browserhost.Tab{{ID: "first", URL: "https://private.invalid/?private-query", Title: "private-page"}},
		Consents: []BrowserConsent{{Origin: "https://private.invalid", Reason: "type private-value", Model: "private-model"}},
		Approval: &BrowserApproval{ID: "private-approval", Reason: "private-form"},
		Error:    "private-error",
	}
	out := browserTaskStatus(state)
	var receipt struct {
		TaskID       string
		TabIDs       []string
		ConsentCount int
	}
	if strings.Contains(out, "private") || json.Unmarshal([]byte(out), &receipt) != nil ||
		receipt.TaskID != "test-job" || len(receipt.TabIDs) != 1 || receipt.TabIDs[0] != "first" || receipt.ConsentCount != 1 {
		t.Fatal("status must retain control IDs and counts but no approval, page or provider contents")
	}
}

func TestBrowserDelayedNativeEventsStayWithTaskAndDocument(t *testing.T) {
	s, _, id := browserFixture(t)
	ctx := context.Background()
	s.onEvent(browserhost.Event{Kind: "loaded", TabID: id, DocumentID: "d1", Generation: 11})
	first, end, err := s.beginTask(computerParentTestContext(t), "owner", "one", id, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if browserhost.TaskIDFromContext(first.ctx) != first.id {
		t.Fatal("missing native task binding")
	}
	end(nil)
	late := browserhost.Event{TabID: id, TaskID: first.id, Kind: "popup", URL: "https://example.test/late", DocumentID: "d1", Generation: 11, UserInitiated: true}
	s.onEvent(late)
	next, finish, err := s.beginTask(computerParentTestContext(t), "owner", "two", id, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	defer finish(nil)
	s.onEvent(late)
	if s.allowNavigationEvent(late) {
		t.Fatal("old task allowed during new lease")
	}
	late.Kind = "blocked"
	s.onEvent(late)
	s.onEvent(browserhost.Event{Kind: "popup", TaskID: next.id, TabID: id, DocumentID: "old", Generation: 9, URL: "https://example.test/old"})
	if st := s.state("owner"); next.ctx.Err() != nil || st.Approval != nil || st.Error != "" || !st.PageReady || len(st.Tabs) != 1 {
		t.Fatalf("stale notification leaked: %+v", st)
	}
	s.onEvent(browserhost.Event{Kind: "popup", TaskID: next.id, TabID: id, DocumentID: "d1", Generation: 11, URL: "https://example.test/fresh"})
	st := s.state("owner")
	if st.Approval == nil {
		t.Fatal("current popup did not request consent")
	}
	s.onEvent(browserhost.Event{Kind: "navigation", TaskID: next.id, TabID: id, DocumentID: "d2", Generation: 12, URL: "https://example.test/next"})
	s.command(ctx, "owner", BrowserCommand{Op: "approve", ApprovalID: st.Approval.ID, Allow: true})
	if err := s.handlePopup(next); !errors.Is(err, browserhost.ErrStaleObservation) {
		t.Fatalf("stale approved popup dispatched: %v", err)
	}
	if st := s.state("owner"); len(st.Tabs) != 1 || st.ActiveTabID != id {
		t.Fatalf("replayed popup: %+v", st)
	}
}

func TestBrowserManualPopupNeedsCurrentGesture(t *testing.T) {
	s, _, id := browserFixture(t)
	s.onEvent(browserhost.Event{Kind: "loaded", TabID: id, DocumentID: "d1", Generation: 11})
	s.onEvent(browserhost.Event{Kind: "popup", TabID: id, URL: "https://example.test/fake", Generation: 11, DocumentID: "d1"})
	s.onEvent(browserhost.Event{Kind: "loaded", TabID: id, DocumentID: "d2", Generation: 13})
	st := s.command(context.Background(), "owner", BrowserCommand{Op: "new", Value: "https://example.test/stale", popupSource: &popupSource{tab: id, document: "d1", generation: 11}})
	if len(st.Tabs) != 1 {
		t.Fatalf("late or synthetic popup treated as manual: %+v", st)
	}
}

func TestBrowserCancelKeepsConcurrentFailure(t *testing.T) {
	s, _, id := browserFixture(t)
	task, end, err := s.beginTask(computerParentTestContext(t), "owner", "one", id, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	s.command(t.Context(), "owner", BrowserCommand{Op: "cancelTask", TaskID: task.id})
	joined := errors.Join(task.ctx.Err(), errors.New("restore failed"))
	end(joined)
	if st := s.state("owner"); st.Error != joined.Error() || st.Busy {
		t.Fatalf("cancellation swallowed an independent error: %q", st.Error)
	}
}

func TestBrowserCancellationDuringPopupAndLateControls(t *testing.T) {
	for _, op := range []string{"takeover", "cancelTask", "expire"} {
		t.Run(op, func(t *testing.T) {
			s, _, id := browserFixture(t)
			task, end, err := s.beginTask(computerParentTestContext(t), "owner", "one", id, "fixture")
			if err != nil {
				t.Fatal(err)
			}
			s.mu.Lock()
			task.popup = &browserPopup{approval: BrowserApproval{ID: "first-prompt"}, answer: make(chan bool, 1)}
			s.owners["owner"].taskState = "awaiting_approval"
			s.mu.Unlock()
			if s.state("owner").Approval == nil {
				t.Fatal("missing pending prompt")
			}
			if op == "expire" {
				task.expire(context.DeadlineExceeded)
			} else {
				s.command(context.Background(), "owner", BrowserCommand{Op: op, TaskID: task.id})
			}
			if st := s.state("owner"); st.Approval != nil || st.ControlledTabID != "" || task.ctx.Err() == nil {
				t.Fatalf("cancelled task can still control page: %+v", st)
			}
			end(task.ctx.Err())
			if st := s.state("owner"); op != "expire" && (st.Error != "" || st.StaleTabID != "") {
				t.Fatalf("intentional %s surfaced as an error: %q", op, st.Error)
			}
			if st := s.state("owner"); op == "expire" && st.Error == "" {
				t.Fatal("deadline should still surface")
			}
			if st := s.state("owner"); st.Busy || st.Approval != nil || !st.PageReady || task.popup != nil {
				t.Fatalf("page obstructed: %+v", st)
			}
			next, finish, err := s.beginTask(computerParentTestContext(t), "owner", "two", id, "fixture")
			if err != nil {
				t.Fatal(err)
			}
			defer finish(nil)
			for _, old := range []string{"", task.id} {
				for _, cmd := range []string{"takeover", "cancelTask"} {
					st := s.command(context.Background(), "owner", BrowserCommand{Op: cmd, TaskID: old})
					if next.ctx.Err() != nil || st.TaskID != next.id || st.TaskState != "running" {
						t.Fatalf("late control hit new task: %+v", st)
					}
				}
			}
		})
	}
}

func TestBrowserBackgroundEventsCannotCancelControlledPage(t *testing.T) {
	s, _, id := browserFixture(t)
	other := s.command(context.Background(), "owner", BrowserCommand{Op: "new"}).ActiveTabID
	task, end, err := s.beginTask(computerParentTestContext(t), "owner", "one", id, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	defer end(context.Canceled)
	for _, kind := range []string{"blocked", "error", "manual", "interaction", "user-input"} {
		s.onEvent(browserhost.Event{TabID: other, Kind: kind, Error: "other tab"})
		if err := task.ctx.Err(); err != nil {
			t.Fatalf("background %s stopped foreground: %v", kind, err)
		}
	}
	s.onEvent(browserhost.Event{TabID: id, Kind: "manual"})
	if !errors.Is(task.ctx.Err(), context.Canceled) {
		t.Fatal("real takeover on controlled page ignored")
	}
}

func TestBrowserHideDoesNotWaitForNavigation(t *testing.T) {
	s, b, id := browserFixture(t)
	ctx := context.Background()
	v := BrowserViewport{TabID: id, Width: 320, Height: 450, Scale: 1, Visible: true}
	if err := s.present(ctx, "owner", v); err != nil {
		t.Fatal(err)
	}
	// A navigation poll or a slow native operation holds ioMu. Hiding the
	// previous conversation must not wait for the navigation timeout.
	s.ioMu.Lock()
	result := make(chan error, 1)
	go func() { result <- s.present(ctx, "owner", BrowserViewport{}) }()
	select {
	case err := <-result:
		s.ioMu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		s.ioMu.Unlock()
		<-result
		t.Fatal("surface waited behind navigation")
	}
	if err := s.representSelected(ctx, "owner", id); err != nil || b.view.Visible {
		t.Fatalf("old command resurfaced hidden page: %+v %v", b.view, err)
	}
}

func TestBrowserSlowNavigationAllowsSwitchAndTakeover(t *testing.T) {
	s, b, id := browserFixture(t)
	other := s.command(t.Context(), "owner", BrowserCommand{Op: "new", Value: "https://example.test/second"}).ActiveTabID
	autoBrowserConsent(s)
	task, end, err := s.beginTask(computerParentTestContext(t), "owner", "parent", id, "fake/model")
	if err != nil {
		t.Fatal(err)
	}
	defer end(context.Canceled)
	const address = "https://example.test/slow"
	if err := s.exposeOrigin(task, address); err != nil {
		t.Fatal(err)
	}
	polled := make(chan struct{}, 1)
	b.command = func(key, op, arg string) (string, error) {
		tab := b.tabs[key]
		if key == id {
			tab.Loading = true
			select {
			case polled <- struct{}{}:
			default:
			}
		}
		js, err := json.Marshal(tab)
		return string(js), err
	}
	done := make(chan error, 1)
	go func() { done <- s.navigateInitial(task, address) }()
	select {
	case <-polled:
	case err := <-done:
		t.Fatalf("unexpected early return: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("navigation did not start")
	}
	switched := make(chan BrowserState, 1)
	go func() { switched <- s.command(t.Context(), "owner", BrowserCommand{Op: "select", TabID: other}) }()
	select {
	case st := <-switched:
		if st.Error != "" || st.ActiveTabID != other || st.ControlledTabID != id {
			t.Fatalf("selection changed controls: %+v", st)
		}
	case <-time.After(time.Second):
		task.cancel()
		t.Fatal("selection blocked behind navigation")
	}
	s.command(t.Context(), "owner", BrowserCommand{Op: "takeover", TaskID: task.id})
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("takeover: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("takeover blocked")
	}
}

func TestBrowserTransferCompletionSurvivesDocumentChange(t *testing.T) {
	s, _, id := browserFixture(t)
	task, end, err := s.beginTask(computerParentTestContext(t), "owner", "transfer", id, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	defer end(nil)
	d := browserhost.Download{TabID: id, ID: "d", Status: "pending", RequiresApproval: true}
	u := browserhost.Upload{TabID: id, ID: "u", Status: "preparing"}
	emit := func() {
		s.onEvent(browserhost.Event{TabID: id, TaskID: task.id, Kind: "download", Generation: 1, Download: &d})
		s.onEvent(browserhost.Event{TabID: id, TaskID: task.id, Kind: "upload", Generation: 1, Upload: &u})
	}
	emit()
	s.onEvent(browserhost.Event{TabID: id, Kind: "loaded", Generation: 2, DocumentID: "two", URL: "https://example.test/after"})
	d.Status, u.Status = "completed", "cancelled"
	emit()
	d.Status, u.Status = "pending", "pending"
	emit()
	d.ID, u.ID = "other-download", "other-upload"
	emit()
	st := s.state("owner")
	if len(st.Downloads) != 1 || len(st.Uploads) != 1 || st.Downloads[0].Status != "completed" || st.Uploads[0].Status != "cancelled" ||
		st.Tabs[0].URL != "https://example.test/after" {
		t.Fatal(st)
	}
	if done, err := s.awaitTaskDownloads(task); err != nil || done != 1 {
		t.Fatalf("completion count=%d: %v", done, err)
	}
}
