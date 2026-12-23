package builtin

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
)

func waitingCommand(t *testing.T, h *commandHarness, owner commandOwner) *commandSession {
	t.Helper()
	s, err := admitPageFixture(h.m, owner)
	if err != nil {
		t.Fatal(err)
	}
	s.done = make(chan struct{})
	return s
}

func finishWaitingCommand(s *commandSession, status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.result.Status = status
	s.result.StdinClosed = true
	close(s.done)
}

func TestCommandSessionWaitForExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newCommandHarness(t)
		s := waitingCommand(t, h, commandOwner{})
		s.Write(bytes.Repeat([]byte("a"), commandPageSize))
		go func() {
			for range 50 {
				time.Sleep(100 * time.Millisecond)
				s.Write([]byte("x"))
			}
			finishWaitingCommand(s, "completed")
		}()
		start := time.Now()
		r := h.must(t, "job_output", map[string]any{"session_id": s.id, "wait": true, "offset": 0})
		if time.Since(start) != 5*time.Second || r.Sequence != 1 || !r.Terminal || r.Status != "completed" ||
			r.Output != strings.Repeat("a", commandPageSize) || !r.HasMore || r.UnreadBytes != 50 ||
			!strings.Contains(r.NextAction, "job_output") {
			t.Fatalf("wait returned at %s: %.512v", time.Since(start), r)
		}
		r = h.must(t, "job_output", map[string]any{"session_id": s.id, "wait": true})
		if time.Since(start) != 5*time.Second || r.Output != strings.Repeat("x", 50) ||
			r.Sequence != 2 || r.HasMore || r.UnreadBytes != 0 || !r.Terminal {
			t.Fatalf("terminal drain: %+v", r)
		}
	})
}

func TestCommandSessionWaitModes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newCommandHarness(t)
		s := waitingCommand(t, h, commandOwner{})
		for _, invalid := range []any{nil, 1, "true"} {
			if _, err := h.call(t.Context(), "job_output", map[string]any{"session_id": s.id, "wait": invalid}); err == nil {
				t.Fatalf("accepted wait=%v", invalid)
			}
		}
		p := map[string]any{"session_id": s.id, "wait": true}
		step := func(delay time.Duration, want string) commandResult {
			t.Helper()
			start := time.Now()
			r := h.must(t, "job_output", p)
			if time.Since(start) != delay || r.Status != "running" || r.Terminal || r.Output != want ||
				!strings.Contains(r.NextAction, "wait:true") {
				t.Fatalf("waited %v, want %v; %+v", time.Since(start), delay, r)
			}
			return r
		}
		s.Write([]byte("first"))
		step(30*time.Second, "first")
		p["yield_time_ms"] = 400
		s.Write([]byte("second"))
		p["offset"] = 0
		if r := step(0, "first"); r.UnreadOffset == nil || *r.UnreadOffset != 5 || r.UnreadBytes != 6 {
			t.Fatalf("preview consumed output: %+v", r)
		}
		p["offset"] = 6
		if r := step(0, "econd"); r.UnreadOffset == nil || *r.UnreadOffset != 5 || !r.HasMore {
			t.Fatalf("forward preview advanced unread cursor: %+v", r)
		}
		delete(p, "offset")
		step(400*time.Millisecond, "second")
		p["yield_time_ms"] = 0
		step(0, "")
		p["wait"], p["yield_time_ms"] = false, 60000
		go func() {
			time.Sleep(5 * time.Millisecond)
			s.Write([]byte("prompt"))
		}()
		step(5*time.Millisecond, "prompt")
	})
}

func TestCommandSessionWaitPressureAndCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newCommandHarness(t)
		s := waitingCommand(t, h, commandOwner{})
		s.Write(bytes.Repeat([]byte("x"), commandHighWater-1))
		p := map[string]any{"session_id": s.id, "wait": true}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := h.call(ctx, "job_output", p)
			done <- err
		}()
		synctest.Wait()
		if s.pressure == nil || s.change != nil {
			t.Fatal("expected only a pressure subscription")
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) || s.snapshot(false).Sequence != 0 {
			t.Fatalf("canceled wait consumed output or returned %v", err)
		}
		go func() {
			time.Sleep(time.Second)
			s.Write([]byte("y"))
		}()
		start := time.Now()
		r := h.must(t, "job_output", p)
		if time.Since(start) != time.Second || r.Terminal || r.Dropped != 0 || r.Sequence != 1 ||
			len(r.Output) != commandPageSize || r.UnreadBytes != commandHighWater-commandPageSize {
			t.Fatalf("pressure after %v: %.512v", time.Since(start), r)
		}
		s.Write(bytes.Repeat([]byte("z"), commandOutputLimit))
		r = h.must(t, "job_output", p)
		if time.Since(start) != time.Second || r.Dropped != commandHighWater-commandPageSize ||
			r.TotalDropped != r.Dropped || r.Output != strings.Repeat("z", commandPageSize) {
			t.Fatalf("lost bytes not reported: %.512v", r)
		}
	})
}

func TestCommandSessionCompletedScopeAndDrain(t *testing.T) {
	h := newCommandHarness(t)
	manager := jobs.NewManager(nil)
	defer manager.Close()
	ctx := jobs.WithManager(context.WithValue(t.Context(), commandTestScope{}, "parent"), manager)
	s := waitingCommand(t, h, commandOwner{jobs: manager, id: "parent"})
	p := map[string]any{"session_id": s.id}
	if r, err := h.call(ctx, "job_output", p); err != nil || r.Status != "running" || h.m.DrainCompleted(ctx, "parent") != "" {
		t.Fatalf("running: %+v %v", r, err)
	}
	s.Write([]byte("synthetic-private-output"))
	finishWaitingCommand(s, "failed")
	// Admission snapshots must not count as a tool observing the terminal status.
	waitingCommand(t, h, commandOwner{})
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if h.m.DrainCompleted(ctx, "other") != "" || h.m.DrainCompleted(t.Context(), "parent") != "" ||
		h.m.DrainCompleted(canceled, "parent") != "" {
		t.Fatal("notice delivered outside the live owner")
	}
	notices := make(chan string, 16)
	for range cap(notices) {
		go func() { notices <- h.m.DrainCompleted(ctx, "parent") }()
	}
	var got string
	for range cap(notices) {
		got += <-notices
	}
	if strings.Count(got, s.id) != 1 || !strings.Contains(got, "failed") || !strings.Contains(got, "job_output") ||
		strings.Contains(got, "synthetic") {
		t.Fatalf("unexpected notices: %q", got)
	}
	r, err := h.call(ctx, "job_output", p)
	if err == nil || r.Output != "synthetic-private-output" || r.Sequence != 2 || r.Offset != 0 || !r.Terminal || r.HasMore {
		t.Fatalf("notice changed failed command result: %+v %v", r, err)
	}
}

func TestCommandSessionCompletedSuppression(t *testing.T) {
	for _, action := range []string{"never-reported", "job_list", "job_output", "reset", "close"} {
		t.Run(action, func(t *testing.T) {
			h := newCommandHarness(t)
			s := waitingCommand(t, h, commandOwner{})
			p := map[string]any{"session_id": s.id}
			if action != "never-reported" {
				h.must(t, "job_output", p)
			}
			s.Write([]byte("tail"))
			finishWaitingCommand(s, "completed")
			switch action {
			case "job_list":
				if out, err := h.tools[action].Execute(t.Context(), nil); err != nil || !strings.Contains(out, "completed") {
					t.Fatalf("list: %s %v", out, err)
				}
			case "job_output":
				p["offset"] = 1
				h.must(t, action, p)
			case "reset":
				h.m.Reset()
			case "close":
				h.m.Close()
			}
			if notice := h.m.DrainCompleted(t.Context(), ""); notice != "" {
				t.Fatalf("stale notice: %q", notice)
			}
		})
	}
}
