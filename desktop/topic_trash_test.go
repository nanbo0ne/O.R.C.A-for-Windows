package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/desktop/browserhost"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

func trashTestApp(t *testing.T) *App {
	t.Helper()
	home := isolateDesktopUserDirs(t)
	t.Setenv("LOCALAPPDATA", home)
	t.Setenv("XDG_CACHE_HOME", home)
	t.Chdir(home)
	s, _ := metadataTestService(t, t.TempDir())
	return &App{tabs: map[string]*WorkspaceTab{}, browser: s}
}

func trashTestSession(t *testing.T, dir, root, id, name string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return writeTopicSessionWithPrompt(t, dir, name+".jsonl", id, "Synthetic", root, name, time.Now())
}

func trashTestBrowser(t *testing.T, s *browserService, scope, root, id string) string {
	t.Helper()
	key := browserStorageKey("", id, scope, root)
	page := browserhost.Tab{ID: browserID(), URL: "https://example.test/synthetic", Title: "Synthetic page"}
	err := s.writeMetadata(browserMetadata{
		Owner: "previous-runtime", Version: 2, StorageKey: key,
		Profile: browserProfileKey(key, scope, root), Active: page.ID, Tabs: []browserhost.Tab{page},
	})
	if err != nil {
		t.Fatal(err)
	}
	return s.metadataPath(key)
}

func TestTopicTrashAmbiguousProject(t *testing.T) {
	const id = "duplicate-topic"
	for _, op := range []string{"lookup", "delete", "trash", "closed"} {
		t.Run(op, func(t *testing.T) {
			app := trashTestApp(t)
			roots := []string{t.TempDir(), t.TempDir()}
			var paths []string
			for i, name := range []string{"alpha", "beta"} {
				root := roots[i]
				if err := ensureTopicIndexed("project", root, id, name, topicTitleSourceManual); err != nil {
					t.Fatal(err)
				}
				paths = append(paths, trashTestSession(t, desktopSessionDir(root), root, id, name))
				if op != "closed" {
					app.tabs[name] = &WorkspaceTab{ID: name, TopicID: id, WorkspaceRoot: root, Scope: "project"}
				}
			}
			app.tabs["keep"] = &WorkspaceTab{ID: "keep", TopicID: "keep", Scope: "global"}
			if op == "lookup" {
				loc := locationForTopic("project", roots[1])
				if path, _ := loc.findSession(id); path != paths[1] || loc.pinnedSession(paths[0], id) != "" {
					t.Fatal("beta did not exclude alpha's history")
				}
				if path, _ := app.findKnownTopicSession(id); path != "" {
					t.Fatal("unscoped lookup selected one project's transcript")
				}
				if app.RenameTopic(id, "ambiguous") == nil || app.SetTopicPinned(id, true) == nil {
					t.Fatal("ID-only metadata command accepted ambiguous ownership")
				}
				if _, err := app.GenerateTopicTitle("project", roots[1], id); err != nil {
					t.Fatal(err)
				}
				if m, _, err := agent.LoadBranchMeta(paths[0]); err != nil || m.TopicTitle != "Synthetic" || m.Pinned {
					t.Fatal("scoped title changed the other project's branch metadata", err)
				}
				return
			}
			remove := app.TrashTopic
			if op == "delete" {
				remove = app.DeleteTopic
			}
			before := len(app.tabs)
			if err := remove(id); err == nil {
				t.Fatal("ambiguous ID accepted")
			}
			if len(app.tabs) != before {
				t.Fatal("ambiguous request closed a tab")
			}
			for i, path := range paths {
				if _, err := os.Stat(path); err != nil || loadTopicTitle(roots[i], id) == "" {
					t.Fatal("ambiguous request modified a project", err)
				}
			}
		})
	}
}

func TestTopicTrashMixedLegacyDirectory(t *testing.T) {
	app := trashTestApp(t)
	const id = "legacy-duplicate"
	dir := config.SessionDir()
	root := t.TempDir()
	own := trashTestSession(t, dir, root, id, "first")
	foreign := trashTestSession(t, dir, t.TempDir(), id, "newer")
	global := trashTestSession(t, dir, "", id, "global")
	if got, _ := app.findKnownTopicSession(id); got != "" {
		t.Fatal("mixed legacy directory was treated as a single workspace")
	}
	loc := locationForTopic("project", root)
	if path, _ := loc.findSession(id); path != own || loc.pinnedSession(own, id) != own ||
		loc.pinnedSession(foreign, id) != "" || loc.pinnedSession(global, id) != "" {
		t.Fatal("legacy branch binding not honored")
	}
	if path, _ := locationForTopic("global", "").findSession(id); path != global {
		t.Fatal("global topic selected project history")
	}
}

