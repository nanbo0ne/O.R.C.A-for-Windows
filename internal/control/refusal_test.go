package control

import (
	"encoding/json"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
)

func TestAutomationUnavailableIsNotAUserRefusal(t *testing.T) {
	actual, observations := 0, 0
	var c *Controller
	sink := event.FuncSink(func(e event.Event) {
		if e.Kind == event.ApprovalRequest {
			actual++
			c.Approve(e.Approval.ID, false, false, false)
		}
	})
	c = New(Options{Sink: sink})
	ctx := permission.WithUserRefusalObserver(t.Context(), func() { observations++ })
	op := json.RawMessage(`{"command":"fixture probe"}`)
	g := permission.NewGate(permission.New("ask", nil, nil, nil), gateApprover{c})
	c.SetTrustedAutomationAccess(false)
	if ok, _, err := g.Check(ctx, "exec_command", op, false); ok || err != nil || actual != 0 || observations != 0 {
		t.Fatalf("disabled access: %v %v requests=%d refusals=%d", ok, err, actual, observations)
	}
	c = New(Options{Sink: sink})
	g.Approver = gateApprover{c}
	if ok, _, err := g.Check(ctx, "exec_command", op, false); ok || err != nil || actual != 1 || observations != 1 {
		t.Fatalf("live refusal: %v %v requests=%d refusals=%d", ok, err, actual, observations)
	}
}
