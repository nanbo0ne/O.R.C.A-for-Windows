package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// Keep the target in the background: a guard on the active tab is insufficient.
func lifecycleTarget(t *testing.T) (*App, *WorkspaceTab, *jobs.Manager, *libraryProbe) {
	t.Helper()
	a, p := libraryFixture(t)
	a.runtimeSwitchHook = func(RuntimeSwitchProgress) {}
	dir := t.TempDir()
	manager := jobs.NewManager(event.Discard)
	session := agent.NewSession("")
	session.Add(provider.Message{Role: provider.RoleUser, Content: "original"})
	executor := agent.New(nil, nil, session, agent.Options{Jobs: manager}, event.Discard)
	tab := &WorkspaceTab{ID: "target", TopicID: "target-topic", Scope: "project", WorkspaceRoot: t.TempDir(),
		SessionPath: filepath.Join(dir, "original.jsonl"), model: "fake/synthetic", promptMode: promptModeAssistant, Ready: true}
	tab.Ctrl = control.New(control.Options{
		Runner:   &blockingRunner{started: make(chan struct{}), release: make(chan struct{})},
		Executor: executor, SessionDir: dir, SessionPath: tab.SessionPath, Jobs: manager,
	})
	other := &WorkspaceTab{ID: "other", Scope: "project", WorkspaceRoot: t.TempDir(), Ready: true}
	a.tabs[tab.ID], a.tabs[other.ID] = tab, other
	a.activeTabID, a.tabOrder = other.ID, []string{tab.ID, other.ID}
	// The fixture's Close runs after these TempDirs are removed. Drain any
	// foreground checkpoint writes and background jobs before removing them.
	t.Cleanup(func() {
		if ctrl := a.ctrlByTabID(tab.ID); ctrl != nil {
			ctrl.Retire()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := ctrl.WaitIdle(ctx); err != nil {
				t.Errorf("drain synthetic controller: %v", err)
			}
		}
	})
	return a, tab, manager, p
}

func lifecycleJob(m *jobs.Manager) {
	m.Start("bash", "synthetic", func(ctx context.Context, _ io.Writer) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	})
}

func TestTabLifecycleBusyReplacement(t *testing.T) {
	for _, op := range []string{"resume", "model", "mode", "effort"} {
		for _, busy := range []string{"idle", "running", "pending", "draining", "job"} {
			t.Run(op+"/"+busy, func(t *testing.T) {
				a, tab, manager, _ := lifecycleTarget(t)
				old, path := tab.Ctrl, tab.SessionPath
				if op == "model" {
					tab.model = "fake/previous"
				}
				switch busy {
				case "running":
					old.Send("synthetic")
				case "pending":
					tab.pendingSubmitCount = 1
					tab.pendingRuntimeSubmits = []pendingRuntimeSubmit{{input: "queued"}}
				case "draining":
					tab.pendingSubmitCount = 1
				case "job":
					lifecycleJob(manager)
				}
				var err error
				switch op {
				case "resume":
					dst := filepath.Join(old.SessionDir(), "other.jsonl")
					writeHistoryTestSession(t, dst, "replacement")
					_, err = a.ResumeSessionForTab(tab.ID, dst)
				case "model":
					err = a.SetModelForTab(tab.ID, "fake/synthetic")
				case "mode":
					err = a.SetConversationModeForTab(tab.ID, promptModeCoding)
				case "effort":
					err = a.SetEffortForTab(tab.ID, "auto")
				}
				if a.activeTabID != "other" || tab.runtimeReconfiguring {
					t.Fatal("changed focus or abandoned a runtime transition")
				}
				if busy == "idle" {
					if err != nil || (op == "resume" && old.SessionPath() == path) || (op != "resume" && tab.Ctrl == old) {
						t.Fatalf("idle replacement failed: %v", err)
					}
					return
				}
				if err == nil || tab.Ctrl != old || old.SessionPath() != path || old.Retired() {
					t.Fatalf("busy controller replaced or retired: %v", err)
				}
				if busy == "job" && len(old.Jobs()) != 1 || busy == "running" && !old.Running() ||
					(busy == "pending" || busy == "draining") && tab.pendingSubmitCount != 1 {
					t.Fatal("refusal interrupted work")
				}
			})
		}
	}
}

