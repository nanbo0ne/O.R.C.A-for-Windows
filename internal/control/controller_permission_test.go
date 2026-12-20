package control

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
)

func TestSingleModelSessionGrantBoundary(t *testing.T) {
	for _, action := range []string{"new", "clear", "resume", "lease", "same"} {
		t.Run(action, func(t *testing.T) {
			dir := t.TempDir()
			executor := agent.New(nil, nil, agent.NewSession("synthetic"), agent.Options{}, event.Discard)
			var c *Controller
			prompts := 0
			c = New(Options{
				Runner: executor, Executor: executor, SessionDir: dir, SessionPath: filepath.Join(dir, "old.jsonl"),
				Policy: permission.New("ask", nil, nil, nil),
				Sink: event.FuncSink(func(e event.Event) {
					if e.Kind == event.ApprovalRequest {
						prompts++
						c.Approve(e.Approval.ID, prompts == 1, true, false)
					}
				}),
			})
			defer c.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			check := func() bool {
				t.Helper()
				// Only drive the approval bridge. No shell is registered or invoked.
				allow, _, err := c.newInteractiveGate().Check(ctx, "host_command", []byte("{\"command\":\"synthetic\"}"), false)
				if err != nil {
					t.Fatal(err)
				}
				return allow
			}
			if !check() || !check() || prompts != 1 {
				t.Fatal("session grant was not reusable within its own session")
			}
			switch action {
			case "new":
				if err := c.NewSession(); err != nil {
					t.Fatal(err)
				}
			case "clear":
				if err := c.ClearSession(); err != nil {
					t.Fatal(err)
				}
			case "resume":
				c.Resume(agent.NewSession("other"), filepath.Join(dir, "other.jsonl"))
			case "lease":
				replacement := agent.NewSession("synthetic")
				if err := replacement.Save(c.SessionPath()); err != nil {
					t.Fatal(err)
				}
				c.refreshSessionFromDisk()
				if c.SessionIdentity() != replacement.ConversationID() {
					t.Fatal("equal-length replacement did not change the conversation identity")
				}
			case "same":
				c.Resume(executor.Session(), c.SessionPath())
				if !check() || prompts != 1 {
					t.Fatal("same-session refresh lost its grant")
				}
				return
			}
			if check() || prompts != 2 {
				t.Fatalf("%s inherited an old grant: prompts=%d, want a fresh denial", action, prompts)
			}
		})
	}
}

func TestSingleModelLateApprovalCannotGrantNextSession(t *testing.T) {
	dir := t.TempDir()
	executor := agent.New(nil, nil, agent.NewSession("synthetic"), agent.Options{}, event.Discard)
	requests := make(chan string, 1)
	c := New(Options{
		Runner: executor, Executor: executor, SessionDir: dir, SessionPath: filepath.Join(dir, "old.jsonl"),
		Policy: permission.New("ask", nil, nil, nil),
		Sink: event.FuncSink(func(e event.Event) {
			if e.Kind == event.ApprovalRequest {
				requests <- e.Approval.ID
			}
		}),
	})
	defer c.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, _, err := c.requestApproval(ctx, "host_command", "synthetic")
		done <- err
	}()
	select {
	case id := <-requests:
		if _, err := c.BeginPermissionUpdate(); err == nil {
			t.Fatal("accepted update during pending approval")
		}
		if err := c.NewSession(); err != nil {
			t.Fatal(err)
		}
		c.Approve(id, true, true, false)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(c.granted) != 0 {
		t.Fatal("late approval reached the new session")
	}
}

func TestPermissionUpdateAppliesToChildAndRetiresResults(t *testing.T) {
	p := permission.New("ask", nil, nil, nil)
	p.WorkspaceDir = t.TempDir()
	p.PatchPaths = func(json.RawMessage) ([]string, error) { return []string{"synthetic.txt"}, nil }
	child := permission.NewGate(p, nil)
	m := jobs.NewManager(nil)
	c := New(Options{Policy: p, Jobs: m})
	defer c.Close()
	c.SetToolApprovalMode(ToolApprovalYolo)
	c.granted["host_command"] = true
	j := m.Start("task", "synthetic", func(context.Context, io.Writer) (string, error) { return "synthetic", nil })
	if got := m.Wait(t.Context(), []string{j.ID}, 3); len(got) != 1 {
		t.Fatal("fixture did not finish")
	}
	if _, _, ok := m.Output(j.ID); !ok {
		t.Fatal("completed job missing before permission change")
	}
	finish, err := c.BeginPermissionUpdate()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.BeginPermissionUpdate(); err == nil {
		t.Fatal("duplicate reservation")
	}
	finish(nil)
	if _, _, ok := m.Output(j.ID); !ok || !c.granted["host_command"] {
		t.Fatal("aborting an update expired prior state")
	}
	finish, err = c.BeginPermissionUpdate()
	if err != nil {
		t.Fatal(err)
	}
	deny := permission.New("ask", nil, nil, []string{"python_repl_exec"})
	finish(&deny)
	if _, _, ok := m.Output(j.ID); ok || len(c.granted) != 0 {
		t.Fatal("permission change retained completed jobs or temporary grants")
	}
	if got := p.Snapshot(); got.WorkspaceDir != p.WorkspaceDir || got.PatchPaths == nil {
		t.Fatal("workspace bindings lost")
	}
	deny.Deny[0].Tool = "unrelated"
	for _, gate := range []*permission.Gate{child, c.newInteractiveGate()} {
		if ok, _, err := gate.Check(t.Context(), "python_repl_exec", []byte("{}"), false); err != nil || ok {
			t.Fatalf("old rules still in force: allowed=%v err=%v", ok, err)
		}
	}
	c.Retire()
	if _, err := c.BeginPermissionUpdate(); !errors.Is(err, ErrControllerRetired) {
		t.Fatalf("revived retired controller: %v", err)
	}
}
