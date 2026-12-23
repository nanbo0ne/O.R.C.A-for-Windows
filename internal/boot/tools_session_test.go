package boot

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/hosttools"
)

func TestRuntimeToolsInDesktopProfiles(t *testing.T) {
	isolateConfigHome(t)
	dir := robustTempDir(t)
	t.Chdir(dir)
	writeFile(t, dir, "deepseek-orca.toml", `
default_model = "isolated"
[codegraph]
enabled = false
[[providers]]
name = "isolated"
kind = "openai"
base_url = "https://example.invalid"
model = "x"
api_key_env = "DEEPSEEK_ORCA_TEST_KEY_UNSET"
`)
	for _, profile := range []string{RuntimeProfileCoding, RuntimeProfileAssistant, RuntimeProfileOrca} {
		ctrl, err := Build(context.Background(), Options{WorkspaceRoot: dir, RuntimeProfile: profile, SessionDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		names := ctrl.ToolNames()
		sys := systemMessage(ctrl.History())
		ctrl.Close()
		for _, name := range []string{"list_skills", "present", "create_goal", "get_goal", "update_goal", "list_agents", "list_subagent_models", "tool_search", "workflow", "read_tool_result", "view_image", "read_pdf", "clock", "apply_patch", "exec_command", "job_list", "job_output", "job_kill", "write_stdin", "load_workspace_dependencies", "python_repl_exec", "node_repl_exec"} {
			if !slices.Contains(names, name) {
				t.Errorf("%s missing %q", profile, name)
			}
		}
		if slices.Contains(names, "extract_zip") || !strings.Contains(sys, "exec_command") || !strings.Contains(sys, "read_tool_result") {
			t.Errorf("%s: unexpected guidance or registry", profile)
		}
	}
}

func TestToolGuideSeparatesReadingFromDiscovery(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Add(profileTestTool{name: "read_file"})
	guide := sessionToolGuidance(reg)
	if !strings.Contains(guide, "literal path") || strings.Contains(guide, "glob") {
		t.Fatalf("constrained read surface: %q", guide)
	}
	for _, name := range []string{"glob", "ls", "grep"} {
		reg.Add(profileTestTool{name: name})
	}
	guide = sessionToolGuidance(reg)
	if strings.Count(guide, "literal path") != 1 || !strings.Contains(guide, "unknown locations") {
		t.Fatalf("read versus discovery: %q", guide)
	}
}

func TestToolGuideDistinguishesTrackingFromDelivery(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Add(profileTestTool{name: "complete_step"})
	if strings.Contains(sessionToolGuidance(reg), "complete_step") {
		t.Fatal("offered sign-off without task tracking")
	}
	for _, name := range []string{"todo_write", "present"} {
		reg.Add(profileTestTool{name: name})
	}
	for _, part := range []string{"only for an existing todo", "finish directly after verification", "Do not call it for a fixed-format answer"} {
		if !strings.Contains(sessionToolGuidance(reg), part) {
			t.Fatalf("tool guidance missing %q", part)
		}
	}
}

func TestRuntimeWorkInstructionsDoNotSuggestDisabledTools(t *testing.T) {
	reg := tool.NewRegistry()
	for _, name := range []string{"exec_command", "list_agents"} {
		reg.Add(profileTestTool{name: name})
	}
	sys := sessionToolGuidance(reg)
	if strings.Contains(strings.ToLower(sys), "bash") || strings.Contains(sys, "with wait") || !strings.Contains(sys, "foreground") {
		t.Fatal("Work instructions suggest unavailable tools")
	}
	if runtime.GOOS == "windows" {
		for _, b := range (builtin.Workspace{Dir: t.TempDir()}).Tools("bash") {
			reg.Add(b)
		}
		for _, s := range agent.NewToolSearch(reg).Schemas() {
			if s.Name == "bash" && (strings.Contains(s.Description, "Use for builds") || !strings.Contains(s.Description, "exec_command")) {
				t.Fatal("conflicting Windows shell guidance")
			}
		}
	}
}

func TestRuntimeToolsDoNotReenableDisabledGroups(t *testing.T) {
	cfg := config.Default()
	cfg.Tools.Enabled = []string{"ls", "read_file", "todo_write"}
	cfg.ToolLibrary = config.ToolLibraryConfig{}
	for _, coding := range []bool{true, false} {
		ws := builtin.Workspace{Dir: t.TempDir()}
		reg := tool.NewRegistry()
		for _, t := range ws.Tools(cfg.Tools.Enabled...) {
			reg.Add(t)
		}
		host := hosttools.Tools(ws.Dir, cfg.ToolLibrary)
		for _, t := range host {
			reg.Add(t)
		}
		rt := installSessionTools(reg, cfg, ws, t.TempDir(), coding, host, nil, nil)
		for _, name := range []string{"todo_write", "complete_step", "present", "workflow", "view_image", "exec_command", "write_stdin", "job_output", "job_list", "job_kill", "node_repl_exec", "python_repl_exec", "load_workspace_dependencies", "apply_patch", "read_pdf"} {
			if _, ok := reg.Get(name); ok || strings.Contains(sessionToolGuidance(reg), name) {
				t.Errorf("disabled tool reappeared: %s", name)
			}
		}
		rt.Close()
	}
}

// This is a real Windows process plus real workflow tools, driven by scripted
// provider turns. The toy translation is supplied by the test, not a network.
func TestRuntimeTwoSyntheticArchives(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows PowerShell")
	}
	if _, err := exec.LookPath("powershell.exe"); err != nil {
		t.Skip("PowerShell unavailable")
	}
	root := t.TempDir()
	originals := make(map[string][]byte)
	for i, word := range []string{"red", "blue"} {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		w, err := z.Create("sample.txt")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(word)); err != nil {
			t.Fatal(err)
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(root, fmt.Sprintf("sample%d.zip", i))
		if err := os.WriteFile(path, b.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		originals[path] = b.Bytes()
	}
	cfg := config.Default()
	ws := builtin.Workspace{Dir: root, WriteRoots: []string{root}, BashTimeout: 45 * time.Second}
	reg := tool.NewRegistry()
	for _, v := range ws.Tools() {
		reg.Add(v)
	}
	gate := permission.NewGate(permission.New("ask", nil, nil, nil), nil)
	rt := installSessionTools(reg, cfg, ws, t.TempDir(), true, nil, nil, gate)
	defer rt.Close()
	extract, _ := json.Marshal(map[string]any{
		"command": `$ErrorActionPreference='Stop'
foreach ($i in 0,1) {
  Expand-Archive -LiteralPath "sample$i.zip" -DestinationPath "out$i"
}
Write-Output 'extracted both'`,
		"yield_time_ms": 30000})
	turn := func(id, name, args string) testutil.Turn {
		return testutil.Turn{ToolCalls: []provider.ToolCall{{ID: id, Name: name, Arguments: args}}}
	}
	const reads = `{"parallel":2,"items":[{"id":"a","src":"out0/sample.txt"},{"id":"b","src":"out1/sample.txt"}],"steps":[{"id":"get","tool":"read_file","args":{"path":{"$ref":"item.src"}}}]}`
	const writes = `{"id":"synthetic-colors","items":[{"id":"a","dst":"out0/zh.txt","value":"红色"},{"id":"b","dst":"out1/zh.txt","value":"蓝色"}],"steps":[{"id":"save","tool":"write_file","args":{"path":{"$ref":"item.dst"},"content":{"$ref":"item.value"}}},{"id":"verify","tool":"read_file","args":{"path":{"$ref":"item.dst"}}}]}`
	mp := testutil.NewMock("synthetic", turn("extract", "exec_command", string(extract)), turn("read", "workflow", reads), turn("write", "workflow", writes), testutil.Turn{Text: "Verified both."})
	a := agent.New(mp, reg, agent.NewSession(sessionToolGuidance(reg)), agent.Options{RuntimeTools: rt, Gate: gate}, event.Discard)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := a.Run(agent.WithParentSession(ctx, "fixture-archive-session"), "Process synthetic archive inputs."); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, m := range a.Session().Snapshot() {
		if m.Role == provider.RoleTool {
			got[m.ToolCallID] = m.Content
		}
	}
	for id, words := range map[string][]string{"extract": {"extracted both", "powershell"}, "read": {"red", "blue"}, "write": {"红色", "蓝色"}} {
		for _, word := range words {
			if !strings.Contains(strings.ToLower(got[id]), word) {
				t.Errorf("missing %q in %s: %.800s", word, id, got[id])
			}
		}
	}
	for i, want := range []string{"红色", "蓝色"} {
		b, err := os.ReadFile(filepath.Join(root, fmt.Sprintf("out%d", i), "zh.txt"))
		if err != nil || string(b) != want {
			t.Fatalf("output %d: %s %v", i, b, err)
		}
	}
	for path, want := range originals {
		b, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(b, want) {
			t.Fatal("archive was modified")
		}
	}
	if mp.CallCount() != 4 {
		t.Fatalf("unexpected model round trips: %d", mp.CallCount())
	}
	t.Logf("synthetic summary: provider_requests=%d exec_command=1 workflow=2 source_files=2 verified_deliveries=2 unchanged_archives=%d", mp.CallCount(), len(originals))
}
