package hosttools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"

	"golang.org/x/text/encoding/simplifiedchinese"
)

func TestToolsExposeDefaultHostLibraryWithoutVisualTools(t *testing.T) {
	tools := Tools(t.TempDir())
	got := map[string]bool{}
	for _, tl := range tools {
		got[tl.Name()] = true
	}
	for _, name := range []string{
		"host_command",
		"host_system_info",
		"host_list_processes",
		"host_kill_process",
		"host_open_app",
		"host_clipboard",
		"notify_user",
		"automation_create",
		"automation_list",
		"automation_cancel",
		"thread_list",
		"web_search",
		"node_repl_exec",
		"python_repl_exec",
		"document_inspect",
		"document_extract",
		"conversation_search",
		"conversation_history_read",
	} {
		if !got[name] {
			t.Fatalf("missing host tool %q", name)
		}
	}
	for _, name := range []string{"conversation_read", "screenshot", "ocr", "computer_use", "click", "type_text"} {
		if got[name] {
			t.Fatalf("tool %q should not be registered by the host library", name)
		}
	}
}

func TestToolsRespectToolLibrarySettings(t *testing.T) {
	settings := config.DefaultToolLibrarySettings()
	settings.WebSearchEnabled = false
	settings.REPLRuntimeEnabled = false
	settings.DocumentToolsEnabled = false
	settings.HostSystemToolsEnabled = false
	settings.ThreadManagementEnabled = false
	settings.ConversationSearchEnabled = false
	tools := Tools(t.TempDir(), settings)
	got := map[string]bool{}
	for _, tl := range tools {
		got[tl.Name()] = true
	}
	for _, name := range []string{"automation_create", "automation_list", "automation_cancel"} {
		if !got[name] {
			t.Fatalf("automation tool %q should remain available", name)
		}
	}
	for _, name := range []string{"host_command", "thread_list", "web_search", "node_repl_exec", "python_repl_exec", "document_inspect", "conversation_search", "conversation_history_read", "conversation_read"} {
		if got[name] {
			t.Fatalf("tool %q should be disabled by tool library settings", name)
		}
	}
}

func TestConversationSearchSkipsSyntheticMessagesAndReadLocator(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("AppData", filepath.Join(home, "AppData"))
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "Local"))
	t.Chdir(home)
	workDir := filepath.Join(home, "workspace")
	dir := config.ProjectSessionDir(workDir)
	for _, root := range []string{dir, config.SessionDir(), config.MemoryUserDir()} {
		if rel, err := filepath.Rel(home, root); err != nil || !filepath.IsLocal(rel) {
			t.Fatal("history fixture is not isolated")
		}
	}
	reg := tool.NewRegistry()
	for _, tl := range Tools(workDir, config.ToolLibraryConfig{ConversationSearchEnabled: true}) {
		reg.Add(tl)
	}
	search, hasSearch := reg.Get("conversation_search")
	read, hasRead := reg.Get("conversation_history_read")
	if !hasSearch || !hasRead || !search.ReadOnly() || !read.ReadOnly() || !strings.Contains(search.Description(), read.Name()) {
		t.Fatal("history search and its read-only locator reader must be registered together")
	}
	s := &agent.Session{Messages: []provider.Message{
		{Role: provider.RoleUser, Content: "<system-reminder>needle hidden</system-reminder>"},
		{Role: provider.RoleUser, Content: "用户要求：查找长期对话检索 needle-visible"},
		{Role: provider.RoleAssistant, Content: "我会实现 conversation_search。"},
	}}
	path := filepath.Join(dir, "session.jsonl")
	if err := s.Save(path); err != nil {
		t.Fatalf("save session: %v", err)
	}

	args, _ := json.Marshal(map[string]any{"query": "needle", "limit": 5})
	out, err := search.Execute(t.Context(), args)
	if err != nil {
		t.Fatalf("conversation_search: %v", err)
	}
	if strings.Contains(out, "needle hidden") {
		t.Fatalf("conversation_search should skip synthetic reminders: %s", out)
	}
	if !strings.Contains(out, "needle-visible") {
		t.Fatalf("conversation_search missing real hit: %s", out)
	}
	var decoded struct {
		Hits []struct {
			Locator string `json:"locator"`
		} `json:"hits"`
	}
	if err := json.Unmarshal([]byte(out), &decoded); err != nil || len(decoded.Hits) != 1 {
		t.Fatalf("decode hits (%d): %v\n%s", len(decoded.Hits), err, out)
	}
	readArgs, _ := json.Marshal(map[string]any{"locator": decoded.Hits[0].Locator, "before": 1, "after": 1})
	readOut, err := read.Execute(t.Context(), readArgs)
	if err != nil {
		t.Fatalf("conversation_history_read: %v", err)
	}
	if !strings.Contains(readOut, "conversation_search") || strings.Contains(readOut, "needle hidden") {
		t.Fatalf("conversation_history_read output mismatch: %s", readOut)
	}
	outside := filepath.Join(home, "outside.jsonl")
	if err := s.Save(outside); err != nil {
		t.Fatal(err)
	}
	invalid, _ := json.Marshal(map[string]string{"locator": conversationLocator(outside, 1)})
	if out, err := read.Execute(t.Context(), invalid); err == nil || !strings.Contains(err.Error(), "outside") || out != "" {
		t.Fatalf("unrecognized history directory accepted: %q, %v", out, err)
	}
	if _, ok := agent.FilterRegistry(reg, []string{"conversation_read"}).Get(read.Name()); ok {
		t.Fatal("an allowlist for the broker granted local transcript access")
	}
}

