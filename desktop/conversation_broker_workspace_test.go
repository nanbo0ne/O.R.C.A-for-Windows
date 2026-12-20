package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

func brokerListedID(t *testing.T, b *ConversationBroker, query, root string) string {
	t.Helper()
	args, err := json.Marshal(map[string]string{"query": query})
	if err != nil {
		t.Fatal(err)
	}
	out, err := (conversationListTool{broker: b, sourceTopicID: "source"}).Execute(context.Background(), args)
	if err != nil {
		t.Fatal(err)
	}
	var entries []ConversationCatalogEntry
	if err := json.Unmarshal([]byte(out), &entries); err != nil || len(entries) != 1 ||
		entries[0].ID == "" || entries[0].WorkspaceRoot != root {
		t.Fatalf("unexpected list for %q: %s (%v)", query, out, err)
	}
	return entries[0].ID
}

func TestConversationBrokerWorkspaceRead(t *testing.T) {
	app, _ := libraryFixture(t)
	b := app.conversationBroker
	const topic = "identical"
	alpha, beta := t.TempDir(), t.TempDir()
	f := desktopProjectFile{
		GlobalTopics: []string{topic},
		Projects: []desktopProject{
			{Root: alpha, Title: "project-alpha", Topics: []string{topic}},
			{Root: beta, Title: "project-beta", Topics: []string{topic}},
		},
	}
	if err := saveProjectsFile(f); err != nil {
		t.Fatal(err)
	}
	// Legacy branches with three different owners can share one directory.
	for root, name := range map[string]string{"": "global-content", alpha: "alpha-content", beta: "beta-content"} {
		trashTestSession(t, config.SessionDir(), root, topic, name)
	}
	ids := map[string]string{
		"global-content": brokerListedID(t, b, "Independent Workspace", ""),
		"alpha-content":  brokerListedID(t, b, "project-alpha", alpha),
		"beta-content":   brokerListedID(t, b, "project-beta", beta),
	}
	if out, err := b.Read("source", topic, 5); err == nil || out != "" {
		t.Errorf("ambiguous raw ID returned %q, %v", out, err)
	}
	index := b.Index("source")
	previews := make(map[string]string)
	for _, entry := range b.Catalog("source") {
		previews[entry.ID] = entry.Preview
	}
	for want, id := range ids {
		if !strings.Contains(index, "id="+id+" |") || !strings.Contains(previews[id], want) {
			t.Errorf("missing or incorrect preview for %q: %q", id, previews[id])
		}
		got, err := b.Read("source", id, 5)
		if err != nil || !strings.Contains(got, want) {
			t.Errorf("read %q: %q, %v", want, got, err)
		}
		for other, otherID := range ids {
			if other != want && (id == otherID || strings.Contains(got, other)) {
				t.Errorf("target %q collided with %q", want, other)
			}
		}
	}
	f.GlobalTopics = nil
	f.Projects = f.Projects[:1]
	if err := saveProjectsFile(f); err != nil {
		t.Fatal(err)
	}
	if got := brokerListedID(t, b, "project-alpha", alpha); got != ids["alpha-content"] {
		t.Fatal("removing another workspace changed the remaining target ID")
	}
	if _, err := b.Read("source", topic, 5); err == nil {
		t.Fatal("legacy ID ignored conflicting unindexed branches")
	}
	if out, err := b.Read("source", ids["beta-content"], 5); err == nil || out != "" {
		t.Fatalf("stale workspace ID resolved to a different owner: %q, %v", out, err)
	}
}

