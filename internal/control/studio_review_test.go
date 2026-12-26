package control

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func TestStudioReviewResumeAdmissionWindow(t *testing.T) {
	h, cmd := controlledBackground(t, 1, nil)
	entered, proceed := make(chan struct{}), make(chan struct{})
	lease := h.c.turnLease
	h.c.turnLease = func(ctx context.Context, path string) (func(), error) {
		if h.admissions.Load() == 1 {
			close(entered)
			select {
			case <-proceed:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return lease(ctx, path)
	}
	h.c.Send("start")
	h.await(t, TurnOutcomeBackground)
	close(cmd.gates[0])
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("resume never requested the lease")
	}
	state := h.c.TurnStatus()
	if !state.Running || !errors.Is(h.c.RunTurn(t.Context(), "probe"), ErrTurnRunning) {
		t.Fatal("expected a busy controller during resume admission")
	}
	if err := h.c.SteerDisplay("guide", "guide", state.TurnID, "q"); err == nil {
		t.Fatal("executor not ready but guidance was acknowledged")
	}
	// Desktop's normal path calls this void API after taking submitMu.
	h.c.SubmitDisplay("queued request", "queued request")
	close(proceed)
	h.await(t, event.TurnOutcomeSuccess)
	for _, msg := range h.c.History() {
		if msg.Role == provider.RoleUser && strings.Contains(msg.Content, "queued request") {
			return
		}
	}
	t.Errorf("SubmitDisplay returned without receipt or recorded input; requests=%d", h.p.CallCount())
}

func TestStudioReviewSupersededTimeout(t *testing.T) {
	h, cmd := controlledBackground(t, 1, context.DeadlineExceeded)
	h.p.SetScript(auditCall("long"), testutil.Turn{Text: "second"}, testutil.Turn{Text: "third"})
	h.c.Send("start")
	h.await(t, TurnOutcomeBackground)
	id := h.c.BackgroundJobs()[0].ID
	h.c.Send("independent request")
	h.await(t, event.TurnOutcomeSuccess)
	close(cmd.gates[0])
	if r := h.m.Wait(t.Context(), []string{id}, 3); len(r) != 1 || r[0].Status != jobs.TimedOut {
		t.Fatal("timeout fixture did not finish")
	}
	h.c.onJobChange()
	if h.admissions.Load() != 0 || h.p.CallCount() != 2 {
		t.Fatal("superseded turn woke automatically")
	}
	// No stale wake or raw output. The next manual request in the same
	// conversation should still learn the terminal status of this job.
	h.c.Send("what happened to the command?")
	h.await(t, event.TurnOutcomeSuccess)
	for _, m := range h.p.LastRequest().Messages {
		if strings.Contains(m.Content, id) && strings.Contains(m.Content, string(jobs.TimedOut)) {
			return
		}
	}
	t.Error("third request has no timeout receipt for the superseded job")
}

func TestStudioReviewAnswerBeforeYield(t *testing.T) {
	reg := tool.NewRegistry()
	agent.RegisterInteractiveTools(reg)
	cmd := &controlledJob{gates: []chan struct{}{make(chan struct{})}}
	reg.Add(cmd)
	h := newBackgroundHarness(t, reg, []provider.ToolCall{
		{ID: "question", Name: "request_user_input_async", Arguments: optionalArgs},
		auditCall("long").ToolCalls[0],
	}, false)
	h.c.executor.SetAsker(h.c)
	next := h.c.sink
	answered := false
	h.c.sink = event.FuncSink(func(e event.Event) {
		next.Emit(e)
		if e.Kind == event.AskRequest && e.Ask.Async {
			h.c.AnswerQuestion(e.Ask.ID, []event.AskAnswer{{QuestionID: "q1", Selected: []string{"Detailed"}}})
			answered = true
		}
	})
	h.c.Send("ask and start independent work")
	h.await(t, TurnOutcomeBackground)
	if !answered {
		t.Fatal("no live question to answer")
	}
	close(cmd.gates[0])
	h.await(t, event.TurnOutcomeSuccess)
	got := 0
	for _, m := range h.p.LastRequest().Messages {
		if m.Role == provider.RoleUser && strings.Contains(m.Content, "Detailed") {
			got++
		}
	}
	if got != 1 {
		t.Errorf("answer delivered %d times after background yield, want once", got)
	}
}
