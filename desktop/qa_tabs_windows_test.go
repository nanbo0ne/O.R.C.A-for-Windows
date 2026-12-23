package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

func qaWriteState(t *testing.T, name string, state any) []byte {
	t.Helper()
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(desktopConfigDir(), name), data, 0600); err != nil {
		t.Fatal(err)
	}
	return data
}

func qaUnchanged(t *testing.T, path string, want []byte) {
	t.Helper()
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, want) {
		t.Fatalf("changed original state %s: %v", filepath.Base(path), err)
	}
}

func TestQAPortableProjectEntrypoints(t *testing.T) {
	base := qaFixture(t)
	official := filepath.Join(os.Getenv("APPDATA"), "orca")
	beta := filepath.Join(os.Getenv("APPDATA"), betaName, "workspace")
	project := filepath.Join(base, "valid")
	for _, dir := range []string{official, beta, project, filepath.Join(project, ".orca")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	linked := filepath.Join(base, "link")
	browserBetaJunction(t, linked, project)
	if err := initializeQAAt(base); err != nil {
		t.Fatal(err)
	}
	if config.ProfileDiscoveryAllowed(beta) {
		t.Fatal("beta discovery became available after APPDATA redirect")
	}
	a := &App{tabs: map[string]*WorkspaceTab{}}
	for _, bad := range []string{official, beta, linked, filepath.Join(project, ".orca"), filepath.Join(base, "missing"),
		"relative", qaProfileRoot, desktopConfigDir()} {
		if _, err := a.SwitchWorkspace(bad); err == nil {
			t.Fatal("switch accepted", bad)
		}
		if _, err := a.OpenProjectTab(bad, "topic"); err == nil {
			t.Fatal("open accepted", bad)
		}
		if _, err := a.openTopicTab("project", bad, "topic", false); err == nil {
			t.Fatal("background open accepted", bad)
		}
		if _, err := a.EnsureBlankTab("project", bad); err == nil {
			t.Fatal("blank accepted", bad)
		}
		if _, err := a.CreateTopic("project", bad, "title"); err == nil {
			t.Fatal("create accepted", bad)
		}
		if addProject(bad, "") == nil || renameProject(bad, "title") == nil || setProjectColor(bad, "red") == nil {
			t.Fatal("project registration accepted", bad)
		}
	}
	for _, path := range []string{workspaceStatePath(), filepath.Join(desktopConfigDir(), desktopProjectsFile),
		filepath.Join(desktopConfigDir(), tabsFileName)} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("rejection changed persistent state", path)
		}
	}
	if len(a.tabs) != 0 {
		t.Fatal("rejection installed a tab")
	}
	if err := os.WriteFile(filepath.Join(project, "orca.toml"), []byte("invalid project fixture ["), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.loadQATabs(); err != nil {
		t.Fatal(err)
	}
	if tab, err := a.EnsureBlankTab("project", project); err != nil || tab.WorkspaceRoot != project {
		t.Fatalf("manual blank: %+v %v", tab, err)
	}
	if _, err := a.OpenProjectTab(project, "other"); err != nil || loadWorkspace() != project {
		t.Fatalf("manual open: %v", err)
	}
	for _, tab := range a.tabs {
		if !tab.Ready || tab.StartupErr != "" || tab.Ctrl != nil {
			t.Fatal("unexpected runtime or external project configuration")
		}
	}
	linkedPointer := filepath.Join(base, "external-pointer")
	if err := os.Link(workspaceStatePath(), linkedPointer); err != nil {
		t.Fatal(err)
	}
	if _, err := a.EnsureBlankTab("project", filepath.Join(qaProfileRoot, "workspace")); err == nil {
		t.Fatal("accepted a hard-linked workspace pointer")
	}
	qaUnchanged(t, linkedPointer, []byte(project))
}

