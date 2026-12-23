package builtin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	fileenc "github.com/nanbo0ne/O.R.C.A-for-Windows/internal/fileutil/encoding"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/sandbox"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

type commandHarness struct {
	m     *CommandSessions
	dir   string
	tools map[string]tool.Tool
}

type commandTestScope struct{}

func newCommandHarness(t *testing.T) *commandHarness {
	t.Helper()
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := []string{
		"HOME=" + dir, "USERPROFILE=" + dir, "TEMP=" + dir, "TMP=" + dir, "TMPDIR=" + dir,
		"APPDATA=" + dir, "LOCALAPPDATA=" + dir, "XDG_CONFIG_HOME=" + dir,
		"POWERSHELL_TELEMETRY_OPTOUT=1", "POWERSHELL_UPDATECHECK=Off",
		"ORCA_CS_TEST_EXE=" + exe, "ORCA_CS_TEST_VALUE=before",
	}
	for _, key := range []string{"PATH", "PATHEXT", "SystemRoot", "WINDIR", "COMSPEC", "ProgramFiles", "ProgramFiles(x86)"} {
		if v, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+v)
		}
	}
	root := []string{dir}
	m := NewCommandSessions(Workspace{Dir: dir, WriteRoots: root, BashTimeout: 20 * time.Second}, env)
	t.Cleanup(m.Close)
	root[0] = filepath.Dir(dir)
	for i, kv := range env {
		if strings.HasPrefix(kv, "ORCA_CS_TEST_VALUE=") {
			env[i] = "ORCA_CS_TEST_VALUE=mutated"
		}
	}
	h := &commandHarness{m: m, dir: dir, tools: map[string]tool.Tool{}}
	for _, tool := range m.Tools(func(ctx context.Context) string {
		name, _ := ctx.Value(commandTestScope{}).(string)
		return name
	}) {
		h.tools[tool.Name()] = tool
	}
	return h
}

func (h *commandHarness) call(ctx context.Context, name string, p map[string]any) (commandResult, error) {
	data, err := json.Marshal(p)
	if err != nil {
		return commandResult{}, err
	}
	out, err := h.tools[name].Execute(ctx, data)
	var r commandResult
	if out != "" {
		if parseErr := json.Unmarshal([]byte(out), &r); parseErr != nil {
			return r, parseErr
		}
	}
	return r, err
}

func (h *commandHarness) must(t *testing.T, name string, p map[string]any) commandResult {
	t.Helper()
	r, err := h.call(t.Context(), name, p)
	if err != nil || r.SessionID == "" || r.InputError != "" || r.OutputError != "" {
		t.Fatalf("%s: err=%v result=%+v", name, err, r)
	}
	return r
}

func (h *commandHarness) until(t *testing.T, r commandResult, match string) commandResult {
	t.Helper()
	var text strings.Builder
	deadline := time.Now().Add(15 * time.Second)
	for {
		text.WriteString(r.Output)
		if match != "" && strings.Contains(text.String(), match) || r.Status != "running" && !r.HasMore {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("poll timeout: %+v", r)
		}
		r = h.must(t, "job_output", map[string]any{"session_id": r.SessionID, "yield_time_ms": 500})
	}
	r.Output = text.String()
	if !strings.Contains(r.Output, match) {
		t.Fatalf("missing %q: %+v", match, r)
	}
	return r
}

// The only child launched by helperCommand is this test binary with a
// single test selected. All child paths and files are synthetic.
func TestCommandSessionHelper(t *testing.T) {
	if os.Getenv("ORCA_CS_TEST_EXE") == "" {
		return
	}
	fmt.Println("READY")
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		fmt.Println("reply:" + scanner.Text())
	}
	fmt.Fprintln(os.Stderr, "EOF")
}

func helperCommand() string {
	if runtime.GOOS == "windows" {
		return `& $env:ORCA_CS_TEST_EXE '-test.run=^TestCommandSessionHelper$'`
	}
	return `"$ORCA_CS_TEST_EXE" '-test.run=^TestCommandSessionHelper$'`
}

