package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/checkpoint"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// Portable QA with no providers exercises persistence even when controller
// startup cannot publish a topic. The source is a synthetic, idle executor.
func forkUpgradeFixture(t *testing.T) (*App, *WorkspaceTab) {
	t.Helper()
	a, parent := qaEmptyDesktop(t)
	if _, err := a.loadQATabs(); err != nil {
		t.Fatal(err)
	}
	main, err := a.ensureAutomationMainTopic()
	if err != nil {
		t.Fatal(err)
	}
	root := automationWorkspaceRoot()
	dir := desktopSessionDir(root)
	path := agent.NewSessionPath(dir, "parent")
	s := agent.NewSession("synthetic-private-persona")
	for _, name := range []string{"image.png", "notes.txt"} {
		p := filepath.Join(root, ".orca", "attachments", name)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("synthetic-"+name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	s.AddWithDisplay(provider.Message{Role: provider.RoleUser, Content: "see @.orca/attachments/notes.txt",
		Images: []provider.ImageContent{{Path: ".orca/attachments/image.png"}}},
		"@[image.png](.orca/attachments/image.png) @[notes.txt](.orca/attachments/notes.txt)")
	s.Add(provider.Message{Role: provider.RoleAssistant, Content: "first reply"})
	cp := checkpoint.New(strings.TrimSuffix(path, ".jsonl")+".ckpt", root)
	cp.Begin(1, "excluded", len(s.Snapshot()), s.ContextEpoch())
	s.Add(provider.Message{Role: provider.RoleUser, Content: "excluded"})
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	if err := agent.SaveBranchMeta(path, agent.BranchMeta{
		Scope: scopeAutomation, WorkspaceRoot: root, TopicID: main.ID, TopicTitle: main.Title,
	}); err != nil {
		t.Fatal(err)
	}
	ctrl := control.New(control.Options{
		Executor: agent.New(nil, nil, s, agent.Options{}, event.Discard), Sink: event.Discard,
		SessionDir: dir, SessionPath: path, WorkspaceRoot: root, Label: "synthetic",
	})
	t.Cleanup(ctrl.Close)
	ctrl.SetTrustedAutomationAccess(true)
	parent.Ctrl, parent.Ready = ctrl, true
	parent.Scope, parent.WorkspaceRoot, parent.SessionPath = scopeAutomation, root, path
	parent.TopicID, parent.TopicTitle, parent.promptMode = main.ID, main.Title, promptModeOrca
	return a, parent
}

func checkForkParent(t *testing.T, parent *WorkspaceTab) func() {
	t.Helper()
	files := make(map[string]os.FileInfo)
	for _, dir := range []string{parent.WorkspaceRoot, filepath.Dir(parent.SessionPath)} {
		err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
			if err == nil {
				files[path] = info
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return func() {
		t.Helper()
		for path, before := range files {
			after, err := os.Stat(path)
			if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) || before.Size() != after.Size() {
				t.Errorf("fork wrote into parent: %s", filepath.Base(path))
			}
		}
		if parent.Ctrl.SessionPath() != parent.SessionPath || len(parent.Ctrl.History()) != 4 ||
			systemPromptFrom(parent.Ctrl.History()) != "synthetic-private-persona" || !parent.Ctrl.AutoApproveTools() {
			t.Error("source runtime changed")
		}
	}
}

func assertIndependentFork(t *testing.T, tab *WorkspaceTab, parent *WorkspaceTab) {
	t.Helper()
	if tab == nil || tab.Scope != "global" || tab.ReadOnly || tab.TopicID == "" || tab.TopicID == parent.TopicID ||
		tab.WorkspaceRoot != independentWorkspaceRoot(tab.TopicID) || filepath.Dir(tab.SessionPath) != desktopSessionDir(tab.WorkspaceRoot) ||
		currentTabPromptMode(tab) == promptModeOrca || currentTabToolApprovalMode(tab) != control.ToolApprovalAsk ||
		tabModeHasAutoApproveTools(currentTabMode(tab)) || tab.automationAccessOverride != nil {
		t.Fatal("fork did not become an ordinary independent tab")
	}
	f := loadProjectsFile()
	if !stringSliceHas(f.GlobalTopics, tab.TopicID) || stringSliceHas(f.AutomationTopics, tab.TopicID) ||
		f.AutomationMainTopicID != parent.TopicID || loadTopicTitle("", tab.TopicID) != forkTopicTitle(parent.TopicTitle) {
		t.Fatal("incorrect topic index")
	}
	meta, ok, err := agent.LoadBranchMeta(tab.SessionPath)
	if err != nil || !ok || meta.Scope != "global" || meta.WorkspaceRoot != tab.WorkspaceRoot || meta.TopicID != tab.TopicID ||
		meta.ParentID != agent.BranchID(parent.SessionPath) || meta.ForkTurn != 1 || meta.ForkMessageIndex != 3 {
		t.Fatalf("incorrect fork metadata: %+v, %v", meta, err)
	}
	entry := desktopTabEntry{Scope: tab.Scope, TopicID: tab.TopicID, WorkspaceRoot: tab.WorkspaceRoot, SessionPath: tab.SessionPath}
	s, path, err := qaRecoverSession(entry)
	if err != nil || s == nil || path != tab.SessionPath || s.ConversationID() == parent.Ctrl.SessionIdentity() {
		t.Fatalf("fork pin or identity lost: %v", err)
	}
	if found, _ := locationForTopic("global", "").findSession(tab.TopicID); found != path {
		t.Fatal("topic lookup did not resolve the independent copy")
	}
	msgs := s.Snapshot()
	raw, err := os.ReadFile(path)
	if err != nil || bytes.Contains(raw, []byte("synthetic-private-persona")) || len(msgs) != 3 || msgs[2].Content != "first reply" {
		t.Fatal("fork leaked the old persona or lost the checkpoint boundary")
	}
	display := s.DisplaySnapshot()[1].DisplayText
	for name, ref := range map[string]string{"image.png": msgs[1].Images[0].Path, "notes.txt": strings.TrimPrefix(msgs[1].Content, "see @")} {
		b, err := os.ReadFile(filepath.Join(tab.WorkspaceRoot, filepath.FromSlash(ref)))
		if err != nil || string(b) != "synthetic-"+name || !strings.Contains(display, "("+ref+")") {
			t.Fatalf("lost independent attachment %s: %v", name, err)
		}
	}
}

func TestForkUpgradeAutomationIndependentRestart(t *testing.T) {
	a, parent := forkUpgradeFixture(t)
	unchanged := checkForkParent(t, parent)
	meta, err := a.Fork(1)
	if err != nil {
		t.Fatal(err)
	}
	unchanged()
	if !meta.Active || meta.Scope != "global" || meta.PromptMode == promptModeOrca || meta.ToolApprovalMode != control.ToolApprovalAsk {
		t.Fatalf("privileged fork: scope=%s prompt=%s mode=%s approval=%s", meta.Scope, meta.PromptMode, meta.Mode, meta.ToolApprovalMode)
	}
	fork := a.tabs[meta.ID]
	assertIndependentFork(t, fork, parent)
	reopened := &App{tabs: map[string]*WorkspaceTab{}}
	reopened.restoreOrBuildTabs()
	if reopened.activeTabID != meta.ID || reopened.tabs[meta.ID] == nil || reopened.tabs[meta.ID].SessionPath != fork.SessionPath {
		t.Fatal("fork pin or selection lost on restart")
	}
	assertIndependentFork(t, reopened.tabs[meta.ID], parent)
}

func TestForkUpgradeLegacyPin(t *testing.T) {
	for _, scenario := range []string{"valid", "wrong-parent", "wrong-root", "occupied", "outside-attachment", "missing-attachment", "retry"} {
		t.Run(scenario, func(t *testing.T) {
			_, parent := forkUpgradeFixture(t)
			dir := filepath.Dir(parent.SessionPath)
			path := agent.NewSessionPath(dir, "old-fork")
			topic := newTopicID()
			meta := agent.BranchMeta{
				Scope: scopeAutomation, TopicID: topic, WorkspaceRoot: parent.WorkspaceRoot,
				ParentID: agent.BranchID(parent.SessionPath), ForkTurn: 1, ForkMessageIndex: 3,
				TopicTitle: forkTopicTitle(parent.TopicTitle),
			}
			legacy := parent.Ctrl.SessionWithContext(parent.Ctrl.History()).ClonePrefix(3)
			dest := filepath.Join(desktopSessionDir(independentWorkspaceRoot(topic)), filepath.Base(path))
			switch scenario {
			case "wrong-parent":
				meta.ParentID = "missing-parent"
			case "occupied":
				if err := agent.NewSession("unrelated").Save(dest); err != nil {
					t.Fatal(err)
				}
			case "outside-attachment":
				legacy.RelocateImages(func(string) string { return parent.SessionPath })
			case "missing-attachment":
				legacy.RelocateImages(func(string) string { return ".orca/attachments/missing.png" })
			case "retry":
				legacy.RelocateImages(func(ref string) string {
					if strings.HasSuffix(ref, "notes.txt") {
						return ".orca/attachments/recovered.txt"
					}
					return ref
				})
			}
			if err := legacy.Save(path); err != nil {
				t.Fatal(err)
			}
			if err := agent.SaveBranchMeta(path, meta); err != nil {
				t.Fatal(err)
			}
			entry := desktopTabEntry{ID: "old", Scope: scopeAutomation, TopicID: topic, WorkspaceRoot: parent.WorkspaceRoot,
				SessionPath: path, Mode: "plan-yolo", ToolApprovalMode: control.ToolApprovalYolo, PromptMode: promptModeOrca}
			if scenario == "wrong-root" {
				entry.WorkspaceRoot = independentWorkspaceRoot("foreign")
			}
			qaWriteState(t, tabsFileName, desktopTabsFile{ActiveTab: entry.ID, Tabs: []desktopTabEntry{entry}})
			for attempt := range 2 {
				retry := scenario == "retry" && attempt == 1
				if retry {
					p := filepath.Join(parent.WorkspaceRoot, ".orca", "attachments", "recovered.txt")
					if err := os.WriteFile(p, []byte("synthetic-notes.txt"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				unchanged := checkForkParent(t, parent)
				app := &App{tabs: map[string]*WorkspaceTab{}}
				app.restoreOrBuildTabs()
				unchanged()
				tab := app.tabs[entry.ID]
				if scenario == "valid" || retry {
					assertIndependentFork(t, tab, parent)
					if tab.SessionPath != dest || tab.TopicID != topic {
						t.Fatal("lost original branch identity or duplicated the copy")
					}
				} else {
					if tab == nil || tab.SessionPath != path || tab.StartupErr == "" || tab.Ctrl != nil || !tab.ReadOnly ||
						stringSliceHas(loadProjectsFile().GlobalTopics, topic) {
						t.Fatal("unsafe pin opened, overwritten, dropped or indexed")
					}
					if scenario == "occupied" {
						s, err := agent.LoadSession(dest)
						if err != nil || systemPromptFrom(s.Snapshot()) != "unrelated" {
							t.Fatal("overwrote an existing destination")
						}
					} else if _, err := os.Stat(dest); !os.IsNotExist(err) {
						t.Fatal("unsafe copy was created")
					}
				}
			}
		})
	}
}
