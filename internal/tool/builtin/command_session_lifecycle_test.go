package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func commandSleeper() string {
	if runtime.GOOS == "windows" {
		return "Start-Sleep -Seconds 30"
	}
	return "sleep 30"
}

func TestCommandSessionTimeoutCancelAndExit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		limit   time.Duration
		request int
	}{{"workspace", 750 * time.Millisecond, 60000}, {"request", time.Minute, 750}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCommandHarness(t)
			h.m.workspace.BashTimeout = tc.limit
			r := h.must(t, "exec_command", map[string]any{"command": commandSleeper(), "timeout_ms": tc.request, "yield_time_ms": 0})
			r, err := h.call(t.Context(), "job_output", map[string]any{"session_id": r.SessionID, "yield_time_ms": 5000})
			if err == nil || r.Status != "timed_out" || r.ExitCode == nil || !r.StdinClosed {
				t.Fatalf("timeout did not reap: %+v %v", r, err)
			}
		})
	}
	h := newCommandHarness(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r, err := h.call(ctx, "exec_command", map[string]any{"command": commandSleeper(), "yield_time_ms": 0})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	r, err = h.call(t.Context(), "job_output", map[string]any{"session_id": r.SessionID, "yield_time_ms": 5000})
	if !errors.Is(err, context.Canceled) || r.Status != "canceled" || r.ExitCode == nil {
		t.Fatalf("parent cancellation: %+v %v", r, err)
	}
	if _, err = h.call(ctx, "exec_command", map[string]any{"command": commandSleeper()}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled launch: %v", err)
	}
	r, err = h.call(t.Context(), "exec_command", map[string]any{"command": "echo error-output; exit 17", "yield_time_ms": 5000})
	if err == nil || r.Status != "failed" || r.ExitCode == nil || *r.ExitCode != 17 || !strings.Contains(r.Output, "error-output") {
		t.Fatalf("nonzero exit: %+v %v", r, err)
	}
}

func TestCommandSessionBackpressureAndConcurrentClose(t *testing.T) {
	h := newCommandHarness(t)
	r := h.must(t, "exec_command", map[string]any{"command": commandSleeper(), "yield_time_ms": 0})
	payload := strings.Repeat("x", commandInputLimit)
	if _, err := h.call(t.Context(), "write_stdin", map[string]any{"session_id": r.SessionID, "chars": payload + "!"}); err == nil {
		t.Fatal("accepted oversized input")
	}
	r = h.must(t, "write_stdin", map[string]any{"session_id": r.SessionID, "chars": payload, "yield_time_ms": 0})
	id := r.SessionID
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			switch i % 4 {
			case 0:
				h.m.Close()
			case 1:
				h.call(t.Context(), "write_stdin", map[string]any{"session_id": id, "chars": "next", "yield_time_ms": 0})
			case 2:
				h.call(t.Context(), "job_output", map[string]any{"session_id": id, "yield_time_ms": 100})
			case 3:
				h.call(t.Context(), "job_kill", map[string]any{"session_id": id})
			}
		}()
	}
	close(start)
	closed := make(chan struct{})
	go func() { wg.Wait(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(8 * time.Second):
		t.Fatal("Close blocked behind stdin")
	}
	if _, err := h.call(t.Context(), "exec_command", map[string]any{"command": "echo closed", "yield_time_ms": 0}); err == nil {
		t.Fatal("accepted command after Close")
	}
	if out, err := h.tools["job_list"].Execute(t.Context(), nil); err != nil || out != "[]" {
		t.Fatalf("retained sessions: %s %v", out, err)
	}
}

func TestCommandSessionWaitingPollsShareBurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &commandSession{result: commandResult{Status: "running"}, done: make(chan struct{})}
		pages := make(chan commandResult, 2)
		for range cap(pages) {
			go func() {
				raw, err := s.collect(t.Context(), 30*time.Second, false, nil)
				var page commandResult
				if err != nil || json.Unmarshal([]byte(raw), &page) != nil {
					t.Errorf("poll failed: %v", err)
				}
				pages <- page
			}()
		}
		synctest.Wait() // Both polls are waiting on the same live command.
		start := time.Now()
		s.Write([]byte(strings.Repeat("a", commandPageSize) + strings.Repeat("b", commandPageSize)))
		first, second := <-pages, <-pages
		if elapsed := time.Since(start); elapsed != 0 {
			t.Errorf("readable page waited for the poll timeout: %v", elapsed)
		}
		if first.Sequence > second.Sequence {
			first, second = second, first
		}
		if first.Sequence != 1 || second.Sequence != 2 || first.Output != strings.Repeat("a", commandPageSize) ||
			second.Output != strings.Repeat("b", commandPageSize) || second.HasMore {
			t.Fatal("polls did not drain the burst exactly once in sequence")
		}
	})
}

