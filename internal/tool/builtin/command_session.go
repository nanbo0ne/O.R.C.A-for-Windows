package builtin

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

const (
	commandSessionLimit = 32
	commandRunningLimit = 8
	commandInputLimit   = 64 << 10
	commandStartWait    = 10 * time.Second
	commandOutputWait   = 30 * time.Second
)

// CommandSessions owns one controller's processes. Foreground pipes die with
// their turn. Detached reservations share admission limits and Reset/Close,
// but expose no foreground session handles.
type CommandSessions struct {
	workspace Workspace
	project   string
	roots     []string
	env       []string

	drainMu   sync.Mutex
	mu        sync.Mutex
	closed    bool
	resetting bool
	sessions  []*commandSession // in admission order
	wg        sync.WaitGroup
}

// NewCommandSessions snapshots the same workspace, sandbox and environment as
// bash. Register Tools only after applying the host's shell permission policy.
// Do not put these tools in the process-wide builtin registry.
func NewCommandSessions(w Workspace, env []string) *CommandSessions {
	w.Bash.WriteRoots = slices.Clone(w.Bash.WriteRoots)
	allowed := w.WriteRoots
	if len(allowed) == 0 {
		allowed = w.Bash.WriteRoots
	}
	if len(allowed) == 0 {
		allowed = []string{w.Dir}
	}
	// Pin both root spellings and symlink targets before any command runs.
	w.WriteRoots = nil
	var roots []string
	for _, path := range allowed {
		if abs, err := filepath.Abs(path); err == nil {
			if real, err := commandFinalPath(abs); err == nil {
				w.WriteRoots = append(w.WriteRoots, abs)
				roots = append(roots, real)
			}
		}
	}
	var project string
	if abs, err := filepath.Abs(w.Dir); err == nil {
		project, _ = commandFinalPath(abs)
	}
	return &CommandSessions{workspace: w, project: project, roots: roots, env: slices.Clone(env)}
}

// CommandDirectoryKey is a lexical pre-approval hint only. Do not probe a
// model-supplied path before authorization. The launcher checks the actual
// resolved directory and shell again before starting the process.
func CommandDirectoryKey(t tool.Tool, dir string) string {
	if cmd, ok := t.(commandSessionTool); ok && !filepath.IsAbs(dir) {
		dir = filepath.Join(cmd.manager.project, dir)
	}
	return filepath.Clean(dir)
}

// Close stops admission, kills live process trees and joins their pipe readers.
// It is safe to call multiple times, including during startup.
func (m *CommandSessions) Close() {
	m.drain(true)
}

// Reset cancels and joins this controller's processes and calls, drops all
// unread output, then reopens admission unless Close has permanently sealed it.
// Call before changing sessions or reducing permissions.
func (m *CommandSessions) Reset() {
	m.drain(false)
}

func (m *CommandSessions) drain(permanent bool) {
	m.drainMu.Lock()
	defer m.drainMu.Unlock()
	m.mu.Lock()
	m.closed = m.closed || permanent
	m.resetting = true
	retired := m.sessions
	for _, s := range retired {
		s.requestCancel(false)
	}
	m.sessions = nil
	m.mu.Unlock()
	m.wg.Wait()
	for _, s := range retired {
		s.mu.Lock()
		s.output = commandBuffer{}
		s.mu.Unlock()
	}
	m.mu.Lock()
	m.resetting = false
	m.mu.Unlock()
}

// Cover preparation as well as execution: a call resolving a shell or owner
// before Reset must not be able to launch into the next conversation.
func (m *CommandSessions) beginCall() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.resetting {
		return false
	}
	m.wg.Add(1)
	return true
}

// A manager identity is only a scope key, never a store for foreground pipes.
type commandOwner struct {
	jobs *jobs.Manager
	id   string
}

func commandOwnerFor(ctx context.Context, id string) commandOwner {
	manager, _ := jobs.FromContext(ctx)
	return commandOwner{jobs: manager, id: id}
}