func TestQAPortableQuarantineAndRestart(t *testing.T) {
	base := qaFixture(t)
	project := filepath.Join(base, "manual")
	old := filepath.Join(base, "old", "QA-Data")
	prev := filepath.Join(old, "workspace")
	missing := filepath.Join(base, "missing")
	for _, dir := range []string{project, filepath.Dir(old)} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := initializeQAAt(filepath.Join(base, "old")); err != nil {
		t.Fatal(err)
	}
	// Simulate relocating the profile with stale absolute paths. The old
	// workspace still exists, so a mere existence check is insufficient.
	oldPin := filepath.Join(config.ProjectSessionDir(prev), "old.jsonl")
	if err := os.MkdirAll(filepath.Dir(oldPin), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldPin, []byte("synthetic session"), 0600); err != nil {
		t.Fatal(err)
	}
	projectData := qaWriteState(t, desktopProjectsFile, desktopProjectFile{Projects: []desktopProject{
		{Root: missing, Topics: []string{"missing"}}, {Root: prev}, {Root: project, Topics: []string{"ok"}},
	}})
	tabData := qaWriteState(t, tabsFileName, desktopTabsFile{ActiveTab: "gone", Tabs: []desktopTabEntry{
		{ID: "gone", Scope: "project", WorkspaceRoot: missing, TopicID: "missing", Goal: "preserve me"},
		{ID: "prior", Scope: "project", WorkspaceRoot: prev, TopicID: "old"},
		{ID: "pin", Scope: "project", WorkspaceRoot: project, SessionPath: oldPin},
		{ID: "ok", Scope: "project", WorkspaceRoot: project, TopicID: "ok"},
		{ID: "global", Scope: "global", WorkspaceRoot: independentWorkspaceRoot("local"), TopicID: "local"},
	}})
	next := filepath.Join(base, "new")
	if err := os.CopyFS(next, os.DirFS(filepath.Dir(old))); err != nil {
		t.Fatal(err)
	}
	os.Clearenv()
	for _, pair := range qaRestartEnv {
		key, value, _ := strings.Cut(pair, "=")
		if err := os.Setenv(key, value); err != nil {
			t.Fatal(err)
		}
	}
	qaProfileRoot = ""
	if err := config.SetIsolatedProfileHome(""); err != nil {
		t.Fatal(err)
	}
	if err := initializeQAAt(next); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		a := &App{tabs: map[string]*WorkspaceTab{}}
		a.restoreOrBuildTabs()
		if len(a.tabs) != 2 || a.tabs["ok"] == nil || a.tabs["global"] == nil || a.activeTabID != "ok" ||
			a.tabs["global"].WorkspaceRoot != independentWorkspaceRoot("local") || a.modelMigrationErr != "" {
			t.Fatalf("restore %d: tabs=%v active=%q err=%q", i, a.tabOrder, a.activeTabID, a.modelMigrationErr)
		}
		if i == 1 && a.tabs["ok"].goal != "kept" {
			t.Fatal("valid tab changes did not persist")
		}
		a.tabs["ok"].goal = "kept"
		if err := a.saveTabsLocked(); err != nil {
			t.Fatal(err)
		}
		projects := loadProjectsFile().Projects
		if len(projects) != 1 || projects[0].Root != project {
			t.Fatal("invalid project returned to sidebar")
		}
		qaUnchanged(t, filepath.Join(desktopConfigDir(), desktopProjectsFile), projectData)
		qaUnchanged(t, filepath.Join(desktopConfigDir(), tabsFileName), tabData)
		qaUnchanged(t, filepath.Join(config.ProjectSessionDir(prev), "old.jsonl"), []byte("synthetic session"))
	}
}

func TestQAPortableCorruptStateNotOverwritten(t *testing.T) {
	base := qaFixture(t)
	if err := initializeQAAt(base); err != nil {
		t.Fatal(err)
	}
	bad := []byte(`{"tabs":[`)
	for _, name := range []string{tabsFileName, desktopProjectsFile} {
		if err := os.WriteFile(filepath.Join(desktopConfigDir(), name), bad, 0600); err != nil {
			t.Fatal(err)
		}
	}
	a := &App{tabs: map[string]*WorkspaceTab{}}
	a.restoreOrBuildTabs()
	if a.modelMigrationErr == "" || a.saveTabsLocked() == nil || addProject(base, "") == nil {
		t.Fatal("unreadable state was accepted")
	}
	for _, name := range []string{tabsFileName, desktopProjectsFile} {
		qaUnchanged(t, filepath.Join(desktopConfigDir(), name), bad)
	}
}

func TestQAPortableLiveProjectLoss(t *testing.T) {
	base := qaFixture(t)
	project := filepath.Join(base, "removable")
	if err := os.Mkdir(project, 0700); err != nil {
		t.Fatal(err)
	}
	if err := initializeQAAt(base); err != nil {
		t.Fatal(err)
	}
	pin := filepath.Join(config.ProjectSessionDir(project), "pending.jsonl")
	if err := validateQATab(desktopTabEntry{Scope: "project", WorkspaceRoot: project, SessionPath: pin}); err != nil {
		t.Fatal("unwritten session pin rejected", err)
	}
	qaWriteState(t, tabsFileName, desktopTabsFile{ActiveTab: "ok", Tabs: []desktopTabEntry{
		{ID: "ok", Scope: "global", TopicID: "local"},
		{ID: "drive", Scope: "project", WorkspaceRoot: project, TopicID: "drive", SessionPath: pin},
	}})
	a := &App{tabs: map[string]*WorkspaceTab{}}
	a.restoreOrBuildTabs()
	if len(a.tabs) != 2 || a.tabs["drive"] == nil || a.tabs["drive"].SessionPath != pin {
		t.Fatalf("initial restore failed: %v", a.tabOrder)
	}
	path := filepath.Join(desktopConfigDir(), tabsFileName)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(project, filepath.Join(base, "detached")); err != nil {
		t.Fatal(err)
	}
	if a.SetActiveTab("drive") == nil {
		t.Fatal("activated a missing project")
	}
	for _, goal := range []string{"first", "second"} {
		a.tabs["ok"].goal = goal
		if err := a.saveTabsLocked(); err != nil {
			t.Fatal(err)
		}
		state, err := readQAState(tabsFileName)
		if err != nil || state.path != path+".qa-1" {
			t.Fatal("incorrect recovery generation", err)
		}
		var saved desktopTabsFile
		if json.Unmarshal(state.raw, &saved) != nil || len(saved.Tabs) != 1 || saved.Tabs[0].Goal != goal {
			t.Fatal("healthy tab did not persist")
		}
		qaUnchanged(t, path, before)
	}
	changed := qaWriteState(t, tabsFileName+".qa-1", desktopTabsFile{ActiveTab: "other"})
	if a.saveTabsLocked() == nil {
		t.Fatal("overwrote a concurrent change")
	}
	qaUnchanged(t, path+".qa-1", changed)
	if err := os.Link(path+".qa-1", filepath.Join(base, "linked-state")); err != nil {
		t.Fatal(err)
	}
	if _, err := readQAState(tabsFileName); err == nil {
		t.Fatal("loaded an unsafe recovery file or fell back to the original")
	}
}
