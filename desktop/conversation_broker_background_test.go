package main

import (
	"context"
	"testing"
)

func brokerColdTarget(t *testing.T, app *App, scope string) ConversationCatalogEntry {
	t.Helper()
	root := ""
	if scope == "project" {
		root = t.TempDir()
	}
	if _, err := app.CreateTopic(scope, root, "Cold fixture"); err != nil {
		t.Fatal(err)
	}
	entries := app.conversationBroker.Catalog("source")
	if len(entries) != 1 || entries[0].Scope != scope {
		t.Fatalf("unexpected synthetic catalog: %+v", entries)
	}
	return entries[0]
}

func TestConversationBrokerBackgroundKeepsBrowser(t *testing.T) {
	for _, scope := range []string{"project", "global"} {
		t.Run(scope, func(t *testing.T) {
			app, _ := libraryFixture(t)
			app.ctx = nil // Synchronous build; no Wails event loop.
			s, host, page := browserFixture(t)
			app.browser = s
			front := &WorkspaceTab{ID: "owner", TopicID: "front", Scope: "project", WorkspaceRoot: t.TempDir()}
			app.tabs[front.ID] = front
			app.activeTabID = front.ID
			saveWorkspace(front.WorkspaceRoot)
			view := BrowserViewport{TabID: page, Visible: true, Width: 640, Height: 480, Scale: 1}
			if err := s.present(context.Background(), front.ID, view); err != nil {
				t.Fatal(err)
			}
			// Leave a synthetic prompt pending; a transient owner switch invalidates it.
			pending := s.command(context.Background(), front.ID, BrowserCommand{Op: "clear", TabID: page})
			if pending.Approval == nil {
				t.Fatal("missing synthetic browser approval")
			}
			entry := brokerColdTarget(t, app, scope)
			var activeAtReady string
			app.readyHook = func() { activeAtReady = loadTabsFile().ActiveTab }
			tab, err := app.ensureBrokerTargetTab(entry)
			if err != nil {
				t.Fatal(err)
			}
			if !entry.target.matches(tab) || !tab.Ready || tab.Ctrl == nil {
				t.Fatal("background target did not build")
			}
			if activeAtReady != front.ID || app.activeTabID != front.ID || loadTabsFile().ActiveTab != front.ID {
				t.Errorf("broker changed focus: at ready=%q, final=%q", activeAtReady, app.activeTabID)
			}
			if got := loadWorkspace(); got != front.WorkspaceRoot {
				t.Errorf("broker changed remembered workspace to %q", got)
			}
			s.mu.Lock()
			owner := s.owners[front.ID]
			visible := s.shownOwner == front.ID && !owner.background && owner.viewport.Visible
			s.mu.Unlock()
			host.mu.Lock()
			presented := host.view.Visible && host.view.TabID == page
			host.mu.Unlock()
			prompt := s.state(front.ID).Approval
			if !visible || !presented || prompt == nil || prompt.ID != pending.Approval.ID {
				t.Error("broker hid the current page or invalidated its pending approval")
			}

			// A subsequent user click must still activate the same loaded tab.
			var meta TabMeta
			if scope == "project" {
				meta, err = app.OpenProjectTab(entry.WorkspaceRoot, tab.TopicID)
			} else {
				meta, err = app.OpenGlobalTab(tab.TopicID)
			}
			if err != nil || !meta.Active || meta.ID != tab.ID || app.activeTabID != tab.ID || len(app.tabs) != 2 {
				t.Fatalf("explicit open did not activate the existing target: %+v, %v", meta, err)
			}
			if scope == "project" && loadWorkspace() != tab.WorkspaceRoot {
				t.Error("explicit open did not remember the selected project")
			}
		})
	}
}

func TestConversationBrokerBackgroundKeepsNewSelection(t *testing.T) {
	for _, scope := range []string{"project", "global"} {
		t.Run(scope, func(t *testing.T) {
			app, _ := libraryFixture(t)
			app.ctx = nil
			entry := brokerColdTarget(t, app, scope)
			for _, id := range []string{"original", "chosen"} {
				app.tabs[id] = &WorkspaceTab{ID: id, TopicID: id, Scope: "project", WorkspaceRoot: t.TempDir()}
			}
			app.activeTabID = "original"
			// The synchronous ready callback runs inside the cold open, before
			// the broker gets control back. Model a user selection in that window.
			app.readyHook = func() {
				if err := app.SetActiveTab("chosen"); err != nil {
					t.Error(err)
				}
			}
			target, err := app.ensureBrokerTargetTab(entry)
			if err != nil {
				t.Fatal(err)
			}
			if app.activeTabID != "chosen" || loadTabsFile().ActiveTab != "chosen" {
				t.Fatalf("broker restored an obsolete selection: %q", app.activeTabID)
			}
			if again, err := app.ensureBrokerTargetTab(entry); err != nil || again != target || app.activeTabID != "chosen" {
				t.Fatalf("warm target changed focus or identity: %v", err)
			}
		})
	}
}

func TestConversationBrokerBackgroundWithoutActiveTab(t *testing.T) {
	for _, scope := range []string{"project", "global"} {
		t.Run(scope, func(t *testing.T) {
			app, _ := libraryFixture(t)
			app.ctx = nil
			entry := brokerColdTarget(t, app, scope)
			target, err := app.ensureBrokerTargetTab(entry)
			if err != nil {
				t.Fatal(err)
			}
			saved := loadTabsFile()
			if len(saved.Tabs) != 1 || saved.Tabs[0].ID != target.ID || saved.ActiveTab != "" || app.activeTabID != "" {
				t.Fatal("background open should persist its tab without selecting it")
			}

			// A user-initiated cold open must still select and persist the new tab.
			topic, err := app.CreateTopic(scope, entry.WorkspaceRoot, "Manual fixture")
			if err != nil {
				t.Fatal(err)
			}
			var meta TabMeta
			if scope == "project" {
				meta, err = app.OpenProjectTab(entry.WorkspaceRoot, topic.ID)
			} else {
				meta, err = app.OpenGlobalTab(topic.ID)
			}
			if err != nil || !meta.Ready || !meta.Active || meta.ID == target.ID || meta.TopicID != topic.ID ||
				app.activeTabID != meta.ID || loadTabsFile().ActiveTab != meta.ID || len(app.tabs) != 2 {
				t.Fatalf("user cold open did not select its own tab: %+v, %v", meta, err)
			}
		})
	}
}
