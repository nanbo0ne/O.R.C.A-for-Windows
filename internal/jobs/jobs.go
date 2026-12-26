// Package jobs is the session-scoped background-job registry behind the agent's
// background tools (bash run_in_background, task run_in_background) and the
// bash_output / kill_shell / wait tools. A Manager owns a context whose lifetime
// is the session, NOT a single turn — so a job started in one turn keeps running
// across turns until a conversation switch, controller shutdown or kill_shell.
// Tools use WithManager / ScopeFromContext to pin the calling conversation.
//
// The Manager emits a user-visible Notice when a job starts and finishes, and
// accumulates a one-line completion summary that the controller drains into the
// next turn (DrainCompletedNote) so the model itself learns of completions.
package jobs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/nilutil"
)

// Status is a job's lifecycle state.
type Status string

const (
	Running  Status = "running"
	Done     Status = "done"
	Failed   Status = "failed"
	TimedOut Status = "timed_out"
	Killed   Status = "killed"
)

// View is a read-only snapshot of a job for the status bar.
type View struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Label     string `json:"label"`
	Status    string `json:"status"`
	StartedAt int64  `json:"startedAt"` // unix milliseconds
}

// Result is one job's terminal (or current) state returned by Wait.
type Result struct {
	ID     string
	Kind   string
	Label  string
	Status Status
	Output string // terminal answer or stream; failed Bash includes both error and stream
}

// Job is one background job. The mutex guards the streaming buffer and the
// terminal fields; the run goroutine writes them, readers (Output/Wait/snapshots)
// take the same lock.
type Job struct {
	ID    string
	Kind  string // "bash" | "exec_command" | "task"
	Label string

	mu         sync.Mutex
	buf        bytes.Buffer
	readOffset int64 // absolute stream positions, including any omitted bytes
	streamSize int64
	status     Status
	result     string
	resultRead bool // result already surfaced by Output (task jobs stream nothing to buf)
	startedAt  int64
	finishedAt int64
	exitCode   *int
	truncated  bool
	owner      *Scope
	cancel     context.CancelFunc
	done       chan struct{}
}

// ExecutionStatus leaves output untouched. Even a cancelled job is busy
// until its worker and process tree have actually unwound.
func (j *Job) ExecutionStatus() Status {
	select {
	case <-j.done:
		j.mu.Lock()
		defer j.mu.Unlock()
		return j.status
	default:
		return Running
	}
}

// Manager is the session's background-job table. It is safe for concurrent use.
type Manager struct {
	sink    event.Sink
	resetMu sync.Mutex

	mu        sync.Mutex
	current   *Scope
	active    map[chan struct{}]struct{} // includes retired jobs still unwinding
	idPrefix  string
	seq       int
	jobs      map[string]*Job
	order     []string
	completed []string // finished-job summaries awaiting drain into the next turn
	stopped   bool
	changed   func()

	commandTimeout func() time.Duration

	retained      []*Job
	retainedBytes int
}

// NewManager returns a Manager whose jobs run under a fresh session-scoped
// context (cancelled by Reset or Close). sink receives job-lifecycle notices; pass the
// session's synchronized sink (event.Sync) since jobs emit from goroutines.
func NewManager(sink event.Sink) *Manager {
	if nilutil.IsNil(sink) {
		sink = event.Discard
	}
	m := &Manager{sink: sink, jobs: map[string]*Job{}, active: map[chan struct{}]struct{}{}}
	m.current = newScope(m)
	return m
}

// jobWriter appends a job's streamed output under its lock so a concurrent
// Output read never races the producing goroutine.
type jobWriter struct{ j *Job }

func (w jobWriter) Write(p []byte) (int, error) {
	w.j.mu.Lock()
	defer w.j.mu.Unlock()
	w.j.captureLocked(p)
	return len(p), nil // always drain the child, even when retention is full
}

