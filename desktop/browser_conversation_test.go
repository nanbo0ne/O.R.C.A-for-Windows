package main

import (
	"context"
	"errors"
	"testing"
)

func TestBrowserPagesKeepAnOtherwiseEmptyProjectConversation(t *testing.T) {
	s, _, _ := browserFixture(t)
	root := t.TempDir()
	tab := &WorkspaceTab{ID: "draft", draft: true, TopicID: "no-messages", Scope: "project", WorkspaceRoot: root}
	app := &App{browser: s}
	if !app.blankTabMatchesTargetLocked(tab, "project", root) {
		t.Fatal("genuinely blank project conversation must still be reusable")
	}
	key := browserStorageKey(tab.ID, tab.TopicID, tab.Scope, root)
	if err := s.register(tab.ID, browserProfileKey(key, tab.Scope, root), key); err != nil {
		t.Fatal(err)
	}
	if st := s.command(context.Background(), tab.ID, BrowserCommand{Op: "new"}); st.Error != "" {
		t.Fatal(st.Error)
	}
	if app.blankTabMatchesTargetLocked(tab, "project", root) {
		t.Fatal("browser work must not be reused by New Session")
	}
	s.closeOwner(tab.ID)
	if !s.topicHasPages("", tab.TopicID, "project", root) {
		t.Fatal("indexed topic lost its browser-only work")
	}
	if s.topicHasPages("", "unrelated", "project", root) || s.topicHasPages("", tab.TopicID, "project", t.TempDir()) {
		t.Fatal("browser metadata leaked to another topic or project")
	}
}

func TestBrowserNewDoesNotWakeRestoredOrForeignTabs(t *testing.T) {
	s, b, first := browserFixture(t)
	ctx := context.Background()
	if err := s.register("other", "project-b"); err != nil {
		t.Fatal(err)
	}
	if got := s.command(ctx, "other", BrowserCommand{Op: "new", TabID: first}); got.Error != errBrowserOwner.Error() || len(got.Tabs) != 0 {
		t.Fatalf("foreign new: %+v", got)
	}
	if err := s.present(ctx, "other", BrowserViewport{}); err != nil {
		t.Fatal("cleanup on an empty owner", err)
	}
	if err := b.Close(ctx, first); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.tabs[first].created = false
	epoch := s.tabs[first].epoch
	s.mu.Unlock()
	st := s.command(ctx, "owner", BrowserCommand{Op: "new", TabID: first})
	if st.Error != "" || len(st.Tabs) != 2 || !st.PageReady {
		t.Fatal(st)
	}
	if _, woke := b.tabs[first]; woke || epoch != s.tabs[first].epoch {
		t.Fatal("new issued an unsolicited navigation or invalidated unrelated page")
	}
	view := BrowserViewport{TabID: first, Width: 420, Height: 400, Scale: 1, Visible: true}
	if err := s.present(ctx, "owner", view); !errors.Is(err, errBrowserOwner) {
		t.Fatal("a stale resize must not present a different tab", err)
	}
	view.TabID = st.ActiveTabID
	if err := s.present(ctx, "owner", view); err != nil {
		t.Fatal(err)
	}
	st = s.command(ctx, "owner", BrowserCommand{Op: "close", TabID: view.TabID})
	if st.Error != "" || st.ActiveTabID != first || b.view.TabID != first || !st.PageReady || b.tabs[first].URL != "https://example.test/page" {
		t.Fatalf("visible adjacent tab was not restored: %+v", st)
	}
}

func TestBrowserAdjacentCloseAndTaskErrorsPreservePage(t *testing.T) {
	s, _, first := browserFixture(t)
	ctx := context.Background()
	for range 3 {
		if st := s.command(ctx, "owner", BrowserCommand{Op: "new"}); st.Error != "" {
			t.Fatal(st)
		}
	}
	tabs := s.state("owner").Tabs
	s.command(ctx, "owner", BrowserCommand{Op: "select", TabID: tabs[1].ID})
	if st := s.command(ctx, "owner", BrowserCommand{Op: "close", TabID: tabs[1].ID}); st.ActiveTabID != tabs[2].ID {
		t.Fatalf("close should select right neighbor: %+v", st)
	}
	if st := s.command(ctx, "owner", BrowserCommand{Op: "close", TabID: first}); st.ActiveTabID != tabs[2].ID {
		t.Fatal("closing a background tab stole selection")
	}
	st := s.command(ctx, "owner", BrowserCommand{Op: "navigate", Value: "javascript:bad()"})
	if st.Error == "" || !st.PageReady {
		t.Fatal("bad address hid the current page")
	}
	s.mu.Lock()
	s.tabs[st.ActiveTabID].Tab.Error = "navigation failed"
	s.mu.Unlock()
	if s.state("owner").PageReady {
		t.Fatal("real page error marked ready")
	}
}

func TestBrowserSwitchToConversationWithoutPanel(t *testing.T) {
	s, b, id := browserFixture(t)
	ctx := context.Background()
	app := &App{browser: s, activeTabID: "owner"}
	v := BrowserViewport{TabID: id, Width: 300, Height: 280, Scale: 1, Visible: true}
	if err := s.present(ctx, "owner", v); err != nil {
		t.Fatal(err)
	}
	approval := s.command(ctx, "owner", BrowserCommand{Op: "clear", TabID: id}).Approval
	if approval == nil {
		t.Fatal("missing clear consent")
	}
	app.mu.Lock()
	app.setActiveTabLocked("next")
	app.mu.Unlock()
	// Flush the asynchronous hide without relying on a timing window.
	s.hideBackground("owner")
	if err := s.present(ctx, "owner", v); !errors.Is(err, errBrowserOwner) {
		t.Fatal("late present revived the previous page")
	}
	b.mu.Lock()
	shown := b.view.Visible
	b.mu.Unlock()
	if shown || s.state("owner").Approval != nil {
		t.Fatal("tab change left a native window or pending clear dialog")
	}
	if r := app.BrowserCommand("owner", BrowserCommand{Op: "close", TabID: id}); r.Error != errBrowserOwner.Error() {
		t.Fatal("stale toolbar mutation accepted")
	}
	app.mu.Lock()
	app.setActiveTabLocked("owner")
	app.mu.Unlock()
	st := s.command(ctx, "owner", BrowserCommand{Op: "approve", ApprovalID: approval.ID, Allow: true})
	if st.Error == "" || st.ActiveTabID != id || !st.PageReady {
		t.Fatal("stale consent cleared the original page")
	}
	if err := s.present(ctx, "owner", v); err != nil {
		t.Fatal("failed to restore original page", err)
	}
}
