package agent

import (
	"crypto/sha256"
	"encoding/json"
	"strings"
	"sync"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/evidence"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// Keep one detector per RunRich. Observe completed batches in provider order,
// never individual parallel completions. Start fresh on consumed user guidance.
type callProgress struct {
	mu      sync.Mutex
	recent  [4]progressBatch // newest first
	sources [4]progressSource
	period  int
	matches int
}

type progressBatch struct {
	action [sha256.Size]byte
	result [sha256.Size]byte
}

type progressSource struct {
	handle progressDigest
	batch  progressBatch
}

// A preview can hide changed middle bytes or contain a new random handle.
// Hash the returned content, never the preview, and retain no raw data.
type progressDigest [sha256.Size]byte

func fullReadDigest(name, raw string) (digest progressDigest) {
	switch name {
	case "read_file", "ls", "grep", "glob", "read_tool_result", "web_fetch", "bash":
	default:
		return
	}
	// Bound both work and scratch space. Unknown content is a barrier,
	// not an invitation to infer equality from a prefix and suffix.
	if len(raw) > 32<<20 {
		return
	}
	h := sha256.New()
	for len(raw) > 0 {
		n := min(len(raw), 32<<10)
		h.Write([]byte(raw[:n]))
		raw = raw[n:]
	}
	h.Sum(digest[:0])
	return
}

func (p *callProgress) observe(calls []provider.ToolCall, outcomes []toolOutcome) string {
	p.mu.Lock()
	defer p.mu.Unlock()

	batch, ok := p.fingerprintProgress(calls, outcomes)
	if !ok {
		p.recent = [4]progressBatch{}
		p.sources = [4]progressSource{}
		p.period, p.matches = 0, 0
		return ""
	}
	if len(calls) == 1 && outcomes[0].truncated && len(outcomes[0].refs) == 1 {
		copy(p.sources[1:], p.sources[:])
		p.sources[0] = progressSource{sha256.Sum256([]byte(outcomes[0].refs[0])), batch}
	}

	// Only match the nearest occurrence. Changing results for A are
	// progress, even when they alternate between two values.
	period := 0
	for i, prev := range p.recent {
		if prev.action == batch.action {
			if prev.result == batch.result {
				period = i + 1
			}
			break
		}
	}
	copy(p.recent[1:], p.recent[:])
	p.recent[0] = batch
	if p.period != period {
		p.period, p.matches = period, 0
	}
	if period == 0 || p.matches >= 9*period {
		return ""
	}
	// The first cycle is the baseline. Count only full subsequent cycles,
	// so ABABAB nudges once, not separately for A and B.
	p.matches++
	switch p.matches {
	case 2 * period:
		return "These checks have returned the same results three times. Reuse the evidence unless something has changed."
	case 4 * period:
		return "Five passes have added no new evidence. Identify what is missing and try a different check."
	case 7 * period:
		return "Eight passes have produced no new evidence. Change approach, or explain the blocker if you cannot proceed."
	}
	return ""
}

func (p *callProgress) stalled() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.period > 0 && p.matches >= 9*p.period
}

// Treat a whole ordered batch as one observation. A new file, a changed
// result, or even one unobservable call prevents a stale subset from firing.
func (p *callProgress) fingerprintProgress(calls []provider.ToolCall, outcomes []toolOutcome) (progressBatch, bool) {
	var batch progressBatch
	if len(calls) == 0 || len(calls) != len(outcomes) || len(calls) > 32 {
		return batch, false
	}
	actions, results := sha256.New(), sha256.New()
	budget := 128 << 10
	for i, call := range calls {
		out := outcomes[i]
		if out.blocked || out.errMsg != "" || out.image.Data != "" || len(call.Arguments) > 16<<10 {
			return batch, false
		}
		budget -= len(call.Arguments)
		if out.readDigest == (progressDigest{}) {
			if out.truncated || len(out.refs) != 0 || len(out.output) > maxToolOutputBytes {
				return batch, false
			}
			budget -= len(out.output)
		}
		if budget < 0 {
			return batch, false
		}
		switch call.Name {
		case "tool_search":
			// Discovery changes the provider window. Only count a complete,
			// isolated result (including its selected tools), never a mixed batch.
			if len(calls) != 1 || !completeSearchResult(out.output) {
				return batch, false
			}
		case "read_file", "ls", "grep", "glob", "read_tool_result", "web_fetch", "bash", "exec_command":
		default:
			// Includes writers, workflows, user interaction, task state,
			// polling and tools whose side effects we cannot infer.
			return batch, false
		}

		args, ok := progressArgs(call.Arguments)
		if !ok {
			return batch, false
		}
		output := out.output
		if call.Name == "bash" || call.Name == "exec_command" {
			command, _ := args["command"].(string)
			if isBackgroundTaskCall(call.Arguments) || !progressQuery(command) {
				return batch, false
			}
			if call.Name == "exec_command" {
				// The display label does not alter the executed command.
				delete(args, "description")
				var ok bool
				output, ok = completedProgressOutput(output)
				if !ok {
					return batch, false
				}
			}
		}
		digest := out.readDigest
		if call.Name == "read_tool_result" && !out.truncated && len(out.refs) != 0 {
			// A freshly issued ref can represent the same source and page.
			// Never strip refs from page text or merge unrelated targets.
			ref, _ := args["ref"].(string)
			handle := sha256.Sum256([]byte(ref))
			for _, src := range p.sources {
				if src.handle != handle {
					continue
				}
				var page map[string]json.RawMessage
				var returned string
				if json.Unmarshal([]byte(output), &page) != nil || json.Unmarshal(page["ref"], &returned) != nil || returned != ref {
					return batch, false
				}
				delete(args, "ref")
				delete(page, "ref")
				body, err := json.Marshal(page)
				if err != nil {
					return batch, false
				}
				actions.Write(src.batch.action[:])
				results.Write(src.batch.result[:])
				digest = sha256.Sum256(body)
				break
			}
		}
		canonical, err := json.Marshal(args)
		if err != nil {
			return batch, false
		}
		// Names and serialized JSON cannot contain literal NUL. Results
		// are arbitrary bytes, so frame them with fixed-size digests.
		actions.Write([]byte(call.Name))
		actions.Write([]byte{0})
		actions.Write(canonical)
		actions.Write([]byte{0})
		if digest == (progressDigest{}) {
			digest = sha256.Sum256([]byte(output))
		}
		results.Write(digest[:])
	}
	actions.Sum(batch.action[:0])
	results.Sum(batch.result[:0])
	return batch, true
}