func TestTopicTrashBuildRestoresOnlyBoundProject(t *testing.T) {
	for _, mode := range []string{"unbound", "stale-pin", "shared-dir", "slug-collision"} {
		t.Run(mode, func(t *testing.T) {
			app, probe := libraryFixture(t)
			app.ctx = nil // no Wails event loop
			const id = "same-id"
			base := t.TempDir()
			a, b := filepath.Join(base, "a-b"), filepath.Join(base, "b")
			if mode == "slug-collision" {
				b = filepath.Join(base, "a", "b")
			}
			for _, root := range []string{a, b} {
				if err := os.MkdirAll(root, 0700); err != nil {
					t.Fatal(err)
				}
				if err := ensureTopicIndexed("project", root, id, "Synthetic", topicTitleSourceManual); err != nil {
					t.Fatal(err)
				}
			}
			dirA, dirB := desktopSessionDir(a), desktopSessionDir(b)
			if mode == "shared-dir" {
				dirA, dirB = config.SessionDir(), config.SessionDir()
			}
			own := trashTestSession(t, dirB, b, id, "beta")
			foreign := trashTestSession(t, dirA, a, id, "alpha")
			tab := app.createTabEntryWithID("project", b, id, "tab-b")
			tab.TopicTitle, tab.model = "Synthetic", "fake/synthetic"
			if mode == "stale-pin" || mode == "shared-dir" {
				tab.SessionPath = foreign
			}
			app.tabs[tab.ID] = tab
			app.tabOrder = []string{tab.ID}
			app.buildTabController(tab)
			if tab.Ctrl == nil || tab.Ctrl.SessionPath() != own {
				t.Fatalf("wrong project restored: %q (%s)", tab.SessionPath, tab.StartupErr)
			}
			history := tab.Ctrl.History()
			if len(history) != 1 || history[0].Content != "beta" || len(probe.requests) != 0 {
				t.Fatal("unexpected controller history or model request")
			}
			if m, ok, err := agent.LoadBranchMeta(foreign); err != nil || !ok || m.WorkspaceRoot != a {
				t.Fatal("foreign branch metadata rewritten")
			}
		})
	}
}

