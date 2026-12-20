package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
)

func TestApprovalResolvedWireOnlyCarriesID(t *testing.T) {
	e := event.Event{Kind: event.ApprovalResolved, Approval: event.Approval{
		ID: "id-1", Tool: "private-tool", Subject: "private-subject",
	}}
	w := toWireTab(e, "target")
	data, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["kind"] != "approval_resolved" || fields["approvalId"] != "id-1" || fields["tabId"] != "target" ||
		fields["approval"] != nil || strings.Contains(string(data), "private-") {
		t.Fatalf("unexpected approval resolution: %s", data)
	}
}

func TestApprovalResolvedBrokerRoutesToOwner(t *testing.T) {
	app := &App{tabs: map[string]*WorkspaceTab{}}
	b := NewConversationBroker(app)
	var received []event.Event
	for _, id := range []string{"a", "b"} {
		ctrl := control.New(control.Options{})
		app.tabs[id] = &WorkspaceTab{ID: id, Ctrl: ctrl, Ready: true}
		source := "source-" + id
		b.tasks[id] = &DispatchTask{ID: id, Status: "running", sourceTabID: source, targetTabID: id, targetCtrl: ctrl}
		b.RegisterSourceSink(source, event.FuncSink(func(e event.Event) {
			if e.Kind == event.ApprovalResolved {
				if e.Approval.ID != "id-"+id {
					t.Errorf("wrong source: %s received %q", source, e.Approval.ID)
				}
				received = append(received, e)
			}
		}))
		b.Observe(id, ctrl, event.Event{Kind: event.ApprovalRequest, Approval: event.Approval{ID: "id-" + id}})
	}
	a := event.Event{Kind: event.ApprovalResolved, Approval: event.Approval{ID: "id-a"}}
	b.Observe("a", app.tabs["b"].Ctrl, a)
	b.Observe("b", app.tabs["b"].Ctrl, a)
	if len(received) != 0 || len(b.pendingApprovals) != 2 {
		t.Fatal("wrong controller or task removed an approval")
	}
	b.Observe("a", app.tabs["a"].Ctrl, a)
	if len(received) != 1 || len(b.pendingApprovals) != 1 || b.pendingApprovals["id-b"].id != "id-b" {
		t.Fatal("automatic resolution did not retire only A")
	}
	// A manual reply removes the broker entry before the controller returns.
	b.ApproveForSource("source-b", "id-b", false, false, false)
	if len(b.pendingApprovals) != 0 {
		t.Fatal("manual reply was not accepted")
	}
	b.Observe("b", app.tabs["b"].Ctrl, event.Event{Kind: event.ApprovalResolved, Approval: event.Approval{ID: "id-b"}})
	if len(received) != 2 || received[1].Approval.ID != "id-b" {
		t.Fatal("manual resolution did not reach B")
	}
}