func progressArgs(raw string) (map[string]any, bool) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var args map[string]any
	if dec.Decode(&args) != nil || args == nil || strings.TrimSpace(raw[dec.InputOffset():]) != "" {
		return nil, false
	}
	return args, true
}

func completeSearchResult(raw string) bool {
	var r struct {
		Tools   []json.RawMessage
		Total   *int
		Next    *int     `json:"next_offset"`
		Plugins []string `json:"selected_plugins"`
	}
	return json.Unmarshal([]byte(raw), &r) == nil && r.Tools != nil && r.Plugins != nil &&
		r.Total != nil && r.Next != nil && len(r.Tools) <= *r.Next && *r.Next <= *r.Total
}

// Paging failures often report only a range, not which page was requested.
// Exclude incidental options such as wait times and never keep raw paths,
// searches or handles in the storm signature.
func pageFailureKey(call provider.ToolCall) (key progressDigest) {
	switch call.Name {
	case "read_tool_result", "job_output", "read_file", "grep", "ls", "glob":
	default:
		return
	}
	var page struct {
		Ref     string       `json:"ref"`
		Session string       `json:"session_id"`
		Path    string       `json:"path"`
		Pattern string       `json:"pattern"`
		Search  string       `json:"search"`
		After   string       `json:"after"`
		Offset  *json.Number `json:"offset"`
		Column  json.Number  `json:"line_byte_offset"`
	}
	if len(call.Arguments) > 16<<10 || json.Unmarshal([]byte(call.Arguments), &page) != nil {
		return
	}
	if page.Offset == nil && call.Name != "job_output" {
		zero := json.Number("0")
		page.Offset = &zero
	}
	data, _ := json.Marshal(page)
	return sha256.Sum256(data)
}

// This is a narrow reminder heuristic, never a permission decision. Leave
// builds, tests, watches, compound commands and arbitrary scripts alone.
func progressQuery(command string) bool {
	if strings.ContainsAny(command, "\r\n;&|<>$`") || evidence.ShellFileWrite(command) {
		return false
	}
	lower := strings.ToLower(command)
	fields := strings.Fields(lower)
	if len(fields) == 0 {
		return false
	}
	switch fields[0] {
	case "cat", "ls", "pwd", "dir", "rg", "grep", "head", "wc", "get-location", "get-childitem", "select-string":
		return true
	case "get-content":
		return !strings.Contains(lower, "-wait")
	case "git":
		if len(fields) > 1 {
			switch fields[1] {
			case "status", "diff", "log", "show", "ls-files", "grep":
				return true
			}
		}
	}
	return false
}

// Session IDs and launch sequence numbers change on every exec_command.
func completedProgressOutput(raw string) (string, bool) {
	var r struct {
		Status       string          `json:"status"`
		ExitCode     *int            `json:"exit_code"`
		HasMore      bool            `json:"has_more"`
		Dropped      int64           `json:"dropped_bytes"`
		TotalDropped int64           `json:"total_dropped_bytes"`
		Partial      bool            `json:"partial"`
		Archive      json.RawMessage `json:"archive"`
		Pending      int             `json:"stdin_pending_bytes"`
		InputError   string          `json:"stdin_error"`
		OutputError  string          `json:"output_error"`
		Output       *string         `json:"output"`
	}
	if json.Unmarshal([]byte(raw), &r) != nil || r.Status != "completed" || r.ExitCode == nil || *r.ExitCode != 0 ||
		r.HasMore || r.Partial || len(r.Archive) != 0 || r.Pending != 0 || r.Dropped != 0 || r.TotalDropped != 0 ||
		r.InputError != "" || r.OutputError != "" || r.Output == nil {
		return "", false
	}
	return *r.Output, true
}