// DrainCompleted returns one-shot hints for commands last seen running.
// Pass the same trusted parent ID and jobs context used by Tools. Notices
// live only on retained sessions; they neither read output nor prove success.
func (m *CommandSessions) DrainCompleted(ctx context.Context, sessionID string) string {
	owner := commandOwnerFor(ctx, sessionID)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.resetting || ctx.Err() != nil {
		return ""
	}
	var notices strings.Builder
	for _, s := range m.sessions {
		if s.owner != owner {
			continue
		}
		s.mu.Lock()
		if s.reportedRunning && s.result.Status != "running" {
			s.reportedRunning = false
			fmt.Fprintf(&notices, "exec_command status=%s; read job_output({\"session_id\":%q})\n", s.result.Status, s.id)
		}
		s.mu.Unlock()
	}
	return notices.String()
}

type commandSessionTool struct {
	manager                   *CommandSessions
	scope                     func(context.Context) string
	name, description, schema string
	readOnly                  bool
}

func (t commandSessionTool) Name() string            { return t.name }
func (t commandSessionTool) Description() string     { return t.description }
func (t commandSessionTool) Schema() json.RawMessage { return json.RawMessage(t.schema) }
func (t commandSessionTool) ReadOnly() bool          { return t.readOnly }

const commandSessionID = `"session_id":{"type":"string","minLength":1,"description":"Opaque exec_command session ID, not a background job ID."}`
const commandYield = `"yield_time_ms":{"type":"integer","minimum":0,"maximum":60000,"description":"Wait up to this long. Zero polls immediately."}`

// Tools accepts an optional trusted session ID resolver (agent.ParentSession).
// Use it when one controller can serve more than one conversation.
func (m *CommandSessions) Tools(sessionID ...func(context.Context) string) []tool.Tool {
	var scope func(context.Context) string
	if len(sessionID) > 0 {
		scope = sessionID[0]
	}
	return []tool.Tool{
		commandSessionTool{m, scope, "exec_command",
			"Run a command (PowerShell on Windows; bash or sh elsewhere). Describe its purpose. Use run_in_background:true for a finite noninteractive background command; never poll job_output for a background job. Foreground waits up to 10s for exit; yield_time_ms:0 for interactive work. Reuse session_id with job_output(wait:true) or write_stdin. Inspect exit_code (even for failure) and total_dropped_bytes. Buffer: 4 MiB. Large previews include archive.ref for read_tool_result.",
			`{"type":"object","additionalProperties":false,"properties":{"description":{"type":"string","maxLength":80,"description":"Short user-facing purpose in their language. No paths, secrets or claims of success."},"command":{"type":"string","minLength":1,"description":"For a user-supplied verbatim command, copy the original text exactly, including quotes and newlines. No wrappers, joined lines, appended status checks or reruns. The tool reports the exit code. For restricted commands every line must be allowed; list, search and verify with dedicated tools, not extra shell statements."},"shell":{"type":"string","enum":["powershell","pwsh","bash","cmd"]},"workdir":{"type":"string","description":"Directory within the workspace."},"timeout_ms":{"type":"integer","minimum":1,"maximum":86400000,"description":"Total runtime; may shorten but never extend the applicable foreground or background limit."},"run_in_background":{"type":"boolean","description":"Returns a background job_id instead of session_id. Stdin closed. Do not combine with yield_time_ms."},` + commandYield + `},"required":["command"]}`, false},
		commandSessionTool{m, scope, "write_stdin",
			"Send exact UTF-8 chars (include a newline if needed) to a running exec_command, or omit chars to poll new output. close_stdin sends EOF after chars. stop terminates the process tree.",
			`{"type":"object","additionalProperties":false,"properties":{` + commandSessionID + `,"chars":{"type":"string","description":"At most 65536 UTF-8 bytes."},"close_stdin":{"type":"boolean"},"stop":{"type":"boolean"},` + commandYield + `},"required":["session_id"]}`, false},
		commandSessionTool{m, scope, "job_list",
			"List this session's foreground exec_command processes, not background jobs. Shows first_offset, offset (next unread) and end_offset without consuming any output.",
			`{"type":"object","additionalProperties":false,"properties":{}}`, true},
		commandSessionTool{m, scope, "job_output",
			"Wait for an existing command with wait:true. Drain has_more without offset. Large output can return a preview and archive.ref; use read_tool_result for details. Explicit offsets read at most 16 KiB. Dropped bytes indicate loss, even on exit 0.",
			`{"type":"object","additionalProperties":false,"properties":{` + commandSessionID + `,"wait":{"type":"boolean","description":"Wait for exit or buffer pressure even with output available (default 30s, override with yield_time_ms). Previews are immediate. Otherwise poll or stream on first output."},"offset":{"type":"integer","minimum":0,"description":"Zero-based UTF-8 byte boundary from first_offset through end_offset (current EOF). At the unread cursor this consumes normally; otherwise it previews without advancing and returns unread_offset. Follow next_offset while below end_offset."},` + commandYield + `},"required":["session_id"]}`, true},
		commandSessionTool{m, scope, "job_kill",
			"Stop an exec_command session's entire process tree and return the next output page. Drain job_output while has_more.",
			`{"type":"object","additionalProperties":false,"properties":{` + commandSessionID + `},"required":["session_id"]}`, false},
	}
}

