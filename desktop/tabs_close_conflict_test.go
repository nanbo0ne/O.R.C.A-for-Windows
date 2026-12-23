package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

func startSyntheticClose(a *App, id string) <-chan error {
	done := make(chan error, 1)
	go func() { done <- a.CloseTab(id) }()
	return done
}

func waitSyntheticClose(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(3 * time.Second):
		t.Fatal("close stalled")
		return nil
	}
}

func TestCloseTabStaleSnapshot(t *testing.T) {
	for _, state := range []string{"idle", "during-drain", "killed-but-unwinding"} {
		t.Run(state, func(t *testing.T) { testCloseStaleSnapshot(t, state) })
	}
}

func testCloseStaleSnapshot(t *testing.T, state string) {
	a := testAppWithOrderedTabs(t, "stale", "stale", "winner")
	dir := t.TempDir()
	path := filepath.Join(dir, "synthetic.jsonl")
	base := agent.NewSession("system")
	base.Add(provider.Message{Role: provider.RoleUser, Content: "original"})
	if err := base.Save(path); err != nil {
		t.Fatal(err)
	}
	open := func(id string, m *jobs.Manager) (*control.Controller, *agent.Session) {
		t.Helper()
		s, err := agent.LoadSession(path)
		if err != nil {
			t.Fatal(err)
		}
		ex := agent.New(nil, nil, s, agent.Options{Jobs: m}, event.Discard)
		c := control.New(control.Options{Executor: ex, Jobs: m, SessionPath: path, Sink: event.Discard})
		tab := a.tabs[id]
		tab.Ctrl, tab.SessionPath, tab.promptMode = c, path, promptModeCoding
		t.Cleanup(func() {
			if a.tabByID(id) == tab {
				c.Close()
			}
		})
		return c, s
	}
	manager := jobs.NewManager(event.Discard)
	stale, left := open("stale", manager)
	winner, right := open("winner", nil)
	left.Add(provider.Message{Role: provider.RoleUser, Content: "local only"})
	left.RecordUsageEvent(event.Event{Kind: event.TurnStarted, TurnID: "local"})
	var done <-chan error
	stopping, finish := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(finish) })
	defer release()
	if state != "idle" {
		job := manager.Start("task", "synthetic", func(ctx context.Context, _ io.Writer) (string, error) {
			<-ctx.Done()
			close(stopping)
			<-finish
			left.Add(provider.Message{Role: provider.RoleUser, Content: "during teardown"})
			return "", ctx.Err()
		})
		if state == "killed-but-unwinding" && !manager.Kill(job.ID) {
			t.Fatal("could not cancel synthetic job")
		}
		done = startSyntheticClose(a, "stale")
		select {
		case <-stopping:
		case <-time.After(3 * time.Second):
			t.Fatal("close did not cancel the background job")
		}
		deadline := time.Now().Add(3 * time.Second)
		for !stale.Retired() && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if a.tabByID("stale") == nil || !stale.Retired() {
			t.Fatal("owner detached early or still admitting work")
		}
	}
	right.Add(provider.Message{Role: provider.RoleUser, Content: "newer"})
	if err := winner.SnapshotActivity(); err != nil {
		t.Fatal(err)
	}
	read := func(file string) []byte {
		t.Helper()
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	meta := agent.BranchMetaPath(path)
	before, beforeMeta := read(path), read(meta)
	if done != nil {
		release()
	} else {
		done = startSyntheticClose(a, "stale")
	}
	err := waitSyntheticClose(t, done)
	if !bytes.Equal(read(path), before) || !bytes.Equal(read(meta), beforeMeta) {
		t.Fatal("stale close changed the winner's transcript or branch")
	}
	if err != nil || a.tabByID("stale") != nil || !stale.Retired() {
		t.Fatalf("stale close: %v; attached=%v retired=%v", err, a.tabByID("stale") != nil, stale.Retired())
	}
	if left.SameDiskVersion(right) {
		t.Fatal("stale controller adopted the winner's write baseline")
	}
	if a.activeTabID != "winner" || a.activeCtrl() != winner || winner.Retired() {
		t.Fatal("winner is not the active, usable tab")
	}
	copies, err := filepath.Glob(filepath.Join(dir, ".session.*.tmp"))
	if err != nil || len(copies) != 1 {
		t.Fatalf("want one recovery copy, got %v, %v", copies, err)
	}
	recovered, err := agent.LoadSession(copies[0])
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(recovered.Snapshot(), left.Snapshot()) ||
		!reflect.DeepEqual(recovered.DisplaySnapshot(), left.DisplaySnapshot()) ||
		recovered.UsageStats().TurnCount != 1 {
		t.Fatal("incomplete recovery copy")
	}
	right.Add(provider.Message{Role: provider.RoleUser, Content: "still writable"})
	if err := winner.Snapshot(); err != nil {
		t.Fatal(err)
	}
}

func TestCloseTabSnapshotWriteFailure(t *testing.T) {
	a := testAppWithOrderedTabs(t, "owner", "owner", "other")
	blocker := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(blocker, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(blocker, "synthetic.jsonl")
	s := agent.NewSession("")
	s.Add(provider.Message{Role: provider.RoleUser, Content: "unsaved"})
	manager := jobs.NewManager(event.Discard)
	ex := agent.New(nil, nil, s, agent.Options{Jobs: manager}, event.Discard)
	c := control.New(control.Options{Executor: ex, Jobs: manager, SessionPath: path, Sink: event.Discard})
	tab := a.tabs["owner"]
	tab.Ctrl, tab.SessionPath, tab.promptMode = c, path, promptModeCoding
	t.Cleanup(func() {
		if a.tabByID(tab.ID) == tab {
			c.Close()
		}
	})
	err := waitSyntheticClose(t, startSyntheticClose(a, tab.ID))
	if err == nil || errors.Is(err, agent.ErrSessionConflict) || agent.SessionConflictRecoveryPath(err) != "" {
		t.Fatalf("write failure treated as a recovered conflict: %v", err)
	}
	if a.activeCtrl() != c || tab.closing || tab.runtimeReconfiguring || c.Retired() {
		t.Fatalf("failed close left the owner detached or frozen: retired=%v", c.Retired())
	}
	job := manager.Start("task", "synthetic", func(context.Context, io.Writer) (string, error) {
		return "still usable", nil
	})
	if got := manager.Wait(t.Context(), []string{job.ID}, 2); len(got) != 1 || got[0].Status != jobs.Done {
		t.Fatalf("failed close shut down background admission: %v", got)
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if err := waitSyntheticClose(t, startSyntheticClose(a, tab.ID)); err != nil {
		t.Fatal(err)
	}
	reloaded, err := agent.LoadSession(path)
	if err != nil || !reflect.DeepEqual(reloaded.Snapshot(), s.Snapshot()) {
		t.Fatalf("retry lost the original unsaved messages: %v", err)
	}
}
