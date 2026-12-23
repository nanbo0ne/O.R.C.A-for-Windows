package builtin

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/evidence"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/instruction"
)

func TestCommandScopeResolvedLaunch(t *testing.T) {
	h := newCommandHarness(t)
	if err := os.Mkdir(filepath.Join(h.dir, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	// Drive actual argument preparation but never start a child. Even a
	// missing callback would fail admission on the closed manager.
	h.m.Close()
	stop := errors.New("synthetic launch boundary")
	var defaultShell string
	for _, dir := range []string{"", ".", h.dir, "sub/..", "sub"} {
		wantRoot := dir != "sub"
		var atRoot bool
		ctx := WithCommandLaunchCheck(t.Context(), func(shell, actual string, root bool) error {
			atRoot = root
			if defaultShell == "" {
				defaultShell = shell
			}
			if shell == "" || shell != defaultShell || root != wantRoot || (actual == h.m.project) != wantRoot {
				t.Fatalf("unexpected scope for %q: shell=%q root=%v", dir, shell, root)
			}
			return stop
		})
		p := commandSessionArgs{Command: "verify", Workdir: dir}
		if _, err := h.m.start(ctx, commandOwner{}, p); !errors.Is(err, stop) {
			t.Fatalf("launch guard: %v", err)
		}
		l := evidence.NewLedger()
		checks := instruction.WithChecks(evidence.WithLedger(t.Context(), l), []instruction.VerifyCheck{{Command: "verify"}})
		l.RecordToolResult("write_file", json.RawMessage(`{"path":"a.go"}`), "", nil, false)
		args, _ := json.Marshal(p)
		l.RecordCommandResult("exec_command", args, `{"session_id":"check","status":"running"}`, nil, "", atRoot)
		l.RecordCommandResult("job_output", json.RawMessage(`{"session_id":"check"}`),
			`{"session_id":"check","status":"completed","terminal":true,"exit_code":0}`, nil, "")
		item := stepEvidence{Kind: "diff", Paths: []string{"a.go"}, Summary: "fixture"}
		if err := signWithReceipt(t, checks, item); (err == nil) != wantRoot {
			t.Fatalf("workdir %q: project sign-off: %v", dir, err)
		}
		l.RecordToolResult("exec_command", json.RawMessage(`{"command":"Set-Content a.go changed"}`),
			`{"session_id":"write","status":"completed","terminal":true,"exit_code":0}`, nil, false)
		if err := signWithReceipt(t, checks, item); err == nil {
			t.Fatal("accepted stale project check after a shell write")
		}
	}
}

func TestCommandScopeSilentTerminalRetention(t *testing.T) {
	m := NewCommandSessions(Workspace{Dir: t.TempDir()}, nil)
	defer m.Close()
	s, err := admitPageFixture(m, commandOwner{})
	if err != nil {
		t.Fatal(err)
	}
	s.snapshot(true)
	s.result.Status = "completed"
	for i := 1; i < commandSessionLimit; i++ {
		other, err := admitPageFixture(m, commandOwner{})
		if err != nil {
			t.Fatal(err)
		}
		other.result.Status = "completed"
		other.snapshot(true)
	}
	if m.DrainCompleted(t.Context(), "") == "" {
		t.Fatal("missing completion notice")
	}
	if _, err := m.list(commandOwner{}); err != nil {
		t.Fatal(err)
	}
	if _, err := admitPageFixture(m, commandOwner{}); err != nil {
		t.Fatal(err)
	}
	if m.lookup(commandOwner{}, s.id) == nil {
		t.Fatal("notice/list consumed an uncollected terminal receipt")
	}
	s.snapshot(true)
	if _, err := admitPageFixture(m, commandOwner{}); err != nil {
		t.Fatal(err)
	}
	if m.lookup(commandOwner{}, s.id) != nil {
		t.Fatal("collected terminal not reclaimable")
	}
}
