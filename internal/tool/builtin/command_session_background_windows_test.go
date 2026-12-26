package builtin

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/sandbox"
	"golang.org/x/sys/windows"
)

func TestCommandSessionBackgroundWindowsTree(t *testing.T) {
	h := newCommandHarness(t)
	m := jobs.NewManager(nil)
	defer m.Close()
	script := `$p=Start-Process -PassThru -WindowStyle Hidden -FilePath "$PSHOME\powershell.exe" -ArgumentList '-NoProfile','-NonInteractive','-Command','Start-Sleep -Seconds 20'
Write-Output $p.Id
Start-Sleep -Seconds 20`
	j := startDetachedCommand(t, h, m, map[string]any{"command": script, "run_in_background": true, "shell": "powershell"})
	var pid uint64
	for deadline := time.Now().Add(6 * time.Second); time.Now().Before(deadline); {
		out, _ := m.Preview(j.ID)
		if strings.Contains(out.Output, "\n") {
			var err error
			pid, err = strconv.ParseUint(strings.TrimSpace(out.Output), 10, 32)
			if err != nil {
				t.Fatal("expected synthetic child id")
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("missing child id")
	}
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(handle)
	if state, err := windows.WaitForSingleObject(handle, 0); err != nil || state != uint32(windows.WAIT_TIMEOUT) {
		t.Fatal("child is not running")
	}
	if !m.Kill(j.ID) {
		t.Fatal("kill did not reach parent")
	}
	if got := m.Wait(t.Context(), []string{j.ID}, 5); len(got) != 1 || j.ExecutionStatus() != jobs.Killed {
		t.Fatal("parent still active")
	}
	if state, err := windows.WaitForSingleObject(handle, 3000); err != nil || state != windows.WAIT_OBJECT_0 {
		t.Fatal("child survived background stop")
	}
}

func TestCommandSessionBackgroundBashWindowsFallback(t *testing.T) {
	h := newCommandHarness(t)
	m := jobs.NewManager(nil)
	defer m.Close()
	sh, _, err := commandShell("powershell")
	if err != nil {
		t.Fatal(err)
	}
	b := bash{shell: sandbox.Shell{Path: sh.Path, Kind: sh.Kind}, environment: h.m.env, workDir: h.dir, timeout: 5 * time.Second}
	ctx, cancel := context.WithCancel(jobs.WithManager(t.Context(), m))
	defer cancel()
	var j *jobs.Job
	ctx = jobs.WithAdmission(ctx, func(job *jobs.Job) { j = job })
	_, err = b.Execute(ctx, []byte(`{"command":"Write-Output 'synthetic'; exit 9","run_in_background":true}`))
	cancel()
	if err != nil || j == nil {
		t.Fatalf("legacy admission: %v", err)
	}
	results := m.Wait(t.Context(), []string{j.ID}, 6)
	r, ok := j.Receipt()
	if !ok || r.Status != jobs.Failed || r.ExitCode == nil || *r.ExitCode != 9 || len(results) != 1 || !strings.Contains(results[0].Output, "synthetic") {
		t.Fatal("bash did not preserve its session lifetime, exit and output")
	}
}
