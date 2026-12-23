package evidence

import (
	"crypto/sha256"
	"encoding/json"
	"path/filepath"
	"strings"
)

// RecordToolResult consumes the original tool return, before output storage,
// rendering or truncation. Pass builtin.PatchPaths to attest workspace-relative
// aliases without importing builtin here (builtin already depends on evidence).
func (l *Ledger) RecordToolResult(name string, args json.RawMessage, result string, callErr error, readOnly bool, patchPaths ...func(json.RawMessage) ([]string, error)) {
	if l == nil {
		return
	}
	switch name {
	case "exec_command", "job_output", "write_stdin", "job_kill":
		l.RecordCommandResult(name, args, result, callErr, "")
		return
	case "job_list", "read_tool_result", "conversation_status":
		if callErr == nil {
			return // Inspecting status or diagnostics is not recovery.
		}
	case "workflow":
		// Each child already went through executeOne. Don't re-parse workflow
		// steps, re-date a write or mask a child failure with wrapper success.
		if callErr == nil {
			return
		}
		if _, failed := l.LatestUnrecoveredFailure(); failed {
			return
		}
	}
	r := ReceiptFromToolCall(name, args, callErr == nil, readOnly)
	if name == "apply_patch" && r.Success {
		r.Paths = committedPatchPaths(result)
		if len(patchPaths) > 0 && patchPaths[0] != nil {
			paths, err := patchPaths[0](args)
			if err == nil && len(paths) == len(r.Paths) {
				r.Paths = append(r.Paths, paths...)
			}
		}
	}
	l.Record(r)
}

// A launch's position, not the time a later poll arrived, determines whether
// this command was run after a write. The host-issued ID is scoped to a ledger.
type commandLaunch struct {
	id             string
	outsideProject bool
	command        string
	start          int
	writeKey       string
	cursor         int64
	failed         bool
	lost           bool
	counted        bool
}

type writeDigest [sha256.Size]byte

// RetireCommands invalidates only live process handles. Verified results and
// possible side effects still belong to the current turn after a policy reset.
func (l *Ledger) RetireCommands() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pending = nil
}

// UncertainWrites is solely a duplicate-execution guard, never evidence.
func (l *Ledger) UncertainWrites(key string) int {
	if l == nil || key == "" {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.uncertainWrites[sha256.Sum256([]byte(key))]
}

type commandOutcome struct {
	ID          string `json:"session_id"`
	Terminal    bool   `json:"terminal"`
	Status      string `json:"status"`
	Dropped     int64  `json:"dropped_bytes"`
	TotalLost   int64  `json:"total_dropped_bytes"`
	Offset      int64  `json:"offset"`
	Next        int64  `json:"next_offset"`
	Preview     *int64 `json:"unread_offset"`
	ExitCode    *int   `json:"exit_code"`
	HasMore     bool   `json:"has_more"`
	TimedOut    bool   `json:"timed_out"`
	Running     bool   `json:"running"`
	Pending     int    `json:"stdin_pending_bytes"`
	InputError  string `json:"stdin_error"`
	OutputError string `json:"output_error"`
}

// CommandUpdate carries only host bookkeeping, never text from stdout.
type CommandUpdate struct {
	CompletedWrite string
	Drained        bool
}

// PendingCommand reports outstanding foreground work. A nonempty key
// restricts the query to a particular write-like launch.
func (l *Ledger) PendingCommand(writeKey string) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, launch := range l.pending {
		if writeKey == "" || launch.writeKey == writeKey {
			return true
		}
	}
	return false
}

// PendingCheckAfter distinguishes an unfinished check from one not yet run.
func (l *Ledger) PendingCheckAfter(command string, after int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, launch := range l.pending {
		if !launch.outsideProject && launch.command == command && launch.start > after {
			return true
		}
	}
	return false
}

