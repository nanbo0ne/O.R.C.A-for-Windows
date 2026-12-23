package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

func TestShutdownDoesNotWaitForeverForStuckJob(t *testing.T) {
	isolateDesktopUserDirs(t)
	path := filepath.Join(t.TempDir(), "synthetic.jsonl")
	s := agent.NewSession("synthetic")
	s.Add(provider.Message{Role: provider.RoleUser, Content: "checkpoint"})
	m := jobs.NewManager(event.Discard)
	closed := make(chan struct{})
	ctrl := control.New(control.Options{
		Executor: agent.New(nil, nil, s, agent.Options{Jobs: m}, event.Discard),
		Jobs:     m, SessionPath: path, Sink: event.Discard,
		Cleanup: func() { close(closed) },
	})
	started, finish := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(finish) })
	defer release()
	m.Start("task", "synthetic", func(ctx context.Context, _ io.Writer) (string, error) {
		close(started)
		<-finish
		s.Add(provider.Message{Role: provider.RoleAssistant, Content: "after timeout"})
		return "", ctx.Err()
	})
	<-started
	ctrl.Retire()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	saved := make(chan bool, 1)
	go func() { saved <- finishRetiredController(cancelled, ctrl) }()
	select {
	case ok := <-saved:
		if ok {
			t.Error("reported a final snapshot for a running job")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stuck job blocked shutdown")
	}
	if data, err := os.ReadFile(path); err != nil || !strings.Contains(string(data), "checkpoint") {
		t.Errorf("no timeout checkpoint: %v", err)
	}
	release()
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("cleanup did not run after job returned")
	}
	if data, err := os.ReadFile(path); err != nil || !strings.Contains(string(data), "after timeout") {
		t.Fatalf("lost final output: %v", err)
	}
}

func TestAppShutdownSavesFinalJobChanges(t *testing.T) {
	isolateDesktopUserDirs(t)
	dir := t.TempDir()
	a := &App{tabs: make(map[string]*WorkspaceTab)}
	// Both jobs must receive cancellation before either can finish.
	ready := make(chan struct{}, 2)
	both := make(chan struct{})
	go func() {
		<-ready
		<-ready
		close(both)
	}()
	for _, id := range []string{"first", "second"} {
		s := agent.NewSession("synthetic")
		s.Add(provider.Message{Role: provider.RoleUser, Content: "before"})
		m := jobs.NewManager(event.Discard)
		ex := agent.New(nil, nil, s, agent.Options{Jobs: m}, event.Discard)
		p := filepath.Join(dir, id+".jsonl")
		c := control.New(control.Options{Executor: ex, Jobs: m, SessionPath: p, Sink: event.Discard})
		a.tabs[id] = &WorkspaceTab{ID: id, Scope: "global", SessionPath: p, promptMode: promptModeCoding, Ctrl: c}
		m.Start("task", "synthetic", func(ctx context.Context, _ io.Writer) (string, error) {
			<-ctx.Done()
			ready <- struct{}{}
			select {
			case <-both:
				s.Add(provider.Message{Role: provider.RoleAssistant, Content: "final-" + id})
			case <-time.After(2 * time.Second):
			}
			return "", ctx.Err()
		})
	}
	a.shutdown(context.Background())
	for id, tab := range a.tabs {
		data, err := os.ReadFile(tab.SessionPath)
		if err != nil || !strings.Contains(string(data), "final-"+id) {
			t.Errorf("%s: missing change made during shutdown: %v", id, err)
		}
	}
}
