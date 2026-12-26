package builtin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/proc"
)

type commandSession struct {
	detached bool
	stream   io.Writer // background decoder target; never exposed to write_stdin
	id       string
	owner    commandOwner
	cancel   context.CancelFunc
	done     chan struct{}
	input    chan commandInput

	mu              sync.Mutex
	change          chan struct{}
	pressure        chan struct{}
	reportedRunning bool
	terminalRead    bool
	stopped         bool
	result          commandResult
	output          commandBuffer
}

type commandInput struct {
	chars string
	eof   bool
}

type commandResult struct {
	SessionID    string                 `json:"session_id"`
	Sequence     uint64                 `json:"sequence"`
	Status       string                 `json:"status"`
	Terminal     bool                   `json:"terminal"`
	UnreadBytes  int                    `json:"unread_bytes"`
	NextAction   string                 `json:"next_action"`
	Shell        string                 `json:"shell"`
	Sandboxed    bool                   `json:"sandboxed"`
	ExitCode     *int                   `json:"exit_code,omitempty"`
	StdinClosed  bool                   `json:"stdin_closed"`
	Pending      int                    `json:"stdin_pending_bytes,omitempty"`
	InputError   string                 `json:"stdin_error,omitempty"`
	OutputError  string                 `json:"output_error,omitempty"`
	Dropped      int64                  `json:"dropped_bytes,omitempty"`
	TotalDropped int64                  `json:"total_dropped_bytes,omitempty"`
	FirstOffset  int64                  `json:"first_offset"`
	Offset       int64                  `json:"offset"`
	NextOffset   int64                  `json:"next_offset"`
	EndOffset    int64                  `json:"end_offset"`
	UnreadOffset *int64                 `json:"unread_offset,omitempty"`
	HasMore      bool                   `json:"has_more"`
	Output       string                 `json:"output"`
	Archive      *archivedCommandOutput `json:"archive,omitempty"`
}

func (m *CommandSessions) commandTimeout(p commandSessionArgs) time.Duration {
	return capCommandTimeout(m.workspace.BashTimeout, p)
}

func capCommandTimeout(timeout time.Duration, p commandSessionArgs) time.Duration {
	if p.TimeoutMS != nil {
		requested := time.Duration(*p.TimeoutMS) * time.Millisecond
		if timeout <= 0 || requested < timeout {
			timeout = requested
		}
	}
	return timeout
}

func (m *CommandSessions) start(parent context.Context, owner commandOwner, p commandSessionArgs) (*commandSession, error) {
	timeout := m.commandTimeout(p)
	var ctx context.Context
	var cancel context.CancelFunc
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(parent, timeout)
	} else {
		ctx, cancel = context.WithCancel(parent)
	}
	session, err := m.launch(ctx, cancel, owner, p)
	if err != nil {
		cancel()
	}
	return session, err
}

type commandLaunchKey struct{}
type commandLaunchCheck func(shell, dir string, atProjectRoot bool) error

// WithCommandLaunchCheck binds host-only bookkeeping to the exact launch.
// The resolved directory never enters tool output or model-supplied arguments.
func WithCommandLaunchCheck(ctx context.Context, check func(shell, dir string, atProjectRoot bool) error) context.Context {
	return context.WithValue(ctx, commandLaunchKey{}, commandLaunchCheck(check))
}

func (m *CommandSessions) launch(ctx context.Context, cancel context.CancelFunc, owner commandOwner, p commandSessionArgs) (*commandSession, error) {
	cmd, shell, wrapped, err := m.checkedCommand(ctx, p)
	if err != nil {
		return nil, err
	}
	// Own both pipes explicitly. Wait must observe leader exit even when a
	// grandchild still holds the handles; only then can we reap and drain it.
	in, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer in.Close()
	reader, out, err := os.Pipe()
	if err != nil {
		writer.Close()
		return nil, err
	}
	defer out.Close()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, out
	s := &commandSession{
		owner: owner, cancel: cancel, done: make(chan struct{}),
		input:  make(chan commandInput, 4),
		result: commandResult{Shell: shell, Status: "running", Sandboxed: wrapped},
	}
	if err := m.admit(s); err != nil {
		reader.Close()
		writer.Close()
		return nil, err
	}
	var job uintptr
	if err = ctx.Err(); err == nil {
		job, err = proc.StartTracked(cmd)
	}
	if err != nil {
		reader.Close()
		writer.Close()
		m.discardStart(s)
		return nil, fmt.Errorf("start %s: %w", shell, err)
	}
	go func() {
		defer m.wg.Done()
		s.run(ctx, cmd, job, writer, reader)
	}()
	return s, nil
}

