package builtin_test

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
)

func backgroundTools(t *testing.T, dir string) map[string]tool.Tool {
	t.Helper()
	ws := builtin.Workspace{Dir: dir}
	tools := make(map[string]tool.Tool)
	for _, b := range ws.Tools("bash", "bash_output", "wait", "kill_shell") {
		tools[b.Name()] = b
	}
	if len(tools) != 4 {
		t.Fatalf("missing background tools: %v", tools)
	}
	return tools
}

func TestBackgroundBashSessionBoundary(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("BASH_ENV", "")
	tools := backgroundTools(t, dir)
	reg := tool.NewRegistry()
	for _, b := range tools {
		reg.Add(b)
	}
	m := jobs.NewManager(nil)
	a := agent.New(nil, reg, agent.NewSession(""), agent.Options{Jobs: m}, nil)
	c := control.New(control.Options{Executor: a, Jobs: m})
	defer c.Close()
	first, endTurn := context.WithCancel(jobs.WithManager(context.Background(), m))
	defer endTurn()
	b := tools["bash"]
	_, err := b.Execute(first, []byte(`{"command":"echo synthetic-a; sleep 30; echo delayed-a","run_in_background":true}`))
	if err != nil {
		t.Fatal(err)
	}
	endTurn()
	next := jobs.WithManager(context.Background(), m)
	a.SetGate(nil)
	running := c.Jobs()
	if len(running) != 1 {
		t.Fatalf("turn end lost the job: %+v", running)
	}
	id := running[0].ID
	byID := []byte(`{"job_id":"` + id + `"}`)
	waitID := []byte(`{"job_ids":["` + id + `"],"timeout_seconds":1}`)
	deadline := time.Now().Add(10 * time.Second)
	for {
		out, err := tools["bash_output"].Execute(next, byID)
		if err != nil || !strings.Contains(out, "running") || time.Now().After(deadline) {
			t.Fatalf("next turn did not see the original running shell: %q, %v", out, err)
		}
		if strings.Contains(out, "synthetic-a") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if err := c.NewSession(); err != nil {
		t.Fatal(err)
	}
	if old := c.Jobs(); len(old) != 0 {
		t.Fatalf("controller retained previous session jobs: %+v", old)
	}
	fresh := jobs.WithManager(context.Background(), m)
	for _, args := range [][]byte{nil, []byte(`{}`), waitID} {
		out, err := tools["wait"].Execute(fresh, args)
		if err != nil || out != "No background jobs to wait for." {
			t.Fatalf("wait(%s) returned the prior shell: %q, %v", args, out, err)
		}
	}
	if out, err := tools["bash_output"].Execute(fresh, byID); err == nil || out != "" {
		t.Fatalf("old shell still readable: %q, %v", out, err)
	}
	if out, err := tools["kill_shell"].Execute(fresh, byID); err != nil || !strings.Contains(out, "unknown") {
		t.Fatalf("old shell still addressable: %q, %v", out, err)
	}
	if _, err := b.Execute(next, []byte(`{"command":"echo stale","run_in_background":true}`)); err == nil {
		t.Fatal("old call could start a shell in the new conversation")
	}
	m.Close()
	if note := m.DrainCompletedNote(); note != "" {
		t.Fatalf("shell teardown sent a late note: %q", note)
	}
}

func TestBackgroundTaskAcrossTurnsAndRetiredTools(t *testing.T) {
	tools := backgroundTools(t, t.TempDir())
	m := jobs.NewManager(nil)
	defer m.Close()
	stale := jobs.WithManager(context.Background(), m)
	m.Reset()
	first, endTurn := context.WithCancel(jobs.WithManager(context.Background(), m))
	defer endTurn()
	scope, ok := jobs.ScopeFromContext(first)
	if !ok {
		t.Fatal("missing job scope")
	}
	release := make(chan struct{})
	job, err := scope.Start("task", "current-task", func(ctx context.Context, _ io.Writer) (string, error) {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-release:
			return "synthetic-b", nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	endTurn()
	byID := []byte(`{"job_id":"` + job.ID + `"}`)
	if _, err := tools["kill_shell"].Execute(stale, byID); err == nil {
		t.Fatal("stale kill accepted")
	}
	if _, err := tools["bash_output"].Execute(stale, byID); err == nil {
		t.Fatal("stale output accepted")
	}
	if _, err := tools["wait"].Execute(stale, []byte(`{"timeout_seconds":1}`)); err == nil {
		t.Fatal("stale implicit wait accepted")
	}
	close(release)
	next := jobs.WithManager(context.Background(), m)
	out, err := tools["wait"].Execute(next, []byte(`{"job_ids":["`+job.ID+`"],"timeout_seconds":5}`))
	if err != nil || !strings.Contains(out, "synthetic-b") || !strings.Contains(out, "done") {
		t.Fatalf("same-session task result: %q, %v", out, err)
	}
	if out, err := tools["bash_output"].Execute(next, byID); err != nil || !strings.Contains(out, "synthetic-b") {
		t.Fatalf("task answer lost across turns: %q, %v", out, err)
	}
	if note := m.DrainCompletedNote(); !strings.Contains(note, job.ID) || m.DrainCompletedNote() != "" {
		t.Fatalf("expected one completion in the owning conversation: %q", note)
	}
}
