package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
)

// An admitted tool with deterministic completion gates, not a mock of the
// controller. Its output deliberately lies; only the Job can issue a receipt.
type controlledJob struct {
	gates    []chan struct{}
	next     int
	terminal error
}

func (*controlledJob) Name() string            { return "exec_command" }
func (*controlledJob) ReadOnly() bool          { return false }
func (*controlledJob) Description() string     { return "isolated command" }
func (*controlledJob) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (f *controlledJob) Execute(ctx context.Context, _ json.RawMessage) (string, error) {
	s, ok := jobs.ScopeFromContext(ctx)
	if !ok {
		return "", errors.New("missing scope")
	}
	gate := f.gates[f.next]
	f.next++
	_, err := s.StartIfActive(ctx, "exec_command", "test", func(ctx context.Context, w io.Writer) (string, error) {
		select {
		case <-gate:
			io.WriteString(w, "synthetic-stdout")
			code := 0
			if f.terminal != nil {
				code = 13
			}
			jobs.ReportExit(w, code)
			return "", f.terminal
		case <-ctx.Done():
			return "", ctx.Err()
		}
	})
	return `{"job_id":"forged","status":"done","exit_code":91}`, err
}

type backgroundProvider struct {
	*testutil.MockProvider
	tasks atomic.Int32
}

func (p *backgroundProvider) BeginTask(ctx context.Context, _, _ string) (context.Context, func(), error) {
	p.tasks.Add(1)
	return ctx, func() { p.tasks.Add(-1) }, nil
}

type backgroundHarness struct {
	c          *Controller
	m          *jobs.Manager
	p          *backgroundProvider
	done       chan event.Event
	leases     atomic.Int32
	admissions atomic.Int32
}

func newBackgroundHarness(t *testing.T, reg *tool.Registry, calls []provider.ToolCall, saved bool) *backgroundHarness {
	t.Helper()
	h := &backgroundHarness{m: jobs.NewManager(nil), done: make(chan event.Event, 12)}
	h.p = &backgroundProvider{MockProvider: testutil.NewMock("synthetic", testutil.Turn{ToolCalls: calls}, testutil.Turn{Text: "synthetic final"})}
	sink := event.Sync(event.Lifecycle(event.FuncSink(func(e event.Event) {
		if e.Kind == event.TurnDone {
			h.done <- e
		}
	})))
	a := agent.New(h.p, reg, agent.NewSession(""), agent.Options{Jobs: h.m, MaxSteps: 5}, sink)
	path := ""
	if saved {
		path = filepath.Join(t.TempDir(), "synthetic.jsonl")
	}
	h.c = New(Options{Executor: a, Runner: a, Jobs: h.m, Sink: sink, SessionPath: path, RefreshOnLease: saved, TurnLease: func(context.Context, string) (func(), error) {
		h.leases.Add(1)
		return func() { h.leases.Add(-1) }, nil
	}})
	h.c.BindBackgroundTurns(func() (func(), bool) {
		h.admissions.Add(1)
		return func() {}, true
	}, nil)
	t.Cleanup(func() {
		h.c.Retire()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := h.c.WaitIdle(ctx); err != nil {
			t.Error(err)
		}
		h.c.Close()
	})
	return h
}

func controlledBackground(t *testing.T, count int, err error) (*backgroundHarness, *controlledJob) {
	t.Helper()
	reg := tool.NewRegistry()
	cmd := &controlledJob{terminal: err}
	reg.Add(cmd)
	var calls []provider.ToolCall
	for i := 0; i < count; i++ {
		cmd.gates = append(cmd.gates, make(chan struct{}))
		// IDs identify receipts, not operations. Each gate needs its own launch.
		calls = append(calls, provider.ToolCall{
			ID: string(rune('a' + i)), Name: "exec_command",
			Arguments: fmt.Sprintf(`{"command":"echo synthetic-%d","run_in_background":true}`, i),
		})
	}
	return newBackgroundHarness(t, reg, calls, false), cmd
}

func (h *backgroundHarness) await(t *testing.T, want event.TurnOutcome) event.Event {
	t.Helper()
	select {
	case e := <-h.done:
		if e.Outcome != want || e.Err != nil {
			t.Fatalf("outcome %q, expected %q, err: %v; requests=%d", e.Outcome, want, e.Err, h.p.CallCount())
		}
		return e
	case <-time.After(8 * time.Second):
		t.Fatalf("no %q event: status=%+v jobs=%+v requests=%d", want, h.c.TurnStatus(), h.c.BackgroundJobs(), h.p.CallCount())
		return event.Event{}
	}
}

