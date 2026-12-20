package evidence

import (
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
		l.recordCommandResult(name, args, result, callErr == nil)
		return
	case "job_list":
		if callErr == nil {
			return // observing a process is not recovery from a failed action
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
	command string
	start   int
}

type commandOutcome struct {
	ID          string `json:"session_id"`
	Status      string `json:"status"`
	Dropped     int64  `json:"dropped_bytes"`
	ExitCode    *int   `json:"exit_code"`
	HasMore     bool   `json:"has_more"`
	TimedOut    bool   `json:"timed_out"`
	Running     bool   `json:"running"`
	Pending     int    `json:"stdin_pending_bytes"`
	InputError  string `json:"stdin_error"`
	OutputError string `json:"output_error"`
}

func (l *Ledger) recordCommandResult(name string, args json.RawMessage, result string, success bool) {
	var in struct {
		Command string `json:"command"`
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
	if out.Dropped != 0 {
		// A later successful poll cannot recover discarded output.
		delete(l.pending, out.ID)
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
		launch = commandLaunch{command: command, start: len(l.receipts)}
	} else if !found {
		// A terminal result may be read again or belong to a previous turn.
		// Never renew an old check, or infer a command from poll arguments.
		if !success {
			l.receipts = append(l.receipts, failure)
		}
		return
	}
	if name == "job_kill" || in.Stop || out.Status == "stopped" {
		delete(l.pending, out.ID)
		if !success {
			l.receipts = append(l.receipts, failure)
		}
		return
	}
	completed := success && out.Status == "completed" && out.ExitCode != nil && *out.ExitCode == 0 &&
		!out.TimedOut && !out.Running && out.Pending == 0 && out.InputError == "" && out.OutputError == ""
	if (success && out.Status == "running" && !out.TimedOut && out.ExitCode == nil) || (completed && out.HasMore) {
		if l.pending == nil {
			l.pending = make(map[string]commandLaunch)
		}
		l.pending[out.ID] = launch
		return
	}
	delete(l.pending, out.ID)
	if !completed {
		l.receipts = append(l.receipts, failure)
		return
	}
	l.receipts = append(l.receipts, Receipt{ToolName: name, Success: true, Command: launch.command, session: &launch})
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