// Start launches run on a goroutine under the manager's session context and
// returns the job immediately. run streams output to the writer and returns the
// terminal result text (a task's final answer; a bash job streams everything to
// the buffer and returns ""). The job is marked killed when its context was
// cancelled, failed on any other error, else done.
func (m *Manager) Start(kind, label string, run func(ctx context.Context, out io.Writer) (string, error)) *Job {
	return m.start(nil, kind, label, run)
}

func (m *Manager) start(owner *Scope, kind, label string, run func(context.Context, io.Writer) (string, error)) *Job {
	j, _ := m.admit(context.Background(), owner, kind, label, run)
	return j
}

// SetCommandTimeoutSource binds a host preference to future detached commands.
// Synchronous callers and hosts without the preference keep their prior limits.
func (m *Manager) SetCommandTimeoutSource(source func() time.Duration) {
	m.mu.Lock()
	m.commandTimeout = source
	m.mu.Unlock()
}

func (s *Scope) CommandTimeout(fallback time.Duration) time.Duration {
	m := s.manager
	m.mu.Lock()
	source := m.commandTimeout
	m.mu.Unlock()
	if source != nil {
		if d := source(); d > 0 && d <= 24*time.Hour {
			return d
		}
	}
	return fallback
}

// StartIfActive checks the caller only at admission. Once registered, the job
// belongs to the session, even if the foreground turn ends immediately.
func (s *Scope) StartIfActive(ctx context.Context, kind, label string, run func(context.Context, io.Writer) (string, error)) (*Job, error) {
	return s.manager.admit(ctx, s, kind, label, run)
}

func (m *Manager) admit(caller context.Context, owner *Scope, kind, label string, run func(context.Context, io.Writer) (string, error)) (*Job, error) {
	label = safeLabel(label)
	m.mu.Lock()
	if err := caller.Err(); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	if owner != nil && (owner != m.current || m.stopped) {
		m.mu.Unlock()
		return nil, fmt.Errorf("background job session is closed")
	}
	if owner != nil && m.changed != nil && len(m.active) >= 8 {
		m.mu.Unlock()
		return nil, errors.New("too many active background jobs; finish or stop one first")
	}
	owner = m.current
	m.seq++
	id := fmt.Sprintf("%s-%s%d", kind, m.idPrefix, m.seq)
	ctx, cancel := context.WithCancel(owner.root)
	j := &Job{ID: id, Kind: kind, Label: label, status: Running, startedAt: nowMs(), owner: owner, cancel: cancel, done: make(chan struct{})}
	m.jobs[id] = j
	m.order = append(m.order, id)
	if m.stopped {
		j.status = Killed
		cancel()
		close(j.done)
		m.mu.Unlock()
		return j, nil
	}
	m.active[j.done] = struct{}{}
	m.mu.Unlock()

	observe, _ := caller.Value(admissionKey{}).(func(*Job))
	if observe != nil {
		observe(j)
	}
	owner.EmitTo(m.sink, event.Event{Kind: event.Notice, Level: event.LevelInfo, Text: startedText(kind, id, "")})
	owner.notify()

	go func() {
		defer func() {
			cancel()
			m.mu.Lock()
			delete(m.active, j.done)
			close(j.done) // WaitStopped can return as soon as this is published.
			m.mu.Unlock()
			owner.notify()
		}()
		result, err := run(ctx, jobWriter{j})

		var st Status
		switch {
		case ctx.Err() != nil || errors.Is(err, context.Canceled):
			st = Killed
		case errors.Is(err, context.DeadlineExceeded):
			st = TimedOut
		case err != nil:
			st = Failed
			if result == "" {
				result = err.Error()
			}
		default:
			st = Done
		}
		// Commit status and note together. A racing Kill must not publish a
		// success notification; a fast Wait must not miss the completion.
		m.mu.Lock()
		j.mu.Lock()
		if j.status == Killed || m.stopped || m.current != owner {
			st = Killed
		}
		j.status, j.finishedAt = st, nowMs()
		j.result = result
		if len(result) > outputLimit {
			j.result = clippedResult(result)
			j.truncated = true
		}
		if m.current == owner && observe == nil {
			m.completed = append(m.completed, fmt.Sprintf("%s: %s", id, st))
		}
		size := j.buf.Cap() + len(j.result)
		j.mu.Unlock()
		if m.current == owner && m.changed != nil && size != 0 {
			m.retainLocked(j, size)
		}
		m.mu.Unlock()
		owner.recordCompletion(id, kind, st)
	}()
	return j, nil
}