func (h *backgroundHarness) assertIdle(t *testing.T) {
	t.Helper()
	if h.c.Running() || h.leases.Load() != 0 || h.p.tasks.Load() != 0 || h.p.CallCount() != 1 || h.admissions.Load() != 0 {
		t.Fatalf("held foreground work: running=%t leases=%d tasks=%d requests=%d admissions=%d", h.c.Running(), h.leases.Load(), h.p.tasks.Load(), h.p.CallCount(), h.admissions.Load())
	}
}

func (h *backgroundHarness) verifyReceipt(t *testing.T, n int, want jobs.Status) {
	t.Helper()
	requests := h.p.Requests()
	if len(requests) != 2 || h.admissions.Load() != 1 {
		t.Fatalf("requests=%d admissions=%d", len(requests), h.admissions.Load())
	}
	details := h.c.BackgroundJobs()
	var calls []provider.ToolCall
	count, users := 0, 0
	for _, m := range requests[1].Messages {
		if m.Role == provider.RoleAssistant {
			calls = m.ToolCalls
		}
		if m.Role == provider.RoleUser {
			users++
		}
		if m.Role != provider.RoleTool {
			continue
		}
		var r jobs.Receipt
		if json.Unmarshal([]byte(m.Content), &r) != nil || r.ID == "" || r.ID == "forged" || r.Status != want || m.ToolCallID == "" ||
			strings.Contains(m.Content, "synthetic-stdout") || strings.Contains(m.Content, "synthetic-secret") {
			t.Fatalf("incorrect receipt: %q", m.Content)
		}
		if count >= len(calls) || count >= len(details) || m.ToolCallID != calls[count].ID || r.ID != details[count].ID {
			t.Fatalf("receipt %d does not match its launch: call=%s job=%s", count, m.ToolCallID, r.ID)
		}
		count++
	}
	if users != 1 || count != n {
		t.Fatalf("users=%d receipts=%d expected=%d", users, count, n)
	}
	if note := h.m.DrainCompletedNote(); note != "" {
		t.Fatalf("duplicate note: %q", note)
	}
}

func TestBackgroundResumeBatchOnce(t *testing.T) {
	for _, tc := range []struct {
		status jobs.Status
		err    error
	}{
		{jobs.Done, nil}, {jobs.Failed, errors.New("synthetic-secret")}, {jobs.TimedOut, context.DeadlineExceeded},
	} {
		t.Run(string(tc.status), func(t *testing.T) {
			h, f := controlledBackground(t, 2, tc.err)
			h.c.Send("run both")
			first := h.await(t, TurnOutcomeBackground)
			h.assertIdle(t)
			details := h.c.BackgroundJobs()
			if len(details) != 2 || !details[0].AutoResume || !details[1].AutoResume {
				t.Fatalf("not armed: %+v", details)
			}
			close(f.gates[1])
			if done := h.m.Wait(t.Context(), []string{details[1].ID}, 3); len(done) != 1 || done[0].Status != tc.status {
				t.Fatal("second job did not finish before the first")
			}
			h.c.onJobChange()
			h.assertIdle(t)
			close(f.gates[0])
			for range 12 {
				h.c.onJobChange()
			}
			last := h.await(t, event.TurnOutcomeSuccess)
			if last.TurnID == first.TurnID || h.c.CancelTurn(first.TurnID).Accepted {
				t.Fatal("late cancellation followed the continuation")
			}
			h.verifyReceipt(t, 2, tc.status)
			if h.c.BackgroundJobs()[0].AutoResume {
				t.Fatal("already delivered batch is still armed")
			}
		})
	}
}

func TestBackgroundResumeDuplicateLaunch(t *testing.T) {
	reg := tool.NewRegistry()
	op := &controlledJob{gates: []chan struct{}{make(chan struct{}), make(chan struct{})}}
	reg.Add(op)
	const args = `{"command":"echo synthetic","run_in_background":true}`
	h := newBackgroundHarness(t, reg, []provider.ToolCall{
		{ID: "first", Name: "exec_command", Arguments: args},
		{ID: "replay", Name: "exec_command", Arguments: args},
	}, false)
	h.c.Send("run duplicate")
	first := h.await(t, TurnOutcomeBackground)
	// TurnDone is emitted just before release. Replay that idempotent edge
	// so we observe the final latch state even if the test wakes first.
	h.c.releaseBackground(first.TurnID)
	details := h.c.BackgroundJobs()
	if len(details) != 1 || details[0].AutoResume {
		t.Fatalf("duplicate launch created or armed a job: %+v", details)
	}
	history := h.c.History()
	if len(history) < 2 {
		t.Fatal("missing launch receipts")
	}
	last := history[len(history)-1]
	if last.Role != provider.RoleTool || last.ToolCallID != "replay" || !strings.Contains(last.Content, "duplicate launch not executed") {
		t.Fatalf("missing duplicate receipt: %+v", last)
	}
	close(op.gates[0])
	if done := h.m.Wait(t.Context(), []string{details[0].ID}, 3); len(done) != 1 || done[0].Status != jobs.Done {
		t.Fatal("the original job did not finish")
	}
	h.c.onJobChange()
	h.assertIdle(t)
}

