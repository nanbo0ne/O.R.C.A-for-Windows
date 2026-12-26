package agent

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/evidence"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
)

// Per stream: absent, announced (false), or complete (true). Without a
// distinct ID a partial card cannot be correlated; wait for the full call.
type dispatchIDs map[string]bool

func (ids dispatchIDs) announce(id string) bool {
	if _, seen := ids[id]; seen || strings.TrimSpace(id) == "" {
		return false
	}
	ids[id] = false
	return true
}

// Assign once, before storing the assistant message or emitting any result
// (including cancellation). Preserve opaque provider IDs whenever possible.
func (ids dispatchIDs) complete(c provider.ToolCall) provider.ToolCall {
	if strings.TrimSpace(c.ID) == "" || ids[c.ID] {
		for {
			c.ID = "call_" + rand.Text()
			if _, seen := ids[c.ID]; !seen {
				break
			}
		}
	}
	ids[c.ID] = true
	return c
}

// These are ordering barriers even if registered as read-only. A read
// following wait must see the finished job; present delivers to the user.
func dispatchBarrier(name string) bool {
	switch name {
	case "complete_step", "todo_write", "job_output", "bash_output", "tool_search", "ask",
		"request_user_input_async", "send_message_to_user_async", "wait", "present",
		"exec_command", "bash", "host_command", "write_stdin", "job_kill":
		return true
	}
	return false
}

// Only serial command segments touch this map. A dispatch attempt is not
// success evidence: a command may partly write and then fail. Never carry
// this reservation into a subsequent batch or an internal workflow call.
// A false entry is foreground-only: allow another foreground read, but
// never detach a second copy of the same work in this batch.
type dispatchBatch map[progressDigest]bool

type dispatchCommandArgs struct {
	Command, Shell, Workdir string
	Background              bool `json:"run_in_background"`
	Yield                   *int `json:"yield_time_ms"`
}

func (p dispatchCommandArgs) key(t tool.Tool, name string) progressDigest {
	// Caption, yield and switching foreground/background do not change
	// the operation. Do not collapse whitespace inside quoted arguments.
	dir := builtin.CommandDirectoryKey(t, p.Workdir)
	raw, _ := json.Marshal([4]string{name, p.Shell, dir, p.Command})
	return sha256.Sum256(raw)
}

const rejectedArgs = "invalid arguments (not executed): "

func rejectArgs(reason string) toolOutcome {
	return toolOutcome{
		errMsg: rejectedArgs + reason,
		output: "error: " + rejectedArgs + reason + ". Correct the arguments before retrying.",
	}
}

func (batch dispatchBatch) preflight(t tool.Tool, c provider.ToolCall) (progressDigest, toolOutcome) {
	var key progressDigest
	if err := checkDispatchArgs(t, json.RawMessage(c.Arguments)); err != nil {
		return key, rejectArgs(err.Error())
	}
	if c.Name != "exec_command" && c.Name != "bash" && c.Name != "host_command" {
		return key, toolOutcome{}
	}
	var p dispatchCommandArgs
	if json.Unmarshal([]byte(c.Arguments), &p) != nil {
		return key, toolOutcome{}
	}
	if c.Name == "exec_command" && p.Background && p.Yield != nil {
		return key, rejectArgs("omit yield_time_ms for run_in_background:true")
	}
	if batch == nil || strings.TrimSpace(p.Command) == "" {
		return key, toolOutcome{}
	}
	key = p.key(t, c.Name)
	if reserved, seen := batch[key]; reserved || (seen && p.Background) {
		return key, toolOutcome{blocked: true, errMsg: "duplicate command in batch",
			output: "blocked: duplicate launch not executed. Check the earlier command receipt in this batch and verify its effects before retrying."}
	}
	if !p.Background && !evidence.ShellFileWrite(p.Command) {
		return progressDigest{}, toolOutcome{}
	}
	return key, toolOutcome{}
}

func (batch dispatchBatch) starting(key progressDigest) {
	if key != (progressDigest{}) {
		batch[key] = true
	}
}

func (batch dispatchBatch) startingForeground(t tool.Tool, c provider.ToolCall) {
	if batch == nil || (c.Name != "exec_command" && c.Name != "bash") {
		return
	}
	var p dispatchCommandArgs
	if json.Unmarshal([]byte(c.Arguments), &p) == nil && !p.Background && strings.TrimSpace(p.Command) != "" {
		batch[p.key(t, c.Name)] = false
	}
}