func TestDocumentToolsWithoutInheritedPython(t *testing.T) {
	for _, tc := range []struct {
		name              string
		docs, repl, child bool
	}{
		{"disabled", false, true, false},
		{"documents-only", true, false, false},
		{"both", true, true, false},
		{"child", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			reg := tool.NewRegistry()
			for _, tl := range Tools(dir, config.ToolLibraryConfig{DocumentToolsEnabled: tc.docs, REPLRuntimeEnabled: tc.repl}) {
				reg.Add(tl)
			}
			if tc.child {
				reg = agent.FilterRegistry(reg, nil, agent.SubagentMetaTools()...)
			}
			if _, ok := reg.Get("python_repl_exec"); ok != (tc.repl && !tc.child) {
				t.Fatal("unexpected Python registration")
			}
			inspect, hasInspect := reg.Get("document_inspect")
			extract, hasExtract := reg.Get("document_extract")
			if hasInspect != tc.docs || hasExtract != tc.docs {
				t.Fatal("document switch did not control both tools")
			}
			if !tc.docs {
				return
			}
			check := func(s string) {
				t.Helper()
				if strings.Contains(s, "python_repl_exec") {
					t.Errorf("document contract assumes a separate runtime: %s", s)
				}
			}
			for _, tl := range []tool.Tool{inspect, extract} {
				check(tl.Description())
				check(string(tl.Schema()))
			}
			for _, ext := range []string{".docx", ".PPTX", ".xlsx"} {
				name := "sample" + ext
				if err := os.WriteFile(filepath.Join(dir, name), []byte("synthetic metadata only"), 0600); err != nil {
					t.Fatal(err)
				}
				args, _ := json.Marshal(map[string]string{"path": name})
				out, err := inspect.Execute(t.Context(), args)
				var result struct{ ToolHint string }
				if err != nil || json.Unmarshal([]byte(out), &result) != nil || result.ToolHint == "" {
					t.Fatalf("inspect %s: %v, %s", ext, err, out)
				}
				check(result.ToolHint)
			}
			_, err := extract.Execute(t.Context(), json.RawMessage(`{"path":"sample.unknown"}`))
			if err == nil || !strings.Contains(err.Error(), ".unknown") {
				t.Fatalf("missing unsupported extension diagnostic: %v", err)
			}
			check(err.Error())
		})
	}
}

func TestWebSearchUsesChinaAccessibleSourcesInDescription(t *testing.T) {
	desc := webSearch{}.Description()
	if strings.Contains(strings.ToLower(desc), "duckduckgo") {
		t.Fatalf("web_search description should not mention DuckDuckGo: %q", desc)
	}
	if !strings.Contains(desc, "China-accessible") {
		t.Fatalf("web_search description should advertise China-accessible sources: %q", desc)
	}
}

func TestParseBingHTML(t *testing.T) {
	html := `<html><body>
<li class="b_algo"><h2><a href="https://example.com/a">Example <b>Title</b></a></h2><p>Example snippet</p></li>
<li class="b_algo"><h2><a href="https://example.com/b">Second</a></h2><p>Second snippet</p></li>
</body></html>`
	got := parseBingHTML(html, 1)
	if len(got) != 1 {
		t.Fatalf("parseBingHTML len = %d, want 1: %#v", len(got), got)
	}
	if got[0].Title != "Example Title" || got[0].URL != "https://example.com/a" || got[0].Snippet != "Example snippet" {
		t.Fatalf("parseBingHTML result = %#v", got[0])
	}
}