type commandSessionArgs struct {
	Background  bool   `json:"run_in_background"`
	Command     string `json:"command"`
	Description string `json:"description"`
	Shell       string `json:"shell"`
	Workdir     string `json:"workdir"`
	TimeoutMS   *int   `json:"timeout_ms"`
	YieldMS     *int   `json:"yield_time_ms"`
	Wait        bool   `json:"wait"`
	SessionID   string `json:"session_id"`
	Offset      *int64 `json:"offset"`
	Chars       string `json:"chars"`
	CloseStdin  bool   `json:"close_stdin"`
	Stop        bool   `json:"stop"`
}

// Reject case aliases (encoding/json otherwise accepts "Command"), nulls and
// fields belonging to another tool. Approval matches the exact "command" key.
func (t commandSessionTool) parse(args json.RawMessage) (commandSessionArgs, error) {
	var p commandSessionArgs
	if len(args) == 0 && t.name == "job_list" {
		return p, nil
	}
	var schema struct{ Properties map[string]json.RawMessage }
	var fields map[string]json.RawMessage
	if json.Unmarshal(t.Schema(), &schema) != nil || json.Unmarshal(args, &fields) != nil || fields == nil {
		return p, errors.New("expected a JSON object")
	}
	for k, v := range fields {
		if _, ok := schema.Properties[k]; !ok || string(v) == "null" {
			return p, fmt.Errorf("invalid %s argument %q", t.name, k)
		}
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return p, fmt.Errorf("invalid arguments: %w", err)
	}
	if utf8.RuneCountInString(p.Description) > 80 || strings.IndexFunc(p.Description, func(r rune) bool {
		return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
	}) >= 0 {
		return p, errors.New("description must be one line of at most 80 characters")
	}
	if p.YieldMS != nil && (*p.YieldMS < 0 || *p.YieldMS > 60000) {
		return p, errors.New("yield_time_ms must be between 0 and 60000")
	}
	if p.Background && p.YieldMS != nil {
		return p, errors.New("yield_time_ms is for foreground commands only")
	}
	if p.Offset != nil && *p.Offset < 0 {
		return p, errors.New("offset must be a nonnegative UTF-8 byte position")
	}
	if p.TimeoutMS != nil && (*p.TimeoutMS < 1 || *p.TimeoutMS > 86400000) {
		return p, errors.New("timeout_ms must be between 1 and 86400000")
	}
	if len(p.Chars) > commandInputLimit {
		return p, fmt.Errorf("chars exceeds %d bytes; send smaller chunks", commandInputLimit)
	}
	if p.Stop && (p.Chars != "" || p.CloseStdin) {
		return p, errors.New("stop cannot be combined with input or close_stdin")
	}
	return p, nil
}

func (t commandSessionTool) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !t.manager.beginCall() {
		if t.name == "job_list" {
			return "[]", nil
		}
		return "", errors.New("command sessions closed or resetting")
	}
	defer t.manager.wg.Done()
	p, err := t.parse(args)
	if err != nil {
		return "", err
	}
	var parent string
	if t.scope != nil {
		parent = t.scope(ctx)
	}
	owner := commandOwnerFor(ctx, parent)
	var s *commandSession
	var yield time.Duration
	switch t.name {
	case "job_list":
		return t.manager.list(owner)
	case "exec_command":
		if strings.TrimSpace(p.Command) == "" {
			return "", errors.New("command is required")
		}
		if p.Background {
			return t.manager.startBackground(ctx, owner, p)
		}
		yield = commandStartWait
		s, err = t.manager.start(ctx, owner, p)
	default:
		if p.SessionID == "" {
			return "", errors.New("session_id is required")
		}
		s = t.manager.lookup(owner, p.SessionID)
		if s == nil {
			return "", errors.New("unknown or expired command session")
		}
		if t.name == "write_stdin" {
			yield = 250 * time.Millisecond
		} else if p.Wait {
			yield = commandOutputWait
		}
	}
	if err != nil {
		return "", err
	}
	if p.YieldMS != nil {
		yield = time.Duration(*p.YieldMS) * time.Millisecond
	}
	if t.name == "job_kill" || p.Stop {
		s.stop()
	} else if p.Chars != "" || p.CloseStdin {
		if err := s.send(ctx, p.Chars, p.CloseStdin); err != nil {
			return "", err
		}
	}
	if p.Wait || (t.name == "exec_command" && p.YieldMS == nil) {
		return s.collectUntil(ctx, yield, commandHighWater, p.Offset)
	}
	return s.collect(ctx, yield, t.name == "exec_command", p.Offset)
}