func pauseLifecycleBuild(t *testing.T, p *libraryProbe, run func() error) (func(), <-chan error) {
	t.Helper()
	pause := &libraryBuildPause{started: make(chan struct{}), resume: make(chan struct{})}
	p.pause.Store(pause)
	proceed := sync.OnceFunc(func() { close(pause.resume) })
	t.Cleanup(proceed)
	done := make(chan error, 1)
	go func() { done <- run() }()
	select {
	case <-pause.started:
	case err := <-done:
		t.Fatalf("build returned early: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("synthetic provider build did not start")
	}
	return proceed, done
}

func TestTabLifecycleLateJob(t *testing.T) {
	for _, op := range []string{"model", "mode", "effort"} {
		t.Run(op, func(t *testing.T) {
			a, tab, manager, p := lifecycleTarget(t)
			old := tab.Ctrl
			if op == "model" {
				tab.model = "fake/previous"
			}
			proceed, done := pauseLifecycleBuild(t, p, func() error {
				switch op {
				case "mode":
					return a.SetConversationModeForTab(tab.ID, promptModeCoding)
				case "effort":
					return a.SetEffortForTab(tab.ID, "auto")
				default:
					return a.SetModelForTab(tab.ID, "fake/synthetic")
				}
			})
			lifecycleJob(manager)
			proceed()
			if err := <-done; err == nil || tab.Ctrl != old || old.Retired() || len(old.Jobs()) != 1 || tab.runtimeReconfiguring {
				t.Fatalf("late job lost during publication: %v", err)
			}
		})
	}
}

func TestTabLifecycleJobGeneration(t *testing.T) {
	for _, kind := range []string{"bash", "task"} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "bound.jsonl")
			controller := func(resume bool) (*control.Controller, *jobs.Manager) {
				m := jobs.NewManager(event.Discard)
				executor := agent.New(nil, nil, agent.NewSession(""), agent.Options{Jobs: m}, event.Discard)
				c := control.New(control.Options{Executor: executor, Jobs: m, SessionDir: filepath.Dir(path)})
				if resume {
					c.Resume(agent.NewSession(""), path)
				} else {
					c.SetSessionPath(path)
				}
				return c, m
			}
			old, previous := controller(false)
			first := previous.Start(kind, "first", func(context.Context, io.Writer) (string, error) { return "old", nil })
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			done := previous.Wait(ctx, []string{first.ID}, 0)
			old.Close()
			if len(done) != 1 || done[0].Status != jobs.Done {
				t.Fatalf("first job did not finish: %+v", done)
			}
			current, next := controller(true)
			defer current.Close()
			ready := make(chan struct{})
			active := next.Start(kind, "second", func(ctx context.Context, out io.Writer) (string, error) {
				_, _ = io.WriteString(out, "new")
				close(ready)
				<-ctx.Done()
				return "", ctx.Err()
			})
			select {
			case <-ready:
			case <-ctx.Done():
				t.Fatal("second job did not start")
			}
			output, _, found := next.Output(first.ID)
			killed := next.Kill(first.ID)
			if found || killed || first.ID == active.ID {
				t.Fatalf("old=%s new=%s read=%q found=%v killed=%v", first.ID, active.ID, output, found, killed)
			}
			if _, _, ok := next.Output(kind + "-1"); ok || next.Kill(kind+"-1") || len(next.Wait(ctx, []string{first.ID}, 0)) != 0 {
				t.Fatal("legacy or previous ID resolved against the new controller")
			}
			if text, status, ok := next.Output(active.ID); !ok || status != jobs.Running || text != "new" || !next.Kill(active.ID) {
				t.Fatalf("legitimate ID no longer works: %q, %v, %v", text, status, ok)
			}
		})
	}
}

func TestTabLifecycleFinishedTurnInvalidatesBuild(t *testing.T) {
	a, tab, _, p := lifecycleTarget(t)
	old := tab.Ctrl
	proceed, done := pauseLifecycleBuild(t, p, func() error {
		return a.SetEffortForTab(tab.ID, "auto")
	})
	old.Send("synthetic intervening turn")
	old.Cancel()
	waitLibraryIdle(t, old)
	proceed()
	if err := <-done; err == nil || tab.Ctrl != old || old.Retired() || tab.runtimeReconfiguring {
		t.Fatalf("intervening turn did not invalidate the candidate: %v", err)
	}
}

