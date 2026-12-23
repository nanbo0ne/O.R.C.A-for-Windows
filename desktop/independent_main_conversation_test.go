package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/boot"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func mainConversationFixture(t *testing.T) (*App, *libraryProbe) {
	t.Helper()
	a, p := libraryFixture(t)
	// Build synchronously, without a Wails event loop.
	a.ctx = nil
	return a, p
}

func mainConversationTab(t *testing.T, a *App, id string) *WorkspaceTab {
	t.Helper()
	tab := a.tabByID(id)
	if tab == nil || tab.ID != id || !tab.Ready || tab.Ctrl == nil || tab.StartupErr != "" {
		t.Fatalf("no ready controller for %q", id)
	}
	return tab
}

// Only the broker and the main topic's own history reader are privileged here.
// Ordinary conversation_search / conversation_history_read have separate policy.
func mainConversationTools() []string {
	return []string{
		"conversation_dispatch", "conversation_read", "conversation_list", "conversation_create",
		"conversation_wait", "conversation_cancel", "conversation_status", "automation_history",
	}
}

func checkMainConversationTurn(t *testing.T, p *libraryProbe, tab *WorkspaceTab, main bool, indexMarker string) {
	t.Helper()
	c := tab.Ctrl
	if (currentTabPromptMode(tab) == promptModeOrca) != main || c.ToolApprovalMode() != control.ToolApprovalAsk {
		t.Fatalf("wrong role or unexpected approval grant for %q", tab.ID)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.RunTurn(ctx, "synthetic conversation boundary check"); err != nil {
		t.Fatal(err)
	}
	r := p.next(t)
	if r.ConversationID == "" || r.ConversationID != c.SessionIdentity() {
		t.Fatal("provider request not bound to the submitting controller")
	}
	if main {
		for _, name := range []string{"conversation_dispatch", "conversation_read"} {
			if !slices.Contains(c.ToolNames(), name) {
				t.Errorf("main controller missing %s", name)
			}
		}
	} else {
		for _, name := range mainConversationTools() {
			if slices.Contains(c.ToolNames(), name) || libraryHas(r, name) {
				t.Errorf("ordinary tab %q exposed %s", tab.ID, name)
			}
		}
	}
	indexed := slices.ContainsFunc(r.Messages, func(m provider.Message) bool {
		return strings.Contains(m.Content, indexMarker)
	})
	if indexed != main {
		t.Errorf("tab %q received synthetic cross-conversation index = %t, want %t", tab.ID, indexed, main)
	}
}

func TestIndependentMainConversationRouting(t *testing.T) {
	a, p := mainConversationFixture(t)
	meta, err := a.OpenAutomationTab("")
	if err != nil {
		t.Fatal(err)
	}
	main := mainConversationTab(t, a, meta.ID)
	if main.ReadOnly || main.Scope != scopeAutomation || main.TopicID == "" || main.TopicID != automationMainTopicID() {
		t.Fatal("main tab is not the writable canonical topic")
	}
	const marker = "synthetic-index-7ae21"
	if _, err := a.CreateTopic("global", "", marker); err != nil {
		t.Fatal(err)
	}
	ordinary, err := a.EnsureBlankTab("global", "")
	if err != nil {
		t.Fatal(err)
	}
	tab := mainConversationTab(t, a, ordinary.ID)
	if tab.TopicID == main.TopicID || sameHistoryPath(tab.WorkspaceRoot, main.WorkspaceRoot) ||
		tab.Ctrl.SessionIdentity() == main.Ctrl.SessionIdentity() {
		t.Fatal("new independent conversation reused the main identity")
	}
	if err := a.SetConversationModeForTab(tab.ID, promptModeOrca); err == nil {
		t.Fatal("ordinary mode switch accepted the control role")
	}
	// The foreground is ordinary; the background main must keep its own binding.
	checkMainConversationTurn(t, p, main, true, marker)
	for _, mode := range []string{promptModeAssistant, promptModeCoding} {
		if !productSupportsPromptMode(mode) {
			continue
		}
		if err := a.SetConversationModeForTab(tab.ID, mode); err != nil {
			t.Fatal(err)
		}
		if currentTabPromptMode(tab) != mode {
			t.Fatalf("failed to enter %s", mode)
		}
		checkMainConversationTurn(t, p, tab, false, marker)
	}
	again, err := a.OpenAutomationTab(main.TopicID)
	if err != nil || again.ID != main.ID || a.activeTab() != main {
		t.Fatalf("opening main failed to reuse its owner: %v", err)
	}
	if _, err := a.conversationBroker.Read(main.TopicID, main.TopicID, 1); err == nil {
		t.Fatal("broker accepted main as its own read target")
	}
	if _, err := a.conversationBroker.Dispatch(main.ID, main.TopicID, main.TopicID, "synthetic"); err == nil {
		t.Fatal("broker accepted main as its own dispatch target")
	}
}

func restoreMainConversationState(t *testing.T, a *App, state desktopTabsFile) {
	t.Helper()
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(desktopConfigDir(), tabsFileName), raw, 0600); err != nil {
		t.Fatal(err)
	}
	a.restoreOrBuildTabs()
}

