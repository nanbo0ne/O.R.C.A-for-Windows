package hosttools

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/proc"
)

const (
	maxREPLStream  = 1 << 20
	replTruncation = "\n[output truncated at 1 MiB]"
)

// A fresh fence on both streams keeps native writes and stderr in order even
// when the OS splits a write. Discard output received between requests.
type replStream struct {
	mu                   sync.Mutex
	fence, pending, data []byte
	status               byte
	ready                chan struct{}
}

func (s *replStream) begin(fence []byte) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fence, s.pending, s.data = fence, s.pending[:0], s.data[:0]
	s.status = 0
	s.ready = make(chan struct{})
	return s.ready
}

func (s *replStream) capture(p []byte) {
	// Keep one lookahead byte to distinguish exact fits and split runes.
	// Write continues draining both pipes through the fence after this cap.
	n := min(maxREPLStream+1-len(s.data), len(p))
	s.data = append(s.data, p[:n]...)
}

func (s *replStream) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ready == nil {
		return len(p), nil
	}
	s.pending = append(s.pending, p...)
	if i := bytes.Index(s.pending, s.fence); i >= 0 && i+len(s.fence) < len(s.pending) {
		s.capture(s.pending[:i])
		s.status = s.pending[i+len(s.fence)]
		s.pending = s.pending[:0]
		close(s.ready)
		s.ready = nil
	} else if n := len(s.pending) - len(s.fence); n > 0 {
		s.capture(s.pending[:n])
		copy(s.pending, s.pending[n:])
		s.pending = s.pending[:len(s.fence)]
	}
	return len(p), nil
}

func replPrefix(text string) string {
	if len(text) <= maxREPLStream {
		return text
	}
	n := maxREPLStream
	for n > maxREPLStream-(utf8.UTFMax-1) && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n]
}

func (s *replStream) finish() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ready = nil
	s.capture(s.pending)
	raw := string(s.data)
	if cap(s.data) > 64<<10 {
		s.data = nil
	}
	// Invalid binary output may grow when replaced; bound it a second time.
	valid := strings.ToValidUTF8(replPrefix(raw), "\uFFFD")
	out := strings.TrimSpace(replPrefix(valid))
	if len(raw) > maxREPLStream || len(valid) > maxREPLStream {
		out += replTruncation
	}
	return out, s.status == '1' || s.status == '3'
}

type replOutput struct {
	stdout, stderr string
	failed, retire bool
}

func (o replOutput) result(language string) (string, error) {
	if o.failed {
		if o.stderr == "" {
			o.stderr = "execution failed"
		}
		return o.stdout, fmt.Errorf("%s failed: %s", language, o.stderr)
	}
	if o.stderr != "" {
		return o.stdout + "\nstderr:\n" + o.stderr, nil
	}
	if o.stdout == "" {
		return "Execution completed with no output.", nil
	}
	return o.stdout, nil
}

type replProcess struct {
	cmd            *exec.Cmd
	root           string
	job            uintptr
	stdin          io.WriteCloser
	stdout, stderr replStream
	done           chan struct{}
	killOnce       sync.Once
}

func startREPL(ctx context.Context, dir, language string) (*replProcess, error) {
	local, err := discoverPrograms(ctx, dir)
	if err != nil {
		return nil, err
	}
	exe := local.find(ctx, language)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if exe == "" {
		return nil, fmt.Errorf("no local %s executable found outside the workspace", language)
	}
	args := []string{"-e", nodeDriver}
	if language == "python" {
		args = []string{"-I", "-B", "-u", "-X", "utf8", "-c", pythonDriver}
	}
	// Load the interpreter and driver outside the workspace. Only then
	// enter the approved directory; in particular avoid CWD DLL searches.
	cmd := exec.Command(exe, append(args, local.root)...)
	proc.HideWindow(cmd)
	cmd.Dir = filepath.Dir(exe)
	cmd.Env = local.environment()
	// A descendant can outlive the interpreter and keep a pipe open.
	cmd.WaitDelay = time.Second
	p := &replProcess{cmd: cmd, root: local.root, done: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = &p.stdout, &p.stderr
	p.stdin, err = cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	p.job, err = proc.StartTracked(cmd)
	if err != nil {
		_ = p.stdin.Close()
		return nil, err
	}
	if runtime.GOOS == "windows" && p.job == 0 {
		// No code has been submitted. Do not run untracked or fall back
		// to an executable searched by name (taskkill).
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, errors.New("cannot track REPL process in a Windows Job Object")
	}
	go func() {
		_ = cmd.Wait()
		p.kill()
		close(p.done)
	}()
	return p, nil
}

func (p *replProcess) kill() {
	p.killOnce.Do(func() { proc.KillTracked(p.cmd, p.job) })
}

func (p *replProcess) close() {
	p.kill()
	<-p.done
}

func (p *replProcess) exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

func (p *replProcess) run(ctx context.Context, stopped <-chan struct{}, input replInput) (out replOutput, err error) {
	var nonce [16]byte
	_, _ = rand.Read(nonce[:])
	fence := "\x1e" + hex.EncodeToString(nonce[:]) + "\x1f"
	line, err := json.Marshal(struct {
		replInput
		Fence string `json:"fence"`
	}{input, fence})
	if err != nil {
		return out, err
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	select {
	case <-stopped:
		return out, context.Canceled
	default:
	}
	stdout, stderr := p.stdout.begin([]byte(fence)), p.stderr.begin([]byte(fence))
	defer func() {
		out.stdout, out.failed = p.stdout.finish()
		out.stderr, _ = p.stderr.finish()
		if err != nil && out.stderr != "" {
			out.stdout += "\nstderr:\n" + out.stderr
		}
	}()
	// The child may be busy or have stopped consuming stdin. Cancellation
	// must interrupt a blocked send as well as a blocked response.
	written := make(chan error, 1)
	go func() {
		_, err := p.stdin.Write(append(line, '\n'))
		written <- err
	}()
	select {
	case <-ctx.Done():
		return out, ctx.Err()
	case <-stopped:
		return out, context.Canceled
	case err := <-written:
		if err != nil {
			return out, err
		}
	}
	for stdout != nil || stderr != nil {
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case <-stopped:
			return out, context.Canceled
		case <-p.done:
			return out, errors.New("process exited before completing the request")
		case <-stdout:
			stdout = nil
		case <-stderr:
			stderr = nil
		}
	}
	// Cancellation may have raced the last two ready notifications.
	if err := ctx.Err(); err != nil {
		return out, err
	}
	select {
	case <-stopped:
		return out, context.Canceled
	default:
	}
	// Closing both ready channels publishes both status bytes. Bit 0
	// reports a code exception; bit 1 forbids reuse even on success.
	status := p.stdout.status
	if status < '0' || status > '3' || status != p.stderr.status {
		return out, errors.New("invalid REPL completion status")
	}
	out.retire = status == '2' || status == '3'
	return out, nil
}
