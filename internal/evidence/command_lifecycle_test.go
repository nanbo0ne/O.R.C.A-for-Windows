package evidence

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

func TestCommandLifecycleLostOutput(t *testing.T) {
	l := NewLedger()
	l.RecordCommandResult("exec_command", json.RawMessage(testLaunch), testRunning, nil, "key")
	recordResult(l, "job_output", testPoll, `{"session_id":"cs_test","status":"completed","exit_code":0,"total_dropped_bytes":7,"has_more":true}`, nil)
	if !l.PendingCommand("key") || l.PendingCommand("other") || l.FailureCount() != 1 {
		t.Fatal("lost output should invalidate verification without losing the outstanding session")
	}
	u := l.RecordCommandResult("job_output", json.RawMessage(testPoll), testComplete, nil, "invented")
	if u.CompletedWrite != "" || l.PendingCommand("") || l.FailureCount() != 1 || l.HasSuccessfulVerificationAfter(-1) {
		t.Fatal("later successful drain repaired a failed launch")
	}
	if l.UncertainWrites("key") != 1 || l.UncertainWrites("invented") != 0 {
		t.Fatal("only the original launch may identify an uncertain side effect")
	}
}

func TestCommandLifecycleUncertainWrite(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		err  error
		want int
	}{
		{`{"session_id":"cs_test","status":"completed","exit_code":0,"total_dropped_bytes":5}`, nil, 1},
		{`{"session_id":"cs_test","status":"failed","exit_code":0,"output_error":"pipe"}`, errors.New("pipe"), 1},
		{`{"session_id":"cs_test","status":"failed","exit_code":1,"dropped_bytes":1}`, errors.New("exit 1"), 0},
		{`{"session_id":"cs_test","status":"canceled","exit_code":0,"dropped_bytes":1}`, errors.New("cancel"), 0},
		{`{"session_id":"cs_test","status":"completed","dropped_bytes":1}`, nil, 0},
	} {
		l := NewLedger()
		l.RecordCommandResult("exec_command", json.RawMessage(testLaunch), tc.raw, tc.err, "key")
		for range 3 {
			recordResult(l, "job_output", testPoll, tc.raw, tc.err)
		}
		if l.FailureCount() != 1 || l.UncertainWrites("key") != tc.want || l.HasSuccessfulCommand("go test ./...") {
			t.Fatalf("wrong side effect or receipt for %s", tc.raw)
		}
		l.Reset()
		if l.UncertainWrites("key") != 0 {
			t.Fatal("uncertainty leaked into another turn")
		}
	}
}

func TestCommandLifecycleLossBeforeExit(t *testing.T) {
	l := NewLedger()
	l.RecordCommandResult("exec_command", json.RawMessage(testLaunch), `{"session_id":"cs_test","status":"running","dropped_bytes":8}`, nil, "key")
	if l.UncertainWrites("key") != 0 || !l.PendingCommand("key") {
		t.Fatal("a running process is not a zero exit")
	}
	for range 3 {
		recordResult(l, "job_output", testPoll, `{"session_id":"cs_test","status":"completed","exit_code":0,"has_more":true}`, nil)
	}
	recordResult(l, "write_stdin", testPoll, testComplete, nil)
	if l.PendingCommand("") || l.UncertainWrites("key") != 1 || l.FailureCount() != 1 || l.HasSuccessfulVerificationAfter(-1) {
		t.Fatal("output loss must survive intervening pages and count only once")
	}
}

func TestCommandLifecycleFailureReplay(t *testing.T) {
	l := NewLedger()
	fail := `{"session_id":"cs_test","status":"failed","exit_code":1}`
	recordResult(l, "exec_command", testLaunch, fail, errors.New("exit 1"))
	recordResult(l, "read_tool_result", `{"ref":"fixture"}`, "diagnostics", nil)
	recordResult(l, "job_output", testPoll, fail, errors.New("exit 1"))
	if r, ok := l.LatestUnrecoveredFailure(); !ok || r.ToolName != "exec_command" || l.FailureCount() != 1 {
		t.Fatal("diagnostic reads hid or re-dated the failure")
	}
	recordResult(l, "bash", testLaunch, "fixed", nil)
	recordResult(l, "job_output", testPoll, fail, errors.New("exit 1"))
	if _, ok := l.LatestUnrecoveredFailure(); ok || l.FailureCount() != 1 {
		t.Fatal("terminal replay undid a later recovery")
	}
	recordResult(l, "job_output", testPoll, "", errors.New("invalid offset"))
	if l.FailureCount() != 2 {
		t.Fatal("a real polling failure was suppressed")
	}
}

func TestCommandLifecycleBound(t *testing.T) {
	l := NewLedger()
	for i := range 40 {
		recordResult(l, "exec_command", testLaunch, fmt.Sprintf(`{"session_id":"cs_%d","status":"running"}`, i), nil)
	}
	if len(l.pending) != 32 || l.FailureCount() != 8 || l.HasSuccessfulCommand("go test ./...") {
		t.Fatal("overflow must be bounded and unverified")
	}
	recordResult(l, "exec_command", testLaunch, testComplete, nil)
	if !l.HasSuccessfulCommand("go test ./...") {
		t.Fatal("immediate result does not occupy a pending slot")
	}
	l.Reset()
	if l.PendingCommand("") || l.FailureCount() != 0 {
		t.Fatal("pending state leaked to another turn")
	}
}
