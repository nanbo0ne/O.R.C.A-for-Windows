//go:build windows

package browserhost

import (
	"context"
	"testing"
)

func TestDocumentGateApprovalAndRedirectIdentity(t *testing.T) {
	const from = "https://site.invalid/go"
	const to = "https://other.invalid/form"
	owner := eventOwner{taskID: "A", automated: true}
	g := &documentGate{ready: true, root: "main"}
	request := func(id, parent, address string) pausedDocument {
		p := pausedDocument{FrameID: "main", ResourceType: "Document", RequestID: id, RedirectedRequestID: parent}
		p.Request.URL = address
		return p
	}
	g.navigation(1, eventOwner{}, from, false, true)
	g.arm(owner)
	if g.allow(request("early", "", from)) {
		t.Fatal("reused a manual decision for the first AI request")
	}
	g.navigation(2, owner, from, false, true)
	g.arm(eventOwner{taskID: "another", automated: true})
	if g.allow(request("superseded", "", from)) {
		t.Fatal("another task inherited an unused permission")
	}
	g.navigation(2, owner, from+"#fragment", false, true)
	if g.allow(request("other", "", to)) {
		t.Fatal("matched a different address")
	}
	if !g.allow(request("a", "", from)) || g.allow(request("replay", "", from)) {
		t.Fatal("initial permission was not single-use")
	}
	g.navigation(2, owner, to, true, false)
	if g.allow(request("blocked", "a", to)) {
		t.Fatal("followed denied redirect")
	}

	g.navigation(3, eventOwner{taskID: "B", automated: true}, from, false, true)
	if !g.allow(request("b", "", from)) {
		t.Fatal("next task could not navigate")
	}
	g.navigation(3, eventOwner{taskID: "B", automated: true}, to, true, true)
	if g.allow(request("late", "a", to)) || g.allow(request("unrelated", "", to)) {
		t.Fatal("old request borrowed approval for a matching URI")
	}
	if !g.allow(request("b-redirect", "b", to)) {
		t.Fatal("legitimate redirect lost approval")
	}
}

func TestDocumentGateCancellationAndFrames(t *testing.T) {
	root, stop := context.WithCancel(context.Background())
	defer stop()
	task := WithTaskID(root, "A")
	op, expire := context.WithCancel(task)
	defer expire()
	owner := ownerFromContext(op)
	g := &documentGate{ready: true, root: "root"}
	p := pausedDocument{ResourceType: "Document", FrameID: "root", RequestID: "one"}
	p.Request.URL = "https://fixture.invalid/form"
	g.navigation(7, owner, p.Request.URL, false, true)
	expire()
	if !g.allow(p) {
		t.Fatal("ending the individual operation cancelled an active task")
	}
	g.navigation(7, owner, p.Request.URL, true, true)
	stop()
	p.RequestID, p.RedirectedRequestID = "two", "one"
	if g.allow(p) {
		t.Fatal("cancelled task sent a previously approved redirect")
	}
	p.FrameID = "child"
	if !g.allow(p) {
		t.Fatal("iframe inherited top-level cancellation")
	}
	p.FrameID = "root"
	for _, kind := range []string{"Image", "Script", "Stylesheet", "Fetch", "XHR"} {
		p.ResourceType = kind
		if !g.allow(p) {
			t.Fatalf("interfered with %s", kind)
		}
	}
	p.ResourceType = "Document"
	g.navigation(8, eventOwner{}, p.Request.URL, false, true)
	p.RedirectedRequestID = ""
	if !g.allow(p) {
		t.Fatal("manual navigation after cancellation was blocked")
	}
	g.navigation(9, eventOwner{taskID: "new", automated: true}, p.Request.URL, false, true)
	p.FrameID = ""
	if g.allow(p) {
		t.Fatal("no frame identity")
	}
	p.FrameID = "root"
	g.ready = false
	if g.allow(p) {
		t.Fatal("renderer failure left an active authorization")
	}
}