func (m *CommandSessions) lookup(owner commandOwner, id string) *commandSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		if !s.detached && s.owner == owner && s.id == id {
			return s
		}
	}
	return nil
}

func (m *CommandSessions) list(owner commandOwner) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	results := []commandResult{}
	for _, s := range m.sessions {
		if !s.detached && s.owner == owner {
			s.mu.Lock()
			r, _ := s.readPageLocked(false, nil)
			s.reportedRunning = !r.Terminal
			s.mu.Unlock()
			results = append(results, r)
		}
	}
	data, err := json.Marshal(results)
	return string(data), err
}

func (m *CommandSessions) admit(s *commandSession) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.resetting {
		return errors.New("command sessions closed or resetting")
	}
	running, evict := 0, -1
	// Reserve a full burst before starting a process. Running sessions can
	// grow up to this charge; terminal sessions can only shrink. Thus the
	// pipe reader never needs the manager lock or a blocking quota wait.
	reserved, required := commandOutputLimit, commandOutputLimit
	for i, old := range m.sessions {
		old.mu.Lock()
		r, _ := old.readPageLocked(false, nil)
		// A silent exit still owes a receipt. Neither job_list nor the
		// one-shot completion notice acknowledges it for the ledger.
		collected := old.terminalRead && !r.HasMore
		old.mu.Unlock()
		if r.Status == "running" {
			running++
		} else if len(m.sessions) >= commandSessionLimit && evict < 0 && collected {
			evict = i
			continue
		}
		if old.owner != s.owner {
			continue
		}
		if r.Status == "running" {
			reserved += commandOutputLimit
			required += commandOutputLimit
		} else {
			reserved += commandRetainedBytes(r.FirstOffset, r.EndOffset)
			required += commandRetainedBytes(r.Offset, r.EndOffset)
		}
	}
	if running >= commandRunningLimit {
		return errors.New("too many running command sessions; finish or stop one first")
	}
	if len(m.sessions) >= commandSessionLimit && evict < 0 {
		return errors.New("too many command sessions; use job_list and collect terminal results with job_output even for silent exits")
	}
	if required > commandOwnerLimit {
		return errors.New("command output quota full (32 MiB); use job_list and drain job_output without offset on sessions with has_more before launching another command")
	}
	if evict >= 0 {
		old := m.sessions[evict]
		old.mu.Lock()
		old.output.releaseHistory()
		old.mu.Unlock()
		m.sessions = slices.Delete(m.sessions, evict, evict+1)
	}
	for _, old := range m.sessions {
		if reserved <= commandOwnerLimit {
			break
		}
		if old.owner == s.owner {
			old.mu.Lock()
			if old.result.Status != "running" {
				reserved -= old.output.releaseHistory()
			}
			old.mu.Unlock()
		}
	}
	s.id = "cs_" + rand.Text()
	m.sessions = append(m.sessions, s)
	m.wg.Add(1)
	return nil
}

func (m *CommandSessions) discardStart(s *commandSession) {
	m.remove(s)
	s.mu.Lock()
	s.result.Status, s.result.StdinClosed = "failed", true
	close(s.done)
	s.mu.Unlock()
	m.wg.Done()
}

func (m *CommandSessions) remove(s *commandSession) {
	m.mu.Lock()
	if i := slices.Index(m.sessions, s); i >= 0 {
		m.sessions = slices.Delete(m.sessions, i, i+1)
	}
	m.mu.Unlock()
}
