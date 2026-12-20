//go:build windows

package browserhost

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestScriptDialogPolicy(t *testing.T) {
	for code, want := range map[int32]string{0: "alert", 1: "confirm", 2: "prompt", 3: "beforeunload", -1: "unknown", 99: "unknown"} {
		if got := scriptDialogKind(code, nil); got != want {
			t.Errorf("kind %d: got %q, want %q", code, got, want)
		}
	}
	if got := scriptDialogKind(0, errors.New("GetKind failed")); got != "unknown" {
		t.Fatalf("failed GetKind was treated as %s", got)
	}
}

func TestNativeEventSourceLeaseAndGesture(t *testing.T) {
	tab := &nativeTab{id: "tab", document: "d1", generation: 7}
	const target = "https://fixture.invalid/"
	if _, ok := tab.popup(target, false); ok {
		t.Fatal("script-only popup routed to manual mode")
	}
	if e, ok := tab.popup(target, true); !ok || !e.UserInitiated || e.TaskID != "" {
		t.Fatalf("native manual gesture lost: %+v", e)
	}
	ctx, cancel := context.WithCancel(WithTaskID(context.Background(), "first"))
	tab.bindAction(ctx)
	cancel()
	// Focus and pointer cleanup do not retire the document's provenance.
	tab.pointer.lease = "second"
	for _, gesture := range []bool{true, false} {
		e, ok := tab.popup(target, gesture)
		if !ok || e.UserInitiated != gesture || e.TaskID != "first" || e.Generation != 7 || e.DocumentID != "d1" {
			t.Fatalf("cancelled source lost: %+v", e)
		}
	}
	if e := tab.inputEvent(""); e.TaskID != "second" {
		t.Fatalf("focus should interrupt the current lease: %+v", e)
	}
	tab.pointer.lease = ""
	tab.bindAction(context.Background())
	if _, ok := tab.popup(target, true); ok {
		t.Fatal("legacy unscoped synthetic action became a manual popup")
	}
}

func TestNativeEventSourceManualRecovery(t *testing.T) {
	root, stop := context.WithCancel(context.Background())
	defer stop()
	op, cancel := context.WithCancel(WithTaskID(root, "old"))
	tab := &nativeTab{id: "t", document: "doc"}
	tab.bindAction(op)
	cancel()
	check := func(gesture bool, want string) {
		t.Helper()
		if e, ok := tab.popup("about:blank", gesture); !ok || e.TaskID != want {
			t.Fatalf("gesture %v: got %+v, want task %q", gesture, e, want)
		}
	}
	record := func(when time.Time) {
		if tab.manualRecoveryAllowed() {
			tab.source.gesture = &manualGesture{until: when.Add(gestureWindow), address: "about:blank", popup: true}
		}
	}
	record(time.Now())
	check(true, "old") // an expired operation is not an expired task
	stop()
	record(time.Now().Add(-2 * gestureWindow))
	check(true, "old")
	record(time.Now())
	check(false, "old")
	check(true, "old")
	tab.pointer.lease = "next"
	record(time.Now())
	tab.pointer.lease = ""
	check(true, "old")
	record(time.Now())
	check(true, "")
	check(true, "old") // no residual grant to a later script
	record(time.Now())
	tab.bindAction(WithTaskID(context.Background(), "next"))
	check(true, "next")
}

func TestNativeEventSourceURLMatching(t *testing.T) {
	const target = "https://fixture.invalid/Foo%20bar?q=1"
	if !sameNavigationURL("https://FIXTURE.invalid:443/Foo bar?q=1", target) {
		t.Fatal("WebView2 canonicalization lost the task")
	}
	for _, other := range []string{
		"https://fixture.invalid/foo%20bar?q=1",
		"https://fixture.invalid/Foo%20bar?q=2",
		"https://fixture.invalid:444/Foo%20bar?q=1",
		"https://other.invalid/Foo%20bar?q=1",
	} {
		if sameNavigationURL(other, target) {
			t.Errorf("matched an unrelated request: %s", other)
		}
	}
}