func TestCommandSessionConcurrentPollsDrainOnce(t *testing.T) {
	s := &commandSession{result: commandResult{Status: "completed"}}
	var data strings.Builder
	for i := 0; i < 12; i++ {
		data.WriteString(strings.Repeat(string(rune('a'+i)), commandPageSize))
	}
	s.Write([]byte(data.String()))
	out := make(chan commandResult, 24)
	for i := 0; i < cap(out); i++ {
		go func() { out <- s.snapshot(true) }()
	}
	seen := map[byte]bool{}
	sequences := map[uint64]bool{}
	for i := 0; i < cap(out); i++ {
		page := <-out
		if page.Sequence == 0 || page.Sequence > uint64(cap(out)) || sequences[page.Sequence] {
			t.Fatalf("invalid sequence %d", page.Sequence)
		}
		sequences[page.Sequence] = true
		part := page.Output
		if part == "" {
			continue
		}
		if page.Sequence != uint64(part[0]-'a')+1 || page.Offset != int64(page.Sequence-1)*commandPageSize {
			t.Fatalf("out of sequence: %d, offset %d, first byte %q", page.Sequence, page.Offset, part[0])
		}
		if len(part) != commandPageSize || seen[part[0]] || strings.Count(part, part[:1]) != commandPageSize {
			t.Fatalf("invalid concurrent page %q (%d)", part[0], len(part))
		}
		seen[part[0]] = true
	}
	if len(seen) != 12 {
		t.Fatalf("received only %d pages", len(seen))
	}
}

func TestCommandSessionRetention(t *testing.T) {
	m := NewCommandSessions(Workspace{}, nil)
	defer m.Close()
	// Fill the ring without starting 32 shells. New commands can displace
	// a drained result, but not unseen output or a running process.
	for i := 0; i < commandSessionLimit; i++ {
		s := &commandSession{id: fmt.Sprint(i), cancel: func() {}, result: commandResult{Status: "completed"}}
		s.Write([]byte("pending"))
		m.sessions = append(m.sessions, s)
	}
	if err := m.admit(&commandSession{}); err == nil {
		m.wg.Done()
		t.Fatal("evicted unread output")
	}
	m.sessions[0].snapshot(true)
	if err := m.admit(&commandSession{cancel: func() {}}); err != nil {
		t.Fatal(err)
	}
	m.wg.Done()
	if m.lookup(commandOwner{}, "0") != nil || m.lookup(commandOwner{}, "1") == nil || len(m.sessions) != commandSessionLimit {
		t.Fatal("evicted wrong session")
	}
}

func TestCommandSessionResetIsReusable(t *testing.T) {
	h := newCommandHarness(t)
	initial := h.must(t, "exec_command", map[string]any{"command": helperCommand(), "yield_time_ms": 0})
	h.until(t, initial, "READY")
	live := h.m.lookup(commandOwner{}, initial.SessionID)
	h.m.Reset()
	select {
	case <-live.done:
	default:
		t.Fatal("Reset returned while the old process was live")
	}
	if out, err := h.tools["job_list"].Execute(t.Context(), nil); err != nil || out != "[]" {
		t.Fatalf("old output survived: %q %v", out, err)
	}
	for _, name := range []string{"job_output", "write_stdin", "job_kill"} {
		if _, err := h.call(t.Context(), name, map[string]any{"session_id": initial.SessionID}); err == nil {
			t.Fatalf("%s reached a pre-reset process", name)
		}
	}
	next := h.must(t, "exec_command", map[string]any{"command": "echo new-owner", "yield_time_ms": 5000})
	if next.SessionID == initial.SessionID || next.Status != "completed" || !strings.Contains(next.Output, "new-owner") {
		t.Fatalf("admission did not reopen: %+v", next)
	}
	h.m.Close()
	h.m.Reset()
	if _, err := h.call(t.Context(), "exec_command", map[string]any{"command": "echo closed"}); err == nil {
		t.Fatal("Reset reopened a closed manager")
	}
}

func TestCommandSessionResetDuringAdmission(t *testing.T) {
	h := newCommandHarness(t)
	entered, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	launcher := h.m.Tools(func(context.Context) string {
		close(entered)
		<-release
		return "previous"
	})[0]
	launched := make(chan error, 1)
	go func() {
		_, err := launcher.Execute(t.Context(), []byte(`{"command":"echo old-owner","yield_time_ms":0}`))
		launched <- err
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("call did not reach owner resolution")
	}
	done := make(chan struct{})
	go func() { h.m.Reset(); close(done) }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		h.m.mu.Lock()
		resetting := h.m.resetting
		h.m.mu.Unlock()
		if resetting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("reset did not close admission")
		}
		runtime.Gosched()
	}
	if _, err := h.call(t.Context(), "exec_command", map[string]any{"command": "echo concurrent"}); err == nil {
		t.Fatal("admitted a new command during reset")
	}
	close(release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("reset failed to join a preparing command")
	}
	if err := <-launched; err == nil {
		t.Fatal("old call launched into a new conversation")
	}
}