func (s *commandSession) run(ctx context.Context, cmd *exec.Cmd, job uintptr, writer, reader *os.File) {
	defer s.cancel()
	written := make(chan struct{})
	go func() {
		defer close(written)
		defer writer.Close()
		s.writeInput(writer)
	}()
	read := make(chan error, 1)
	go func() {
		err := s.readOutput(reader)
		reader.Close()
		read <- err
	}()

	err := waitTracked(ctx, cmd, job)
	ctxErr := ctx.Err()
	s.mu.Lock()
	s.result.StdinClosed = true
	close(s.input)
	s.mu.Unlock()
	// A process outside the tracked group might have inherited a handle.
	timer := time.AfterFunc(bashWaitDelay, func() {
		reader.Close()
		writer.Close()
	})
	readErr := <-read
	<-written
	timer.Stop()

	s.mu.Lock()
	defer s.mu.Unlock()
	// Only retain the result, not the initiating call context or queued text.
	s.cancel, s.input = nil, nil
	code := cmd.ProcessState.ExitCode()
	s.result.ExitCode = &code
	if readErr != nil {
		s.result.OutputError = readErr.Error()
	}
	switch {
	case s.stopped:
		s.result.Status = "stopped"
	case errors.Is(ctxErr, context.DeadlineExceeded):
		s.result.Status = "timed_out"
	case ctxErr != nil:
		s.result.Status = "canceled"
	case err != nil || readErr != nil:
		s.result.Status = "failed"
	default:
		s.result.Status = "completed"
	}
	close(s.done)
}

func waitTracked(ctx context.Context, cmd *exec.Cmd, job uintptr) error {
	var kill sync.Once
	terminate := func() { kill.Do(func() { proc.KillTracked(cmd, job) }) }
	unwatch := context.AfterFunc(ctx, terminate)
	err := cmd.Wait()
	unwatch()
	// Never taskkill an already exited PID when job assignment failed.
	if runtime.GOOS != "windows" || job != 0 {
		terminate()
	} else {
		kill.Do(func() {})
	}
	return err
}

func (s *commandSession) stop() {
	s.requestCancel(true)
	<-s.done
}

func (s *commandSession) requestCancel(explicit bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		s.stopped = s.stopped || explicit
		s.result.StdinClosed = true
		s.cancel()
	}
}

// A bounded, single-writer queue keeps input ordered and prevents a command
// that never reads stdin from wedging a poll, stop or controller shutdown.
func (s *commandSession) send(ctx context.Context, chars string, eof bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.result.StdinClosed || s.stopped {
		return errors.New("command stdin is closed; poll without chars to collect output")
	}
	select {
	case s.input <- commandInput{chars, eof}:
		s.result.Pending += len(chars)
		s.result.StdinClosed = eof
		return nil
	default:
		return errors.New("command stdin queue full; input was not queued")
	}
}

func (s *commandSession) writeInput(writer io.Writer) {
	for item := range s.input {
		n, err := io.WriteString(writer, item.chars)
		s.mu.Lock()
		s.result.Pending -= n
		if err != nil {
			s.result.InputError = err.Error()
			s.result.StdinClosed = true
		}
		if err != nil || item.eof {
			s.notifyLocked()
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
	}
}

// One pipe read can make several pages ready. Wake every waiter that
// observed the previous state, including polls with different offsets.
func (s *commandSession) notifyLocked() {
	if s.change != nil {
		close(s.change)
		s.change = nil
	}
}
