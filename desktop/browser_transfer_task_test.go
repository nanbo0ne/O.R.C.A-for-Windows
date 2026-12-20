package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/desktop/browserhost"
)

func startTransferTask(t *testing.T, s *browserService, id string) *browserTask {
	t.Helper()
	task, end, err := s.beginTask(computerParentTestContext(t), "owner", "synthetic-transfers", id, "fake/model")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { end(nil) })
	return task
}

func uploadWaitResult(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("upload waiter did not return")
	}
	return nil
}

func TestBrowserTransferManualStaysInteractive(t *testing.T) {
	s, b, id := browserFixture(t)
	if err := s.register("other", "project-b"); err != nil {
		t.Fatal(err)
	}
	d := browserhost.Download{ID: "manual-download", TabID: id, Status: "pending", RequiresApproval: true}
	u := browserhost.Upload{ID: "manual-upload", TabID: id, Status: "pending", RequiresApproval: true}
	t.Run("mixed", func(t *testing.T) {
		task := startTransferTask(t, s, id)
		s.onEvent(browserhost.Event{Kind: "download", TabID: id, Download: &d})
		s.onEvent(browserhost.Event{Kind: "upload", TabID: id, Upload: &u})
		own := browserhost.Download{ID: "task-download", TabID: id, Status: "pending", RequiresApproval: true}
		s.onEvent(browserhost.Event{Kind: "download", TaskID: task.id, TabID: id, Download: &own})
		s.mu.Lock()
		tracked := len(task.downloads) == 1 && task.downloads[own.ID]
		s.mu.Unlock()
		if !tracked {
			t.Fatal("only the task download should join the wait")
		}
		done := make(chan error, 1)
		go func() { done <- s.waitUploads(task) }()
		if err := uploadWaitResult(t, done); err != nil {
			t.Fatal(err)
		}
		if s.state("owner").TaskState != "running" {
			t.Fatal("manual request paused the task")
		}
		own.Status, own.RequiresApproval = "completed", false
		s.onEvent(browserhost.Event{Kind: "download", TaskID: task.id, TabID: id, Download: &own})
		if n, err := s.awaitTaskDownloads(task); err != nil || n != 1 {
			t.Fatalf("mixed download count: %d %v", n, err)
		}
	})
	// The subtest released the lease. The user's choices must still be live.
	st := s.state("owner")
	if st.TaskState != "succeeded" || len(st.Uploads) != 1 || st.Uploads[0] != u || !slices.Contains(st.Downloads, d) {
		t.Fatal("manual requests disappeared from the approval UI")
	}
	if st := s.state("other"); len(st.Uploads)+len(st.Downloads) != 0 {
		t.Fatal("transfers escaped their owner")
	}
	var calls int
	b.command = func(tab, op, value string) (string, error) {
		if tab != id || !(op == "upload-deny" && value == u.ID || op == "download-deny" && value == d.ID) {
			t.Fatalf("unexpected native command %s", op)
		}
		calls++
		return "", nil
	}
	for _, owner := range []string{"other", "owner"} {
		up := s.uploadCommand(t.Context(), owner, id, BrowserCommand{Op: "upload-deny", Value: u.ID})
		down := s.downloadCommand(t.Context(), owner, id, BrowserCommand{Op: "download-deny", Value: d.ID})
		if owner == "other" && (!errors.Is(up, errBrowserOwner) || !errors.Is(down, errBrowserOwner)) || owner == "owner" && (up != nil || down != nil) {
			t.Fatalf("manual decisions: upload=%v download=%v", up, down)
		}
	}
	if calls != 2 {
		t.Fatal("manual approval path was lost or bypassed")
	}
	d.Status, d.RequiresApproval = "denied", false
	u.Status, u.RequiresApproval = "denied", false
	s.onEvent(browserhost.Event{Kind: "download", TabID: id, Download: &d})
	s.onEvent(browserhost.Event{Kind: "upload", TabID: id, Upload: &u})
	if st := s.state("owner"); !slices.Contains(st.Downloads, d) || !slices.Contains(st.Uploads, u) {
		t.Fatal("manual decisions lost after task completion")
	}
}

func TestBrowserTransferListAheadOfEvents(t *testing.T) {
	s, _, id := browserFixture(t)
	task := startTransferTask(t, s, id)
	d := browserhost.Download{ID: "d", TabID: id, TaskID: task.id, Status: "completed"}
	u := browserhost.Upload{ID: "u", TabID: id, TaskID: task.id, Status: "selected"}
	// A native list may already have returned the result while earlier
	// callbacks for the same request are queued for the service.
	s.mu.Lock()
	s.downloads[d.ID], s.uploads[u.ID] = d, u
	s.mu.Unlock()
	for _, status := range []string{"preparing", "pending", "validating"} {
		u.Status, u.RequiresApproval = status, status == "pending"
		s.onEvent(browserhost.Event{Kind: "upload", TaskID: task.id, TabID: id, Upload: &u})
	}
	for _, status := range []string{"pending", "inProgress"} {
		d.Status, d.RequiresApproval = status, status == "pending"
		s.onEvent(browserhost.Event{Kind: "download", TaskID: task.id, TabID: id, Download: &d})
	}
	st := s.state("owner")
	if len(st.Uploads) != 1 || st.Uploads[0].Status != "selected" || len(st.Downloads) != 1 || st.Downloads[0].Status != "completed" {
		t.Fatal("a delayed callback reopened a resolved transfer")
	}
	if n, err := s.awaitTaskDownloads(task); err != nil || n != 1 {
		t.Fatalf("lost task completion: %d %v", n, err)
	}
}

