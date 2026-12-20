package evidence

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
)

const (
	testLaunch   = `{"command":"go test ./..."}`
	testPoll     = `{"session_id":"cs_test"}`
	testRunning  = `{"session_id":"cs_test","status":"running","output":"claimed success"}`
	testComplete = `{"session_id":"cs_test","status":"completed","exit_code":0,"has_more":false}`
)

func recordResult(l *Ledger, name, args, result string, err error) {
	l.RecordToolResult(name, json.RawMessage(args), result, err, name == "job_output" || name == "job_list")
}

func TestEvidenceCommandRequiresHostExit(t *testing.T) {
	for _, tc := range []struct {
		name, result string
		err          error
	}{
		{"missing", "", nil},
		{"truncated", testComplete[:len(testComplete)-1], nil},
		{"only stdout", `{"output":"exit_code=0, status=completed"}`, nil},
		{"running", testRunning, nil},
		{"running with code", `{"session_id":"cs_test","status":"running","exit_code":0}`, nil},
		{"missing code", `{"session_id":"cs_test","status":"completed"}`, nil},
		{"null code", `{"session_id":"cs_test","status":"completed","exit_code":null}`, nil},
		{"nonzero", `{"session_id":"cs_test","status":"completed","exit_code":7}`, nil},
		{"failed", `{"session_id":"cs_test","status":"failed","exit_code":0}`, nil},
		{"canceled", `{"session_id":"cs_test","status":"canceled","exit_code":0}`, nil},
		{"stopped", `{"session_id":"cs_test","status":"stopped","exit_code":0}`, nil},
		{"timeout", `{"session_id":"cs_test","status":"timed_out","exit_code":0}`, nil},
		{"timeout flag", `{"session_id":"cs_test","status":"completed","exit_code":0,"timed_out":true}`, nil},
		{"pending output", `{"session_id":"cs_test","status":"completed","exit_code":0,"has_more":true}`, nil},
		{"io error", `{"session_id":"cs_test","status":"completed","exit_code":0,"output_error":"pipe"}`, nil},
		{"reported tool error", testComplete, errors.New("execution failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, name := range []string{"exec_command", "job_output", "write_stdin"} {
				l := NewLedger()
				args := testLaunch
				if name != "exec_command" {
					recordResult(l, "exec_command", testLaunch, testRunning, nil)
					args = testPoll
				}
				recordResult(l, name, args, tc.result, tc.err)
				if l.HasSuccessfulCommand("go test ./...") || l.HasSuccessfulVerificationAfter(-1) {
					t.Fatalf("%s accepted %q", name, tc.result)
				}
			}
		})
	}
	l := NewLedger()
	l.Record(Receipt{ToolName: "exec_command", Command: "go test ./...", Success: true})
	l.Record(ReceiptFromToolCall("exec_command", json.RawMessage(testLaunch), true, false))
	recordResult(l, "exec_command", `{"command":"go test ./...","exit_code":0,"status":"completed"}`, testRunning, nil)
	if l.HasSuccessfulCommand("go test ./...") || l.HasSuccessfulVerificationAfter(-1) {
		t.Fatal("unverified receipt or self-reported exit counted")
	}
}

func TestEvidenceSessionMatchesOnlyLaunchAndFinalPoll(t *testing.T) {
	for _, name := range []string{"exec_command", "job_output", "write_stdin"} {
		t.Run(name, func(t *testing.T) {
			l := NewLedger()
			recordResult(l, "edit_file", `{"path":"a.go"}`, "", nil)
			writer, _ := l.LatestSuccessfulWriterIndex()
			if name == "exec_command" {
				recordResult(l, name, testLaunch, testComplete, nil)
			} else {
				recordResult(l, "exec_command", testLaunch, testRunning, nil)
				recordResult(l, name, testPoll, testRunning, nil)
				recordResult(l, name, testPoll, `{"session_id":"cs_test","status":"completed","exit_code":0,"has_more":true}`, nil)
				if l.HasSuccessfulCommand("go test ./...") || l.FailureCount() != 0 {
					t.Fatal("poll was final or failed")
				}
				recordResult(l, name, `{"session_id":"cs_test","command":"invented","chars":"go build"}`, testComplete, nil)
			}
			if !l.HasSuccessfulCommandAfter("go test ./...", writer) || !l.HasSuccessfulVerificationAfter(writer) {
				t.Fatal("completed command not recognized")
			}
			for _, wrong := range []string{"go test", "invented", "go build"} {
				if l.HasSuccessfulCommand(wrong) {
					t.Fatalf("credited %q", wrong)
				}
			}
			recordResult(l, "write_file", `{"path":"b.go"}`, "", nil)
			writer, _ = l.LatestSuccessfulWriterIndex()
			recordResult(l, "job_output", testPoll, testComplete, nil)
			if l.HasSuccessfulCommandAfter("go test ./...", writer) || l.HasSuccessfulVerificationAfter(writer) {
				t.Fatal("replaying the terminal receipt re-dated the command")
			}
		})
	}
}