func TestParseBaiduHTML(t *testing.T) {
	html := `<html><body>
<div class="result c-container"><h3 class="t"><a href="https://example.com/a">百度 <em>标题</em></a></h3><div class="c-abstract">摘要内容</div></div>
</body></html>`
	got := parseBaiduHTML(html, 5)
	if len(got) != 1 {
		t.Fatalf("parseBaiduHTML len = %d, want 1: %#v", len(got), got)
	}
	if got[0].Title != "百度 标题" || got[0].URL != "https://example.com/a" || got[0].Snippet != "摘要内容" {
		t.Fatalf("parseBaiduHTML result = %#v", got[0])
	}
}

func TestDecodeOutputDecodesGB18030(t *testing.T) {
	raw, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte("你好世界\n第二行"))
	if err != nil {
		t.Fatalf("encode gb18030: %v", err)
	}
	got := decodeOutput(raw)
	if got != "你好世界\n第二行" {
		t.Fatalf("decodeOutput = %q", got)
	}
	if strings.ContainsRune(got, '\uFFFD') {
		t.Fatalf("decodeOutput left replacement characters: %q", got)
	}
}

func TestHostCommandSuccessUsesStructuredStatus(t *testing.T) {
	tl := hostCommand{workDir: t.TempDir()}
	command := "printf ok"
	shell := "auto"
	if runtime.GOOS == "windows" {
		command = "echo ok"
		shell = "cmd"
	}
	args, _ := json.Marshal(map[string]any{"command": command, "shell": shell})
	out, err := tl.Execute(context.Background(), args)
	if err != nil {
		t.Fatalf("host_command failed: %v (out=%q)", err, out)
	}
	for _, want := range []string{"status=done", "tool=host_command", "ok"} {
		if !strings.Contains(out, want) {
			t.Fatalf("host_command output missing %q: %q", want, out)
		}
	}
}

func TestHostCommandFailureUsesStructuredStatus(t *testing.T) {
	tl := hostCommand{workDir: t.TempDir()}
	command := "exit 7"
	shell := "auto"
	if runtime.GOOS == "windows" {
		command = "exit /b 7"
		shell = "cmd"
	}
	args, _ := json.Marshal(map[string]any{"command": command, "shell": shell})
	out, err := tl.Execute(context.Background(), args)
	if err == nil {
		t.Fatalf("host_command should fail, got out=%q", out)
	}
	msg := err.Error()
	for _, want := range []string{"status=failed", "tool=host_command", "exit_code=7", "reason=process_returned_non_zero", "advice="} {
		if !strings.Contains(msg, want) {
			t.Fatalf("host_command error missing %q: %q", want, msg)
		}
	}
}

func TestHostExitSummaryShutdownCases(t *testing.T) {
	msg := hostExitSummaryV2("shutdown /s /t 1800", exitErrWithCode(t, 1190), "System shutdown is already scheduled (1190)", "cmd")
	if !strings.Contains(msg, "status=failed") || !strings.Contains(msg, "reason=shutdown_already_scheduled") {
		t.Fatalf("1190 should be classified as already scheduled, got %q", msg)
	}
	msg = hostExitSummaryV2("shutdown /a", exitErrWithCode(t, 1116), "No shutdown is pending", "cmd")
	if !strings.Contains(msg, "reason=shutdown_none_pending") {
		t.Fatalf("no pending shutdown should be classified, got %q", msg)
	}
	msg = hostExitSummaryV2("shutdown /s /t 60", exitErrWithCode(t, 5), "Access is denied.", "cmd")
	if !strings.Contains(msg, "reason=shutdown_access_denied") {
		t.Fatalf("access denied should be classified, got %q", msg)
	}
}

func exitErrWithCode(t *testing.T, code int) error {
	t.Helper()
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("cmd.exe", "/c", "exit", "/b", strconv.Itoa(code))
	} else {
		cmd = exec.Command("sh", "-c", "exit "+strconv.Itoa(code))
	}
	err := cmd.Run()
	if err == nil {
		t.Fatalf("expected exit error for code %d", code)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("expected *exec.ExitError, got %T", err)
	}
	return err
}
