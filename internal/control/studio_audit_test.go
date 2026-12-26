package control

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func TestStudioAuditCompletionStorm(t *testing.T) {
	for _, op := range []string{"resume", "stop-one", "cancel-all", "ordinary-turn"} {
		t.Run(op, func(t *testing.T) {
			const n = 6
			h, f := controlledBackground(t, n, nil)
			h.c.Send("audit batch")
			first := h.await(t, TurnOutcomeBackground)
			items := h.c.BackgroundJobs()
			if len(items) != n {
				t.Fatalf("launched %d of %d", len(items), n)
			}
			// Hold job zero until the other workers and repeated notifications
			// have all settled. No provider lease may be parked on this wait.
			var wg sync.WaitGroup
			for i := 1; i < n; i++ {
				wg.Go(func() {
					close(f.gates[i])
					for range 16 {
						h.c.onJobChange()
						_, _ = h.c.BackgroundOutput(items[i].ID)
						_ = h.c.BackgroundJobs()
					}
				})
			}
			switch op {
			case "stop-one":
				if err := h.c.StopBackgroundJob(items[0].ID); err != nil {
					t.Error(err)
				}
			case "cancel-all":
				if !h.c.CancelTurn(first.TurnID).Accepted {
					t.Error("cancel rejected during completion burst")
				}
			case "ordinary-turn":
				h.c.Send("unrelated manual request")
			}
			wg.Wait()
			if op == "ordinary-turn" {
				h.await(t, event.TurnOutcomeSuccess)
				req := h.p.LastRequest()
				if req == nil || len(req.Messages) == 0 || req.Messages[len(req.Messages)-1].Content != "unrelated manual request" {
					t.Fatal("manual turn replaced by continuation")
				}
			} else {
				h.assertIdle(t)
			}
			var ids []string
			for _, item := range items {
				ids = append(ids, item.ID)
			}
			if op == "resume" || op == "ordinary-turn" {
				close(f.gates[0])
			}
			results := h.m.Wait(t.Context(), ids, 3)
			if len(results) != n {
				t.Fatalf("lost results: %d", len(results))
			}
			for i, result := range results {
				if op == "cancel-all" && i != 0 && result.Status == jobs.Killed {
					continue // cancellation may win or lose against earlier exits
				}
				want := jobs.Done
				if i == 0 && (op == "cancel-all" || op == "stop-one") {
					want = jobs.Killed
				}
				if result.Status != want {
					t.Fatalf("job %d: got %s want %s", i, result.Status, want)
				}
			}
			for range 12 {
				wg.Go(h.c.onJobChange)
			}
			wg.Wait()
			switch op {
			case "resume":
				h.await(t, event.TurnOutcomeSuccess)
				h.verifyReceipt(t, n, jobs.Done)
			case "ordinary-turn":
				if h.admissions.Load() != 0 || h.p.CallCount() != 2 || h.c.Running() {
					t.Fatal("old batch woke after manual input")
				}
			default:
				h.assertIdle(t)
			}
			for _, item := range h.c.BackgroundJobs() {
				if item.AutoResume {
					t.Fatal("terminal batch still armed")
				}
			}
		})
	}
}

func auditCall(command string) testutil.Turn {
	return testutil.Turn{ToolCalls: []provider.ToolCall{{
		ID: "reused", Name: "exec_command", Arguments: `{"command":"echo ` + command + `","run_in_background":true}`,
	}}}
}

func TestStudioAuditReusedCallAfterNewInput(t *testing.T) {
	h, f := controlledBackground(t, 2, nil)
	h.p.SetScript(auditCall("old"), auditCall("new"), testutil.Turn{Text: "new answer"})
	h.c.Send("old input")
	first := h.await(t, TurnOutcomeBackground)
	h.c.Send("new input")
	h.await(t, TurnOutcomeBackground)
	items := h.c.BackgroundJobs()
	if len(items) != 2 || items[0].AutoResume || !items[1].AutoResume || h.c.CancelTurn(first.TurnID).Accepted {
		t.Fatal("old turn retained authority")
	}
	close(f.gates[0])
	h.m.Wait(t.Context(), []string{items[0].ID}, 3)
	h.c.onJobChange()
	if h.p.CallCount() != 2 || h.p.tasks.Load() != 0 || h.leases.Load() != 0 || h.admissions.Load() != 0 {
		t.Fatal("unrelated completion caused a wake or retained a task")
	}
	close(f.gates[1])
	h.await(t, event.TurnOutcomeSuccess)
	var got []jobs.Receipt
	for _, msg := range h.p.LastRequest().Messages {
		if msg.Role == provider.RoleTool {
			var r jobs.Receipt
			if err := json.Unmarshal([]byte(msg.Content), &r); err != nil {
				t.Fatal(err)
			}
			got = append(got, r)
		}
	}
	if len(got) != 2 || got[0].ID != items[0].ID || got[0].Status != "started" ||
		got[1].ID != items[1].ID || got[1].Status != jobs.Done || h.p.CallCount() != 3 || h.admissions.Load() != 1 {
		t.Fatalf("incorrect delivery after call ID reuse: %+v", got)
	}
}

func TestStudioAuditRestartWhileWaiting(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Add(&controlledJob{gates: []chan struct{}{make(chan struct{})}})
	old := newBackgroundHarness(t, reg, auditCall("before").ToolCalls, true)
	old.c.Send("before restart")
	old.await(t, TurnOutcomeBackground)
	path := old.c.SessionPath()
	id := old.c.BackgroundJobs()[0].ID
	old.c.Retire()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := old.c.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	saved, err := agent.LoadSession(path)
	if err != nil || len(saved.Snapshot()) != 3 {
		t.Fatalf("missing suspended transcript: %v", err)
	}
	fresh := newBackgroundHarness(t, tool.NewRegistry(), nil, false)
	fresh.p.SetScript(testutil.Turn{Text: "new answer"})
	fresh.c.Resume(saved, path)
	fresh.c.onJobChange()
	if _, err := fresh.c.BackgroundOutput(id); err == nil || len(fresh.c.BackgroundJobs()) != 0 ||
		fresh.c.Running() || fresh.p.CallCount() != 0 || fresh.admissions.Load() != 0 {
		t.Fatal("restart rehydrated a live capability from a started receipt")
	}
	fresh.c.Send("after restart")
	fresh.await(t, event.TurnOutcomeSuccess)
	if fresh.p.CallCount() != 1 || old.p.CallCount() != 1 || old.admissions.Load() != 0 {
		t.Fatal("unexpected wake on either side of restart")
	}
}