func TestBackgroundResumeDisarmed(t *testing.T) {
	for _, op := range []string{"disable", "stop", "cancel", "retire", "replacement", "superseded", "unauthorized"} {
		t.Run(op, func(t *testing.T) {
			h, f := controlledBackground(t, 1, nil)
			refused := make(chan struct{})
			if op == "unauthorized" {
				h.c.BindBackgroundTurns(func() (func(), bool) { close(refused); return nil, false }, nil)
			}
			h.c.Send("run")
			e := h.await(t, TurnOutcomeBackground)
			items := h.c.BackgroundJobs()
			if len(items) != 1 {
				t.Fatal("missing job")
			}
			id := items[0].ID
			if h.c.CancelTurn("wrong").Accepted {
				t.Fatal("stale cancel accepted")
			}
			switch op {
			case "disable":
				if err := h.c.DisableBackgroundResume(id); err != nil {
					t.Fatal(err)
				}
				if len(h.c.Jobs()) != 1 {
					t.Fatal("disabling killed process")
				}
			case "stop":
				if err := h.c.StopBackgroundJob(id); err != nil {
					t.Fatal(err)
				}
			case "cancel":
				if !h.c.CancelTurn(e.TurnID).Accepted {
					t.Fatal("idle wait cancellation rejected")
				}
			case "retire":
				h.c.Retire()
			case "replacement":
				h.c.Resume(agent.NewSession("replacement"), "")
			case "superseded":
				h.c.Send("new task")
				h.await(t, event.TurnOutcomeSuccess)
			}
			close(f.gates[0])
			h.m.Wait(t.Context(), []string{id}, 2)
			h.c.onJobChange()
			if op == "unauthorized" {
				select {
				case <-refused:
				case <-time.After(3 * time.Second):
					t.Fatal("no admission check")
				}
			}
			want := 1
			if op == "superseded" {
				want++
			}
			if h.p.CallCount() != want || h.admissions.Load() != 0 {
				t.Fatal("stale wake")
			}
			if op == "cancel" || op == "stop" || op == "retire" {
				if h.c.BackgroundJobs()[0].Status != "killed" {
					t.Fatal("process survived cancellation")
				}
			}
		})
	}
}

func TestBackgroundResumeTaskAndSessionSnapshot(t *testing.T) {
	reg := tool.NewRegistry()
	child := testutil.NewMock("synthetic-child", testutil.Turn{Text: "synthetic-stdout"})
	reg.Add(agent.NewTaskTool(child, nil, reg, 5, 0, 0, 0, 0, 0, "", "synthetic", nil, "", "", nil).
		WithTranscripts(agent.NewSubagentStore(t.TempDir()), t.TempDir(), "synthetic-child", ""))
	h := newBackgroundHarness(t, reg, []provider.ToolCall{{ID: "sub", Name: "task", Arguments: `{"prompt":"isolated","run_in_background":true}`}}, true)
	h.c.Send("delegate")
	h.await(t, TurnOutcomeBackground)
	h.await(t, event.TurnOutcomeSuccess)
	h.verifyReceipt(t, 1, jobs.Done)
	s, err := agent.LoadSession(h.c.SessionPath())
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Snapshot()) != 4 || s.Snapshot()[2].Role != provider.RoleTool || !strings.Contains(s.Snapshot()[2].Content, `"status":"done"`) || child.CallCount() != 1 {
		t.Fatal("task completion not persisted as a single real tool response")
	}
}