func TestCommandSessionInteractive(t *testing.T) {
	h := newCommandHarness(t)
	r := h.must(t, "exec_command", map[string]any{"command": helperCommand(), "yield_time_ms": 0})
	if r.Status != "running" || r.StdinClosed || r.ExitCode != nil {
		t.Fatalf("start: %+v", r)
	}
	id := r.SessionID
	h.until(t, r, "READY")
	poll := h.must(t, "write_stdin", map[string]any{"session_id": id, "chars": "", "yield_time_ms": 0})
	if poll.Status != "running" || strings.Contains(poll.Output, "READY") {
		t.Fatalf("empty poll replayed output or closed input: %+v", poll)
	}
	for _, line := range []string{"first", "第二行"} {
		r = h.must(t, "write_stdin", map[string]any{"session_id": id, "chars": line + "\n", "yield_time_ms": 1500})
		r = h.until(t, r, "reply:"+line)
		if r.SessionID != id || r.Status != "running" {
			t.Fatalf("wrong session: %+v", r)
		}
	}
	r = h.must(t, "write_stdin", map[string]any{"session_id": id, "chars": "last", "close_stdin": true})
	r = h.until(t, r, "")
	if r.Status != "completed" || !r.StdinClosed || r.ExitCode == nil || *r.ExitCode != 0 ||
		!strings.Contains(r.Output, "reply:last") || !strings.Contains(r.Output, "EOF") {
		t.Fatalf("EOF did not flush stdout/stderr: %+v", r)
	}
	if _, err := h.call(t.Context(), "write_stdin", map[string]any{"session_id": id, "chars": "again"}); err == nil {
		t.Fatal("accepted input after EOF")
	}
	if got := h.must(t, "job_output", map[string]any{"session_id": id}); got.Output != "" || got.HasMore {
		t.Fatalf("replayed terminal output: %+v", got)
	}
}

func TestCommandSessionBoundaries(t *testing.T) {
	h := newCommandHarness(t)
	for _, name := range []string{"exec_command", "write_stdin", "job_list", "job_output", "job_kill"} {
		tool := h.tools[name]
		if tool == nil || tool.ReadOnly() != (name == "job_list" || name == "job_output") || !json.Valid(tool.Schema()) {
			t.Fatalf("bad tool %s", name)
		}
	}
	for _, tc := range []struct{ name, raw string }{
		{"exec_command", `{}`},
		{"exec_command", `{"command":"echo hello","Command":"echo other"}`},
		{"exec_command", `{"command":"echo hello","sandbox_permissions":"require_escalated"}`},
		{"exec_command", `{"command":"echo hello","shell":"./pwsh"}`},
		{"exec_command", `{"command":"echo hello","workdir":".."}`},
		{"exec_command", `{"command":"echo hello","timeout_ms":0}`},
		{"exec_command", `{"command":"echo hello","yield_time_ms":60001}`},
		{"exec_command", `{"command":"echo hello","offset":0}`},
		{"exec_command", `{"command":"echo hello","wait":true}`},
		{"write_stdin", `{"session_id":"unknown","stop":true,"chars":"x"}`},
		{"write_stdin", `{"session_id":"unknown","offset":0}`},
		{"job_output", `{"session_id":"unknown","chars":"x"}`},
		{"job_output", `{"session_id":"unknown","stop":true}`},
		{"job_kill", `{"session_id":"bash-1"}`},
	} {
		if _, err := h.tools[tc.name].Execute(t.Context(), json.RawMessage(tc.raw)); err == nil {
			t.Fatalf("accepted %s %s", tc.name, tc.raw)
		}
	}
	if _, err := h.call(t.Context(), "exec_command", map[string]any{"command": "echo hello", "workdir": filepath.Dir(h.dir)}); err == nil {
		t.Fatal("mutable workspace root or out-of-bounds absolute workdir")
	}
	if got, _ := h.tools["job_list"].Execute(t.Context(), nil); got != "[]" {
		t.Fatalf("invalid calls spawned processes: %s", got)
	}
}

func TestCommandSessionIsolation(t *testing.T) {
	h, other := newCommandHarness(t), newCommandHarness(t)
	manager := jobs.NewManager(nil)
	defer manager.Close()
	ctx := jobs.WithManager(context.WithValue(t.Context(), commandTestScope{}, "a"), manager)
	r, err := h.call(ctx, "exec_command", map[string]any{"command": helperCommand(), "yield_time_ms": 0})
	if err != nil {
		t.Fatal(err)
	}
	p := map[string]any{"session_id": r.SessionID}
	for _, tc := range []struct {
		h   *commandHarness
		ctx context.Context
	}{
		{other, ctx},
		{h, context.WithValue(ctx, commandTestScope{}, "b")},
		{h, context.WithValue(t.Context(), commandTestScope{}, "a")},
	} {
		for _, name := range []string{"job_output", "write_stdin", "job_kill"} {
			if _, err := tc.h.call(tc.ctx, name, p); err == nil {
				t.Fatalf("cross-session %s", name)
			}
		}
		if out, _ := tc.h.tools["job_list"].Execute(tc.ctx, nil); out != "[]" {
			t.Fatalf("leaked job list: %s", out)
		}
	}
	if out, _ := h.tools["job_list"].Execute(ctx, nil); !strings.Contains(out, r.SessionID) {
		t.Fatal("owner cannot list session")
	}
	if _, _, ok := manager.Output(r.SessionID); ok {
		t.Fatal("foreground command registered as background job")
	}
	if got, err := h.call(ctx, "job_kill", p); err != nil || got.Status != "stopped" || got.ExitCode == nil {
		t.Fatalf("kill: %+v %v", got, err)
	}
}