func TestIndependentMainConversationLegacyRestore(t *testing.T) {
	a, p := mainConversationFixture(t)
	main, err := a.ensureAutomationMainTopic()
	if err != nil {
		t.Fatal(err)
	}
	const marker = "synthetic-restore-index-5c12"
	if _, err := a.CreateTopic("global", "", marker); err != nil {
		t.Fatal(err)
	}
	legacy := newTopicID()
	projects := loadProjectsFile()
	projects.AutomationTopics = append(projects.AutomationTopics, legacy)
	if err := saveProjectsFile(projects); err != nil {
		t.Fatal(err)
	}
	// Stale automation location and mode flags must not confer broker access.
	restoreMainConversationState(t, a, desktopTabsFile{ActiveTab: "legacy", Tabs: []desktopTabEntry{
		{ID: "main", Scope: scopeAutomation, TopicID: main.ID, PromptMode: promptModeCoding},
		{ID: "legacy", Scope: scopeAutomation, TopicID: legacy, PromptMode: promptModeOrca},
		{ID: "project", Scope: "project", WorkspaceRoot: t.TempDir(), TopicID: newTopicID(), PromptMode: promptModeOrca},
	}})
	owner := mainConversationTab(t, a, "main")
	old := mainConversationTab(t, a, "legacy")
	if owner.TopicID != main.ID || owner.Scope != scopeAutomation || owner.ReadOnly ||
		old.TopicID != legacy || old.Scope != "global" || !sameHistoryPath(old.WorkspaceRoot, independentWorkspaceRoot(legacy)) {
		t.Fatal("startup failed to separate migrated automation from main")
	}
	redirect, err := a.OpenAutomationTab(legacy)
	if err != nil || redirect.ID != old.ID {
		t.Fatalf("stale automation link did not resolve to migrated tab: %v", err)
	}
	checkMainConversationTurn(t, p, old, false, marker)
	checkMainConversationTurn(t, p, mainConversationTab(t, a, "project"), false, marker)
	checkMainConversationTurn(t, p, owner, true, marker)
}