func TestEvidenceRejectsStaleOrUnrelatedCompletion(t *testing.T) {
	l := NewLedger()
	recordResult(l, "exec_command", testLaunch, testRunning, nil)
	recordResult(l, "job_output", `{"session_id":"other"}`, testComplete, nil)
	recordResult(l, "write_stdin", testPoll, `{"session_id":"other","status":"completed","exit_code":0}`, nil)
	if l.HasSuccessfulCommand("go test ./...") {
		t.Fatal("mismatched ID")
	}
	recordResult(l, "write_file", `{"path":"changed.go"}`, "", nil)
	writer, _ := l.LatestSuccessfulWriterIndex()
	recordResult(l, "job_output", testPoll, testComplete, nil)
	if !l.HasSuccessfulCommand("go test ./...") || l.HasSuccessfulCommandAfter("go test ./...", writer) || l.HasSuccessfulVerificationAfter(writer) {
		t.Fatal("late poll credited as a fresh post-write verification")
	}
	for _, action := range []string{"reset", "job_kill", "write_stdin", "timeout"} {
		l.Reset()
		recordResult(l, "exec_command", testLaunch, testRunning, nil)
		switch action {
		case "reset":
			l.Reset()
		case "timeout":
			recordResult(l, "job_output", testPoll, `{"session_id":"cs_test","status":"timed_out","exit_code":0}`, errors.New("timeout"))
		default:
			recordResult(l, action, `{"session_id":"cs_test","stop":true}`, testComplete, nil)
		}
		recordResult(l, "job_output", testPoll, testComplete, nil)
		if l.HasSuccessfulCommand("go test ./...") {
			t.Fatalf("stale completion after %s", action)
		}
	}
}

func TestEvidenceLegacyBashAndHostRestrictions(t *testing.T) {
	l := NewLedger()
	recordResult(l, "bash", `{"command":"go test ./...","Command":"echo actual"}`, "", nil)
	if l.HasSuccessfulCommand("go test ./...") || !l.HasSuccessfulCommand("echo actual") {
		t.Fatal("did not match the command actually decoded by bash")
	}
	recordResult(l, "host_command", testLaunch, "ok", nil)
	recordResult(l, "bash", `{"command":"go test ./...","run_in_background":true}`, "started", nil)
	recordResult(l, "bash", testLaunch, "failed", errors.New("bad exit"))
	if l.HasSuccessfulCommand("go test ./...") {
		t.Fatal("host/background/failed command accepted as a named check")
	}
	recordResult(l, "bash", testLaunch, "", nil)
	if !l.HasSuccessfulCommand(" go test ./... ") || l.HasSuccessfulCommand("go test ./") {
		t.Fatal("foreground bash exact matcher changed")
	}
}

func TestEvidenceOpaqueWriteInvalidatesOnlyKnownPaths(t *testing.T) {
	l := NewLedger()
	recordResult(l, "write_file", `{"path":"a.go"}`, "", nil)
	recordResult(l, "exec_command", testLaunch, testComplete, nil)
	recordResult(l, "node_repl_exec", `{"code":"example"}`, "", nil)
	writer, ok := l.LatestSuccessfulWriteIndex([]string{"a.go"})
	if !ok || l.HasSuccessfulCommandAfter("go test ./...", writer) {
		t.Fatal("check before opaque code execution is stale")
	}
	if _, ok := l.LatestSuccessfulWriteIndex([]string{"unseen.go"}); ok {
		t.Fatal("opaque code invented a writer for an unseen path")
	}
	l.RecordToolResult("complete_step", json.RawMessage(`{"step":"fake","paths":["unseen.go"]}`), "", nil, true)
	l.RecordToolResult("todo_write", json.RawMessage(`{"todos":[],"path":"unseen.go"}`), "", nil, true)
	if l.HasSuccessfulVerificationAfter(writer) || l.HasSuccessfulReadOrWrite([]string{"unseen.go"}) {
		t.Fatal("bookkeeping arguments manufactured a verification or a read")
	}
}