func TestBrowserTransferDoesNotRelabelManualRequest(t *testing.T) {
	s, _, id := browserFixture(t)
	task := startTransferTask(t, s, id)
	d := browserhost.Download{ID: "d", TabID: id, Status: "pending", RequiresApproval: true}
	u := browserhost.Upload{ID: "u", TabID: id, Status: "pending", RequiresApproval: true}
	emit := func(src string) {
		s.onEvent(browserhost.Event{Kind: "download", TaskID: src, TabID: id, Download: &d})
		s.onEvent(browserhost.Event{Kind: "upload", TaskID: src, TabID: id, Upload: &u})
	}
	emit("")
	emit(task.id)
	u.Status, d.Status = "cancelled", "denied"
	emit(task.id)
	// A payload without a matching event source must not grant attribution.
	d.ID, u.ID = "conflict-d", "conflict-u"
	d.TaskID, u.TaskID = task.id, task.id
	d.Status, u.Status = "pending", "pending"
	emit("")
	d.TaskID, u.TaskID = "", ""
	emit(task.id + "-other")
	st := s.state("owner")
	if len(st.Downloads) != 1 || len(st.Uploads) != 1 || st.Downloads[0].TaskID != "" || st.Uploads[0].TaskID != "" ||
		st.Downloads[0].Status != "pending" || st.Uploads[0].Status != "pending" {
		t.Fatal("manual approval changed or an unowned request was admitted")
	}
	s.mu.Lock()
	count := len(task.downloads)
	s.mu.Unlock()
	if count != 0 {
		t.Fatal("manual approval was attached to the task")
	}
	done := make(chan error, 1)
	go func() { done <- s.waitUploads(task) }()
	if err := uploadWaitResult(t, done); err != nil {
		t.Fatal(err)
	}
}

func TestBrowserTransferTaskWaitsForItsOwnRequests(t *testing.T) {
	for _, mode := range []string{"current", "visited", "list-first", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			s, b, id := browserFixture(t)
			second := s.command(t.Context(), "owner", BrowserCommand{Op: "new", Value: "https://example.test/second"}).ActiveTabID
			if second == "" || second == id {
				t.Fatal("missing second synthetic tab")
			}
			task := startTransferTask(t, s, id)
			if mode == "visited" {
				s.mu.Lock()
				task.tab = second
				task.visited[second] = true
				s.mu.Unlock()
			}
			d := browserhost.Download{ID: "download", TabID: id, Status: "pending", RequiresApproval: true}
			u := browserhost.Upload{ID: "upload", TabID: id, Status: "preparing"}
			download := func(source string) {
				s.onEvent(browserhost.Event{Kind: "download", TaskID: source, TabID: id, Download: &d})
			}
			upload := func(source string) {
				s.onEvent(browserhost.Event{Kind: "upload", TaskID: source, TabID: id, Upload: &u})
			}
			list := func() {
				t.Helper()
				b.command = func(tab, op, _ string) (string, error) {
					var records any
					switch op {
					case "download-list":
						snapshot := d
						snapshot.TaskID = task.id
						records = []browserhost.Download{snapshot}
					case "upload-list":
						snapshot := u
						snapshot.TaskID = task.id
						records = []browserhost.Upload{snapshot}
					default:
						t.Fatalf("unexpected command %s", op)
					}
					data, err := json.Marshal(records)
					return string(data), err
				}
				if err := s.downloadCommand(t.Context(), "owner", id, BrowserCommand{Op: "download-list"}); err != nil {
					t.Fatal(err)
				}
				if err := s.uploadCommand(t.Context(), "owner", id, BrowserCommand{Op: "upload-list"}); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "list-first" {
				list()
			}
			download(task.id)
			upload(task.id)
			s.mu.Lock()
			tracked := task.downloads[d.ID]
			s.mu.Unlock()
			if !tracked {
				t.Error("task download not tracked")
			}
			wait := make(chan error, 1)
			go func() { wait <- s.waitUploads(task) }()
			deadline := time.After(2 * time.Second)
			for s.state("owner").TaskState != "awaiting_upload" {
				select {
				case err := <-wait:
					t.Fatalf("upload skipped: %v", err)
				case <-deadline:
					t.Fatal("never entered upload wait")
				case <-time.After(time.Millisecond):
				}
			}
			if mode == "cancel" {
				task.cancel()
				if err := uploadWaitResult(t, wait); !errors.Is(err, context.Canceled) {
					t.Fatalf("upload cancellation: %v", err)
				}
				if _, err := s.awaitTaskDownloads(task); !errors.Is(err, context.Canceled) {
					t.Fatalf("download cancellation: %v", err)
				}
				return
			}
			u.Status, u.RequiresApproval = "pending", true
			upload(task.id)
			if mode == "list-first" {
				list()
			}
			d.Status, d.RequiresApproval = "inProgress", false
			download(task.id)
			// A late event with another source must not resolve these IDs.
			u.Status, u.RequiresApproval = "selected", false
			d.Status = "completed"
			upload("retired")
			download("")
			if st := s.state("owner"); len(st.Uploads) != 1 || st.Uploads[0].Status != "pending" || len(st.Downloads) != 1 || st.Downloads[0].Status != "inProgress" {
				t.Fatal("another source resolved an active transfer")
			}
			u.Status = "validating"
			upload(task.id)
			select {
			case err := <-wait:
				t.Fatalf("returned during validation: %v", err)
			case <-time.After(80 * time.Millisecond):
			}
			u.Status = "selected"
			upload(task.id)
			download(task.id)
			if err := uploadWaitResult(t, wait); err != nil {
				t.Fatal(err)
			}
			if n, err := s.awaitTaskDownloads(task); err != nil || n != 1 {
				t.Fatalf("wrong task completion count: %d %v", n, err)
			}
			if b.observations != 0 || s.state("owner").TaskState != "running" {
				t.Fatal("wait changed the page or left task paused")
			}
		})
	}
}