func TestIndependentMainConversationDuplicateRestore(t *testing.T) {
	a, _ := mainConversationFixture(t)
	main, err := a.ensureAutomationMainTopic()
	if err != nil {
		t.Fatal(err)
	}
	root := automationWorkspaceRoot()
	segment := func(name string) string {
		t.Helper()
		path := filepath.Join(desktopSessionDir(root), name+".jsonl")
		session := agent.NewSession("system")
		session.Add(provider.Message{Role: provider.RoleUser, Content: "synthetic-" + name})
		if err := session.Save(path); err != nil {
			t.Fatal(err)
		}
		if err := agent.SaveBranchMetaPreserveUpdated(path, agent.BranchMeta{
			ID: agent.BranchID(path), Scope: scopeAutomation, WorkspaceRoot: root, TopicID: main.ID,
			TopicTitle: automationMainTopicTitle, CreatedAt: time.Now(), UpdatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		return path
	}
	first, second := segment("first"), segment("second")
	restoreMainConversationState(t, a, desktopTabsFile{ActiveTab: "second", Tabs: []desktopTabEntry{
		{ID: "first", Scope: scopeAutomation, TopicID: main.ID, SessionPath: first, Goal: "first-goal"},
		{ID: "second", Scope: scopeAutomation, TopicID: " " + main.ID + " ", SessionPath: second},
	}})
	var owners []string
	for _, tab := range a.tabs {
		if tab.Ctrl != nil && slices.Contains(tab.Ctrl.ToolNames(), "conversation_dispatch") {
			owners = append(owners, tab.ID)
		}
	}
	if len(owners) != 1 {
		t.Fatalf("restored %d dispatch owners for one main topic", len(owners))
	}
	owner := mainConversationTab(t, a, owners[0])
	if owner.TopicID != main.ID || owner.Scope != scopeAutomation || owner.ReadOnly || a.activeTab() != owner {
		t.Fatal("restored selection no longer points at the canonical owner")
	}
	if owner.ID != "second" || !sameHistoryPath(owner.Ctrl.SessionPath(), second) || len(loadTabsFile().Tabs) != 1 {
		t.Fatal("restore did not retain the selected pin as the sole active tab")
	}
	if rows, err := a.PreviewSession(first); err != nil || len(rows) == 0 || !sameHistoryPath(owner.Ctrl.SessionPath(), second) {
		t.Fatalf("inactive segment no longer available for read-only preview: %v", err)
	}
	backups, err := filepath.Glob(filepath.Join(desktopConfigDir(), tabsFileName+".pre-single-orca-*.bak"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected a single recovery snapshot: %v", err)
	}
	var saved desktopTabsFile
	body, err := os.ReadFile(backups[0])
	if err != nil || json.Unmarshal(body, &saved) != nil || len(saved.Tabs) != 2 ||
		saved.Tabs[0].Goal != "first-goal" || saved.Tabs[0].SessionPath != first || saved.Tabs[1].SessionPath != second {
		t.Fatal("recovery snapshot lost duplicate tab data")
	}
}

func TestIndependentMainConversationBlankEntry(t *testing.T) {
	a, _ := mainConversationFixture(t)
	main, err := a.CreateTopic(scopeAutomation, "", "")
	if err != nil {
		t.Fatal(err)
	}
	// Exercise the public blank-tab path before a reusable main tab exists.
	meta, err := a.EnsureBlankTab(scopeAutomation, "")
	if err == nil && meta.TopicID != main.ID {
		tab := mainConversationTab(t, a, meta.ID)
		t.Errorf("blank entry created a second control topic (writable=%t dispatch=%t)",
			!tab.ReadOnly, slices.Contains(tab.Ctrl.ToolNames(), "conversation_dispatch"))
	}
	if topics := loadProjectsFile().AutomationTopics; !slices.Equal(topics, []string{main.ID}) {
		t.Error("blank entry changed the canonical automation topic set")
	}
}

func TestIndependentMainConversationConcurrentOpen(t *testing.T) {
	a, _ := mainConversationFixture(t)
	type result struct {
		meta TabMeta
		err  error
	}
	const callers = 8
	results := make(chan result, callers)
	start := make(chan struct{})
	for i := range callers {
		go func() {
			<-start
			var r result
			if i%2 == 0 {
				r.meta, r.err = a.EnsureBlankTab(scopeAutomation, "")
			} else {
				r.meta, r.err = a.OpenAutomationTab("")
			}
			results <- r
		}()
	}
	close(start)
	var owner string
	for range callers {
		r := <-results
		if owner == "" {
			owner = r.meta.ID
		}
		if r.err != nil || r.meta.ID != owner || r.meta.Scope != scopeAutomation {
			t.Errorf("concurrent open did not reuse main: %v", r.err)
		}
	}
	tab := mainConversationTab(t, a, owner)
	if len(a.tabs) != 1 || tab.TopicID != automationMainTopicID() || !slices.Contains(tab.Ctrl.ToolNames(), "conversation_dispatch") {
		t.Fatal("concurrent opens did not yield exactly one live main controller")
	}
}

func TestIndependentMainConversationRestrictedControllers(t *testing.T) {
	a, _ := mainConversationFixture(t)
	main, err := a.ensureAutomationMainTopic()
	if err != nil {
		t.Fatal(err)
	}
	for _, tab := range []*WorkspaceTab{
		{ID: "viewer", TopicID: main.ID, WorkspaceRoot: automationWorkspaceRoot(), ReadOnly: true},
		{ID: "stale", TopicID: newTopicID(), WorkspaceRoot: automationWorkspaceRoot()},
		{ID: "wrong-root", TopicID: main.ID, WorkspaceRoot: t.TempDir()},
	} {
		grant := true
		tab.Scope, tab.automationAccessOverride = scopeAutomation, &grant
		a.tabs[tab.ID] = tab
		built, err := a.prepareTabController(tab, boot.Options{Model: "fake/synthetic", SessionDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		a.mu.Lock()
		built.installLocked(tab)
		a.mu.Unlock()
		if !tab.ReadOnly || tab.Ctrl.ToolApprovalMode() != control.ToolApprovalAsk {
			t.Errorf("%s acquired write or trusted access", tab.ID)
		}
		for _, name := range mainConversationTools() {
			if slices.Contains(tab.Ctrl.ToolNames(), name) {
				t.Errorf("%s inherited %s", tab.ID, name)
			}
		}
	}
}

func TestIndependentMainConversationDelegation(t *testing.T) {
	a, _ := mainConversationFixture(t)
	meta, err := a.OpenAutomationTab("")
	if err != nil {
		t.Fatal(err)
	}
	parent := tool.NewRegistry()
	for _, entry := range a.conversationBroker.Tools(meta.ID, meta.TopicID) {
		parent.Add(entry)
	}
	parent.Add(automationHistoryTool{topicID: meta.TopicID})
	for role, child := range map[string]*tool.Registry{
		"task":    agent.FilterRegistry(parent, nil, agent.SubagentMetaTools()...),
		"skill":   agent.FilterRegistry(parent, mainConversationTools(), agent.SubagentMetaTools()...),
		"planner": agent.PlannerToolRegistry(parent),
	} {
		if inherited := child.Names(); len(inherited) != 0 {
			t.Errorf("%s inherited parent-bound tools: %v", role, inherited)
		}
	}
}