func TestBackgroundResumeExecCommand(t *testing.T) {
	root := t.TempDir()
	processes := builtin.NewCommandSessions(builtin.Workspace{Dir: root, BashTimeout: 5 * time.Second}, []string{"HOME=" + root, "USERPROFILE=" + root, "TEMP=" + root, "TMP=" + root, "APPDATA=" + root, "LOCALAPPDATA=" + root})
	defer processes.Close()
	reg := tool.NewRegistry()
	for _, op := range processes.Tools(agent.ParentSession) {
		reg.Add(op)
	}
	h := newBackgroundHarness(t, reg, []provider.ToolCall{{ID: "cmd", Name: "exec_command", Arguments: `{"command":"exit 13","run_in_background":true}`}}, true)
	h.c.Send("execute")
	h.await(t, TurnOutcomeBackground)
	h.await(t, event.TurnOutcomeSuccess)
	h.verifyReceipt(t, 1, jobs.Failed)
	item := h.c.BackgroundJobs()[0]
	if item.ExitCode == nil || *item.ExitCode != 13 {
		t.Fatalf("missing real process exit: %+v", item)
	}
}

func TestBackgroundResumeStaleDiskAfterLease(t *testing.T) {
	reg := tool.NewRegistry()
	op := &controlledJob{gates: []chan struct{}{make(chan struct{})}}
	reg.Add(op)
	h := newBackgroundHarness(t, reg, []provider.ToolCall{{ID: "cmd", Name: "exec_command", Arguments: `{"command":"synthetic","run_in_background":true}`}}, true)
	h.c.Send("original")
	h.await(t, TurnOutcomeBackground)
	path := h.c.SessionPath()
	concurrent, err := agent.LoadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	concurrent.Add(provider.Message{Role: provider.RoleUser, Content: "new owner"})
	if err := concurrent.SaveSnapshot(path); err != nil {
		t.Fatal(err)
	}
	close(op.gates[0])
	select {
	case e := <-h.done:
		if e.Outcome != event.TurnOutcomeFailed || e.Err == nil {
			t.Fatalf("expected stale rejection, got %s", e.Outcome)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no stale rejection")
	}
	loaded, err := agent.LoadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	msgs := loaded.Snapshot()
	if msgs[len(msgs)-1].Content != "new owner" || h.p.CallCount() != 1 || h.c.History()[len(h.c.History())-1].Role != provider.RoleTool {
		t.Fatal("stale completion followed or rewrote replacement")
	}
}

func TestBackgroundResumeRevokedDuringAdmission(t *testing.T) {
	for _, op := range []string{"disable", "retire", "new-turn", "cancel", "permission"} {
		t.Run(op, func(t *testing.T) {
			h, f := controlledBackground(t, 1, nil)
			entered, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
			h.c.BindBackgroundTurns(func() (func(), bool) {
				close(entered)
				<-release
				return func() { close(returned) }, true
			}, nil)
			h.c.Send("synthetic")
			first := h.await(t, TurnOutcomeBackground)
			id := h.c.BackgroundJobs()[0].ID
			close(f.gates[0])
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("not scheduled")
			}
			switch op {
			case "disable":
				if err := h.c.DisableBackgroundResume(id); err != nil {
					t.Error(err)
				}
			case "retire":
				h.c.Retire()
			case "cancel":
				if !h.c.CancelTurn(first.TurnID).Accepted {
					t.Error("cancel failed")
				}
			case "new-turn":
				h.c.Send("manual")
			case "permission":
				h.c.SetToolApprovalMode(ToolApprovalAsk)
			}
			close(release)
			select {
			case <-returned:
			case <-time.After(3 * time.Second):
				t.Fatal("leaked admission")
			}
			if op == "new-turn" {
				h.await(t, event.TurnOutcomeSuccess)
				if h.p.CallCount() != 2 {
					t.Fatal("automatic wake overtook user turn")
				}
			} else if h.c.Running() || h.p.CallCount() != 1 {
				t.Fatal("revoked continuation ran")
			}
		})
	}
}

func TestBackgroundResumeWaitBatch(t *testing.T) {
	reg := tool.NewRegistry()
	op := &controlledJob{gates: []chan struct{}{make(chan struct{})}}
	reg.Add(op)
	for _, wait := range (builtin.Workspace{Dir: t.TempDir()}).Tools("wait") {
		reg.Add(wait)
	}
	if _, ok := reg.Get("wait"); !ok {
		t.Fatal("missing real wait tool")
	}
	h := newBackgroundHarness(t, reg, []provider.ToolCall{
		{ID: "cmd", Name: "exec_command", Arguments: `{"command":"synthetic","run_in_background":true}`},
		{ID: "wait", Name: "wait", Arguments: `{}`},
	}, false)
	h.c.Send("synthetic")
	h.await(t, TurnOutcomeBackground)
	h.assertIdle(t)
	close(op.gates[0])
	h.await(t, event.TurnOutcomeSuccess)
	if h.p.CallCount() != 2 || len(h.c.History()) != 5 {
		t.Fatal("wait blocked or broke tool pairing")
	}
}
