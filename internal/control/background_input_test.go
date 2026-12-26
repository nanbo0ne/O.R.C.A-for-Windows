package control

import (
	"context"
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

func TestBackgroundInputAcrossYields(t *testing.T) {
	reg := tool.NewRegistry()
	agent.RegisterInteractiveTools(reg)
	cmd := &controlledJob{gates: []chan struct{}{make(chan struct{}), make(chan struct{})}}
	reg.Add(cmd)
	h := newBackgroundHarness(t, reg, nil, true)
	h.c.executor.SetAsker(h.c)
	ask := provider.ToolCall{ID: "style", Name: "request_user_input_async", Arguments: optionalArgs}
	h.p.SetScript(
		testutil.Turn{ToolCalls: []provider.ToolCall{ask}},
		auditCall("first"),
		testutil.Turn{ToolCalls: []provider.ToolCall{ask, auditCall("second").ToolCalls[0]}},
		testutil.Turn{Text: "finished"},
	)
	next := h.c.sink
	choice := "Brief"
	h.c.sink = event.FuncSink(func(e event.Event) {
		next.Emit(e)
		if e.Kind != event.AskRequest || !e.Ask.Async {
			return
		}
		ans := []event.AskAnswer{{QuestionID: "q1", Selected: []string{choice}}}
		h.c.AnswerQuestion(e.Ask.ID, ans)
		h.c.AnswerQuestion(e.Ask.ID, ans)
		if choice == "Detailed" && !h.c.SteerRunning("additional note") {
			t.Error("active controller rejected guidance")
		}
		choice = "Detailed"
	})
	h.c.Send("synthetic request")
	h.await(t, TurnOutcomeBackground)
	close(cmd.gates[0])
	h.await(t, TurnOutcomeBackground)
	parked, err := agent.LoadSession(h.c.SessionPath())
	if err != nil {
		t.Fatal(err)
	}
	close(cmd.gates[1])
	h.await(t, event.TurnOutcomeSuccess)
	for _, messages := range [][]provider.Message{parked.Snapshot(), h.p.LastRequest().Messages} {
		var guidance []string
		for _, m := range messages {
			if text, ok := agent.SteerDisplayText(m.Content); ok && m.Role == provider.RoleUser {
				guidance = append(guidance, text)
			}
		}
		if len(guidance) != 3 || !strings.Contains(guidance[0], "Brief") ||
			!strings.Contains(guidance[1], "Detailed") || guidance[2] != "additional note" {
			t.Fatalf("lost, repeated or reordered guidance: %q", guidance)
		}
	}
}

func TestBackgroundInputTimeoutOnce(t *testing.T) {
	for _, replace := range []bool{false, true} {
		h, cmd := controlledBackground(t, 1, context.DeadlineExceeded)
		h.p.SetScript(auditCall("slow"), testutil.Turn{Text: "next"}, testutil.Turn{Text: "later"}, testutil.Turn{Text: "end"})
		h.c.Send("start")
		h.await(t, TurnOutcomeBackground)
		id := h.c.BackgroundJobs()[0].ID
		h.c.Send("another request")
		h.await(t, event.TurnOutcomeSuccess)
		close(cmd.gates[0])
		if r := h.m.Wait(t.Context(), []string{id}, 3); len(r) != 1 || r[0].Status != jobs.TimedOut {
			t.Fatal("missing synthetic timeout")
		}
		for range 8 {
			h.c.onJobChange()
		}
		if replace {
			h.c.Resume(agent.NewSession("replacement"), "")
		}
		for i := range 2 {
			h.c.Send("check")
			h.await(t, event.TurnOutcomeSuccess)
			messages := h.p.LastRequest().Messages
			last := messages[len(messages)-1]
			want := 0
			if !replace && i == 0 {
				want = 1
			}
			if strings.Count(last.Content, id+": "+string(jobs.TimedOut)) != want ||
				strings.Contains(last.Content, "synthetic-stdout") || h.admissions.Load() != 0 {
				t.Fatalf("replacement=%v turn=%d unexpected receipt: %q", replace, i, last.Content)
			}
		}
	}
}

func holdBackgroundLease(t *testing.T, script ...testutil.Turn) (*backgroundHarness, chan struct{}) {
	t.Helper()
	h, cmd := controlledBackground(t, 1, nil)
	if len(script) != 0 {
		cmd.gates = append(cmd.gates, make(chan struct{}))
		h.p.SetScript(script...)
	}
	entered, proceed := make(chan struct{}), make(chan struct{})
	lease := h.c.turnLease
	h.c.turnLease = func(ctx context.Context, path string) (func(), error) {
		if h.admissions.Load() > 0 {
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
		t.Fatal("no lease request")
	}
	return h, proceed
}

func TestBackgroundInputSteerDuringLease(t *testing.T) {
	h, proceed := holdBackgroundLease(t)
	if !h.c.SteerRunning("additional note") {
		t.Fatal("guidance redirected into a new submission")
	}
	close(proceed)
	h.await(t, event.TurnOutcomeSuccess)
	count := 0
	for _, m := range h.p.LastRequest().Messages {
		if text, ok := agent.SteerDisplayText(m.Content); ok && text == "additional note" {
			count++
		}
	}
	if count != 1 || h.p.CallCount() != 2 {
		t.Fatalf("guidance count=%d calls=%d", count, h.p.CallCount())
	}
}

func TestBackgroundInputReplacementDuringLease(t *testing.T) {
	h, proceed := holdBackgroundLease(t)
	h.c.SteerRunning("old guidance")
	h.c.SubmitDisplay("old draft", "old request")
	h.c.Resume(agent.NewSession("replacement"), "")
	close(proceed)
	select {
	case e := <-h.done:
		if e.Outcome != event.TurnOutcomeFailed || h.p.CallCount() != 1 || len(h.c.History()) != 1 {
			t.Fatalf("input crossed conversation boundary: outcome=%s calls=%d", e.Outcome, h.p.CallCount())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stale admission did not end")
	}
}

func TestBackgroundInputSubmissionsDuringLease(t *testing.T) {
	h, proceed := holdBackgroundLease(t, auditCall("old"), auditCall("new"), testutil.Turn{Text: "finished"})
	h.c.SubmitDisplay("first display", "first request")
	h.c.SubmitDisplay("last display", "last request")
	close(proceed)
	h.await(t, event.TurnOutcomeSuccess)
	var users []string
	for _, e := range h.c.executor.Session().DisplaySnapshot() {
		if e.Message.Role == provider.RoleUser {
			users = append(users, e.DisplayText)
		}
	}
	if h.p.CallCount() != 3 || strings.Join(users, "|") != "start|first display|last display" {
		t.Fatalf("calls=%d display=%q", h.p.CallCount(), users)
	}
	if details := h.c.BackgroundJobs(); len(details) != 2 || details[1].AutoResume {
		t.Fatal("manual submission did not supersede the intervening background wait")
	}
}
