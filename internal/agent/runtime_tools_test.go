package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/diff"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
)

type runtimeFixtureTool struct {
	name string
	raw  string
	err  error
}

func (v runtimeFixtureTool) Name() string            { return v.name }
func (v runtimeFixtureTool) Description() string     { return "Synthetic test tool" }
func (v runtimeFixtureTool) ReadOnly() bool          { return true }
func (v runtimeFixtureTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (v runtimeFixtureTool) Execute(context.Context, json.RawMessage) (string, error) {
	return v.raw, v.err
}

func TestRuntimeShellGuidanceMatchesRegistry(t *testing.T) {
	reg := tool.NewRegistry()
	for _, name := range []string{"bash", "host_command"} {
		reg.Add(runtimeFixtureTool{name: name})
	}
	search := NewToolSearch(reg)
	for _, schema := range search.Schemas() {
		if strings.Contains(schema.Description, "exec_command") {
			t.Fatalf("%s suggests an unavailable command", schema.Name)
		}
	}
	reg.Add(runtimeFixtureTool{name: "exec_command"})
	for _, schema := range search.Schemas() {
		if schema.Name != "exec_command" && strings.Contains(schema.Description, "exec_command") != (runtime.GOOS == "windows") {
			t.Errorf("incorrect shell guidance for %s: %s", schema.Name, schema.Description)
		}
	}
}

type searchDecoy struct{ runtimeFixtureTool }

func (searchDecoy) Description() string {
	return "See other tools for 批量解压ZIP, 搜索文件名, 查找内容, extract archives and search files."
}

func TestRuntimeSearchRanksIndexedOperations(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Add(searchDecoy{runtimeFixtureTool{name: "aaa"}})
	for _, name := range []string{"exec_command", "glob", "grep", "workflow"} {
		reg.Add(runtimeFixtureTool{name: name})
	}
	search := NewToolSearch(reg)
	for query, want := range map[string]string{
		"批量解压ZIP": "exec_command", "extract archives": "exec_command",
		"搜索文件名": "glob", "search files": "glob", "查找内容": "grep",
		"aaa": "aaa", "search missing": "",
	} {
		got, err := search.Execute(t.Context(), json.RawMessage(fmt.Sprintf(`{"query":%q,"limit":1}`, query)))
		var result struct{ Tools []struct{ Name string } }
		if err != nil || json.Unmarshal([]byte(got), &result) != nil {
			t.Fatalf("%q: %s %v", query, got, err)
		}
		if want == "" && len(result.Tools) == 0 {
			continue
		}
		if len(result.Tools) != 1 || result.Tools[0].Name != want {
			t.Errorf("%q: want %q first, got %s", query, want, got)
		}
	}
}

func TestRuntimeChineseToolDiscovery(t *testing.T) {
	reg := tool.NewRegistry()
	for _, name := range []string{"workflow", "exec_command", "view_image", "browser_task", "present"} {
		reg.Add(runtimeFixtureTool{name: name})
	}
	search := NewToolSearch(reg)
	for query, want := range map[string]string{"批量解压": "exec_command", "powershell 解压压缩包": "exec_command", "查看图片": "view_image", "浏览器点击": "browser_task", "批量读取文件": "workflow", "文件交付": "present"} {
		got, err := search.Execute(t.Context(), json.RawMessage(fmt.Sprintf(`{"query":%q}`, query)))
		if err != nil || !strings.Contains(got, `"name":"`+want+`"`) {
			t.Errorf("query %q: %s %v", query, got, err)
		}
	}
	for _, args := range []string{`null`, `{} {}`, `{"q":"test"}`, `{"limit":101}`} {
		if _, err := search.Execute(t.Context(), json.RawMessage(args)); err == nil {
			t.Errorf("accepted invalid query %s", args)
		}
	}
}

func TestRuntimeSearchProviderWindowAndGate(t *testing.T) {
	reg := tool.NewRegistry()
	for i := 0; i < pluginWindow+5; i++ {
		reg.Add(runtimeFixtureTool{name: fmt.Sprintf("mcp__demo__lookup_%02d", i)})
	}
	const chosen = "mcp__demo__lookup_09"
	reg.Add(runtimeFixtureTool{name: "mcp__demo__connect"})
	reg.Add(runtimeFixtureTool{name: "exec_command"})
	rt := NewRuntimeTools(reg)
	defer rt.Close()
	prov := testutil.NewMock("synthetic",
		testutil.Turn{ToolCalls: []provider.ToolCall{{Name: "tool_search", ID: "search", Arguments: `{"query":"lookup_09","include_schema":true}`}}},
		testutil.Turn{ToolCalls: []provider.ToolCall{{Name: chosen, ID: "use", Arguments: "{}"}}},
		testutil.Turn{Text: "The requested plugin was denied."})
	denied := false
	gate := workflowTestGate(func(_ context.Context, name string, _ json.RawMessage, _ bool) (bool, string, error) {
		if name == chosen {
			denied = true
			return false, "denied", nil
		}
		return true, "", nil
	})
	a := New(prov, reg, NewSession(""), Options{RuntimeTools: rt, Gate: gate}, event.Discard)
	if err := a.Run(workflowSession(), "synthetic"); err != nil {
		t.Fatal(err)
	}
	seen := func(s []provider.ToolSchema, name string) bool {
		return slices.ContainsFunc(s, func(t provider.ToolSchema) bool { return t.Name == name })
	}
	req := prov.Requests()
	if len(req) != 3 || seen(req[0].Tools, chosen) || !seen(req[0].Tools, "tool_search") || !seen(req[0].Tools, "mcp__demo__connect") || !seen(req[1].Tools, chosen) || !denied {
		t.Fatal("deferred plugin activation or permission gate failed")
	}
	out, err := rt.catalog.Execute(context.Background(), []byte(`{"query":"解压"}`))
	if err != nil || !strings.Contains(out, "exec_command") {
		t.Fatalf("keyword discovery: %s %v", out, err)
	}
	a.SetSession(NewSession(""))
	if seen(a.toolSchemas(), chosen) {
		t.Fatal("catalog leaked into next session")
	}
	_, _ = rt.catalog.Execute(context.Background(), []byte(`{"query":"lookup","limit":99}`))
	enabled := 0
	for _, s := range a.toolSchemas() {
		if deferPlugin(s.Name) {
			enabled++
		}
	}
	if enabled != pluginWindow {
		t.Fatalf("activation window: %d", enabled)
	}
	reg.Remove("mcp__demo__lookup_00")
	if seen(a.toolSchemas(), "mcp__demo__lookup_00") {
		t.Fatal("disconnected plugin still present")
	}
}

func TestRuntimeReferenceReadbackAndSessionIsolation(t *testing.T) {
	for _, failure := range []bool{false, true} {
		reg := tool.NewRegistry()
		big := strings.Repeat("示例", 9000) + "needle-123" + strings.Repeat("b", 12000)
		v := runtimeFixtureTool{name: "large", raw: big}
		if failure {
			v.raw = ""
			v.err = errors.New(big)
		}
		reg.Add(v)
		rt := NewRuntimeTools(reg)
		defer rt.Close()
		a := New(nil, reg, NewSession(""), Options{RuntimeTools: rt}, event.Discard)
		call := func(name, args string) toolOutcome {
			return a.executeOne(context.Background(), provider.ToolCall{ID: "test", Name: name, Arguments: args})
		}
		out := call("large", "{}")
		ref := regexp.MustCompile("tr_[a-f0-9]{32}").FindString(out.output)
		if !out.truncated || ref == "" || strings.Contains(out.output, "needle-123") || len(out.errMsg) > 4096 {
			t.Fatal("missing bounded result reference")
		}
		args := fmt.Sprintf(`{"ref":%q,"search":"needle-123","limit":16}`, ref)
		got := call("read_tool_result", args)
		if got.errMsg != "" || !strings.Contains(got.output, "needle-123") || got.truncated {
			t.Fatalf("readback: %+v", got)
		}
		if failure {
			a.SetPlanMode(true)
		} else {
			a.SetSession(NewSession(""))
		}
		if call("read_tool_result", args).errMsg == "" {
			t.Fatal("stale result readable after session or permission change")
		}
	}
}

func TestRuntimePatchApprovalAndCheckpoints(t *testing.T) {
	root := t.TempDir()
	reg := tool.NewRegistry()
	reg.Add(builtin.NewApplyPatch(root, []string{root}))
	first := filepath.Join(root, "first.txt")
	second := filepath.Join(root, "second.txt")
	workflowFile(t, first, "alpha\n")
	workflowFile(t, second, "beta\n")
	changeDuringApproval := true
	gate := workflowTestGate(func(context.Context, string, json.RawMessage, bool) (bool, string, error) {
		if changeDuringApproval {
			workflowFile(t, second, "user change\n")
		}
		return true, "", nil
	})
	a := New(nil, reg, NewSession(""), Options{Gate: gate}, event.Discard)
	var snaps []diff.Change
	a.SetPreEditHook(func(change diff.Change) {
		workflowWantFile(t, first, "alpha\n")
		snaps = append(snaps, change)
	})
	raw, _ := json.Marshal(map[string]string{"patch": "*** Begin Patch\n*** Update File: first.txt\n@@\n-alpha\n+new\n*** Delete File: second.txt\n*** End Patch"})
	call := func() toolOutcome {
		return a.executeOne(context.Background(), provider.ToolCall{ID: "patch", Name: "apply_patch", Arguments: string(raw)})
	}
	if got := call(); !strings.Contains(got.errMsg, "changed during approval") || len(snaps) != 0 {
		t.Fatalf("stale patch was not vetoed: %+v", got)
	}
	workflowWantFile(t, first, "alpha\n")
	workflowWantFile(t, second, "user change\n")
	changeDuringApproval = false
	if got := call(); got.errMsg != "" || len(snaps) != 2 {
		t.Fatalf("missing snapshots or patch failure: %+v, %d", got, len(snaps))
	}
	workflowWantFile(t, first, "new\n")
	if _, err := os.Stat(second); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected deleted file: %v", err)
	}
}

