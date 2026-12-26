package main

import (
	"context"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func TestStudioAuditReplacementDuringDrain(t *testing.T) {
	m := jobs.NewManager(nil)
	ctrl := control.New(control.Options{Jobs: m, ProviderKind: "synthetic"})
	defer ctrl.Close()
	tab := &WorkspaceTab{ID: "a", Ready: true, Ctrl: ctrl}
	app := &App{tabs: map[string]*WorkspaceTab{"a": tab}}
	drain, stopping := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(drain) })
	defer unblock()
	j := m.Start("exec_command", "audit", func(ctx context.Context, _ io.Writer) (string, error) {
		<-ctx.Done()
		close(stopping)
		<-drain
		return "", ctx.Err()
	})
	check := func() error {
		app.mu.RLock()
		defer app.mu.RUnlock()
		_, err := tab.replacementStateLocked(0)
		return err
	}
	if check() == nil {
		t.Fatal("running command did not block model replacement")
	}
	if err := app.StopStudioJob("a", j.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopping:
	case <-time.After(3 * time.Second):
		t.Fatal("job did not observe cancellation")
	}
	if _, ok := j.Receipt(); ok || j.ExecutionStatus() != jobs.Running {
		t.Fatal("expected a draining worker")
	}
	if check() == nil {
		t.Errorf("model replacement allowed mid-drain: Jobs=%d execution=%s", len(ctrl.Jobs()), j.ExecutionStatus())
	}
	unblock()
	m.Wait(t.Context(), []string{j.ID}, 3)
	if j.ExecutionStatus() != jobs.Killed || check() != nil {
		t.Fatal("model replacement still blocked after drain")
	}
}

func auditEventually(t *testing.T, ready func() bool) {
	t.Helper()
	for deadline := time.Now().Add(4 * time.Second); !ready(); {
		if time.Now().After(deadline) {
			t.Fatal("desktop admission failed to reach the expected barrier")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestStudioAuditInactiveTab(t *testing.T) {
	for _, action := range []string{"cancel", "replace-controller", "pending-input", "disable-resume"} {
		t.Run(action, func(t *testing.T) {
			reg := tool.NewRegistry()
			op := studioTestCommand{release: make(chan struct{}), wrote: make(chan struct{})}
			reg.Add(op)
			p := testutil.NewMock("synthetic-first", testutil.Turn{ToolCalls: []provider.ToolCall{{
				Name: "exec_command", ID: "a", Arguments: `{"command":"echo audit","run_in_background":true}`,
			}}}, testutil.Turn{Text: "unexpected wake"})
			m := jobs.NewManager(nil)
			a := agent.New(p, reg, agent.NewSession(""), agent.Options{Jobs: m}, event.Discard)
			ctrl := control.New(control.Options{Executor: a, Runner: a, Jobs: m, ProviderKind: "synthetic", ModelRef: "synthetic/first", Sink: event.Discard})
			defer ctrl.Close()
			other := control.New(control.Options{Jobs: jobs.NewManager(nil), ProviderKind: "synthetic", ModelRef: "synthetic/second"})
			defer other.Close()
			tab := &WorkspaceTab{ID: "a", Ready: true, Ctrl: ctrl}
			app := &App{tabs: map[string]*WorkspaceTab{"a": tab, "b": {ID: "b", Ready: true, Ctrl: other}}, activeTabID: "a"}
			app.bindStudioJobs(tab, ctrl)
			ctrl.Send("run audit")
			auditEventually(t, func() bool { return ctrl.TurnStatus().Outcome == control.TurnOutcomeBackground })
			app.mu.Lock()
			app.activeTabID = "b"
			app.mu.Unlock()
			items := app.StudioJobsForTab("a")
			if len(items) != 1 || !items[0].AutoResume || p.CallCount() != 1 {
				t.Fatal("missing armed wait")
			}
			id := items[0].ID
			if action == "cancel" {
				turn := ctrl.TurnStatus().TurnID
				if app.RequestCancelTurnForTab("b", turn).Accepted || !app.RequestCancelTurnForTab("a", turn).Accepted {
					t.Fatal("cancel did not respect original tab and turn")
				}
				results := m.Wait(t.Context(), []string{id}, 3)
				if len(results) != 1 || results[0].Status != jobs.Killed {
					t.Fatal("inactive worker survived cancellation")
				}
			} else {
				// Wait for admission's first check, then invalidate its snapshot
				// while it is parked behind the same lock as a manual submission.
				tab.submitMu.Lock()
				unlock := sync.OnceFunc(tab.submitMu.Unlock)
				defer unlock()
				close(op.release)
				auditEventually(t, func() bool { return app.admittedWork.Load() == 1 })
				switch action {
				case "replace-controller":
					next := control.New(control.Options{Jobs: jobs.NewManager(nil), ProviderKind: "synthetic", ModelRef: "synthetic/replacement"})
					defer next.Close()
					app.mu.Lock()
					tab.Ctrl = next
					app.mu.Unlock()
					if _, err := app.StudioJobOutput("a", id); err == nil {
						t.Fatal("replacement tab inherited retired command output")
					}
				case "pending-input":
					app.mu.Lock()
					tab.pendingSubmitCount++
					app.mu.Unlock()
				case "disable-resume":
					if err := app.DisableStudioJobResume("a", id); err != nil {
						t.Fatal(err)
					}
				}
				unlock()
				auditEventually(t, func() bool {
					return app.admittedWork.Load() == 0 && !ctrl.BackgroundJobs()[0].AutoResume
				})
			}
			if p.CallCount() != 1 || ctrl.Running() || other.Running() || app.activeTabID != "b" || app.admittedWork.Load() != 0 {
				t.Fatal("revoked wake ran, switched tab or retained admission")
			}
		})
	}
}