func TestTopicTrashPurgePreservesUnprovenOrReferencedMetadata(t *testing.T) {
	for _, kind := range []string{"changed", "foreign", "hardlink", "tab", "runtime", "index", "broken-index", "history", "restored"} {
		t.Run(kind, func(t *testing.T) {
			app := trashTestApp(t)
			const id = "not-last"
			root := t.TempDir()
			dir := desktopSessionDir(root)
			if err := ensureTopicIndexed("project", root, id, "Synthetic", topicTitleSourceManual); err != nil {
				t.Fatal(err)
			}
			target := trashTestBrowser(t, app.browser, "project", root, id)
			trashTestSession(t, dir, root, id, "one")
			if kind == "restored" {
				trashTestSession(t, dir, root, id, "two")
			}
			if err := app.TrashTopic(id); err != nil {
				t.Fatal(err)
			}
			items := app.ListTrashedSessions()
			if len(items) == 0 {
				t.Fatal("no trash entries")
			}
			switch kind {
			case "changed":
				trashTestBrowser(t, app.browser, "project", root, id)
			case "foreign":
				other := trashTestBrowser(t, app.browser, "project", root, "neighbor")
				data, err := os.ReadFile(other)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(target, data, 0600); err != nil {
					t.Fatal(err)
				}
			case "hardlink":
				if err := os.Link(target, filepath.Join(filepath.Dir(target), "linked.json")); err != nil {
					t.Skipf("hard links unavailable: %v", err)
				}
			case "tab":
				app.tabs["reopened"] = &WorkspaceTab{ID: "reopened", Scope: "project", WorkspaceRoot: root, TopicID: id}
			case "runtime":
				key := browserStorageKey("", id, "project", root)
				if err := app.browser.register("runtime", browserProfileKey(key, "project", root), key); err != nil {
					t.Fatal(err)
				}
			case "index":
				if err := ensureTopicIndexed("project", root, id, "New", topicTitleSourceManual); err != nil {
					t.Fatal(err)
				}
			case "broken-index":
				if err := os.WriteFile(topicTitlesPath(root), []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			case "history":
				trashTestSession(t, config.SessionDir(), root, id, "active")
			case "restored":
				if len(items) != 2 {
					t.Fatal("missing second entry")
				}
				if err := app.RestoreSession(items[1].Path); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadFile(target)
			if err != nil {
				t.Fatal(err)
			}
			if err := app.PurgeTrashedSession(items[0].Path); err != nil {
				t.Fatal(err)
			}
			after, err := os.ReadFile(target)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("must preserve metadata", err)
			}
		})
	}
}

func TestTopicTrashRejectsMismatchedOwnership(t *testing.T) {
	app := trashTestApp(t)
	const id = "tampered"
	root := t.TempDir()
	if err := ensureTopicIndexed("project", root, id, "Synthetic", topicTitleSourceManual); err != nil {
		t.Fatal(err)
	}
	target := trashTestBrowser(t, app.browser, "project", root, id)
	if err := app.TrashTopic(id); err != nil {
		t.Fatal(err)
	}
	items := app.ListTrashedSessions()
	if len(items) != 1 {
		t.Fatal("missing trash record")
	}
	path := items[0].Path
	data, err := os.ReadFile(filepath.Join(filepath.Dir(path), sessionTrashMetaFile))
	if err != nil || bytes.Contains(data, []byte("example.test")) || bytes.Contains(data, []byte("Synthetic page")) {
		t.Fatal("trash marker must not contain page data", err)
	}
	if err := app.PurgeTrashedSession(filepath.Join(filepath.Base(path), filepath.Base(path))); err == nil {
		t.Fatal("accepted relative path")
	}
	if err := agent.SaveBranchMeta(path, agent.BranchMeta{TopicID: id, Scope: "project", WorkspaceRoot: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if len(app.ListTrashedSessions()) != 0 || app.RestoreSession(path) == nil || app.PurgeTrashedSession(path) == nil {
		t.Fatal("accepted cross-project trash record")
	}
	for _, file := range []string{path, target} {
		if _, err := os.Stat(file); err != nil {
			t.Fatal("removed data after ownership conflict", err)
		}
	}
}

func TestTopicTrashIndependentAfterRestart(t *testing.T) {
	app := trashTestApp(t)
	const id = "independent-topic"
	if err := ensureTopicIndexed("global", "", id, "Synthetic", topicTitleSourceManual); err != nil {
		t.Fatal(err)
	}
	root, err := ensureIndependentWorkspaceRoot(id)
	if err != nil {
		t.Fatal(err)
	}
	dir := desktopSessionDir(root)
	path := trashTestSession(t, dir, "", id, "independent")
	if err := backfillGlobalBranchWorkspace(path, root, id); err != nil {
		t.Fatal(err)
	}
	if err := app.TrashTopic(id); err != nil {
		t.Fatal(err)
	}
	restarted := &App{}
	items := restarted.ListTrashedSessions()
	if len(items) != 1 || items[0].Path != filepath.Join(sessionTrashPath(dir), "independent.jsonl", "independent.jsonl") {
		t.Fatalf("lost independent trash after index removal: %+v", items)
	}
	if preview, err := restarted.PreviewSession(items[0].Path); err != nil || len(preview) != 1 {
		t.Fatalf("missing independent trash preview: %v", err)
	}
	if err := restarted.RestoreSession(items[0].Path); err != nil {
		t.Fatal(err)
	}
	if got, _ := restarted.findKnownTopicSession(id); got != path || loadTopicTitle("", id) == "" {
		t.Fatal("restore did not reindex the original independent session")
	}
	if err := restarted.TrashTopic(id); err != nil {
		t.Fatal(err)
	}
	if err := restarted.PurgeTrashedSession(items[0].Path); err != nil {
		t.Fatal(err)
	}
	if len(restarted.ListTrashedSessions()) != 0 {
		t.Fatal("purged item still listed")
	}
}

func TestTopicTrashBrowserOnly(t *testing.T) {
	for _, scope := range []string{"project", "global"} {
		t.Run(scope, func(t *testing.T) {
			app := trashTestApp(t)
			const id = "only-browser"
			root := t.TempDir()
			if scope == "global" {
				root = ""
			}
			if err := ensureTopicIndexed(scope, root, id, "Browser only", topicTitleSourceManual); err != nil {
				t.Fatal(err)
			}
			path := trashTestBrowser(t, app.browser, scope, root, id)
			if err := app.TrashTopic(id); err != nil {
				t.Fatal(err)
			}
			s, fake := metadataTestService(t, app.browser.root)
			restarted := &App{browser: s}
			items := restarted.ListTrashedSessions()
			if len(items) != 1 || items[0].Turns != 0 || items[0].Title != "Browser only" || items[0].DeletedAt == 0 {
				t.Fatalf("missing browser-only restore entry: %+v", items)
			}
			if err := restarted.RestoreSession(items[0].Path); err != nil {
				t.Fatal(err)
			}
			if loadTopicTitle(root, id) != "Browser only" || !s.topicHasPages("", id, scope, root) || len(fake.tabs) != 0 {
				t.Fatal("restore did not preserve the topic and its dormant browser pages")
			}
			if err := restarted.TrashTopic(id); err != nil {
				t.Fatal(err)
			}
			items = restarted.ListTrashedSessions()
			if len(items) != 1 {
				t.Fatalf("invalid repeated trash: %+v", items)
			}
			if err := restarted.PurgeTrashedSession(items[0].Path); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("browser metadata survived permanent deletion", err)
			}
		})
	}
}

func TestTopicTrashPurgeLastReference(t *testing.T) {
	app := trashTestApp(t)
	root := t.TempDir()
	const id = "two-sessions"
	if err := ensureTopicIndexed("project", root, id, "Synthetic", topicTitleSourceManual); err != nil {
		t.Fatal(err)
	}
	trashTestSession(t, desktopSessionDir(root), root, id, "first")
	trashTestSession(t, config.SessionDir(), root, id, "legacy")
	target := trashTestBrowser(t, app.browser, "project", root, id)
	neighbor := trashTestBrowser(t, app.browser, "project", root, "other-topic")
	otherProject := trashTestBrowser(t, app.browser, "project", t.TempDir(), id)
	profile := filepath.Join(app.browser.root, browserProfileKey("", "project", root))
	if err := os.MkdirAll(profile, 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(profile, "synthetic-marker")
	if err := os.WriteFile(marker, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := app.TrashTopic(id); err != nil {
		t.Fatal(err)
	}
	items := app.ListTrashedSessions()
	if len(items) != 2 {
		t.Fatalf("expected both project and legacy references, got %d", len(items))
	}
	for i, item := range items {
		if _, err := os.Stat(target); err != nil {
			t.Fatalf("metadata removed before last confirmation %d: %v", i, err)
		}
		if err := app.PurgeTrashedSession(item.Path); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("exact metadata not purged after final reference", err)
	}
	for _, file := range []string{neighbor, otherProject, marker} {
		if _, err := os.Stat(file); err != nil {
			t.Fatal("unrelated data was modified", err)
		}
	}
}

func TestTopicTrashPurgeRequiresExactItem(t *testing.T) {
	app := trashTestApp(t)
	const id = "exact-item"
	root := t.TempDir()
	if err := ensureTopicIndexed("project", root, id, "Synthetic", topicTitleSourceManual); err != nil {
		t.Fatal(err)
	}
	target := trashTestBrowser(t, app.browser, "project", root, id)
	original := trashTestSession(t, desktopSessionDir(root), root, id, "exact")
	if err := app.PurgeTrashedSession(original); err == nil {
		t.Fatal("purged live transcript")
	}
	if err := app.TrashTopic(id); err != nil {
		t.Fatal(err)
	}
	items := app.ListTrashedSessions()
	if len(items) != 1 {
		t.Fatal("missing trash item")
	}
	path := items[0].Path
	extra := filepath.Join(filepath.Dir(path), "unrelated.txt")
	if err := os.WriteFile(extra, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := app.PurgeTrashedSession(path); err == nil {
		t.Fatal("accepted unrelated artifact")
	}
	for _, p := range []string{target, path, extra} {
		if _, err := os.Stat(p); err != nil {
			t.Fatal("deleted unrelated or unverified data", err)
		}
	}
}

func TestTopicTrashRestorePurgeRace(t *testing.T) {
	app := trashTestApp(t)
	const id = "single-winner"
	if err := ensureTopicIndexed("global", "", id, id, topicTitleSourceManual); err != nil {
		t.Fatal(err)
	}
	target := trashTestBrowser(t, app.browser, "global", "", id)
	if err := app.TrashTopic(id); err != nil {
		t.Fatal(err)
	}
	items := app.ListTrashedSessions()
	if len(items) != 1 {
		t.Fatal("missing browser trash item")
	}
	start := make(chan struct{})
	restored, purged := make(chan error, 1), make(chan error, 1)
	go func() {
		<-start
		restored <- app.RestoreSession(items[0].Path)
	}()
	go func() {
		<-start
		purged <- app.PurgeTrashedSession(items[0].Path)
	}()
	close(start)
	r, p := <-restored, <-purged
	if (r == nil) == (p == nil) {
		t.Fatalf("expected one winner: restore=%v purge=%v", r, p)
	}
	_, err := os.Stat(target)
	if r == nil {
		if err != nil || loadTopicTitle("", id) != id {
			t.Fatalf("lost restored topic or browser metadata: %v", err)
		}
	} else if !os.IsNotExist(err) || loadTopicTitle("", id) != "" {
		t.Fatalf("incomplete permanent deletion: %v", err)
	}
}