func TestNativeEventSourceOverlappingNavigations(t *testing.T) {
	tab := &nativeTab{id: "tab", document: "original"}
	tab.bindAction(WithTaskID(context.Background(), "old"))
	send := func(id, address string) {
		t.Helper()
		if err := tab.requestNavigation(WithTaskID(context.Background(), id), address, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	send("A", "https://a.invalid")
	send("B", "https://b.invalid/new")
	first, ok := tab.navigationOwner(11, "https://a.invalid/", false, false)
	if !ok || first.taskID != "A" {
		t.Fatalf("first dispatch was overwritten: %+v", first)
	}
	tab.navigationID, tab.source.navigation = 11, first
	tab.source.previousDocument, tab.document = tab.document, "navigating"
	if e, ok := tab.popup("about:blank", true); !ok || e.TaskID != "old" || e.DocumentID != "original" {
		t.Fatalf("uncommitted document laundered old popup: %+v", e)
	}
	if owner, ok := tab.navigationOwner(11, "https://b.invalid/new", true, false); !ok || owner != first {
		t.Fatalf("redirect consumed B's pending intent: %+v", owner)
	}
	second, ok := tab.navigationOwner(12, "https://b.invalid/new", false, false)
	if !ok || second.taskID != "B" {
		t.Fatalf("second dispatch lost: %+v", second)
	}
	tab.navigationID, tab.source.navigation = 12, second
	if _, ok := tab.navigationOwner(11, "https://old.invalid/", true, true); ok {
		t.Fatal("superseded redirect was allowed to run the current guard")
	}
	tab.commitNavigation(11)
	if tab.source.page.taskID != "old" {
		t.Fatal("late commit replaced live document")
	}
	tab.commitNavigation(12)
	if tab.source.page != second {
		t.Fatal("current commit did not adopt B")
	}
	if err := tab.requestNavigation(context.Background(), "https://failed.invalid", func() error { return context.Canceled }); err == nil {
		t.Fatal("failed dispatch reported success")
	}
	if owner, _ := tab.navigationOwner(13, "https://failed.invalid", false, false); owner != second {
		t.Fatal("failed manual dispatch retired the last task")
	}
}

func TestNativeEventSourceDialogFloodAndFault(t *testing.T) {
	tab := &nativeTab{id: "tab", document: "doc", generation: 9}
	tab.bindAction(WithTaskID(context.Background(), "old"))
	var safety nativeEventSafety
	events := make(chan Event, 4)
	for i := 0; i < 1000; i++ {
		safety.enqueue(events, tab, tab.event("dialog"))
	}
	if safety.check(tab) != nil || len(events) != 2 || !safety.enqueue(events, tab, tab.event("blocked")) {
		t.Fatal("dialog flood consumed capacity needed for critical events")
	}
	safety.enqueue(events, tab, tab.event("popup"))
	if safety.enqueue(events, tab, tab.event("user-input")) {
		t.Fatal("critical event unexpectedly fit")
	}
	tab.bindAction(WithTaskID(context.Background(), "next"))
	var fault Event
	safety.flush(func(e Event) { fault = e })
	if fault.Kind != "error" || fault.TaskID != "old" || fault.DocumentID != "doc" || fault.Generation != 9 {
		t.Fatalf("overflow lost its source: %+v", fault)
	}
}

func TestNativeEventSourceSnapshotsBeforeDelivery(t *testing.T) {
	h := New(func(Event) {})
	tab := &nativeTab{id: "tab", document: "d1", generation: 3}
	h.tabs[tab.id] = tab
	tab.bindAction(WithTaskID(context.Background(), "first"))
	upload := &nativeUpload{source: tab.event("upload"), data: Upload{TabID: tab.id, ID: "up"}}
	download := &nativeTransfer{source: tab.event("download"), data: Download{TabID: tab.id, ID: "down"}}
	for _, kind := range []string{"blocked", "error", "user-input", "popup", "dialog"} {
		h.event(tab, tab.event(kind))
	}
	tab.bindAction(WithTaskID(context.Background(), "second"))
	tab.generation++
	tab.document = "d2"
	if !h.publishUpload(upload) || !h.publishTransfer(download) {
		t.Fatal("transfer notification lost")
	}
	h.tabs[tab.id] = &nativeTab{id: tab.id}
	h.event(tab, tab.event("blocked"))
	if len(h.events) != 7 {
		t.Fatalf("expected 7 snapshots and no detached callback, got %d", len(h.events))
	}
	for len(h.events) > 0 {
		e := <-h.events
		if e.TaskID != "first" || e.DocumentID != "d1" || e.Generation != 3 {
			t.Fatalf("event relabelled at delivery: %+v", e)
		}
	}
}
