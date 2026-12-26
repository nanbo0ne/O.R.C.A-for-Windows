//go:build windows

package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/proc"
	"golang.org/x/sys/windows"
)

// Only the two copies of this test binary participate. The descendant writes
// through the actual inherited stdout pipe, then holds both handles open.
func TestStudioAuditPipeHelper(t *testing.T) {
	switch os.Args[len(os.Args)-1] {
	case "audit-child":
		fmt.Println(os.Getpid())
		time.Sleep(10 * time.Second)
	case "audit-leader":
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		child := exec.Command(exe, "-test.run=^TestStudioAuditPipeHelper$", "audit-child")
		proc.HideWindow(child)
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		_ = child.Process.Release()
		// Test-only synchronization: the harness opens a process handle
		// before releasing the leader, never relying on PID polling after exit.
		if _, err := io.ReadFull(os.Stdin, make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		fmt.Fprint(os.Stderr, "leader-tail")
		os.Exit(17)
	}
}

func TestStudioAuditInheritedPipe(t *testing.T) {
	for _, op := range []string{"leader-exit", "cancel-tree"} {
		t.Run(op, func(t *testing.T) {
			h := newCommandHarness(t)
			m := jobs.NewManager(nil)
			defer m.Close()
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			in, release, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer in.Close()
			defer release.Close()
			cmd := exec.Command(exe, "-test.run=^TestStudioAuditPipeHelper$", "audit-leader")
			cmd.Dir, cmd.Env, cmd.Stdin = h.dir, h.m.env, in
			proc.HideWindow(cmd)
			j := m.Start("exec_command", "audit", func(ctx context.Context, out io.Writer) (string, error) {
				return "", runDetached(ctx, cmd, 12*time.Second, out)
			})
			var pid uint64
			for until := time.Now().Add(6 * time.Second); time.Now().Before(until); {
				p, _ := m.Preview(j.ID)
				if strings.Contains(p.Output, "\n") {
					pid, err = strconv.ParseUint(strings.TrimSpace(p.Output), 10, 32)
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if pid == 0 || err != nil {
				t.Fatal("no child PID through inherited stdout")
			}
			handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
			if err != nil {
				t.Fatal(err)
			}
			defer windows.CloseHandle(handle)
			if state, err := windows.WaitForSingleObject(handle, 0); err != nil || state != uint32(windows.WAIT_TIMEOUT) {
				t.Fatal("child already gone")
			}
			if _, ready := j.Receipt(); ready {
				t.Fatal("premature terminal receipt")
			}
			if op == "leader-exit" {
				if _, err := release.Write([]byte{1}); err != nil {
					t.Fatal(err)
				}
			} else if !j.Cancel() {
				t.Fatal("cancel rejected")
			}
			m.Wait(t.Context(), []string{j.ID}, 4)
			r, ok := j.Receipt()
			if !ok || r.ExitCode == nil {
				t.Fatal("descendant retained output beyond the leader's exit")
			}
			if state, err := windows.WaitForSingleObject(handle, 1000); err != nil || state != windows.WAIT_OBJECT_0 {
				t.Fatal("descendant still alive after receipt")
			}
			p, _ := m.Preview(j.ID)
			if op == "leader-exit" && (r.Status != jobs.Failed || *r.ExitCode != 17 || !strings.HasSuffix(p.Output, "leader-tail")) {
				t.Fatalf("lost leader exit or final stderr: %s, code=%d", r.Status, *r.ExitCode)
			}
			if op == "cancel-tree" && r.Status != jobs.Killed {
				t.Fatalf("cancelled status: %s", r.Status)
			}
		})
	}
}

func TestStudioAuditDetachedFlood(t *testing.T) {
	h := newCommandHarness(t)
	m := jobs.NewManager(nil)
	defer m.Close()
	const script = `[Console]::Out.Write('audit-first:{"exit_code":99}')
[Console]::Out.Write(([string][char]0x4e2d) * 1500000)
[Console]::Error.Write('audit-last')
exit 0`
	j := startDetachedCommand(t, h, m, map[string]any{
		"command": script, "shell": "powershell", "run_in_background": true,
	})
	results := m.Wait(t.Context(), []string{j.ID}, 12)
	r, ok := j.Receipt()
	if !ok || !r.Truncated || r.Status != jobs.Done || r.ExitCode == nil || *r.ExitCode != 0 {
		t.Fatalf("flood blocked, forged an exit or evaded truncation: ready=%t status=%s truncated=%t", ok, r.Status, r.Truncated)
	}
	p, ok := m.Preview(j.ID)
	if !ok || !p.Truncated || !strings.HasPrefix(p.Output, "audit-first") || len(p.Output) > 16<<10 ||
		!utf8.ValidString(p.Output) || strings.ContainsRune(p.Output, utf8.RuneError) {
		t.Fatalf("invalid bounded UTF-8 preview: bytes=%d", len(p.Output))
	}
	out, _, found := m.Output(j.ID)
	if len(results) != 1 || !found || results[0].Output != out || len(out) > commandOutputLimit+128 ||
		!strings.HasPrefix(out, "audit-first") || !strings.HasSuffix(out, "audit-last") ||
		!strings.Contains(out, "stream truncated") || strings.ContainsRune(out, utf8.RuneError) || !utf8.ValidString(out) {
		t.Fatalf("lost or corrupted output at the capture limit: bytes=%d", len(out))
	}
	if again, _, _ := m.Output(j.ID); again != "" {
		t.Fatal("incremental reader replayed a drained stream")
	}
}

func TestStudioAuditShellFailureAndTimeout(t *testing.T) {
	for _, name := range []string{"bash", "exec_command"} {
		for _, action := range []string{"failure", "timeout"} {
			t.Run(name+"/"+action, func(t *testing.T) {
				h := newCommandHarness(t)
				m := jobs.NewManager(nil)
				defer m.Close()
				timeout := 8 * time.Second
				command := "Write-Output 'audit-diagnostic'; exit 19"
				want := jobs.Failed
				if action == "timeout" {
					timeout = 300 * time.Millisecond
					command = "Start-Sleep -Seconds 10"
					want = jobs.TimedOut
				}
				h.m.workspace.BashTimeout = timeout
				args := map[string]any{"command": command, "run_in_background": true}
				ctx := jobs.WithManager(t.Context(), m)
				var j *jobs.Job
				if name == "exec_command" {
					args["shell"] = "powershell"
					j = startDetachedCommand(t, h, m, args)
				} else {
					sh, _, err := commandShell("powershell")
					if err != nil {
						t.Fatal(err)
					}
					b := bash{shell: sh, workDir: h.dir, environment: h.m.env, timeout: timeout}
					raw, _ := json.Marshal(args)
					caller, cancel := context.WithCancel(jobs.WithAdmission(ctx, func(job *jobs.Job) { j = job }))
					_, err = b.Execute(caller, raw)
					cancel()
					if err != nil || j == nil {
						t.Fatalf("bash admission: %v", err)
					}
				}
				raw, _ := json.Marshal(map[string]any{"job_ids": []string{j.ID}, "timeout_seconds": 9})
				reply, err := (waitJob{}).Execute(ctx, raw)
				r, ok := j.Receipt()
				if err != nil || !ok || r.Status != want || !strings.Contains(reply, string(want)) {
					t.Fatalf("wait: err=%v ready=%t status=%s want=%s", err, ok, r.Status, want)
				}
				if action == "failure" {
					p, _ := m.Preview(j.ID)
					if r.ExitCode == nil || *r.ExitCode != 19 || !strings.Contains(p.Output, "audit-diagnostic") {
						t.Fatal("failure lost the real exit or the diagnostic stream")
					}
					if !strings.Contains(reply, "audit-diagnostic") {
						t.Errorf("wait lost captured output: %q", reply)
					}
				}
			})
		}
	}
}
