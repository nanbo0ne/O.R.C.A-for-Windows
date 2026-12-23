package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
)

func TestCommandArchiveThroughRealAgentPermit(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("PowerShell fixture")
	}
	dir := t.TempDir()
	reg := tool.NewRegistry()
	env := []string{
		"SystemRoot=" + os.Getenv("SystemRoot"),
		"WINDIR=" + os.Getenv("WINDIR"),
		"Path=" + os.Getenv("Path"),
		"USERPROFILE=" + dir, "HOME=" + dir, "TEMP=" + dir, "TMP=" + dir,
		"APPDATA=" + dir, "LOCALAPPDATA=" + dir,
	}
	runner := builtin.NewCommandSessions(builtin.Workspace{Dir: dir, WriteRoots: []string{dir}, BashTimeout: 45 * time.Second}, env)
	defer runner.Close()
	for _, cmd := range runner.Tools() {
		reg.Add(cmd)
	}
	rt := NewRuntimeTools(reg)
	defer rt.Close()
	a := New(nil, reg, NewSession("fixture"), Options{Gate: workflowTestGate(nil), RuntimeTools: rt}, event.Discard)
	run := func(name, raw string) toolOutcome {
		t.Helper()
		o := a.executeOne(t.Context(), provider.ToolCall{Name: name, Arguments: raw, ID: "local-" + name})
		if o.errMsg != "" {
			t.Fatalf("%s failed: %s", name, o.errMsg)
		}
		return o
	}
	out := run("exec_command", `{"command":"[Console]::Write(('a' * 524288) + 'MID_3285' + ('b' * 524280))","description":"Generate synthetic output"}`)
	var cmd struct {
		SessionID string `json:"session_id"`
		Terminal  bool
		Archive   struct {
			Ref   string
			Bytes int
		}
	}
	if err := json.Unmarshal([]byte(out.output), &cmd); err != nil {
		t.Fatal(err)
	}
	if !cmd.Terminal {
		out = run("job_output", fmt.Sprintf(`{"session_id":%q,"wait":true}`, cmd.SessionID))
		if err := json.Unmarshal([]byte(out.output), &cmd); err != nil {
			t.Fatal(err)
		}
	}
	id := cmd.Archive.Ref
	if !cmd.Terminal || len(out.refs) != 1 || id == "" || id != out.refs[0] || cmd.Archive.Bytes != 1<<20 || len(out.output) > 4096 || strings.Contains(out.output, "MID_3285") {
		t.Fatalf("lost ref: %+v, refs=%v, length=%d", cmd, out.refs, len(out.output))
	}
	search := fmt.Sprintf(`{"ref":%q,"search":"MID_3285","limit":8}`, id)
	if result := run("read_tool_result", search); !strings.Contains(result.output, `"text":"MID_3285"`) {
		t.Fatal("cannot find omitted match")
	}
	var full strings.Builder
	for n := 0; n < 256; n++ {
		var page struct {
			Text         string
			End          int `json:"next_offset"`
			EOF, Partial bool
		}
		p := run("read_tool_result", fmt.Sprintf(`{"ref":%q,"offset":%d}`, id, full.Len()))
		if err := json.Unmarshal([]byte(p.output), &page); err != nil {
			t.Fatal(err)
		}
		full.WriteString(page.Text)
		if page.End != full.Len() || page.EOF != (n == 255) || page.Partial {
			t.Fatalf("bad page: %d", n)
		}
	}
	if full.String() != strings.Repeat("a", 524288)+"MID_3285"+strings.Repeat("b", 524280) {
		t.Fatal("output changed")
	}
	a.ResetToolState()
	if o := a.executeOne(t.Context(), provider.ToolCall{Name: "read_tool_result", Arguments: search, ID: "expired"}); o.errMsg == "" || strings.Contains(o.output, "MID_3285") {
		t.Fatal("per-session output remained readable after reset")
	}
}
