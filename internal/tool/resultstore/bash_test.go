package resultstore_test

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/sandbox"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/resultstore"
)

// Use only shell builtins and synthetic output. In particular, no real
// user file or long-running server is needed to exercise the pipe limits.
func TestBashBoundedCapture(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BASH_ENV", "")
	sh := sandbox.ResolveShell()
	if _, err := exec.LookPath(sh.Path); err != nil {
		t.Skip("no local shell")
	}
	// 5 leading ASCII bytes deliberately put a three-byte code point
	// across the 64 KiB progress, 4 MiB capture and head/tail cutoffs.
	const glyph = "\u4e2d"
	cmd := "printf BEGIN\nfor ((i=0; i<8192; i++)); do printf '%s' '" + strings.Repeat(glyph, 256) + "'; done\nprintf END"
	if sh.Kind == sandbox.ShellPowerShell {
		cmd = "[Console]::Out.Write('BEGIN' + ('" + glyph + "' * 2097152) + 'END')"
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	bash := builtin.ConfineBash(sandbox.Spec{})
	var progress strings.Builder
	foreground := tool.WithProgress(ctx, func(part string) { progress.WriteString(part) })
	args, _ := json.Marshal(map[string]any{"command": cmd + "\nexit 7"})
	out, err := bash.Execute(foreground, args)
	if err == nil || !strings.Contains(err.Error(), "code 7") {
		t.Fatalf("lost exit status: %v", err)
	}
	if len(out) > (4<<20)+128 || !strings.HasPrefix(out, "BEGIN"+glyph) || !strings.HasSuffix(out, glyph+"END") ||
		!strings.Contains(out, "2097162 raw bytes omitted") || !utf8.ValidString(out) || strings.Contains(out, "\uFFFD") {
		t.Fatalf("unexpected foreground capture, %d bytes", len(out))
	}
	if progress.Len() > (64<<10)+128 || strings.Count(progress.String(), "stream truncated") != 1 ||
		!strings.Contains(progress.String(), glyph+"\n[bash stream") {
		t.Fatalf("progress not bounded (%d bytes)", progress.Len())
	}
	s := resultstore.New()
	defer s.Close()
	preview, _ := s.Truncate("error: " + err.Error() + "\n" + out)
	if !strings.Contains(preview, "read_tool_result") || !strings.Contains(preview, "bash output truncated") || !strings.HasSuffix(preview, "END") {
		t.Fatal("agent summary lost the capture warning or final diagnostics")
	}

	manager := jobs.NewManager(event.Discard)
	defer manager.Close()
	args, _ = json.Marshal(map[string]any{"command": cmd, "run_in_background": true})
	msg, err := bash.Execute(jobs.WithManager(ctx, manager), args)
	if err != nil {
		t.Fatal(err)
	}
	_, after, _ := strings.Cut(msg, `"`)
	id, _, _ := strings.Cut(after, `"`)
	results := manager.Wait(ctx, []string{id}, 0)
	if len(results) != 1 || results[0].Status != jobs.Done {
		t.Fatal("background process did not finish normally")
	}
	bg := results[0].Output
	if len(bg) > (4<<20)+128 || !strings.HasPrefix(bg, "BEGIN"+glyph) || strings.Count(bg, "stream truncated") != 1 ||
		!strings.Contains(bg, glyph+"\n[bash stream") {
		t.Fatalf("background capture not bounded (%d bytes)", len(bg))
	}
}
