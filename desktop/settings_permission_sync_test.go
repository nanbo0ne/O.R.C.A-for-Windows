package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

// No interpreter: execution is observable solely via this in-memory counter.
type permissionSyncProbe struct {
	calls, resets atomic.Int32
	reg           *tool.Registry
}

func (*permissionSyncProbe) Name() string            { return "python_repl_exec" }
func (*permissionSyncProbe) Description() string     { return "synthetic" }
func (*permissionSyncProbe) ReadOnly() bool          { return false }
func (*permissionSyncProbe) Schema() json.RawMessage { return json.RawMessage("{\"type\":\"object\"}") }
func (p *permissionSyncProbe) Execute(context.Context, json.RawMessage) (string, error) {
	p.calls.Add(1)
	return strings.Repeat("x", 32000) + "needle-synthetic" + strings.Repeat("y", 16000), nil
}

func permissionSyncTarget(t *testing.T, a *App) (*WorkspaceTab, *permissionSyncProbe) {
	t.Helper()
	dir := t.TempDir()
	p := new(permissionSyncProbe)
	reg := tool.NewRegistry()
	p.reg = reg
	reg.Add(p)
	runtime := agent.NewRuntimeTools(reg)
	runtime.ResetProcesses = func() { p.resets.Add(1) }
	mock := testutil.NewMock("synthetic")
	for _, id := range []string{"one", "two", "three"} {
		mock.Append(testutil.Turn{ToolCalls: []provider.ToolCall{{ID: id, Name: p.Name(), Arguments: "{\"code\":\"synthetic\"}"}}}, testutil.Turn{Text: "finished"})
	}
	executor := agent.New(mock, reg, agent.NewSession("synthetic"), agent.Options{RuntimeTools: runtime}, event.Discard)
	path := filepath.Join(dir, "background.jsonl")
	c := control.New(control.Options{
		Runner: executor, Executor: executor, Policy: permission.New("ask", nil, nil, nil),
		SessionDir: dir, SessionPath: path, Cleanup: runtime.Close,
	})
	c.SetToolApprovalMode(control.ToolApprovalYolo)
	tab := &WorkspaceTab{ID: "background", Scope: "project", TopicID: "background", WorkspaceRoot: t.TempDir(), Ctrl: c, SessionPath: path, Ready: true, model: "fake/synthetic"}
	a.tabs[tab.ID] = tab
	a.tabOrder = append(a.tabOrder, tab.ID)
	return tab, p
}

func TestDesktopPermissionRuleReachesOpenTabs(t *testing.T) {
	a, _ := libraryFixture(t)
	libraryTab(t, a, "active", "project")
	other, probe := permissionSyncTarget(t, a)
	run := func() {
		t.Helper()
		if err := other.Ctrl.RunTurn(t.Context(), "synthetic"); err != nil {
			t.Fatal(err)
		}
	}
	run()
	if probe.calls.Load() != 1 {
		t.Fatal("synthetic control call was not executed")
	}
	ctrl, session, path := other.Ctrl, other.Ctrl.SessionIdentity(), other.Ctrl.SessionPath()
	history := ctrl.History()
	raw, err := json.Marshal(history)
	if err != nil {
		t.Fatal(err)
	}
	ref := regexp.MustCompile("tr_[a-f0-9]{32}").FindString(string(raw))
	reader, ok := probe.reg.Get("read_tool_result")
	if ref == "" || !ok {
		t.Fatal("synthetic large output was not retained")
	}
	args, _ := json.Marshal(map[string]string{"ref": ref, "search": "needle-synthetic"})
	if text, err := reader.Execute(t.Context(), args); err != nil || !strings.Contains(text, "needle-synthetic") {
		t.Fatalf("synthetic result unavailable before update: %v", err)
	}
	before := probe.resets.Load()
	if err := a.AddPermissionRule("deny", probe.Name()); err != nil {
		t.Fatal(err)
	}
	if probe.resets.Load() == before {
		t.Error("idle background tab retained its old process and result scope")
	}
	reset := probe.resets.Load()
	if err := a.AddPermissionRule("deny", probe.Name()); err != nil || probe.resets.Load() != reset {
		t.Fatalf("duplicate rule unnecessarily reset tools: %v", err)
	}
	if ctrl != other.Ctrl || ctrl.SessionIdentity() != session || ctrl.SessionPath() != path || len(ctrl.History()) != len(history) {
		t.Fatal("permission update discarded the conversation")
	}
	current, ok := probe.reg.Get("read_tool_result")
	if !ok {
		t.Fatal("no result reader after update")
	}
	for _, r := range []tool.Tool{reader, current} {
		if _, err := r.Execute(t.Context(), args); err == nil {
			t.Error("old result still readable after tightening permissions")
		}
	}
	if err := a.SetActiveTab(other.ID); err != nil {
		t.Fatal(err)
	}
	run()
	if got := probe.calls.Load(); got != 1 {
		t.Fatalf("background tab executed a denied tool: calls=%d, want 1", got)
	}
	if err := a.RemovePermissionRule("deny", probe.Name()); err != nil {
		t.Fatal(err)
	}
	run()
	if probe.calls.Load() != 2 {
		t.Fatal("removed denial still applied")
	}
}

