//go:build windows

package browserhost

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// Run the real command dispatcher on its STA. The records have no COM
// handles, browser profile, filesystem paths or live page.
func newCleanupHost(t *testing.T, downloads []*nativeTransfer, uploads []*nativeUpload) (*Host, <-chan Event) {
	t.Helper()
	events := make(chan Event, 32)
	h := New(func(e Event) { events <- e })
	tab := &nativeTab{id: "tab", document: "doc", generation: 7}
	tab.bindAction(WithTaskID(t.Context(), "new-task"))
	h.tabs[tab.id] = tab
	h.transfers.tabs = map[*nativeTab]*tabTransfers{tab: {items: downloads}}
	h.uploads.tabs = map[*nativeTab]*tabUploads{tab: {ready: true, requests: uploads}}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		// The synthetic tab has no COM controller to detach.
		if err := h.call(ctx, func() error { delete(h.tabs, tab.id); return nil }); err != nil {
			t.Error(err)
			return
		}
		if err := h.ShutdownConfirmed(ctx); err != nil {
			t.Error(err)
		}
	})
	return h, events
}

func cleanupCommand[T any](t *testing.T, h *Host, op, value string) []T {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	body, err := h.Command(ctx, "tab", op, value)
	if err != nil {
		t.Fatal(err)
	}
	var items []T
	if err := json.Unmarshal([]byte(body), &items); err != nil || items == nil {
		t.Fatalf("%s returned %q: %v", op, body, err)
	}
	return items
}

func nextCleanupEvent(t *testing.T, events <-chan Event) Event {
	t.Helper()
	select {
	case e := <-events:
		return e
	case <-time.After(3 * time.Second):
		t.Fatal("missing transfer notification")
	}
	return Event{}
}

func TestTransferCleanupPreservesApprovalBoundaries(t *testing.T) {
	// A late cleanup for an old task must not consume a pending manual
	// request or replace a different task's approval timeout with cancellation.
	var downloads []*nativeTransfer
	var uploads []*nativeUpload
	for _, owner := range []string{"", "new-task"} {
		id := "request-" + owner
		downloads = append(downloads, &nativeTransfer{
			source: Event{Kind: "download", TabID: "tab", TaskID: owner},
			data:   Download{ID: id, TabID: "tab", Status: "pending", RequiresApproval: true},
		})
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		uploads = append(uploads, &nativeUpload{
			source: Event{Kind: "upload", TabID: "tab", TaskID: owner}, ctx: ctx, cancel: cancel,
			data: Upload{ID: id, TabID: "tab", DocumentID: "doc", Generation: 7, Status: "pending", RequiresApproval: true},
		})
	}
	h, events := newCleanupHost(t, downloads, uploads)
	for _, kind := range []string{"download", "upload"} {
		op := kind + "-cancel-pending"
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := h.Command(ctx, "tab", op, ""); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled %s cleanup: %v", kind, err)
		}
		if got := cleanupCommand[json.RawMessage](t, h, op, "old-task"); len(got) != 0 {
			t.Fatalf("%s reported unrelated requests", op)
		}
		// Both deadlines are in the past. Approval must fail before any
		// filesystem or renderer access, still attributed to the new task.
		if _, err := h.Command(t.Context(), "tab", kind+"-approve", `{"id":"request-new-task"}`); err == nil {
			t.Fatalf("accepted expired %s approval", kind)
		}
		e := nextCleanupEvent(t, events)
		if e.Kind != kind || e.TaskID != "new-task" ||
			kind == "download" && (e.Download == nil || e.Download.Status != "timedOut") ||
			kind == "upload" && (e.Upload == nil || e.Upload.Status != "timedOut") {
			t.Fatalf("%s timeout misattributed: %+v", kind, e)
		}
		if got := cleanupCommand[json.RawMessage](t, h, op, ""); len(got) != 2 {
			t.Fatalf("legacy %s cleanup lost history", kind)
		}
		e = nextCleanupEvent(t, events)
		if e.Kind != kind || e.TaskID != "" ||
			kind == "download" && (e.Download == nil || e.Download.Status != "cancelled") ||
			kind == "upload" && (e.Upload == nil || e.Upload.Status != "cancelled") {
			t.Fatalf("%s pending manual request survived tab cleanup: %+v", kind, e)
		}
	}
}