func TestConversationBrokerWorkspaceDispatch(t *testing.T) {
	app, probe := libraryFixture(t)
	app.ctx = nil // Build synchronously without Wails.
	b := app.conversationBroker
	const topic = "same-id"
	alpha, beta := t.TempDir(), t.TempDir()
	if err := saveProjectsFile(desktopProjectFile{Projects: []desktopProject{
		{Root: alpha, Title: "project-alpha", Topics: []string{topic}},
		{Root: beta, Title: "project-beta", Topics: []string{topic}},
	}}); err != nil {
		t.Fatal(err)
	}
	own := trashTestSession(t, desktopSessionDir(beta), beta, topic, "beta-history")
	foreign := trashTestSession(t, desktopSessionDir(alpha), alpha, topic, "alpha-history")
	meta, err := app.OpenProjectTab(alpha, topic)
	if err != nil {
		t.Fatal(err)
	}
	if tab := app.tabs[meta.ID]; tab.Ctrl == nil || tab.Ctrl.SessionPath() != foreign {
		t.Fatalf("alpha did not start: %s", tab.StartupErr)
	}
	target := brokerListedID(t, b, "project-beta", beta)
	task, err := b.Dispatch("source-tab", "source", target, "report-fixture")
	if err != nil {
		t.Fatal(err)
	}
	done, err := b.Wait(context.Background(), "source-tab", task.ID, 5*time.Second)
	if err != nil || done.Status != "completed" || done.TargetID != target || done.targetSessionPath != own || done.targetTabID == meta.ID {
		t.Fatalf("dispatch used the wrong target: %+v (%v)", done, err)
	}
	waitForAutosaveIdle(t, app.tabs[done.targetTabID])
	request := probe.next(t)
	if raw, _ := json.Marshal(request.Messages); !strings.Contains(string(raw), "beta-history") || strings.Contains(string(raw), "alpha-history") {
		t.Fatalf("provider received the wrong project history: %s", raw)
	}
	if app.activeTabID != meta.ID || len(app.tabs[meta.ID].Ctrl.History()) != 1 {
		t.Fatal("dispatch changed the foreground conversation")
	}
	if task, err := b.Dispatch("source-tab", "source", topic, "ambiguous"); err == nil {
		_, _ = b.Wait(context.Background(), "source-tab", task.ID, 5*time.Second)
		t.Fatal("ambiguous raw ID was dispatched")
	}
	if len(probe.requests) != 0 {
		t.Fatal("ambiguous dispatch reached a provider")
	}
}

func TestConversationBrokerWorkspaceCreateAndLegacyID(t *testing.T) {
	app, _ := libraryFixture(t)
	app.ctx = nil
	b := app.conversationBroker
	out, err := (conversationCreateTool{broker: b}).Execute(context.Background(), json.RawMessage(`{"scope":"global","title":"New fixture"}`))
	if err != nil {
		t.Fatal(err)
	}
	var created TopicMeta
	if err := json.Unmarshal([]byte(out), &created); err != nil {
		t.Fatal(err)
	}
	topics := loadProjectsFile().GlobalTopics
	if len(topics) != 1 || created.ID == topics[0] || created.ID != brokerListedID(t, b, "Independent Workspace", "") {
		t.Fatalf("created id not bound to listed conversation: %q, topics: %v", created.ID, topics)
	}
	raw := topics[0]
	path := trashTestSession(t, desktopSessionDir(independentWorkspaceRoot(raw)), "", raw, "own-history")
	for _, id := range []string{created.ID, raw} {
		if got, err := b.Read("source", id, 1); err != nil || !strings.Contains(got, "own-history") {
			t.Fatalf("could not read unique conversation via %q: %q, %v", id, got, err)
		}
		if _, err := b.Read(raw, id, 1); err == nil {
			t.Fatalf("source exclusion lost for %q", id)
		}
	}
	app.tabs["unindexed"] = &WorkspaceTab{ID: "unindexed", TopicID: raw, Scope: "project", WorkspaceRoot: t.TempDir()}
	if _, err := b.Read("source", raw, 1); err == nil {
		t.Fatal("legacy ID ignored another open workspace")
	}
	if got, err := b.Read("source", created.ID, 1); err != nil || !strings.Contains(got, "own-history") {
		t.Fatalf("open project shadowed scoped independent topic: %q, %v", got, err)
	}
	task, err := b.Dispatch("source-tab", "source", created.ID, "global-fixture")
	if err != nil {
		t.Fatal(err)
	}
	done, err := b.Wait(context.Background(), "source-tab", task.ID, 5*time.Second)
	if err != nil || done.Status != "completed" || done.targetSessionPath != path {
		t.Fatalf("created conversation did not route to its independent workspace: %+v, %v", done, err)
	}
	waitForAutosaveIdle(t, app.tabs[done.targetTabID])
}

