package evidence

import (
	"encoding/json"
	"testing"
)

func TestCommandScopeLateStop(t *testing.T) {
	for _, name := range []string{"job_kill", "write_stdin"} {
		t.Run(name, func(t *testing.T) {
			l := NewLedger()
			l.RecordCommandResult("exec_command", json.RawMessage(`{"command":"Add-Content a value"}`), testRunning, nil, "write")
			args := json.RawMessage(testPoll)
			if name == "write_stdin" {
				args = json.RawMessage(`{"session_id":"cs_test","stop":true}`)
			}
			const terminal = `{"session_id":"cs_test","terminal":true,"status":"completed","exit_code":0,"has_more":false}`
			update := l.RecordCommandResult(name, args, terminal, nil, "")
			if update.CompletedWrite != "write" || !l.HasSuccessfulCommand("Add-Content a value") || l.PendingCommand("") {
				t.Fatal("lost natural exit on late stop")
			}
			if again := l.RecordCommandResult(name, args, terminal, nil, ""); again.CompletedWrite != "" {
				t.Fatal("duplicate receipt")
			}
		})
	}
}

func TestCommandScopeLateStopWithUnread(t *testing.T) {
	l := NewLedger()
	l.RecordCommandResult("exec_command", json.RawMessage(`{"command":"Add-Content a value"}`), testRunning, nil, "write")
	update := l.RecordCommandResult("job_kill", json.RawMessage(testPoll),
		`{"session_id":"cs_test","terminal":true,"status":"completed","exit_code":0,"has_more":true}`, nil, "")
	if update.CompletedWrite != "" || !l.PendingCommand("write") || l.HasSuccessfulCommand("Add-Content a value") {
		t.Fatal("late stop acknowledged unread output")
	}
	if got := l.RecordCommandResult("job_output", json.RawMessage(testPoll), testComplete, nil, ""); got.CompletedWrite != "write" || l.PendingCommand("") {
		t.Fatal("terminal page did not settle the original launch")
	}
}