func TestDownloadCancelPendingTaskScope(t *testing.T) {
	pending := func(id, owner string) *nativeTransfer {
		p := &nativeTransfer{source: Event{Kind: "download", TabID: "tab", TaskID: owner},
			data: Download{ID: id, TabID: "tab", Status: "pending", RequiresApproval: true}, deadline: time.Now().Add(time.Hour), timer: time.NewTimer(time.Hour)}
		timer := p.timer
		t.Cleanup(func() { timer.Stop() })
		return p
	}
	mine, other, manual := pending("first", "task"), pending("other", "new-task"), pending("manual", "")
	second := pending("second", "task")
	active := &nativeTransfer{source: mine.source, data: Download{ID: "approved", TabID: "tab", Status: "inProgress", Phase: "transferring"}}
	h, events := newCleanupHost(t, []*nativeTransfer{other, mine, manual, active, second}, nil)
	const op = "download-cancel-pending"
	for _, id := range []string{"TASK", "tas", "task ", " "} {
		if got := cleanupCommand[Download](t, h, op, id); len(got) != 0 {
			t.Fatalf("nonmatching task %q returned %d items", id, len(got))
		}
	}
	for range 2 {
		got := cleanupCommand[Download](t, h, op, "task")
		if len(got) != 3 || got[0].ID != "first" || got[1].Status != "inProgress" || got[2].ID != "second" {
			t.Fatalf("unexpected scoped list: %+v", got)
		}
	}
	for _, p := range []*nativeTransfer{mine, second} {
		e := nextCleanupEvent(t, events)
		if e.TaskID != "task" || e.Download == nil || e.Download.ID != p.data.ID || e.Download.Status != "cancelled" || e.Download.RequiresApproval || p.timer != nil {
			t.Fatalf("wrong cancellation: %+v", e)
		}
	}
	for _, p := range []*nativeTransfer{manual, other} {
		if p.finished || !p.data.RequiresApproval || p.timer == nil || p.data.Status != "pending" {
			t.Fatalf("lost approval wait: %+v", p.data)
		}
	}
	if _, err := h.Command(t.Context(), "tab", "download-approve", `{"id":"first"}`); err == nil || err.Error() != "download is no longer active" {
		t.Errorf("late download approval: %v", err)
	}
	if _, err := h.Command(t.Context(), "tab", "download-deny", "manual"); err != nil {
		t.Fatal(err)
	}
	if e := nextCleanupEvent(t, events); e.TaskID != "" || e.Download == nil || e.Download.Status != "denied" {
		t.Fatalf("manual request changed owner: %+v", e)
	}
	got := cleanupCommand[Download](t, h, op, "")
	if len(got) != 5 || got[0].Status != "cancelled" || got[2].Status != "denied" || active.finished || active.data.Phase != "transferring" {
		t.Fatalf("legacy all-pending cleanup: %+v", got)
	}
	if e := nextCleanupEvent(t, events); e.TaskID != "new-task" || e.Download == nil || e.Download.ID != "other" {
		t.Fatalf("wrong remaining transfer: %+v", e)
	}
}

func TestUploadCancelPendingTaskScope(t *testing.T) {
	request := func(id, owner, status string) *nativeUpload {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		return &nativeUpload{source: Event{Kind: "upload", TabID: "tab", TaskID: owner}, ctx: ctx, cancel: cancel, deadline: time.Now().Add(time.Hour),
			data: Upload{ID: id, TabID: "tab", DocumentID: "doc", Generation: 7, Status: status, RequiresApproval: status == "pending"}}
	}
	mine := request("mine", "task", "pending")
	preparing := request("preparing", "task", "preparing")
	inFlight := request("flight", "task", "validating")
	inFlight.inFlight = true
	manual := request("manual", "", "pending")
	other := request("other", "new-task", "validating")
	stale := request("old-doc", "task-suffix", "pending")
	stale.data.Generation--
	h, events := newCleanupHost(t, nil, []*nativeUpload{manual, stale, mine, other, preparing, inFlight})
	const op = "upload-cancel-pending"
	for range 2 {
		got := cleanupCommand[Upload](t, h, op, "task")
		if len(got) != 3 || got[0].Status != "cancelled" || got[1].Status != "cancelled" || got[2].Status != "uncertain" {
			t.Fatalf("scoped result: %+v", got)
		}
	}
	for _, p := range []*nativeUpload{mine, preparing, inFlight} {
		e := nextCleanupEvent(t, events)
		if e.TaskID != "task" || e.Upload == nil || e.Upload.ID != p.data.ID || e.Upload.RequiresApproval || !errors.Is(p.ctx.Err(), context.Canceled) {
			t.Fatalf("wrong cancellation: %+v", e)
		}
	}
	for _, p := range []*nativeUpload{manual, other, stale} {
		if p.finished || p.ctx.Err() != nil {
			t.Fatalf("changed unrelated upload: %+v", p.data)
		}
	}
	if _, err := h.Command(t.Context(), "tab", "upload-approve", `{"id":"mine"}`); err == nil || err.Error() != "upload request is no longer active" {
		t.Errorf("late upload approval: %v", err)
	}
	if _, err := h.Command(t.Context(), "tab", "upload-deny", "manual"); err != nil {
		t.Fatal(err)
	}
	if e := nextCleanupEvent(t, events); e.TaskID != "" || e.Upload == nil || e.Upload.Status != "denied" {
		t.Fatalf("manual request changed owner: %+v", e)
	}
	if got := cleanupCommand[Upload](t, h, "upload-list", ""); len(got) != 6 || got[1].Status != "stale" || got[3].Status != "validating" {
		t.Fatalf("normal list changed: %+v", got)
	}
	if e := nextCleanupEvent(t, events); e.TaskID != "task-suffix" || e.Upload == nil || e.Upload.Status != "stale" {
		t.Fatalf("missing stale event: %+v", e)
	}
	if got := cleanupCommand[Upload](t, h, op, ""); len(got) != 6 || got[3].Status != "cancelled" || other.ctx.Err() == nil || got[5].Status != "uncertain" {
		t.Fatalf("legacy cleanup: %+v", got)
	}
}
