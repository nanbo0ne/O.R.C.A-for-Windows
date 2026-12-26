package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/proc"
)

func (m *CommandSessions) checkedCommand(ctx context.Context, p commandSessionArgs) (*exec.Cmd, string, bool, error) {
	cmd, shell, wrapped, err := m.prepare(ctx, p)
	if err == nil {
		if check, _ := ctx.Value(commandLaunchKey{}).(commandLaunchCheck); check != nil {
			err = check(shell, cmd.Dir, cmd.Dir == m.project)
		}
	}
	return cmd, shell, wrapped, err
}

func (m *CommandSessions) startBackground(ctx context.Context, owner commandOwner, p commandSessionArgs) (string, error) {
	scope, ok := jobs.ScopeFromContext(ctx)
	if !ok {
		return "", errors.New("background execution is not available in this context")
	}
	// Resolve the workdir, shell, sandbox and duplicate-write guard on the
	// authorizing goroutine. Never retain the turn context or its callbacks.
	cmd, shell, wrapped, err := m.checkedCommand(ctx, p)
	if err != nil {
		return "", err
	}
	lifetime, stop := context.WithCancel(context.Background())
	s := &commandSession{owner: owner, detached: true, cancel: stop, done: make(chan struct{}),
		result: commandResult{Status: "running", StdinClosed: true, Shell: shell, Sandboxed: wrapped}}
	if err := m.admit(s); err != nil {
		stop()
		return "", err
	}
	timeout := capCommandTimeout(scope.CommandTimeout(m.workspace.BashTimeout), p)
	if timeout <= 0 {
		timeout = 24 * time.Hour
	}
	job, err := scope.StartIfActive(ctx, "exec_command", shell, func(jobCtx context.Context, out io.Writer) (string, error) {
		defer m.wg.Done()
		defer m.remove(s)
		defer stop()
		unlink := context.AfterFunc(jobCtx, stop)
		defer unlink()
		if jobCtx.Err() != nil {
			return "", jobCtx.Err()
		}
		return "", runDetached(lifetime, cmd, timeout, out)
	})
	if err != nil {
		stop()
		m.discardStart(s)
		return "", err
	}
	data, err := json.Marshal(struct {
		ID        string `json:"job_id"`
		Shell     string `json:"shell"`
		Sandboxed bool   `json:"sandboxed"`
		Status    string `json:"status"`
	}{job.ID, shell, wrapped, "started"})
	return string(data), err
}

// A nil Stdin is the null device. Own the pipe ourselves so Wait observes
// leader exit even if a descendant inherits stdout, then reap before EOF.
func runDetached(ctx context.Context, cmd *exec.Cmd, timeout time.Duration, out io.Writer) error {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	defer reader.Close()
	cmd.Stdout, cmd.Stderr = writer, writer
	if err := ctx.Err(); err != nil {
		writer.Close()
		return err
	}
	job, err := proc.StartTracked(cmd)
	writer.Close()
	if err != nil {
		return errors.New("background process could not start")
	}
	read := make(chan error, 1)
	go func() {
		decoder := commandSession{stream: out}
		read <- decoder.readOutput(reader)
	}()
	err = waitTracked(ctx, cmd, job)
	runErr := ctx.Err()
	timer := time.AfterFunc(bashWaitDelay, func() { reader.Close() })
	readErr := <-read
	timer.Stop()
	if cmd.ProcessState != nil {
		jobs.ReportExit(out, cmd.ProcessState.ExitCode())
	}
	if runErr != nil {
		return runErr
	}
	if err != nil {
		return err
	}
	return readErr
}
