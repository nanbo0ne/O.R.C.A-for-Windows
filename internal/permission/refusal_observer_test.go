package permission

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

func TestUserRefusalObserver(t *testing.T) {
	for _, tool := range []string{"exec_command", "bash", "host_command"} {
		t.Run(tool, func(t *testing.T) {
			seen := 0
			ctx := WithUserRefusalObserver(t.Context(), func() { seen++ })
			args := commandApprovalArgs(tool, "probe fixture")
			g := NewGate(New("ask", nil, nil, nil), rejectingApprover{})
			if ok, reason, err := g.Check(ctx, tool, args, false); ok || reason == "" || err != nil || seen != 1 {
				t.Fatalf("refusal: %v %q %v notifications=%d", ok, reason, err, seen)
			}
			g.Policy = New("allow", nil, nil, nil)
			g.AutoReviewer = &fakeAutoReviewer{allow: false}
			if ok, _, err := g.Check(ctx, tool, args, false); ok || err != nil || seen != 2 {
				t.Fatalf("refusal after escalation: %v %v notifications=%d", ok, err, seen)
			}
			g.Approver = &stubApprover{allow: true}
			if ok, _, err := g.Check(ctx, tool, args, false); !ok || err != nil || seen != 2 {
				t.Fatalf("approval: %v %v notifications=%d", ok, err, seen)
			}
			g.Approver = rejectingApprover{}
			g.Check(t.Context(), tool, args, false)
			g.Check(WithUserRefusalObserver(ctx, nil), tool, args, false)
			if seen != 2 {
				t.Fatal("observer leaked to another check")
			}
		})
	}
}

type canceledRefusal struct{ cancel context.CancelFunc }

func (a canceledRefusal) Approve(context.Context, string, string, json.RawMessage) (bool, bool, error) {
	a.cancel()
	return false, false, nil
}

func TestUserRefusalObserverExcludesNonUserDecisions(t *testing.T) {
	ctx := WithUserRefusalObserver(t.Context(), func() { t.Error("non-user decision reported as refusal") })
	ask := New("ask", nil, nil, nil)
	failure := errors.New("synthetic approval error")
	unavailable := &stubApprover{err: fmt.Errorf("invalidated: %w", ErrApprovalUnavailable)}
	for _, tc := range []struct {
		name string
		gate *Gate
		tool string
		raw  string
		err  error
	}{
		{"rule", NewGate(New("allow", nil, nil, []string{"bash"}), rejectingApprover{}), "bash", `{"command":"probe"}`, nil},
		{"invalid", NewGate(ask, rejectingApprover{}), "exec_command", `{"command":"probe","shell":"unknown"}`, nil},
		{"missing", NewGate(ask, rejectingApprover{}), "bash", `{"description":"probe"}`, nil},
		{"headless", NewGate(New("allow", nil, []string{"host_command"}, nil), nil), "host_command", `{"command":"probe"}`, nil},
		{"disabled", NewGate(ask, unavailable), "bash", `{"command":"probe"}`, nil},
		{"stale delegation", NewGate(ask, unavailable), "task", `{"prompt":"synthetic"}`, nil},
		{"failed", NewGate(ask, &stubApprover{err: failure}), "bash", `{"command":"probe"}`, failure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if ok, reason, err := tc.gate.Check(ctx, tc.tool, json.RawMessage(tc.raw), false); ok || reason == "" || !errors.Is(err, tc.err) {
				t.Fatalf("allow=%v reason=%q err=%v", ok, reason, err)
			}
		})
	}
	canceled, cancel := context.WithCancel(ctx)
	defer cancel()
	if ok, _, err := NewGate(ask, canceledRefusal{cancel}).Check(canceled, "bash", commandApprovalArgs("bash", "probe"), false); ok || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled while waiting: %v %v", ok, err)
	}
	if ok, _, err := NewGate(ask, rejectingApprover{}).Check(canceled, "host_command", commandApprovalArgs("host_command", "probe"), false); ok || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled approval: %v %v", ok, err)
	}
}
