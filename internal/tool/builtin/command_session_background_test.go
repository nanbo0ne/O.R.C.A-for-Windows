package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
)

func startDetachedCommand(t *testing.T, h *commandHarness, m *jobs.Manager, args map[string]any) *jobs.Job {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(jobs.WithManager(t.Context(), m))
	defer cancel()
	var j *jobs.Job
	ctx = jobs.WithAdmission(ctx, func(job *jobs.Job) { j = job })
	out, err := h.tools["exec_command"].Execute(ctx, raw)
	if err != nil || j == nil || !strings.Contains(out, j.ID) || strings.Contains(out, "session_id") {
		t.Fatalf("start: %q %v", out, err)
	}
	if list, _ := h.tools["job_list"].Execute(ctx, nil); list != "[]" {
		t.Fatal("detached process in foreground list")
	}
	if _, err := h.call(ctx, "write_stdin", map[string]any{"session_id": j.ID, "chars": "unsafe"}); err == nil {
		t.Fatal("attached to detached job")
	}
	return j
}

func TestCommandSessionBackgroundStdinAndTimeout(t *testing.T) {
	for _, op := range []string{"eof", "timeout", "cap", "kill", "reset", "close"} {
		t.Run(op, func(t *testing.T) {
			h := newCommandHarness(t)
			m := jobs.NewManager(nil)
			defer m.Close()
			p := map[string]any{"command": commandSleeper(), "run_in_background": true}
			want := jobs.Killed
			switch op {
			case "eof":
				p["command"] = helperCommand()
				want = jobs.Done
			case "timeout":
				p["timeout_ms"] = 100
				want = jobs.TimedOut
			case "cap":
				h.m.workspace.BashTimeout = 100 * time.Millisecond
				p["timeout_ms"] = 60000
				want = jobs.TimedOut
			}
			j := startDetachedCommand(t, h, m, p)
			switch op {
			case "kill":
				if !m.Kill(j.ID) {
					t.Fatal("kill rejected")
				}
			case "reset":
				h.m.Reset()
			case "close":
				h.m.Close()
			}
			results := m.Wait(t.Context(), []string{j.ID}, 8)
			if len(results) != 1 || results[0].Status != want {
				t.Fatalf("terminal: %+v", results)
			}
			r, ok := j.Receipt()
			if !ok || r.Status != want {
				t.Fatalf("receipt=%+v", r)
			}
			if op == "eof" && (r.ExitCode == nil || *r.ExitCode != 0 || !strings.Contains(results[0].Output, "EOF")) {
				t.Fatalf("stdin did not close or foreground killed the process: %+v", results)
			}
			if got := h.m.DrainCompleted(jobs.WithManager(t.Context(), m), ""); got != "" {
				t.Fatal("prompted foreground poll")
			}
		})
	}
}

func TestCommandSessionBackgroundDeadlineSnapshot(t *testing.T) {
	h := newCommandHarness(t)
	m := jobs.NewManager(nil)
	defer m.Close()
	h.m.workspace.BashTimeout = time.Millisecond
	m.SetCommandTimeoutSource(func() time.Duration { return 12 * time.Second })
	first := startDetachedCommand(t, h, m, map[string]any{
		"command": helperCommand(), "run_in_background": true,
	})
	m.SetCommandTimeoutSource(func() time.Duration { return 90 * time.Millisecond })
	next := startDetachedCommand(t, h, m, map[string]any{
		"command": commandSleeper(), "run_in_background": true, "timeout_ms": 60000,
	})
	m.SetCommandTimeoutSource(func() time.Duration { return time.Hour })
	short := startDetachedCommand(t, h, m, map[string]any{
		"command": commandSleeper(), "run_in_background": true, "timeout_ms": 90,
	})
	m.Wait(t.Context(), []string{first.ID, next.ID, short.ID}, 15)
	for j, want := range map[*jobs.Job]jobs.Status{
		first: jobs.Done, next: jobs.TimedOut, short: jobs.TimedOut,
	} {
		if receipt, ok := j.Receipt(); !ok || receipt.Status != want {
			t.Errorf("job %q: got %v, want %v", j.ID, receipt.Status, want)
		}
	}
	if d := h.m.commandTimeout(commandSessionArgs{}); d != time.Millisecond {
		t.Fatalf("foreground deadline was changed to %v", d)
	}
}

func TestCommandSessionBackgroundAdmission(t *testing.T) {
	h := newCommandHarness(t)
	m := jobs.NewManager(nil)
	defer m.Close()
	ctx := jobs.WithManager(t.Context(), m)
	valid := json.RawMessage(`{"command":"exit 0","run_in_background":true}`)
	check := WithCommandLaunchCheck(ctx, func(string, string, bool) error { return errors.New("denied") })
	for _, tc := range []struct {
		ctx context.Context
		raw json.RawMessage
	}{
		{t.Context(), valid}, {check, valid},
		{ctx, json.RawMessage(`{"command":"exit 0","run_in_background":true,"workdir":".."}`)},
		{ctx, json.RawMessage(`{"command":"exit 0","run_in_background":true,"yield_time_ms":0}`)},
		{ctx, json.RawMessage(`{"command":"exit 0","run_in_background":true,"sandbox_permissions":"elevated"}`)},
		{ctx, json.RawMessage(`{"command":"exit 0","Run_In_Background":true}`)},
	} {
		if _, err := h.tools["exec_command"].Execute(tc.ctx, tc.raw); err == nil {
			t.Fatal("invalid launch accepted")
		}
	}
	m.Reset()
	if _, err := h.tools["exec_command"].Execute(ctx, valid); err == nil || len(m.Details()) != 0 {
		t.Fatal("stale job admission")
	}
}

func TestCommandSessionBackgroundQuotaShared(t *testing.T) {
	h := newCommandHarness(t)
	m := jobs.NewManager(nil)
	defer m.Close()
	for range commandRunningLimit {
		startDetachedCommand(t, h, m, map[string]any{"command": commandSleeper(), "run_in_background": true})
	}
	if _, err := h.call(jobs.WithManager(t.Context(), m), "exec_command", map[string]any{"command": "exit 0"}); err == nil || !strings.Contains(err.Error(), "too many running") {
		t.Fatalf("foreground bypassed shared quota: %v", err)
	}
	h.m.Reset()
	if len(h.m.sessions) != 0 {
		t.Fatal("reset retained reservations")
	}
}
