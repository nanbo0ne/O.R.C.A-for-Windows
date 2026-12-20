package control

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

type editGateResult struct {
	allow bool
	err   error
}

func editApprovalController(t *testing.T) (*Controller, <-chan event.Approval) {
	t.Helper()
	prompts := make(chan event.Approval, 4)
	c := New(Options{
		Policy: permission.New("ask", []string{"automation_edit"}, nil, nil),
		Sink: event.FuncSink(func(e event.Event) {
			if e.Kind == event.ApprovalRequest {
				prompts <- e.Approval
			}
		}),
		OnRemember: func(rule string) RememberResult {
			t.Errorf("unexpected persistent grant: %q", rule)
			return RememberResult{}
		},
	})
	c.granted["automation_edit"] = true // Legacy bare grants cannot authorize an edit.
	return c, prompts
}

func checkEditGate(ctx context.Context, c *Controller) <-chan editGateResult {
	done := make(chan editGateResult, 1)
	gate := c.newInteractiveGate()
	go func() {
		args := json.RawMessage(`{"id":"automation-1","revision":"` + strings.Repeat("a", 64) + `","label":"Synthetic"}`)
		ok, _, err := gate.Check(ctx, "automation_edit", args, false)
		done <- editGateResult{ok, err}
	}()
	return done
}

func expectEditPrompt(t *testing.T, ctx context.Context, prompts <-chan event.Approval, done <-chan editGateResult) string {
	t.Helper()
	select {
	case p := <-prompts:
		if p.Tool != "automation_edit" || p.ID == "" || !strings.Contains(p.Subject, "Synthetic") {
			t.Fatalf("unexpected approval: %+v", p)
		}
		return p.ID
	case result := <-done:
		t.Fatalf("edit finished without a prompt: %+v", result)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	return ""
}

func expectEditDecision(t *testing.T, ctx context.Context, done <-chan editGateResult, allow bool) {
	t.Helper()
	select {
	case result := <-done:
		if result.err != nil || result.allow != allow {
			t.Fatalf("edit result %+v, want allow=%t", result, allow)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestAutomationEditControllerAlwaysAsks(t *testing.T) {
	for mode, configure := range map[string]func(*Controller){
		"auto":          func(c *Controller) { c.SetToolApprovalMode(ToolApprovalAuto) },
		"full":          func(c *Controller) { c.SetToolApprovalMode(ToolApprovalYolo) },
		"trusted":       func(c *Controller) { c.SetTrustedAutomationAccess(true) },
		"approved plan": func(c *Controller) { c.approvedPlanAutoApproveTools = true },
	} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			c, prompts := editApprovalController(t)
			configure(c)
			for _, allow := range []bool{true, false} {
				done := checkEditGate(ctx, c)
				id := expectEditPrompt(t, ctx, prompts, done)
				c.Approve(id, allow, true, true)
				expectEditDecision(t, ctx, done, allow)
			}
			if len(c.granted) != 1 || !c.granted["automation_edit"] {
				t.Fatalf("edit changed the session grants: %v", c.granted)
			}
		})
	}
}

func TestAutomationEditControllerModeChangeWhileQueued(t *testing.T) {
	for _, mode := range []string{ToolApprovalAuto, ToolApprovalYolo, "trusted"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			c, prompts := editApprovalController(t)
			first := checkEditGate(ctx, c)
			id := expectEditPrompt(t, ctx, prompts, first)

			// The first prompt holds promptMu. Wait until the second request
			// has passed the initial bypass check before changing modes.
			queued := make(chan struct{})
			second := checkEditGate(provider.WithTaskHumanWait(ctx, func() func() {
				close(queued)
				return func() {}
			}), c)
			select {
			case <-queued:
			case r := <-second:
				t.Fatalf("queued edit bypassed approval: %+v", r)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			ordinary := make(chan approvalReply, 1)
			c.mu.Lock()
			c.approvals["ordinary"] = pendingApproval{tool: "ordinary", autoDrain: true, reply: ordinary}
			c.mu.Unlock()
			if mode == "trusted" {
				c.SetTrustedAutomationAccess(true)
			} else {
				c.SetToolApprovalMode(mode)
			}
			select {
			case r := <-ordinary:
				if !r.allow {
					t.Fatal("ordinary auto-approval was denied")
				}
			default:
				t.Fatal("ordinary auto-approval was not drained")
			}
			c.mu.Lock()
			_, pending := c.approvals[id]
			c.mu.Unlock()
			if !pending {
				t.Fatal("mode change drained a pending edit")
			}
			c.Approve(id, false, false, false)
			expectEditDecision(t, ctx, first, false)
			next := expectEditPrompt(t, ctx, prompts, second)
			c.Approve(next, false, false, false)
			expectEditDecision(t, ctx, second, false)
		})
	}
}

func TestAutomationEditControllerDisabledAccess(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c, prompts := editApprovalController(t)
	c.SetTrustedAutomationAccess(false)
	expectEditDecision(t, ctx, checkEditGate(ctx, c), false)
	if len(prompts) != 0 {
		t.Fatal("disabled automation access should deny without a prompt")
	}
}
