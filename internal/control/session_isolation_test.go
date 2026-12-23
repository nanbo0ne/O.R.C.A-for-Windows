package control

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func isolatedTurnController(t *testing.T, s *agent.Session, path string) *Controller {
	t.Helper()
	mock := testutil.NewMock("synthetic", testutil.Turn{Text: "ok"})
	ex := agent.New(mock, tool.NewRegistry(), s, agent.Options{MaxSteps: 2}, event.Discard)
	c := New(Options{Runner: ex, Executor: ex, SystemPrompt: "sys", AutoPlan: "off",
		SessionDir: filepath.Dir(path), SessionPath: path, RefreshOnLease: true})
	t.Cleanup(c.Close)
	return c
}

func TestControllerTurnStateFollowsIdentity(t *testing.T) {
	for _, mode := range []string{"new", "clear", "resume", "same"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "fixture.jsonl")
			s := agent.NewSession("sys")
			c := isolatedTurnController(t, s, path)
			c.SetGoal("goal-A")
			c.QueueMemory("note-A")
			var err error
			switch mode {
			case "new":
				err = c.NewSession()
			case "clear":
				err = c.ClearSession()
			case "resume":
				c.Resume(agent.NewSession("sys"), filepath.Join(filepath.Dir(path), "other.jsonl"))
			case "same":
				c.Resume(s.WithContext(s.Snapshot()), path)
			}
			if err != nil {
				t.Fatal(err)
			}
			next := c.Compose("next")
			for _, marker := range []string{"goal-A", "note-A"} {
				if strings.Contains(next, marker) != (mode == "same") {
					t.Fatalf("wrong identity for %s", marker)
				}
			}
		})
	}
}

func TestControllerSnapshotConflict(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fixture.jsonl")
	s := agent.NewSession("sys")
	s.Add(provider.Message{Role: provider.RoleUser, Content: "original"})
	s.Add(provider.Message{Role: provider.RoleAssistant, Content: "same tail"})
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	load := func() *agent.Session {
		t.Helper()
		x, err := agent.LoadSession(path)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	left, right := load(), load()
	a := isolatedTurnController(t, left, path)
	b := isolatedTurnController(t, right, path)
	change := right.Snapshot()
	change[1].Content = "modified"
	right.Replace(change)
	if err := b.Snapshot(); err != nil {
		t.Fatal(err)
	}
	if err := a.Snapshot(); !errors.Is(err, agent.ErrSessionConflict) {
		t.Fatalf("stale snapshot: %v", err)
	}
	if err := a.ClearSession(); !errors.Is(err, agent.ErrSessionConflict) {
		t.Fatalf("stale clear: %v", err)
	}
	if err := a.RunTurn(t.Context(), "follow up"); err != nil {
		t.Fatal(err)
	}
	if got := load().Snapshot(); len(got) != 5 || got[1].Content != "modified" || got[3].Content != "follow up" {
		t.Fatal("same-tail edit lost or ordinary save blocked after refresh")
	}
	a.Resume(a.SessionWithContext(a.History()), path)
	if err := a.Snapshot(); err != nil {
		t.Fatalf("same-session rebuild lost write baseline: %v", err)
	}
	if err := os.WriteFile(path, []byte("invalid synthetic edit"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.RunTurn(t.Context(), "must not run"); err == nil {
		t.Fatal("corrupt on-disk edit ignored")
	}
	if err := a.Snapshot(); !errors.Is(err, agent.ErrSessionConflict) {
		t.Fatal("overwrote malformed edit")
	}
}

func TestControllerConcurrentSnapshots(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fixture.jsonl")
	if err := agent.NewSession("sys").Save(path); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, text := range []string{"left", "right"} {
		s, err := agent.LoadSession(path)
		if err != nil {
			t.Fatal(err)
		}
		c := isolatedTurnController(t, s, path)
		s.Add(provider.Message{Role: provider.RoleUser, Content: text})
		go func() {
			<-start
			results <- c.SnapshotActivity()
		}()
	}
	close(start)
	x, y := <-results, <-results
	if !((x == nil && errors.Is(y, agent.ErrSessionConflict)) || (y == nil && errors.Is(x, agent.ErrSessionConflict))) {
		t.Fatalf("expected one commit and one conflict: %v / %v", x, y)
	}
}