func TestTabLifecycleSubmissionReservedForBuild(t *testing.T) {
	a, tab, _, p := lifecycleTarget(t)
	tab.model = "fake/previous"
	old := tab.Ctrl
	proceed, done := pauseLifecycleBuild(t, p, func() error {
		return a.SetModelForTab(tab.ID, "fake/synthetic")
	})
	if err := a.SubmitToTab(tab.ID, "synthetic queued message"); err != nil {
		t.Fatal(err)
	}
	if old.Running() || !a.TurnStatusForTab(tab.ID).Running {
		t.Fatal("submission was not reserved for the new runtime")
	}
	proceed()
	if err := <-done; err != nil || tab.Ctrl == old {
		t.Fatalf("reservation for this generation prevented publication: %v", err)
	}
	r := p.next(t)
	waitSlashNewWork(t, a)
	waitLibraryIdle(t, tab.Ctrl)
	if len(r.Messages) == 0 || r.Messages[len(r.Messages)-1].Content != "synthetic queued message" ||
		tab.pendingSubmitCount != 0 || len(tab.pendingRuntimeSubmits) != 0 || len(p.requests) != 0 {
		t.Fatalf("queued message lost, modified or replayed: queued=%d, requests=%d", tab.pendingSubmitCount, len(p.requests))
	}
}

func TestTabLifecycleDetachedBuildCannotPersist(t *testing.T) {
	a, tab, _, p := lifecycleTarget(t)
	a.ctx = nil
	tab.Ctrl.Close()
	tab.Ctrl, tab.Ready = nil, false
	tab.SessionPath = filepath.Join(desktopSessionDir(tab.WorkspaceRoot), "building.jsonl")
	proceed, done := pauseLifecycleBuild(t, p, func() error {
		a.buildTabController(tab)
		return nil
	})
	err := a.CloseTab(tab.ID)
	proceed()
	<-done
	if err != nil || tab.Ctrl != nil {
		t.Fatalf("close during startup: %v", err)
	}
	if _, err := os.Stat(agent.BranchMetaPath(tab.SessionPath)); !os.IsNotExist(err) || loadTopicTitle(tab.WorkspaceRoot, tab.TopicID) != "" {
		t.Fatal("detached build wrote branch metadata or recreated the topic index")
	}
}

func TestTabLifecycleCloseRechecksOwnerBeforeSnapshot(t *testing.T) {
	a, tab, manager, _ := lifecycleTarget(t)
	old, path := tab.Ctrl, tab.SessionPath
	defer old.Close()
	stopping, finish := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(finish) })
	defer release()
	manager.Start("task", "synthetic", func(ctx context.Context, _ io.Writer) (string, error) {
		<-ctx.Done()
		close(stopping)
		<-finish
		return "", ctx.Err()
	})
	done := make(chan error, 1)
	go func() { done <- a.CloseTab(tab.ID) }()
	select {
	case <-stopping:
	case <-time.After(5 * time.Second):
		t.Fatal("close did not stop background work")
	}

	// A replacement owner may reuse both the logical ID and the saved path.
	replacement := &WorkspaceTab{ID: tab.ID, WorkspaceRoot: tab.WorkspaceRoot, SessionPath: path}
	a.mu.Lock()
	a.tabs[tab.ID] = replacement
	a.mu.Unlock()
	writeHistoryTestSession(t, path, "new owner")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if err := <-done; err == nil || a.tabByID(tab.ID) != replacement {
		t.Fatalf("late close detached the replacement: %v", err)
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != string(before) {
		t.Fatalf("late close overwrote the new owner's transcript: %v", err)
	}
}

type lifecycleRunner struct {
	started, cancelled, finish chan struct{}
}

func (r *lifecycleRunner) Run(ctx context.Context, _ string) error {
	close(r.started)
	<-ctx.Done()
	close(r.cancelled)
	<-r.finish
	return ctx.Err()
}

func TestTabLifecycleCloseWaitsForActualExit(t *testing.T) {
	a, tab, _, _ := lifecycleTarget(t)
	tab.Ctrl.Close()
	r := &lifecycleRunner{make(chan struct{}), make(chan struct{}), make(chan struct{})}
	finish := sync.OnceFunc(func() { close(r.finish) })
	defer finish()
	ctrl := control.New(control.Options{Runner: r})
	tab.Ctrl = ctrl
	ctrl.Send("synthetic")
	<-r.started
	done := make(chan error, 1)
	go func() { done <- a.CloseTab(tab.ID) }()
	select {
	case <-r.cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("close never requested cancellation")
	}
	if !ctrl.Retired() || a.tabByID(tab.ID) != tab {
		t.Error("old owner can still accept work or be reopened before teardown")
	}
	if err := a.SubmitToTab(tab.ID, "must not queue while closing"); err == nil || tab.pendingSubmitCount != 0 {
		t.Fatalf("closing tab accepted new work: %v", err)
	}
	finish()
	if err := <-done; err != nil || ctrl.Running() || a.tabByID(tab.ID) != nil {
		t.Fatalf("close did not drain and detach the target: %v", err)
	}
}
