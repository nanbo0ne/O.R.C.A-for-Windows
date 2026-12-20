package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/desktop/browserhost"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

// Native callbacks must be able to re-enter App, and must never see a
// half-detached workspace tab.
type tabCleanupHost struct {
	*browserFake
	check func(string)
}

func (b *tabCleanupHost) Present(ctx context.Context, v browserhost.Viewport) error {
	if !v.Visible {
		b.check("hide")
	}
	return b.browserFake.Present(ctx, v)
}

func (b *tabCleanupHost) Close(ctx context.Context, id string) error {
	b.check("close")
	return b.browserFake.Close(ctx, id)
}

func TestWorkspaceTabBrowserRelease(t *testing.T) {
	for _, op := range []string{"close", "trash", "delete"} {
		t.Run(op, func(t *testing.T) {
			app := testAppWithOrderedTabs(t, "old", "old", "keep")
			root := t.TempDir()
			if err := addProject(root, ""); err != nil {
				t.Fatal(err)
			}
			tab := app.tabs["old"]
			if err := setTopicTitle(root, tab.TopicID, "Synthetic"); err != nil {
				t.Fatal(err)
			}
			dir := config.SessionDir()
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			tab.SessionPath = writeTopicSession(t, dir, "synthetic.jsonl", tab.TopicID, "Synthetic", root)
			s, fake := metadataTestService(t, t.TempDir())
			app.browser = s
			ctx := context.Background()
			open := func(tab *WorkspaceTab) string {
				t.Helper()
				tab.Scope, tab.WorkspaceRoot = "project", root
				key := browserStorageKey(tab.ID, tab.TopicID, tab.Scope, root)
				if err := s.register(tab.ID, browserProfileKey(key, tab.Scope, root), key); err != nil {
					t.Fatal(err)
				}
				st := s.command(ctx, tab.ID, BrowserCommand{Op: "new", Value: "https://example.test/" + tab.ID})
				if st.Error != "" {
					t.Fatal(st.Error)
				}
				s.downloads[tab.ID] = browserhost.Download{TabID: st.ActiveTabID}
				s.uploads[tab.ID] = browserhost.Upload{TabID: st.ActiveTabID}
				return st.ActiveTabID
			}
			old, keep := open(tab), open(app.tabs["keep"])
			if err := s.present(ctx, "old", BrowserViewport{TabID: old, Width: 480, Height: 360, Scale: 1, Visible: true}); err != nil {
				t.Fatal(err)
			}
			var events []string
			s.host = &tabCleanupHost{browserFake: fake, check: func(event string) {
				events = append(events, event)
				if !app.mu.TryLock() {
					t.Errorf("App.mu held during native %s", event)
					return
				}
				defer app.mu.Unlock()
				if app.tabs["old"] != nil || app.activeTabID != "keep" {
					t.Errorf("workspace was not detached before %s", event)
				}
			}}
			task, end, err := s.beginTask(computerParentTestContext(t), "old", "first", old, "fake/model")
			if err != nil {
				t.Fatal(err)
			}
			switch op {
			case "trash":
				err = app.TrashTopic(tab.TopicID)
			case "delete":
				err = app.DeleteTopic(tab.TopicID)
			default:
				err = app.CloseTab("old")
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(events) != 2 || events[0] != "hide" || events[1] != "close" || fake.view.Visible {
				t.Fatalf("native teardown order: %v, view=%+v", events, fake.view)
			}
			if task.ctx.Err() == nil || !task.budget.stopped || s.leases[task.profile] != nil || s.budgets[task.turn] != nil {
				t.Fatal("task, profile lease or turn budget survived detachment")
			}
			if s.shownOwner != "" || s.owners["old"] != nil || s.paused["old"] || s.tabs[old] != nil || len(fake.tabs) != 1 {
				t.Fatal("detached owner or native page survived")
			}
			if len(s.uploads) != 1 || len(s.downloads) != 1 || s.uploads["keep"].TabID != keep || s.downloads["keep"].TabID != keep || s.tabs[keep] == nil {
				t.Fatal("cleanup leaked transfers or affected the other conversation")
			}
			key := browserStorageKey(tab.ID, tab.TopicID, tab.Scope, root)
			if err := s.register(tab.ID, task.profile, key); !errors.Is(err, errBrowserStopped) {
				t.Fatal("stale owner was not revoked", err)
			}
			if op == "trash" {
				trash := filepath.Join(dir, sessionTrashDir, "synthetic.jsonl", "synthetic.jsonl")
				if err := app.RestoreSession(trash); err != nil {
					t.Fatal(err)
				}
				if loadTopicTitle(root, tab.TopicID) != "Synthetic" {
					t.Fatal("restore lost original topic")
				}
			} else if op == "delete" {
				if _, err := os.Stat(tab.SessionPath); err != nil || loadTopicTitle(root, tab.TopicID) != "" {
					t.Fatal("direct deletion must remove the index but preserve session history", err)
				}
			}
			if err := s.register("fresh", task.profile, key); err != nil {
				t.Fatal(err)
			}
			restored := s.state("fresh")
			if restored.Error != "" || len(restored.Tabs) != 1 || restored.ActiveTabID == old || restored.Tabs[0].URL != "https://example.test/old" || len(fake.tabs) != 1 {
				t.Fatalf("topic did not restore lazily with a new page identity: %+v", restored)
			}
			next, finish, err := s.beginTask(computerParentTestContext(t), "keep", "next", keep, "fake/model")
			if err != nil {
				t.Fatal("profile lease not immediately reusable", err)
			}
			defer finish(nil)
			end(context.Canceled)
			if s.leases[task.profile] != next || next.ctx.Err() != nil {
				t.Fatal("late completion revoked a different owner's new lease")
			}
		})
	}
}

func TestWorkspaceTabBrowserSnapshotCleanup(t *testing.T) {
	skipOnMacOS(t, "the browser host rejects the macOS /var system symlink")
	for _, fail := range []bool{false, true} {
		app := testAppWithOrderedTabs(t, "owner", "owner", "keep")
		s, fake, id := browserFixture(t)
		app.browser = s
		snap, err := newBrowserUploadSnapshot(syntheticUploadFile(t), s.root)
		if err != nil {
			t.Fatal(err)
		}
		s.snapshots[id] = []*browserUploadSnapshot{snap}
		if fail {
			fake.closeErr = context.DeadlineExceeded
		}
		if err := app.CloseTab("owner"); err != nil {
			t.Fatal(err)
		}
		_, err = os.Stat(snap.path)
		if fail {
			if err != nil || len(s.snapshots[id]) != 1 {
				t.Fatal("unconfirmed native close released a potentially in-use snapshot", err)
			}
			s.shutdown()
			_, err = os.Stat(snap.path)
		}
		if !os.IsNotExist(err) || len(s.snapshots[id]) != 0 {
			t.Fatal("confirmed closure did not release upload snapshot", err)
		}
	}
}

func TestWorkspaceTabCloseProtectsOtherBrowserOwner(t *testing.T) {
	app := testAppWithOrderedTabs(t, "owner", "owner", "background")
	s, fake, id := browserFixture(t)
	app.browser = s
	if err := s.register("background", "project-a"); err != nil {
		t.Fatal(err)
	}
	if err := s.present(context.Background(), "owner", BrowserViewport{TabID: id, Width: 480, Height: 360, Scale: 1, Visible: true}); err != nil {
		t.Fatal(err)
	}
	task, end, err := s.beginTask(computerParentTestContext(t), "owner", "outer", id, "fake/model")
	if err != nil {
		t.Fatal(err)
	}
	defer end(nil)
	if err := app.DeleteTopic(app.tabs["owner"].TopicID); err == nil || app.tabs["owner"] == nil {
		t.Fatal("unindexed topic should not be detached by a failed deletion")
	}
	if err := app.CloseTab("background"); err != nil {
		t.Fatal(err)
	}
	if err := app.CloseTab("owner"); err == nil {
		t.Fatal("last tab was allowed to close")
	}
	if !fake.view.Visible || s.shownOwner != "owner" || s.leases[task.profile] != task || task.ctx.Err() != nil || s.budgets[task.turn] != task.budget {
		t.Fatal("background close or rejected close disrupted the visible owner")
	}
}