func TestRuntimeClockAndNonInheritedTools(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (clockTool{}).Execute(ctx, []byte(`{"wait_ms":30000}`)); !errors.Is(err, context.Canceled) {
		t.Fatal("clock ignored cancellation")
	}
	if _, err := (clockTool{}).Execute(context.Background(), []byte(`{"wait_ms":30001}`)); err == nil {
		t.Fatal("accepted long delay")
	}
	reg := tool.NewRegistry()
	rt := NewRuntimeTools(reg)
	defer rt.Close()
	for _, name := range []string{"workflow", "view_image", "read_pdf", "exec_command", "write_stdin", "job_output", "node_repl_exec", "python_repl_exec"} {
		reg.Add(runtimeFixtureTool{name: name})
	}
	task := &TaskTool{parentReg: reg}
	if _, err := task.Execute(t.Context(), []byte(`{"prompt":"fixture","tools":["write_stdin","read_tool_result"]}`)); err == nil || !strings.Contains(err.Error(), "none of the requested tools") {
		t.Fatalf("silent empty subagent whitelist: %v", err)
	}
	sub := FilterRegistry(reg, nil, SubagentMetaTools()...)
	if !slices.Equal(sub.Names(), []string{"clock"}) {
		t.Fatalf("leaked parent state: %v", sub.Names())
	}
}
