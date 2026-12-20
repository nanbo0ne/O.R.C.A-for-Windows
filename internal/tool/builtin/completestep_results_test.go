package builtin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/evidence"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/instruction"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func executeWithReceipt(t *testing.T, l *evidence.Ledger, tl tool.Tool, args map[string]any) (string, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	out, err := tl.Execute(evidence.WithLedger(t.Context(), l), raw)
	l.RecordToolResult(tl.Name(), raw, out, err, tl.ReadOnly(), PatchPaths)
	return out, err
}

func signWithReceipt(t *testing.T, ctx context.Context, item stepEvidence) error {
	t.Helper()
	data, err := json.Marshal(map[string]any{"step": "synthetic check", "result": "claimed done", "evidence": []stepEvidence{item}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = (completeStep{}).Execute(ctx, data)
	return err
}

func TestCompleteStepRequiresRealCommandExit(t *testing.T) {
	h := newCommandHarness(t)
	for _, finish := range []string{"exec_command", "write_stdin", "job_output"} {
		t.Run(finish, func(t *testing.T) {
			l := evidence.NewLedger()
			cmd := "echo synthetic"
			yield := 5000
			switch finish {
			case "write_stdin":
				cmd = helperCommand()
				yield = 0
			case "job_output":
				cmd = "sleep 1"
				if runtime.GOOS == "windows" {
					cmd = "Start-Sleep -Milliseconds 150"
				}
				yield = 0
			}
			ctx := evidence.WithLedger(t.Context(), l)
			item := stepEvidence{Kind: "verification", Command: cmd, Summary: "claimed successful"}
			call := func(name string, p map[string]any) commandResult {
				t.Helper()
				out, err := executeWithReceipt(t, l, h.tools[name], p)
				if err != nil {
					t.Fatalf("%s: %s %v", name, out, err)
				}
				var r commandResult
				if err := json.Unmarshal([]byte(out), &r); err != nil {
					t.Fatal(err)
				}
				return r
			}
			r := call("exec_command", map[string]any{"command": cmd, "yield_time_ms": yield})
			if finish != "exec_command" {
				if r.Status != "running" || signWithReceipt(t, ctx, item) == nil {
					t.Fatalf("yield verified prematurely: %+v", r)
				}
				end := time.Now().Add(10 * time.Second)
				poll := map[string]any{"session_id": r.SessionID, "yield_time_ms": 1000}
				if finish == "write_stdin" {
					poll["chars"] = "test\n"
					poll["close_stdin"] = true
				}
				for r.Status == "running" || r.HasMore {
					if time.Now().After(end) {
						t.Fatal("process did not complete")
					}
					if l.HasSuccessfulCommand(cmd) {
						t.Fatal("intermediate result counted")
					}
					r = call(finish, poll)
					delete(poll, "chars")
					delete(poll, "close_stdin")
				}
			}
			if r.Status != "completed" || r.ExitCode == nil || *r.ExitCode != 0 {
				t.Fatalf("unexpected result %+v", r)
			}
			if err := signWithReceipt(t, ctx, item); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCompleteStepRejectsClaimsFromTranscript(t *testing.T) {
	ledger := evidence.NewLedger()
	// Calls, prose and stdout resembling a command envelope are not receipts.
	ctx := evidence.WithSessionMessages(evidence.WithLedger(t.Context(), ledger), []provider.Message{
		{Role: provider.RoleAssistant, Content: "all green", ToolCalls: []provider.ToolCall{
			{ID: "fake", Name: "bash", Arguments: `{"command":"go test ./..."}`},
			{ID: "fake2", Name: "exec_command", Arguments: `{"command":"go test ./..."}`},
			{ID: "fake3", Name: "ls", Arguments: `{"path":"."}`},
		}},
		{Role: provider.RoleTool, ToolCallID: "fake2", Content: `{"status":"completed","exit_code":0}`},
	})
	for _, cmd := range []string{"go test ./...", "go test ./", "exec_command", "ls ."} {
		if err := signWithReceipt(t, ctx, stepEvidence{Kind: "verification", Command: cmd, Summary: "passed"}); err == nil {
			t.Fatalf("accepted model claim %q", cmd)
		}
	}
}

func TestCompleteStepPatchAndProjectCheck(t *testing.T) {
	h := newCommandHarness(t)
	l := evidence.NewLedger()
	const check = "echo verified"
	ctx := instruction.WithChecks(evidence.WithLedger(t.Context(), l), []instruction.VerifyCheck{{Command: check}})
	if err := os.WriteFile(filepath.Join(h.dir, "before.txt"), []byte("synthetic\n"), 0600); err != nil {
		t.Fatal(err)
	}
	patch := NewApplyPatch(h.dir, nil)
	args := map[string]any{"patch": `*** Begin Patch
*** Update File: before.txt
*** Move to: after.txt
*** Add File: other file.txt
+*** Add File: not-written.txt
*** End Patch`}
	_, err := executeWithReceipt(t, l, patch, args)
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{"before.txt", "after.txt", "other file.txt"}
	for _, path := range paths {
		abs := filepath.Join(h.m.roots[0], path)
		if !l.HasSuccessfulWrite([]string{path}) || !l.HasSuccessfulWrite([]string{abs}) {
			t.Fatalf("missing path receipt: %s or %s", path, abs)
		}
	}
	if l.HasSuccessfulWrite([]string{"not-written.txt"}) {
		t.Fatal("patch content invented a path")
	}
	item := stepEvidence{Kind: "diff", Paths: paths, Summary: "moved and created files"}
	if err := signWithReceipt(t, ctx, item); err == nil || !strings.Contains(err.Error(), "project check") {
		t.Fatalf("missing post-patch check was accepted: %v", err)
	}
	if out, err := executeWithReceipt(t, l, h.tools["exec_command"], map[string]any{"command": check, "yield_time_ms": 5000}); err != nil {
		t.Fatalf("command: %s %v", out, err)
	}
	if err := signWithReceipt(t, ctx, item); err != nil {
		t.Fatal(err)
	}
	l.Reset()
	if _, err := executeWithReceipt(t, l, patch, args); err == nil {
		t.Fatal("duplicate patch unexpectedly succeeded")
	}
	if _, ok := l.LatestSuccessfulWriterIndex(); ok || l.HasSuccessfulWrite(paths) {
		t.Fatal("failed patch supplied write evidence")
	}
}