func TestConversationBrokerWorkspaceQueuedRebind(t *testing.T) {
	app, probe := libraryFixture(t)
	app.ctx = nil
	b := app.conversationBroker
	const topic = "queued-topic"
	root, other := t.TempDir(), t.TempDir()
	if err := ensureTopicIndexed("project", root, topic, "Queued fixture", topicTitleSourceManual); err != nil {
		t.Fatal(err)
	}
	meta, err := app.OpenProjectTab(root, topic)
	if err != nil {
		t.Fatal(err)
	}
	tab := app.tabs[meta.ID]
	id := brokerListedID(t, b, "Queued fixture", root)
	lock := &sync.Mutex{}
	b.targetLocks[id] = lock
	lock.Lock()
	task, err := b.Dispatch("source-tab", "source", topic, "queued-fixture")
	if err != nil {
		lock.Unlock()
		t.Fatal(err)
	}
	app.mu.Lock()
	tab.WorkspaceRoot = other
	app.mu.Unlock()
	lock.Unlock()
	done, err := b.Wait(context.Background(), "source-tab", task.ID, 5*time.Second)
	if err != nil || task.TargetID != id || len(b.targetLocks) != 1 || done.Status != "failed" || len(probe.requests) != 0 {
		t.Fatalf("legacy dispatch escaped workspace queue or followed a changed owner: %+v, %v", done, err)
	}

	// Even matching tab metadata must not authorize the old controller.
	if err := ensureTopicIndexed("project", other, topic, "Other fixture", topicTitleSourceManual); err != nil {
		t.Fatal(err)
	}
	otherID := brokerListedID(t, b, "Other fixture", other)
	if pending, err := b.Dispatch("source-tab", "source", otherID, "wrong-controller"); err == nil {
		done, err = b.Wait(context.Background(), "source-tab", pending.ID, 5*time.Second)
		if err != nil || done.Status != "failed" {
			t.Fatalf("mismatched controller was used: %+v, %v", done, err)
		}
	}
	if len(probe.requests) != 0 {
		t.Fatal("a different workspace's controller received a request")
	}
}

func TestConversationBrokerWorkspaceForeignSession(t *testing.T) {
	app, probe := libraryFixture(t)
	app.ctx = nil
	b := app.conversationBroker
	root := t.TempDir()
	const topic = "shared-directory"
	if err := ensureTopicIndexed("project", root, topic, "Bound fixture", topicTitleSourceManual); err != nil {
		t.Fatal(err)
	}
	own := trashTestSession(t, config.SessionDir(), root, topic, "bound")
	other := trashTestSession(t, config.SessionDir(), t.TempDir(), topic, "foreign")
	meta, err := app.OpenProjectTab(root, topic)
	if err != nil {
		t.Fatal(err)
	}
	ctrl := app.tabs[meta.ID].Ctrl
	if ctrl == nil || ctrl.SessionPath() != own {
		t.Fatal("fixture did not start on the owned branch")
	}
	id := brokerListedID(t, b, "Bound fixture", root)
	ctrl.SetSessionPath(other)
	defer ctrl.SetSessionPath(own)
	task, err := b.Dispatch("source-tab", "source", id, "foreign-branch")
	if err == nil {
		done, waitErr := b.Wait(context.Background(), "source-tab", task.ID, 5*time.Second)
		if waitErr != nil || done.Status != "failed" || !strings.Contains(done.Error, "ownership") {
			t.Fatalf("foreign session not rejected: %+v, %v", done, waitErr)
		}
	}
	if len(probe.requests) != 0 {
		t.Fatal("instruction reached a different workspace's session")
	}
}