func TestDesktopPermissionModeAndProjectRecovery(t *testing.T) {
	a, _ := libraryFixture(t)
	libraryTab(t, a, "active", "project")
	other, probe := permissionSyncTarget(t, a)
	project := config.ProjectConfigPath(other.WorkspaceRoot)
	if err := os.MkdirAll(filepath.Dir(project), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(project, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	before := probe.resets.Load()
	write("[permissions\n")
	if err := a.SetPermissionMode("deny"); err == nil {
		t.Fatal("accepted unreadable workspace policy")
	}
	if probe.resets.Load() != before || config.LoadForEdit(config.UserConfigPath()).Permissions.Mode == "deny" {
		t.Fatal("bad project left a partially committed change")
	}
	write("[permissions]\nask = [\"conversation_read\"]\n")
	if err := a.SetPermissionMode("deny"); err != nil {
		t.Fatal(err)
	}
	if err := other.Ctrl.RunTurn(t.Context(), "denied synthetic"); err != nil {
		t.Fatal(err)
	}
	if probe.calls.Load() != 0 {
		t.Fatal("writer fallback deny was ignored in a background tab")
	}
	global := config.LoadForEdit(config.UserConfigPath()).Permissions
	if global.Mode != "deny" || len(global.Ask) != 0 {
		t.Fatal("project rules leaked into the global config")
	}
	local, err := tabPermissionPolicy(other.WorkspaceRoot, global)
	if err != nil || local.Decide("conversation_history_read", true, nil) != permission.Ask {
		t.Fatalf("missing local history restriction: %v", err)
	}
	if err := a.SetPermissionMode("ask"); err != nil {
		t.Fatal(err)
	}
	if err := other.Ctrl.RunTurn(t.Context(), "allowed synthetic"); err != nil || probe.calls.Load() != 1 {
		t.Fatalf("session approval mode did not recover: %v", err)
	}
}

func TestDesktopPermissionAdmissionDuringUpdate(t *testing.T) {
	for _, commit := range []bool{false, true} {
		name := "abort"
		if commit {
			name = "commit"
		}
		t.Run(name, func(t *testing.T) {
			a, _ := libraryFixture(t)
			tab, probe := permissionSyncTarget(t, a)
			ctrl := tab.Ctrl
			finish, err := ctrl.BeginPermissionUpdate()
			if err != nil {
				t.Fatal(err)
			}
			defer finish(nil)
			started, result := make(chan struct{}), make(chan error, 1)
			go func() {
				close(started)
				result <- ctrl.RunTurn(t.Context(), "racing synthetic")
			}()
			<-started
			select {
			case err := <-result:
				t.Fatalf("turn passed a reserved controller: %v", err)
			case <-time.After(40 * time.Millisecond):
			}
			want := int32(1)
			if commit {
				deny := permission.New("ask", nil, nil, []string{probe.Name()})
				finish(&deny)
				want = 0
			} else {
				finish(nil)
			}
			select {
			case err := <-result:
				if err != nil || probe.calls.Load() != want {
					t.Fatalf("wrong admission after %s: calls=%d, want %d; err=%v", name, probe.calls.Load(), want, err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("turn did not resume")
			}
		})
	}
}

func TestDesktopPermissionBusyIsRetryable(t *testing.T) {
	for _, kind := range []string{"turn", "queued", "draining", "job", "building"} {
		t.Run(kind, func(t *testing.T) {
			a, p := libraryFixture(t)
			tab := libraryTab(t, a, "busy", "project")
			active := libraryTab(t, a, "active", "project")
			saved, err := os.ReadFile(config.UserConfigPath())
			if err != nil {
				t.Fatal(err)
			}
			var finish func()
			switch kind {
			case "turn":
				if err := a.SubmitToTab(tab.ID, "hold-fixture"); err != nil {
					t.Fatal(err)
				}
				p.next(t)
				finish = func() {
					if !tab.Ctrl.Running() {
						t.Error("running turn was cancelled")
					}
					close(p.release)
					waitLibraryIdle(t, tab.Ctrl)
				}
			case "queued":
				gen := a.beginTabRuntimeReconfigure(tab)
				if err := a.SubmitToTab(tab.ID, "queued-synthetic"); err != nil {
					t.Fatal(err)
				}
				a.finishTabRuntimeReconfigure(tab, gen, false)
				finish = func() {
					if tab.pendingSubmitCount != 1 || len(tab.pendingRuntimeSubmits) != 1 {
						t.Fatal("accepted work was lost")
					}
					a.finishTabRuntimeReconfigure(tab, a.beginTabRuntimeReconfigure(tab), true)
					r := p.next(t)
					if !strings.Contains(r.Messages[len(r.Messages)-1].Content, "queued-synthetic") {
						t.Fatal("wrong turn resumed")
					}
					waitLibraryIdle(t, tab.Ctrl)
					waitSlashNewWork(t, a)
				}
			case "draining":
				tab.pendingSubmitCount = 1
				finish = func() { tab.pendingSubmitCount = 0 }
			case "job":
				m := jobs.NewManager(nil)
				tab.Ctrl.Close()
				tab.Ctrl = control.New(control.Options{Jobs: m})
				m.Start("task", "synthetic", func(ctx context.Context, _ io.Writer) (string, error) {
					<-ctx.Done()
					return "", ctx.Err()
				})
				finish = func() {
					if len(tab.Ctrl.Jobs()) != 1 {
						t.Error("background job was cancelled")
					}
					m.Reset()
				}
			case "building":
				tab.runtimeMu.Lock()
				finish = tab.runtimeMu.Unlock
			}
			old, foreground := tab.Ctrl, active.Ctrl
			err = a.AddPermissionRule("deny", "python_repl_exec")
			finish()
			if err == nil || tab.Ctrl != old || active.Ctrl != foreground {
				t.Fatal("permission change succeeded or swapped controllers while busy")
			}
			if got, err := os.ReadFile(config.UserConfigPath()); err != nil || string(got) != string(saved) {
				t.Fatal("rejected permission change modified the user configuration")
			}
			if err := a.AddPermissionRule("deny", "python_repl_exec"); err != nil {
				t.Fatalf("retry after becoming idle: %v", err)
			}
		})
	}
}
