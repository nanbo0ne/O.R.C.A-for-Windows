package main

import (
	"context"
	"encoding/json"
	"io"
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

type studioTestCommand struct{ release, wrote chan struct{} }

func (studioTestCommand) Name() string            { return "exec_command" }
func (studioTestCommand) Description() string     { return "synthetic" }
func (studioTestCommand) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (studioTestCommand) ReadOnly() bool          { return false }
func (op studioTestCommand) Execute(ctx context.Context, _ json.RawMessage) (string, error) {
	scope, _ := jobs.ScopeFromContext(ctx)
	j, err := scope.StartIfActive(ctx, "exec_command", "synthetic", func(ctx context.Context, w io.Writer) (string, error) {
		io.WriteString(w, "only-a")
		close(op.wrote)
		select {
		case <-op.release:
			jobs.ReportExit(w, 0)
			return "", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	})
	if err != nil {
		return "", err
	}
	return j.ID, nil
}

func TestStudioJobsOriginalTabOnly(t *testing.T) {
	op := studioTestCommand{make(chan struct{}), make(chan struct{})}
	reg := tool.NewRegistry()
	reg.Add(op)
	p := testutil.NewMock("synthetic", testutil.Turn{ToolCalls: []provider.ToolCall{{Name: "exec_command", ID: "test", Arguments: `{"command":"synthetic","run_in_background":true}`}}}, testutil.Turn{Text: "finished"})
	done := make(chan event.Event, 4)
	sink := event.Sync(event.Lifecycle(event.FuncSink(func(e event.Event) {
		if e.Kind == event.TurnDone {
			done <- e
		}
	})))
	m := jobs.NewManager(nil)
	ag := agent.New(p, reg, agent.NewSession(""), agent.Options{Jobs: m}, sink)
	ctrl := control.New(control.Options{Executor: ag, Runner: ag, Jobs: m, ProviderKind: "synthetic", ModelRef: "synthetic/test", Sink: sink})
	defer ctrl.Close()
	tab := &WorkspaceTab{ID: "a", Ctrl: ctrl, Ready: true}
	other := &WorkspaceTab{ID: "b", Ctrl: control.New(control.Options{Jobs: jobs.NewManager(nil)}), Ready: true}
	defer other.Ctrl.Close()
	app := &App{tabs: map[string]*WorkspaceTab{"a": tab, "b": other}, activeTabID: "a"}
	app.bindStudioJobs(tab, ctrl)
	await := func(want event.TurnOutcome) {
		t.Helper()
		select {
		case e := <-done:
			if e.Outcome != want || e.Err != nil {
				t.Fatalf("turn: %s %v", e.Outcome, e.Err)
			}
		case <-time.After(4 * time.Second):
			t.Fatalf("missing %s", want)
		}
	}
	ctrl.Send("run synthetic command")
	await(control.TurnOutcomeBackground)
	select {
	case <-op.wrote:
	case <-time.After(3 * time.Second):
		t.Fatal("job failed to write")
	}
	app.mu.Lock()
	app.activeTabID = "b"
	app.mu.Unlock()
	items := app.StudioJobsForTab("a")
	if len(items) != 1 || !items[0].AutoResume || items[0].Status != "running" {
		t.Fatalf("jobs=%+v", items)
	}
	id := items[0].ID
	for _, wrong := range []string{"", "unknown", "b"} {
		if got := app.StudioJobsForTab(wrong); got == nil || len(got) != 0 {
			t.Fatal("expected empty scoped array")
		}
		if _, err := app.StudioJobOutput(wrong, id); err == nil || app.StopStudioJob(wrong, id) == nil || app.DisableStudioJobResume(wrong, id) == nil {
			t.Fatal("foreign access permitted")
		}
	}
	for range 2 {
		out, err := app.StudioJobOutput("a", id)
		if err != nil || out.Output != "only-a" {
			t.Fatalf("preview: %+v %v", out, err)
		}
	}
	if ctrl.Running() || p.CallCount() != 1 {
		t.Fatal("polling or foreground retained")
	}
	close(op.release)
	await(event.TurnOutcomeSuccess)
	out, _, _ := m.Output(id)
	if out != "only-a" || p.CallCount() != 2 || app.activeTabID != "b" || other.Ctrl.Running() {
		t.Fatal("wrong reader or conversation")
	}
	j := app.StudioJobsForTab("a")[0]
	if j.AutoResume || j.Status != "done" || j.ExitCode == nil || *j.ExitCode != 0 || j.FinishedAt == 0 {
		t.Fatalf("terminal=%+v", j)
	}
}

func TestStudioJobsAdmissionFailClosed(t *testing.T) {
	for _, mode := range []string{"retired", "shutdown", "read-only", "old-tab", "old-controller", "new-tools", "pending", "rebuilding", "not-ready", "closing", "updating", "missing-model"} {
		t.Run(mode, func(t *testing.T) {
			c := control.New(control.Options{ProviderKind: "synthetic"})
			defer c.Close()
			tab := &WorkspaceTab{ID: "tab", Ctrl: c, Ready: true}
			a := &App{tabs: map[string]*WorkspaceTab{"tab": tab}}
			switch mode {
			case "retired":
				c.Retire()
			case "shutdown":
				a.forceQuit.Store(true)
			case "read-only":
				tab.ReadOnly = true
			case "old-tab":
				a.tabs["tab"] = &WorkspaceTab{ID: "tab", Ctrl: c, Ready: true}
			case "old-controller":
				tab.Ctrl = nil
			case "new-tools":
				a.toolLibraryRevision++
			case "pending":
				tab.pendingSubmitCount = 1
			case "rebuilding":
				tab.runtimeReconfiguring = true
			case "not-ready":
				tab.Ready = false
			case "closing":
				tab.closing = true
			case "updating":
				a.updateApplying.Store(true)
			case "missing-model":
				tab.modelUnavailable = true
			}
			if release, ok := a.admitStudioResume("tab", tab, c); ok {
				release()
				t.Fatal("stale admission")
			}
			if a.admittedWork.Load() != 0 {
				t.Fatal("leaked work reservation")
			}
		})
	}
}