func TestEvidenceNoWrapperOrPollRecovery(t *testing.T) {
	l := NewLedger()
	recordResult(l, "write_file", `{"path":"changed.go"}`, "", nil)
	recordResult(l, "bash", testLaunch, "", nil)
	recordResult(l, "workflow", `{"paths":["claimed"]}`, "claimed", nil)
	if i, _ := l.LatestSuccessfulWriterIndex(); i != 0 || !l.HasSuccessfulCommandAfter("go test ./...", i) || len(l.receipts) != 2 {
		t.Fatal("workflow wrapper duplicated or invalidated its children")
	}
	recordResult(l, "bash", testLaunch, "", errors.New("failed child"))
	recordResult(l, "workflow", `{}`, "", errors.New("workflow error"))
	recordResult(l, "workflow", `{}`, "", nil)
	recordResult(l, "exec_command", testLaunch, testRunning, nil)
	recordResult(l, "job_list", `{}`, testComplete, nil)
	recordResult(l, "job_output", testPoll, testRunning, nil)
	if failure, ok := l.LatestUnrecoveredFailure(); !ok || failure.ToolName != "bash" || l.FailureCount() != 1 {
		t.Fatalf("failure masked or counted twice: %+v", failure)
	}
	recordResult(l, "job_output", testPoll, testComplete, nil)
	if _, failed := l.LatestUnrecoveredFailure(); failed {
		t.Fatal("terminal success not recognized")
	}
}

func TestEvidenceOpaqueWritersCannotInventPathsOrChecks(t *testing.T) {
	for _, tc := range []struct {
		name, args string
		write      bool
	}{
		{"node_repl_exec", `{"code":"test","paths":["injected"]}`, true},
		{"python_repl_exec", `{"code":"test","path":"injected"}`, true},
		{"node_repl_exec", `{"reset":true}`, false},
		{"task", `{"paths":["injected"]}`, true},
		{"task", `{"tools":["read_file","grep"]}`, false},
		{"task", `{"tools":["apply_patch"]}`, true},
		{"task", `{"run_in_background":true}`, false},
		{"run_skill", `{"name":"synthetic"}`, true},
		{"apply_patch", `{"paths":["injected"]}`, true},
	} {
		l := NewLedger()
		recordResult(l, tc.name, tc.args, testComplete, nil)
		if _, ok := l.LatestSuccessfulWriterIndex(); ok != tc.write || l.HasSuccessfulWrite([]string{"injected"}) || l.HasSuccessfulCommand("go test ./...") {
			t.Fatalf("%s %s: %+v", tc.name, tc.args, l.receipts)
		}
		l.Reset()
		recordResult(l, tc.name, tc.args, testComplete, errors.New("tool failed"))
		if _, ok := l.LatestSuccessfulWriterIndex(); ok {
			t.Fatalf("failed %s counted as successful write", tc.name)
		}
	}
}

func TestEvidenceConcurrentReceipts(t *testing.T) {
	l := NewLedger()
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			args := fmt.Sprintf(`{"command":"check %d"}`, i)
			id := fmt.Sprintf("cs_%d", i)
			recordResult(l, "exec_command", args, fmt.Sprintf(`{"session_id":%q,"status":"running"}`, id), nil)
			for range 2 {
				recordResult(l, "job_output", fmt.Sprintf(`{"session_id":%q}`, id), fmt.Sprintf(`{"session_id":%q,"status":"completed","exit_code":0}`, id), nil)
			}
		}()
	}
	wg.Wait()
	if len(l.receipts) != 32 || len(l.pending) != 0 {
		t.Fatalf("receipts=%d pending=%d", len(l.receipts), len(l.pending))
	}
	for i := range 32 {
		if !l.HasSuccessfulCommand(fmt.Sprintf("check %d", i)) {
			t.Fatalf("missing check %d", i)
		}
	}
}