func TestCommandSessionWorkspaceAndSandbox(t *testing.T) {
	h := newCommandHarness(t)
	dir := filepath.Join(h.dir, "inside")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	h.m.workspace.Bash = sandbox.Spec{Mode: "enforce", WriteRoots: []string{h.dir}}
	cmd, _, wrapped, err := h.m.prepare(t.Context(), commandSessionArgs{Command: "echo test", Workdir: dir})
	if err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil || cmd.Dir != real || wrapped != sandbox.Available() {
		t.Fatalf("dir=%q, wrapped=%t, err=%v", cmd.Dir, wrapped, err)
	}
	if v, ok := envValue(cmd.Env, "ORCA_CS_TEST_VALUE"); !ok || v != "before" {
		t.Fatalf("environment not snapshotted: %q", v)
	}
	h.m.env = []string{}
	cmd, _, _, err = h.m.prepare(t.Context(), commandSessionArgs{Command: "echo test"})
	if err != nil || cmd.Env == nil {
		t.Fatalf("empty environment inherited parent: %v", err)
	}
}

func TestCommandSessionSymlinkEscape(t *testing.T) {
	h := newCommandHarness(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(h.dir, "outside")); err != nil {
		if runtime.GOOS != "windows" {
			t.Fatal(err)
		}
		// NTFS junctions do not require the symlink privilege.
		rel, err := filepath.Rel(h.dir, outside)
		if err != nil {
			t.Fatal(err)
		}
		r := h.must(t, "exec_command", map[string]any{"shell": "cmd", "command": `mklink /J outside "` + rel + `"`})
		h.until(t, r, "")
	}
	if _, err := os.Stat(filepath.Join(h.dir, "outside")); err != nil {
		t.Fatal(err)
	}
	if dir, err := h.m.workdir("outside"); err == nil {
		t.Fatalf("symlink escaped workspace: %q", dir)
	}
}

func TestCommandSessionEncodingAndPaging(t *testing.T) {
	const message = "中文测试 𠀋\n"
	for _, enc := range []fileenc.Kind{fileenc.UTF8, fileenc.UTF8BOM, fileenc.GB18030, fileenc.UTF16LE, fileenc.UTF16BE} {
		data := fileenc.Encode(message, enc)
		var parts []io.Reader
		for i := range data {
			parts = append(parts, bytes.NewReader(data[i:i+1]))
		}
		s := &commandSession{}
		if err := s.readOutput(io.MultiReader(parts...)); err != nil {
			t.Fatal(err)
		}
		if got := s.snapshot(true).Output; got != message {
			t.Fatalf("encoding %d: %q", enc, got)
		}
	}
	s := &commandSession{}
	input := strings.Repeat("测", commandOutputLimit/3+100) + "END"
	for i := 0; i < len(input); i += 3000 {
		s.Write([]byte(input[i:min(i+3000, len(input))]))
	}
	var text strings.Builder
	var dropped int64
	for {
		page := s.snapshot(true)
		if len(page.Output) > commandPageSize || !utf8.ValidString(page.Output) {
			t.Fatal("invalid page")
		}
		dropped += page.Dropped
		text.WriteString(page.Output)
		if !page.HasMore {
			break
		}
	}
	if dropped == 0 || text.Len() > commandOutputLimit || text.String() != input[dropped:] {
		t.Fatalf("dropped=%d read=%d", dropped, text.Len())
	}
	text.Reset()
	input = strings.Repeat("<>&\x01", commandPageSize)
	s.Write([]byte(input))
	for {
		page := s.snapshot(true)
		encoded, err := json.Marshal(page)
		if err != nil || len(encoded) > 32<<10 {
			t.Fatalf("JSON page size: %d", len(encoded))
		}
		text.WriteString(page.Output)
		if !page.HasMore {
			break
		}
	}
	if text.String() != input {
		t.Fatal("escaped output changed while paging")
	}
}
