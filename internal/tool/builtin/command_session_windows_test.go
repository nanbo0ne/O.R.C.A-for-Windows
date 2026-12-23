package builtin

import (
	"archive/zip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestCommandSessionPowerShellTwoZips(t *testing.T) {
	h := newCommandHarness(t)
	const sub = "合成 空间"
	dir := filepath.Join(h.dir, sub)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"one", "two"} {
		f, err := os.Create(filepath.Join(dir, name+".zip"))
		if err != nil {
			t.Fatal(err)
		}
		z := zip.NewWriter(f)
		entry, err := z.Create("note.txt")
		if err == nil {
			_, err = entry.Write([]byte("synthetic:" + name))
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	const script = `$ErrorActionPreference='Stop'
foreach ($name in 'one','two') {
    Expand-Archive -LiteralPath "$name.zip" -DestinationPath $name
    Write-Output "完成:$name"
}
Write-Output $env:ORCA_CS_TEST_VALUE`
	r := h.must(t, "exec_command", map[string]any{"command": script, "workdir": sub, "yield_time_ms": 5})
	r = h.until(t, r, "")
	if r.Shell != "powershell" || r.Status != "completed" || r.ExitCode == nil || *r.ExitCode != 0 ||
		!strings.Contains(r.Output, "完成:one") || !strings.Contains(r.Output, "完成:two") || !strings.Contains(r.Output, "before") {
		t.Fatalf("PowerShell: %+v", r)
	}
	for _, name := range []string{"one", "two"} {
		b, err := os.ReadFile(filepath.Join(dir, name, "note.txt"))
		if err != nil || string(b) != "synthetic:"+name {
			t.Fatalf("%s extraction: %q %v", name, b, err)
		}
	}
}

func TestCommandSessionWindowsPowerShellModuleIsolation(t *testing.T) {
	core, err := exec.LookPath("pwsh.exe")
	if err != nil {
		t.Skip("PowerShell Core not installed")
	}
	desktop, err := exec.LookPath("powershell.exe")
	if err != nil {
		t.Skip("Windows PowerShell not installed")
	}
	h := newCommandHarness(t)
	coreModules := filepath.Join(filepath.Dir(core), "Modules")
	nativeModules := filepath.Join(filepath.Dir(desktop), "Modules")
	custom := filepath.Join(h.dir, "Custom Tools", "Modules")
	inherited := strings.Join([]string{custom, strings.ToLower(coreModules), nativeModules}, ";")
	h.m.env = append(h.m.env, "PsModulePath="+inherited)
	r := h.must(t, "exec_command", map[string]any{
		"command":       "(Get-Command Expand-Archive -ErrorAction Stop).Module.Path",
		"yield_time_ms": 5000,
	})
	r = h.until(t, r, "")
	want := filepath.Join(nativeModules, "Microsoft.PowerShell.Archive", "Microsoft.PowerShell.Archive.psd1")
	if !strings.EqualFold(strings.TrimSpace(r.Output), want) {
		t.Fatalf("Windows PowerShell loaded %q, want %q", r.Output, want)
	}
	for _, shell := range []string{"", "powershell", "pwsh", "cmd"} {
		cmd, _, _, err := h.m.prepare(t.Context(), commandSessionArgs{Shell: shell, Command: "echo ok"})
		if err != nil {
			t.Fatal(err)
		}
		want := inherited
		if shell == "" || shell == "powershell" {
			want = custom + ";" + nativeModules
		}
		if got, _ := envValue(cmd.Env, "PSModulePath"); got != want {
			t.Fatalf("shell %q PSModulePath=%q, want %q", shell, got, want)
		}
	}
	if got, _ := envValue(h.m.env, "PSModulePath"); got != inherited {
		t.Fatal("mutated the controller environment")
	}
	// A parent can contribute several versions, even if none are on PATH.
	t.Setenv("PATH", filepath.Dir(desktop))
	onlyCore := "PSModulePath=" + coreModules + ";" + strings.ToUpper(coreModules) + "\\"
	h.m.env = append(h.m.env, onlyCore)
	prepared, _, _, err := h.m.prepare(t.Context(), commandSessionArgs{Shell: "powershell", Command: "echo ok"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := envValue(prepared.Env, "PSModulePath"); ok {
		t.Fatal("Core-only path should fall back to normal Windows PowerShell discovery")
	}
	if got, _ := envValue(h.m.env, "PSModulePath"); "PSModulePath="+got != onlyCore {
		t.Fatal("Core-only fallback mutated the controller environment")
	}
}

func TestCommandSessionWindowsShells(t *testing.T) {
	h := newCommandHarness(t)
	for _, tc := range []struct{ shell, command, want string }{
		{"powershell", `Write-Output '原样 && 文本'`, "原样 && 文本"},
		{"pwsh", `Write-Output '你好' && Write-Output 'OK'`, "你好"},
		{"cmd", `echo "two words" & echo %ORCA_CS_TEST_VALUE%`, `"two words"`},
		{"bash", `printf '%s' "$ORCA_CS_TEST_VALUE"`, "before"},
	} {
		t.Run(tc.shell, func(t *testing.T) {
			if tc.shell == "pwsh" {
				if _, err := exec.LookPath("pwsh"); err != nil {
					t.Skip("pwsh not installed")
				}
			}
			if tc.shell == "bash" {
				if _, _, err := commandShell("bash"); err != nil {
					t.Skip("native bash not installed")
				}
			}
			r := h.must(t, "exec_command", map[string]any{"shell": tc.shell, "command": tc.command, "yield_time_ms": 5000})
			r = h.until(t, r, "")
			if r.Status != "completed" || r.Shell != tc.shell || !strings.Contains(r.Output, tc.want) {
				t.Fatalf("wrong interpreter: %+v", r)
			}
		})
	}
	if _, err := h.call(t.Context(), "exec_command", map[string]any{"command": "echo first && echo second", "shell": "powershell"}); err == nil {
		t.Fatal("Windows PowerShell 5.1 chaining was accepted")
	}
}

func TestCommandSessionWindowsPowerShellExit(t *testing.T) {
	for _, shell := range []string{"powershell", "pwsh"} {
		t.Run(shell, func(t *testing.T) {
			if _, err := exec.LookPath(shell); err != nil && shell == "pwsh" {
				t.Skip("pwsh not installed")
			}
			h := newCommandHarness(t)
			for _, tc := range []struct {
				command, want string
				code          int
			}{
				{"Write-Output '中文'; exit 17", "中文", 17},
				{"Write-Output '中文'; cmd.exe /d /c exit 23 # final native failure", "中文", 23},
				{"Write-Error 'synthetic-failure'; Write-Output 'unexpected-success'", "synthetic-failure", 1},
				{"cmd.exe /d /c exit 23; Write-Output 'recovered'", "recovered", 0},
				{"try { throw 'handled' } catch { Write-Output 'caught' }", "caught", 0},
				{"Write-Error 'ignored' -ErrorAction SilentlyContinue; Write-Output 'ok'", "ok", 0},
			} {
				got, err := h.call(t.Context(), "exec_command", map[string]any{"command": tc.command, "shell": shell})
				status := "completed"
				if tc.code != 0 {
					status = "failed"
				}
				if (err != nil) != (tc.code != 0) || !got.Terminal || got.Status != status || got.ExitCode == nil ||
					*got.ExitCode != tc.code || !strings.Contains(got.Output, tc.want) || got.HasMore {
					t.Fatalf("%s: %+v, err=%v", tc.command, got, err)
				}
				if hint := h.m.DrainCompleted(t.Context(), ""); hint != "" {
					t.Fatalf("already returned terminal result: %s", hint)
				}
			}
		})
	}
}

func TestCommandSessionWindowsDefaultCollect(t *testing.T) {
	h := newCommandHarness(t)
	r := h.must(t, "exec_command", map[string]any{
		"command": "[Console]::Write('x'*20000); Start-Sleep -Milliseconds 1100; [Console]::Write('END')",
	})
	if r.Status != "completed" || !r.Terminal || !r.HasMore || r.Output != strings.Repeat("x", commandPageSize) ||
		r.UnreadBytes != 20003-commandPageSize || r.EndOffset != 20003 {
		t.Fatalf("default launch yielded before exit: %.512v", r)
	}
	last := h.must(t, "job_output", map[string]any{"session_id": r.SessionID, "wait": true})
	if last.HasMore || last.Output != strings.Repeat("x", 20000-commandPageSize)+"END" {
		t.Fatalf("unread tail changed: %.512v", last)
	}
}

func TestCommandSessionWindowsAsyncFailure(t *testing.T) {
	h := newCommandHarness(t)
	r := h.must(t, "exec_command", map[string]any{
		"command":       "[Console]::ReadLine() | Out-Null; [Console]::Write('private-tail'); exit 19",
		"yield_time_ms": 0,
	})
	if r.Terminal || r.Status != "running" {
		t.Fatalf("unexpected initial result: %+v", r)
	}
	s := h.m.lookup(commandOwner{}, r.SessionID)
	if err := s.send(t.Context(), "go\n", true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.done:
	case <-time.After(10 * time.Second):
		t.Fatal("child did not exit")
	}
	hint := h.m.DrainCompleted(t.Context(), "")
	if !strings.Contains(hint, r.SessionID) || !strings.Contains(hint, "failed") ||
		strings.Contains(hint, "private") || strings.Contains(hint, "Console") || h.m.DrainCompleted(t.Context(), "") != "" {
		t.Fatalf("wrong completion hint: %q", hint)
	}
	result, err := h.call(t.Context(), "job_output", map[string]any{"session_id": r.SessionID, "wait": true})
	if err == nil || !result.Terminal || result.Status != "failed" || result.ExitCode == nil || *result.ExitCode != 19 ||
		result.Output != "private-tail" || result.Sequence != 2 || result.Offset != 0 || result.HasMore {
		t.Fatalf("expected failure after notice, got %+v %v", result, err)
	}
}

func TestCommandSessionWindowsStartFailure(t *testing.T) {
	h := newCommandHarness(t)
	// Exceed CreateProcess's command-line limit without running a command.
	_, err := h.call(t.Context(), "exec_command", map[string]any{"command": "echo " + strings.Repeat("x", 40000)})
	if err == nil {
		t.Fatal("unexpected launch")
	}
	if out, err := h.tools["job_list"].Execute(t.Context(), nil); err != nil || out != "[]" {
		t.Fatalf("failed launch retained: %s %v", out, err)
	}
}

func TestCommandSessionWindowsLargeOutput(t *testing.T) {
	h := newCommandHarness(t)
	r := h.must(t, "exec_command", map[string]any{"command": "[Console]::Write('x'*600000); [Console]::Write('END')", "yield_time_ms": 0})
	s := h.m.lookup(commandOwner{}, r.SessionID)
	select {
	case <-s.done:
	case <-time.After(10 * time.Second):
		t.Fatal("large output blocked the process")
	}
	var received strings.Builder
	received.WriteString(r.Output)
	dropped := r.Dropped
	for {
		r = h.must(t, "job_output", map[string]any{"session_id": r.SessionID})
		received.WriteString(r.Output)
		dropped += r.Dropped
		if !r.HasMore {
			break
		}
	}
	if r.Status != "completed" || dropped != 0 || received.String() != strings.Repeat("x", 600000)+"END" {
		t.Fatalf("received=%d dropped=%d status=%s", received.Len(), dropped, r.Status)
	}
}

func TestCommandSessionWindowsBurstWithoutReader(t *testing.T) {
	h := newCommandHarness(t)
	for _, excess := range []int{0, 65537} {
		const burst = 4 << 20
		n := burst + excess - len("HEADEND")
		cmd := "[Console]::Write('HEAD'); [Console]::Write('x'*" + strconv.Itoa(n) + "); [Console]::Write('END')"
		// No polling at all until the pipe has reached EOF.
		s, err := h.m.start(t.Context(), commandOwner{}, commandSessionArgs{Command: cmd})
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-s.done:
		case <-time.After(15 * time.Second):
			t.Fatal("pipe drain blocked waiting for a reader")
		}
		want := "HEAD" + strings.Repeat("x", n) + "END"
		for seq, off := uint64(1), excess; ; seq++ {
			r := h.must(t, "job_output", map[string]any{"session_id": s.id})
			lost := int64(0)
			if seq == 1 {
				lost = int64(excess)
			}
			if r.Status != "completed" || r.Sequence != seq || r.Offset != int64(off) ||
				r.Dropped != lost || r.TotalDropped != int64(excess) || len(r.Output) != commandPageSize ||
				r.Output != want[off:off+commandPageSize] {
				t.Fatalf("seq=%d off=%d bytes=%d dropped=%d total=%d status=%s", r.Sequence, r.Offset, len(r.Output), r.Dropped, r.TotalDropped, r.Status)
			}
			off += len(r.Output)
			if !r.HasMore {
				if off != len(want) || r.NextOffset != r.EndOffset {
					t.Fatalf("premature end at %d of %d", off, len(want))
				}
				break
			}
		}
	}
}

func TestCommandSessionWindowsProcessTree(t *testing.T) {
	for _, action := range []string{"stop", "close", "reset", "exit"} {
		t.Run(action, func(t *testing.T) {
			h := newCommandHarness(t)
			// A real detached child of the synthetic shell, observed by handle
			// so a reused PID cannot give a false positive.
			script := `$p=Start-Process -PassThru -WindowStyle Hidden -FilePath "$PSHOME\powershell.exe" -ArgumentList '-NoProfile','-NonInteractive','-Command','Start-Sleep -Seconds 30'
Write-Output $p.Id
[Console]::ReadLine() | Out-Null`
			r := h.must(t, "exec_command", map[string]any{"command": script, "yield_time_ms": 1000})
			r = h.until(t, r, "\n")
			pid, err := strconv.ParseUint(strings.TrimSpace(r.Output), 10, 32)
			if err != nil || r.Status != "running" {
				t.Fatalf("child launch: %+v %v", r, err)
			}
			handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
			if err != nil {
				t.Fatal(err)
			}
			defer windows.CloseHandle(handle)
			if result, err := windows.WaitForSingleObject(handle, 0); err != nil || result != uint32(windows.WAIT_TIMEOUT) {
				t.Fatalf("child not running: %d %v", result, err)
			}
			switch action {
			case "stop":
				r = h.must(t, "write_stdin", map[string]any{"session_id": r.SessionID, "stop": true})
				if r.Status != "stopped" {
					t.Fatalf("stop: %+v", r)
				}
			case "close":
				h.m.Close()
			case "reset":
				h.m.Reset()
			case "exit":
				r = h.must(t, "write_stdin", map[string]any{"session_id": r.SessionID, "close_stdin": true})
				r = h.until(t, r, "")
				if r.Status != "completed" {
					t.Fatalf("leader exit: %+v", r)
				}
			}
			if result, err := windows.WaitForSingleObject(handle, uint32((3 * time.Second).Milliseconds())); err != nil || result != windows.WAIT_OBJECT_0 {
				t.Fatalf("descendant still running after %s: %d %v", action, result, err)
			}
		})
	}
}
