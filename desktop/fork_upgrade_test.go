package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/checkpoint"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

func TestForkUpgradeInstalledController(t *testing.T) {
	a, probe := mainConversationFixture(t)
	main, err := a.OpenAutomationTab("")
	if err != nil {
		t.Fatal(err)
	}
	parent := mainConversationTab(t, a, main.ID)
	ctrl := parent.Ctrl
	ctrl.SetTrustedAutomationAccess(true)
	for _, input := range []string{"synthetic before fork", "synthetic after fork"} {
		if err := ctrl.RunTurn(t.Context(), input); err != nil {
			t.Fatal(err)
		}
		probe.next(t)
	}
	original := ctrl.History()
	originalID, originalPath := ctrl.SessionIdentity(), ctrl.SessionPath()
	meta, err := a.Fork(1)
	if err != nil {
		t.Fatal(err)
	}
	child := mainConversationTab(t, a, meta.ID)
	if child.ReadOnly || child.Scope != "global" || child.Ctrl.SessionIdentity() == originalID ||
		child.Ctrl.SessionPath() == originalPath || child.Ctrl.ToolApprovalMode() != control.ToolApprovalAsk {
		t.Fatal("installed a privileged, read-only or shared controller")
	}
	got := child.Ctrl.History()
	if len(got) != 3 || got[1].Role != provider.RoleUser || !strings.Contains(got[1].Content, "synthetic before fork") ||
		systemPromptFrom(got) == systemPromptFrom(original) {
		t.Fatal("incorrect prefix or automation persona survived boot")
	}
	checkMainConversationTurn(t, probe, child, false, "synthetic-not-in-fork-index")
	if ctrl.SessionIdentity() != originalID || ctrl.SessionPath() != originalPath ||
		len(ctrl.History()) != len(original) || !ctrl.AutoApproveTools() {
		t.Fatal("continuing the fork changed the parent")
	}
	if err := child.Ctrl.Snapshot(); err != nil {
		t.Fatal(err)
	}
	reopened := &App{tabs: map[string]*WorkspaceTab{}, readyHook: func() {}, sessionGate: newSessionExecutionGate()}
	reopened.conversationBroker = NewConversationBroker(reopened)
	reopened.restoreOrBuildTabs()
	for _, tab := range reopened.tabs {
		if tab.Ctrl != nil {
			t.Cleanup(tab.Ctrl.Close)
		}
	}
	resumed := mainConversationTab(t, reopened, meta.ID)
	if reopened.activeTabID != meta.ID || resumed.ReadOnly || resumed.Scope != "global" ||
		resumed.Ctrl.SessionIdentity() != child.Ctrl.SessionIdentity() || resumed.Ctrl.SessionPath() != child.Ctrl.SessionPath() ||
		len(resumed.Ctrl.History()) != len(child.Ctrl.History()) || systemPromptFrom(resumed.Ctrl.History()) == systemPromptFrom(original) {
		t.Fatal("desktop restart lost fork identity, role or continuation")
	}
	checkMainConversationTurn(t, probe, resumed, false, "synthetic-not-in-fork-index")
}

func TestForkUpgradeCheckpointMismatch(t *testing.T) {
	a, _ := mainConversationFixture(t)
	main, err := a.OpenAutomationTab("")
	if err != nil {
		t.Fatal(err)
	}
	parent := mainConversationTab(t, a, main.ID)
	path := parent.Ctrl.SessionPath()
	cp := checkpoint.New(strings.TrimSuffix(path, ".jsonl")+".ckpt", parent.WorkspaceRoot)
	cp.Begin(0, "synthetic", 1)
	s := agent.NewSession("synthetic host")
	s.Add(provider.Message{Role: provider.RoleUser, Content: "excluded"})
	parent.Ctrl.Resume(s, path)
	cp.Begin(0, "stale", 2, 1)
	for _, turn := range []int{0, 1} {
		if _, err := a.Fork(turn); err == nil {
			t.Fatal("accepted stale or missing boundary")
		}
	}
	if a.activeTabID != main.ID || len(a.tabs) != 1 || len(loadProjectsFile().GlobalTopics) != 0 {
		t.Fatal("failed fork published a tab or topic")
	}
	if sessions, err := agent.ListSessions(filepath.Dir(path)); err != nil || len(sessions) != 0 {
		t.Fatalf("failed fork wrote a transcript: %v", err)
	}
}
