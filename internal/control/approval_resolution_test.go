package control

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
)

func TestApprovalResolutionAfterConcurrentReplay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		events := make(chan event.Event, 4)
		replaying := make(chan struct{})
		release := make(chan struct{})
		first := true
		c := New(Options{Sink: event.FuncSink(func(e event.Event) {
			switch e.Kind {
			case event.ApprovalRequest:
				if !first {
					close(replaying)
					<-release
				}
				first = false
			case event.ApprovalResolved:
			default:
				return
			}
			events <- e
		})})
		go func() {
			allow, _, err := c.requestApproval(t.Context(), "multi_edit", "synthetic")
			if err != nil || !allow {
				t.Errorf("allow = %v, err = %v", allow, err)
			}
		}()
		request := <-events
		go c.ReplayPendingPrompts()
		<-replaying
		c.SetToolApprovalMode(ToolApprovalYolo)
		synctest.Wait()
		if len(events) != 0 {
			t.Error("resolution overtook an in-flight approval replay")
		}
		close(release)
		replay, resolved := <-events, <-events
		if replay.Kind != event.ApprovalRequest || replay.Approval != request.Approval ||
			resolved.Kind != event.ApprovalResolved || resolved.Approval.ID != request.Approval.ID {
			t.Fatal("expected the replay first and its matching resolution last")
		}
	})
}

func TestApprovalResolutionFollowsWaitNotMode(t *testing.T) {
	for _, tc := range []struct {
		name, tool, mode string
		drain, cancel    bool
	}{
		{"ask-fallback", "multi_edit", ToolApprovalAsk, false, false},
		{"auto-fallback", "multi_edit", ToolApprovalAuto, true, false},
		{"auto-explicit", "bash", ToolApprovalAuto, false, false},
		{"yolo-explicit", "bash", ToolApprovalYolo, true, false},
		{"ask-edit", "automation_edit", ToolApprovalAsk, false, false},
		{"auto-edit", "automation_edit", ToolApprovalAuto, false, false},
		{"yolo-edit", "automation_edit", ToolApprovalYolo, false, false},
		{"ask-plan", planApprovalTool, ToolApprovalAsk, false, false},
		{"auto-plan", planApprovalTool, ToolApprovalAuto, false, false},
		{"yolo-plan", planApprovalTool, ToolApprovalYolo, false, false},
		{"cancel", "automation_edit", ToolApprovalYolo, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			events := make(chan event.Event, 8)
			c := New(Options{
				Policy: permission.New("ask", nil, []string{"bash(synthetic*)"}, nil),
				Sink: event.FuncSink(func(e event.Event) {
					if e.Kind == event.ApprovalRequest || e.Kind == event.ApprovalResolved {
						events <- e
					}
				}),
			})
			done := make(chan error, 1)
			go func() {
				allow, _, err := c.requestApproval(ctx, tc.tool, "synthetic data")
				if allow != tc.drain {
					t.Errorf("allow = %v, want %v", allow, tc.drain)
				}
				done <- err
			}()
			var request event.Event
			select {
			case request = <-events:
			case <-ctx.Done():
				t.Fatal("missing request")
			}
			id := request.Approval.ID
			if request.Kind != event.ApprovalRequest || id == "" || request.Approval.Tool != tc.tool {
				t.Fatalf("unexpected request: %+v", request.Approval)
			}
			c.Approve("wrong-id", true, true, true)
			c.SetToolApprovalMode(tc.mode)
			c.SetToolApprovalMode(tc.mode) // A tab reactivation reapplies the same mode.
			if !tc.drain {
				c.ReplayPendingPrompts()
				select {
				case replay := <-events:
					if replay.Kind != event.ApprovalRequest || replay.Approval != request.Approval {
						t.Fatalf("expected the same pending request, got %v %+v", replay.Kind, replay.Approval)
					}
				default:
					t.Fatal("missing replay of pending approval")
				}
				if tc.cancel {
					cancel()
				} else {
					c.Approve(id, false, false, false)
				}
			}
			select {
			case err := <-done:
				if tc.cancel && !errors.Is(err, context.Canceled) || !tc.cancel && err != nil {
					t.Fatalf("requestApproval: %v", err)
				}
			case <-time.After(4 * time.Second):
				t.Fatal("approval remained stuck")
			}
			c.Approve(id, true, false, false)
			c.ReplayPendingPrompts()
			close(events)
			resolved, ok := <-events
			if !ok || resolved.Kind != event.ApprovalResolved || resolved.Approval != (event.Approval{ID: id}) {
				t.Fatalf("expected ID-only resolution %q, got %v %+v", id, resolved.Kind, resolved.Approval)
			}
			if extra, ok := <-events; ok {
				t.Fatalf("duplicate event: %v %+v", extra.Kind, extra.Approval)
			}
		})
	}
}