// RecordCommandResult consumes a raw host result exactly once. Only the
// launch supplies a write key; a poll cannot invent or change it.
func (l *Ledger) RecordCommandResult(name string, args json.RawMessage, result string, callErr error, writeKey string, atProjectRoot ...bool) (update CommandUpdate) {
	switch name {
	case "exec_command", "job_output", "write_stdin", "job_kill":
	default:
		return
	}
	success := callErr == nil
	var in struct {
		Command string `json:"command"`
		Workdir string `json:"workdir"`
		ID      string `json:"session_id"`
		Stop    bool   `json:"stop"`
	}
	var out commandOutcome
	valid := json.Unmarshal(args, &in) == nil && json.Unmarshal([]byte(result), &out) == nil &&
		strings.TrimSpace(out.ID) != "" && (name == "exec_command" || in.ID == out.ID)

	l.mu.Lock()
	defer l.mu.Unlock()
	failure := Receipt{ToolName: name}
	if !valid {
		// A rejected stdin write can be followed by a valid terminal poll.
		// Never remove the pending launch on a missing/mismatched response.
		l.receipts = append(l.receipts, failure)
		return
	}
	launch, found := l.pending[out.ID]
	if name == "exec_command" {
		command := strings.TrimSpace(in.Command)
		if command == "" || found {
			l.receipts = append(l.receipts, failure)
			return
		}
		// Only the launcher can attest an absolute path or a directory alias.
		// A poll must never re-scope a command to its own working directory.
		root := in.Workdir == "" || in.Workdir == "."
		if len(atProjectRoot) != 0 {
			root = atProjectRoot[0]
		}
		launch = commandLaunch{id: out.ID, command: command, start: len(l.receipts), writeKey: writeKey, outsideProject: !root}
	} else if !found {
		// Terminal replays carry the original exit error, not a new failed
		// invocation. Invalid reads (including bad offsets) fail above.
		switch out.Status {
		case "completed", "failed", "timed_out", "canceled", "stopped":
			return
		}
		if !success || out.Dropped != 0 {
			l.receipts = append(l.receipts, failure)
		}
		return
	}
	// A zero exit can already have mutated the workspace even if stdout
	// was lost. Count it once, including loss on an earlier running page.
	launch.lost = launch.lost || out.Dropped != 0 || out.TotalLost != 0 || out.OutputError != ""
	zeroExit := out.ExitCode != nil && *out.ExitCode == 0 && !out.TimedOut && !out.Running &&
		(out.Status == "completed" || (out.Status == "failed" && out.OutputError != ""))
	if launch.lost && zeroExit && launch.writeKey != "" && !launch.counted {
		if l.uncertainWrites == nil {
			l.uncertainWrites = make(map[writeDigest]int)
		}
		l.uncertainWrites[sha256.Sum256([]byte(launch.writeKey))]++
		launch.counted = true
	}
	// A late stop on a process that already exited returns the actual terminal
	// result. Missing terminal confirmation must not turn a stop into success.
	if out.Status == "stopped" || ((name == "job_kill" || in.Stop) && !out.Terminal) {
		delete(l.pending, out.ID)
		if !launch.failed && (!success || out.Dropped != 0) {
			l.receipts = append(l.receipts, failure)
		}
		return
	}
	// A replay/preview advertises unread_offset and never advances the
	// consumer. A new diagnostic page is progress even on a failed process.
	if out.Preview == nil && out.Offset >= launch.cursor && out.Next > out.Offset {
		update.Drained = found
		launch.cursor = out.Next
	}
	running := success && out.Status == "running" && !out.TimedOut && out.ExitCode == nil
	completed := success && out.Status == "completed" && out.ExitCode != nil && *out.ExitCode == 0 &&
		!out.TimedOut && !out.Running && out.Pending == 0 && out.InputError == "" && out.OutputError == ""
	// Keep the first failure sticky across pages. Neither a later exit 0
	// nor draining the buffer can restore lost output or re-date a failure.
	if !launch.failed && ((!running && !completed) || launch.lost) {
		launch.failed = true
		l.receipts = append(l.receipts, failure)
	}
	if running || out.HasMore {
		// Match the host's session bound. Stale launches must not evict a
		// pending write or prevent recording an immediate terminal result.
		if !found && len(l.pending) >= 32 {
			if !launch.failed {
				l.receipts = append(l.receipts, failure)
			}
			return
		}
		if l.pending == nil {
			l.pending = make(map[string]commandLaunch)
		}
		l.pending[out.ID] = launch
		return
	}
	delete(l.pending, out.ID)
	if launch.failed {
		return
	}
	update.CompletedWrite = launch.writeKey
	launch.writeKey = ""
	l.receipts = append(l.receipts, Receipt{ToolName: name, Success: true, Command: launch.command,
		Write: update.CompletedWrite != "" || ShellFileWrite(launch.command), session: &launch})
	return
}

// The successful patch tool emits one canonical path per committed target.
// Move operations are a delete plus a create. Never trust generic "paths" or
// scan patch content for lines resembling headers.
func committedPatchPaths(result string) []string {
	body, ok := strings.CutPrefix(result, "Applied patch:\n")
	if !ok {
		return nil
	}
	var paths []string
	for line := range strings.SplitSeq(body, "\n") {
		op, path, ok := strings.Cut(line, " ")
		if !ok || (op != "create" && op != "modify" && op != "delete") || !filepath.IsAbs(path) {
			return nil
		}
		paths = append(paths, path)
	}
	return paths
}

// Opaque runtimes can invalidate prior checks but cannot establish a specific
// changed path, a successful command, or any claims made in their output.
func potentialWriter(name string, args json.RawMessage) bool {
	var p struct {
		Code       string   `json:"code"`
		Background bool     `json:"run_in_background"`
		Tools      []string `json:"tools"`
	}
	if json.Unmarshal(args, &p) != nil {
		return true
	}
	switch name {
	case "node_repl_exec", "python_repl_exec":
		return strings.TrimSpace(p.Code) != ""
	case "task":
		if p.Background {
			return false
		}
		for _, tool := range p.Tools {
			switch tool {
			case "read_file", "ls", "glob", "grep", "web_fetch", "web_search", "read_skill":
			default:
				return true
			}
		}
		return len(p.Tools) == 0
	default:
		return true
	}
}
