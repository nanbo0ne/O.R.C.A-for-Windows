package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
)

func TestStudioBackgroundCommandDeadline(t *testing.T) {
	if !studioLocalProfile(t) {
		return
	}
	app, tab := studioLocalDraft(t)
	root := tab.WorkspaceRoot
	procs := builtin.NewCommandSessions(builtin.Workspace{Dir: root, BashTimeout: time.Minute}, []string{
		"HOME=" + root, "USERPROFILE=" + root, "TEMP=" + root, "TMP=" + root, "APPDATA=" + root, "LOCALAPPDATA=" + root,
	})
	defer procs.Close()
	reg := tool.NewRegistry()
	for _, op := range procs.Tools(agent.ParentSession) {
		reg.Add(op)
	}
	p := testutil.NewMock("synthetic", testutil.Turn{ToolCalls: []provider.ToolCall{{
		Name: "exec_command", ID: "deadline", Arguments: `{"shell":"powershell","command":"Start-Sleep -Seconds 30","run_in_background":true,"timeout_ms":60000}`,
	}}}, testutil.Turn{Text: "timeout acknowledged"})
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
	tab.Ctrl, tab.Ready = ctrl, true
	app.bindStudioJobs(tab, ctrl)
	if err := app.SetStudioBackgroundTimeout(2); err != nil {
		t.Fatal(err)
	}
	ctrl.Send("synthetic timeout")
	for _, want := range []event.TurnOutcome{control.TurnOutcomeBackground, event.TurnOutcomeSuccess} {
		select {
		case e := <-done:
			if e.Outcome != want || e.Err != nil {
				t.Fatalf("turn=%v, want %v; error=%v", e.Outcome, want, e.Err)
			}
		case <-time.After(12 * time.Second):
			t.Fatalf("timeout waiting for %v", want)
		}
		if want == control.TurnOutcomeBackground {
			if p.CallCount() != 1 || ctrl.Running() {
				t.Fatal("foreground still active while background command runs")
			}
			if err := app.SetStudioBackgroundTimeout(60); err != nil {
				t.Fatal(err)
			}
		}
	}
	list := app.StudioJobsForTab(tab.ID)
	if len(list) != 1 || list[0].Status != string(jobs.TimedOut) || list[0].AutoResume || p.CallCount() != 2 {
		t.Fatalf("unexpected terminal jobs=%+v, calls=%d", list, p.CallCount())
	}
	var receipts, users int
	for _, msg := range p.Requests()[1].Messages {
		switch msg.Role {
		case provider.RoleUser:
			users++
		case provider.RoleTool:
			var receipt jobs.Receipt
			if json.Unmarshal([]byte(msg.Content), &receipt) != nil || receipt.ID != list[0].ID ||
				receipt.Status != jobs.TimedOut || msg.ToolCallID != "deadline" {
				t.Fatal("invalid timeout receipt")
			}
			receipts++
		}
	}
	if receipts != 1 || users != 1 {
		t.Fatalf("receipts=%d users=%d", receipts, users)
	}
}