// Never put command lines, task answers or raw errors into lifecycle notices.
func (s *Scope) recordCompletion(id, kind string, st Status) {
	level, text := event.LevelInfo, fmt.Sprintf("background %s finished: %s", kind, id)
	switch st {
	case Failed, TimedOut:
		level, text = event.LevelWarn, fmt.Sprintf("background %s %s: %s", kind, st, id)
	case Killed:
		text = fmt.Sprintf("background %s killed: %s", kind, id)
	}
	s.EmitTo(s.manager.sink, event.Event{Kind: event.Notice, Level: level, Text: text})
}

func (s *Scope) get(id string) *Job {
	m := s.manager
	m.mu.Lock()
	defer m.mu.Unlock()
	if s != m.current {
		return nil
	}
	return m.jobs[id]
}

// Output returns the job's output produced since the last Output call plus its
// current status. ok is false when the id is unknown.
func (m *Manager) Output(id string) (text string, status Status, ok bool) {
	return m.scope().Output(id)
}

// Output reads only the calling conversation's job buffer.
func (s *Scope) Output(id string) (text string, status Status, ok bool) {
	j := s.get(id)
	if j == nil {
		return "", "", false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	text = j.streamLocked(j.readOffset)
	j.readOffset = j.streamSize
	// A task job streams nothing to the buffer — its answer lands in result. Once
	// it is terminal with no buffered output, surface that result once so a task's
	// answer is visible here too (bash_output's description promises task support).
	if text == "" && j.status != Running && j.result != "" && !j.resultRead {
		text = j.result
		j.resultRead = true
	}
	if s.retired() {
		return "", "", false
	}
	return text, j.status, true
}

// Kill cancels a running job. Returns false when the id is unknown or the job has
// already finished.
func (m *Manager) Kill(id string) bool {
	return m.scope().Kill(id)
}

// Kill never resolves an id against a replacement conversation.
func (s *Scope) Kill(id string) bool {
	j := s.get(id)
	if j == nil {
		return false
	}
	j.mu.Lock()
	running := j.status == Running
	if running {
		// Flip to Killed synchronously so Output/Wait reflect the kill the instant
		// it's requested, not whenever the run goroutine's cmd.Run returns (which
		// trails by WaitDelay while a cancelled process tree tears down). The
		// goroutine still sets Killed + records completion on return; this only
		// fires when the job is actually Running, so a job that just finished
		// keeps its real terminal status.
		j.status = Killed
	}
	j.mu.Unlock()
	if !running {
		return false
	}
	j.cancel()
	return true
}

// Wait blocks until the named jobs (or every currently-running job when ids is
// empty) reach a terminal state, or ctx is cancelled, or timeoutSec elapses
// (0 = no timeout). It returns each target's snapshot regardless of why it
// returned, so a timeout still reports partial progress.
func (m *Manager) Wait(ctx context.Context, ids []string, timeoutSec int) []Result {
	return m.scope().Wait(ctx, ids, timeoutSec)
}

// Wait is interrupted by Reset even if a cancelled process is slow to exit.
func (s *Scope) Wait(ctx context.Context, ids []string, timeoutSec int) []Result {
	if pin, _ := ctx.Value(ctxKey{}).(*Scope); pin != nil && pin != s {
		return nil
	}
	targets := s.resolve(ids)
	if len(targets) == 0 {
		return nil
	}
	var timeout <-chan time.Time
	if timeoutSec > 0 {
		t := time.NewTimer(time.Duration(timeoutSec) * time.Second)
		defer t.Stop()
		timeout = t.C
	}
	for _, j := range targets {
		select {
		case <-j.done:
		case <-s.closed:
			return nil
		case <-ctx.Done():
			return s.results(targets)
		case <-timeout:
			return s.results(targets)
		}
	}
	return s.results(targets)
}

// resolve maps requested ids to jobs; an empty list selects all running jobs.
func (s *Scope) resolve(ids []string) []*Job {
	m := s.manager
	m.mu.Lock()
	defer m.mu.Unlock()
	if s != m.current {
		return nil
	}
	var out []*Job
	if len(ids) == 0 {
		for _, id := range m.order {
			j := m.jobs[id]
			j.mu.Lock()
			running := j.status == Running
			j.mu.Unlock()
			if running {
				out = append(out, j)
			}
		}
		return out
	}
	for _, id := range ids {
		if j := m.jobs[id]; j != nil {
			out = append(out, j)
		}
	}
	return out
}

func (s *Scope) results(targets []*Job) []Result {
	out := make([]Result, 0, len(targets))
	for _, j := range targets {
		j.mu.Lock()
		text := j.result
		if text == "" {
			text = j.streamLocked(0)
		} else if (j.Kind == "bash" || j.Kind == "exec_command") && j.status == Failed && j.buf.Len() != 0 {
			// Bash returns the exit error separately from its diagnostics.
			// Wait reads the entire stream without advancing bash_output.
			text += "\n" + j.streamLocked(0)
		}
		out = append(out, Result{ID: j.ID, Kind: j.Kind, Label: j.Label, Status: j.status, Output: text})
		j.mu.Unlock()
	}
	if s.retired() {
		return nil
	}
	return out
}

// Running returns a snapshot of the still-running jobs (for the status bar).
func (m *Manager) Running() []View {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []View
	for _, id := range m.order {
		j := m.jobs[id]
		j.mu.Lock()
		if j.status == Running {
			out = append(out, View{ID: j.ID, Kind: j.Kind, Label: j.Label, Status: string(j.status), StartedAt: j.startedAt})
		}
		j.mu.Unlock()
	}
	return out
}

// DrainCompletedNote returns (and clears) a one-line summary of jobs that
// finished since the last drain, for the controller to fold into the next turn
// so the model learns of completions. "" when nothing finished.
func (m *Manager) DrainCompletedNote() string {
	m.mu.Lock()
	owner := m.current
	c := m.completed
	m.completed = nil
	m.mu.Unlock()
	if len(c) == 0 {
		return ""
	}
	note := "Background jobs finished since your last message: " + strings.Join(c, "; ") +
		". Read their output with bash_output or wait if you still need it."
	if owner.retired() {
		return ""
	}
	return note
}

// Close cancels the session context and waits for every background job goroutine
// to return before unblocking. Non-cooperative jobs can keep this blocked; use
// Stop and WaitStopped for a bounded caller. This matters for callers tearing
// down a t.TempDir: without the wait, RemoveAll can
// race a job goroutine that still holds a file under that dir.
func (m *Manager) Close() {
	m.Stop()
	_ = m.WaitStopped(context.Background())
}

// Stop closes job admission and requests cancellation without claiming exit.
func (m *Manager) Stop() {
	m.mu.Lock()
	m.stopped = true
	cancel := m.current.cancel
	m.mu.Unlock()
	cancel()
}

// WaitStopped observes execution completion, including jobs whose public
// status was already changed to Killed. Call Stop before waiting.
func (m *Manager) WaitStopped(ctx context.Context) error {
	m.mu.Lock()
	if !m.stopped {
		m.mu.Unlock()
		return fmt.Errorf("job admission is still open")
	}
	targets := make([]chan struct{}, 0, len(m.active))
	for done := range m.active {
		targets = append(targets, done)
	}
	m.mu.Unlock()
	for _, done := range targets {
		select {
		case <-done:
			continue
		default:
		}
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func nowMs() int64 { return time.Now().UnixMilli() }

func startedText(kind, id, label string) string {
	if label != "" {
		return fmt.Sprintf("background %s started: %s (%s)", kind, id, label)
	}
	return fmt.Sprintf("background %s started: %s", kind, id)
}
