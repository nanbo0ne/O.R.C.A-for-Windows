package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

const surfaceCore = `ask todo_write complete_step request_user_input_async send_message_to_user_async
exec_command write_stdin job_list job_output job_kill wait read_file edit_file write_file apply_patch ls glob grep
view_image web_search web_fetch present read_tool_result task workflow
load_workspace_dependencies document_inspect document_extract read_pdf tool_search conversation_dispatch
conversation_wait conversation_status conversation_cancel conversation_create conversation_list conversation_read
automation_history conversation_search conversation_history_read
browser_task browser_status browser_stop`

const surfaceRare = `automation_create automation_list automation_edit automation_cancel automation_view host_command
host_clipboard host_system_info host_open_app host_list_processes host_kill_process
node_repl_exec python_repl_exec notify_user artifact_create artifact_validate artifact_preview artifact_edit
install_source install_skill list_skills read_skill run_skill create_goal update_goal get_goal remember forget
computer_task clock
list_agents list_subagent_models thread_list
explore review security_review research`

type surfaceProbe struct {
	runtimeFixtureTool
	description string
}

func (p surfaceProbe) Description() string { return p.description }
func (surfaceProbe) ReadOnly() bool        { return false }
func (surfaceProbe) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"text":{"type":"string","minLength":1}},"required":["text"],"additionalProperties":false}`)
}

func surfaceRegistry() (*tool.Registry, *ToolSearch) {
	reg := tool.NewRegistry()
	for _, name := range strings.Fields(surfaceCore + " " + surfaceRare) {
		reg.Add(runtimeFixtureTool{name: name})
	}
	search := NewToolSearch(reg)
	reg.Add(search)
	return reg, search
}

func surfaceNames(s *ToolSearch) []string {
	var names []string
	for _, schema := range s.Schemas() {
		names = append(names, schema.Name)
	}
	return names
}

type surfaceResponse struct {
	Tools []struct {
		Name       string
		Parameters json.RawMessage
		ReadOnly   bool `json:"read_only"`
	}
	Local   []string `json:"selected_local"`
	Plugins []string `json:"selected_plugins"`
	More    bool     `json:"has_more"`
	Next    int      `json:"next_offset"`
	Total   int
}

func surfaceQuery(t *testing.T, search *ToolSearch, query string) surfaceResponse {
	t.Helper()
	raw, err := search.Execute(t.Context(), []byte(query))
	var response surfaceResponse
	if err != nil || json.Unmarshal([]byte(raw), &response) != nil {
		t.Fatalf("query %s: %s %v", query, raw, err)
	}
	return response
}

func TestFocusedSurfaceOptInAndFallbacks(t *testing.T) {
	reg, s := surfaceRegistry()
	if len(surfaceNames(s)) != reg.Len() || len(s.DeferredLocalNames()) != 0 || surfaceQuery(t, s, `{}`).Local != nil {
		t.Fatal("legacy surface changed")
	}
	s.EnableFocusedSurface()
	core, rare := strings.Fields(surfaceCore), strings.Fields(surfaceRare)
	slices.Sort(core)
	slices.Sort(rare)
	if got := surfaceNames(s); !slices.Equal(got, core) {
		t.Fatalf("want core %v, got %v", core, got)
	}
	if got := s.DeferredLocalNames(); !slices.Equal(got, rare) {
		t.Fatalf("index %v", got)
	}
	t.Logf("%d registered, %d initial, %d deferred", reg.Len(), len(core), len(rare))
	selected := surfaceQuery(t, s, `{"query":"host_command"}`)
	if !slices.Contains(selected.Local, "host_command") || !slices.Contains(surfaceNames(s), "host_command") {
		t.Fatal("explicit native fallback lookup did not load its schema")
	}
	s.reset()
	for _, name := range []string{"bash", "bash_output", "kill_shell", "custom_control"} {
		reg.Add(runtimeFixtureTool{name: name})
	}
	reg.Remove("exec_command")
	for _, name := range []string{"bash", "bash_output", "kill_shell", "host_command", "custom_control"} {
		if !slices.Contains(surfaceNames(s), name) || slices.Contains(s.DeferredLocalNames(), name) {
			t.Fatalf("lost fallback %s", name)
		}
	}
	reg.Remove("tool_search")
	if len(surfaceNames(s)) != reg.Len() || len(s.DeferredLocalNames()) != 0 {
		t.Fatal("hid local tool without discovery")
	}
	small := tool.NewRegistry()
	search := NewToolSearch(small)
	search.EnableFocusedSurface()
	small.Add(search)
	small.Add(runtimeFixtureTool{name: "automation_create"})
	for i := 0; i < 50; i++ {
		small.Add(runtimeFixtureTool{name: fmt.Sprintf("mcp__demo__tool%d", i)})
	}
	if !slices.Equal(surfaceNames(search), []string{"automation_create", "tool_search"}) || len(search.DeferredLocalNames()) != 0 {
		t.Fatal("plugins inflated local threshold")
	}
	small.Remove("tool_search")
	if len(surfaceNames(search)) != small.Len() {
		t.Fatal("hidden plugins without discovery entry point")
	}
}

func TestFocusedSurfaceDiscovery(t *testing.T) {
	reg, s := surfaceRegistry()
	s.EnableFocusedSurface()
	for i := 0; i < 12; i++ {
		reg.Add(surfaceProbe{runtimeFixtureTool{name: fmt.Sprintf("mcp__demo__lookup_%02d", i)}, "host_clipboard 读取剪贴板 定时提醒 search files"})
	}
	reg.Add(runtimeFixtureTool{name: "mcp__demo__connect"})
	reg.Add(surfaceProbe{runtimeFixtureTool{name: "host_clipboard"}, "Synthetic clipboard"})
	index := s.DeferredLocalNames()
	if len(index) != len(strings.Fields(surfaceRare)) || !slices.Contains(surfaceNames(s), "mcp__demo__connect") {
		t.Fatal("plugin discovery changed local index or hid connect")
	}
	if r := surfaceQuery(t, s, `{}`); len(r.Local) != 0 || len(r.Plugins) != 0 || r.Total != reg.Len() {
		t.Fatal("listing must not activate tools")
	}
	if r := surfaceQuery(t, s, `{"query":"定时提醒","limit":1}`); !slices.Equal(r.Local, []string{"automation_create"}) || len(r.Plugins) != 0 {
		t.Fatalf("unexpected reminder selection %+v", r)
	}
	s.reset()
	r := surfaceQuery(t, s, `{"query":"读取剪贴板","include_schema":true}`)
	if len(r.Tools) == 0 || r.Tools[0].Name != "host_clipboard" || r.Tools[0].ReadOnly || !slices.Equal(r.Local, []string{"host_clipboard"}) || len(r.Plugins) != 0 {
		t.Fatalf("keyword selection %+v", r)
	}
	var canonical string
	for _, schema := range reg.Schemas() {
		if schema.Name == "host_clipboard" {
			canonical = string(schema.Parameters)
		}
	}
	if canonical == "" || string(r.Tools[0].Parameters) != canonical || !strings.Contains(canonical, `"required":["text"]`) {
		t.Fatalf("missing parameters: %s", r.Tools[0].Parameters)
	}
	if !slices.Equal(s.DeferredLocalNames(), index) || !slices.Contains(surfaceNames(s), "host_clipboard") {
		t.Fatal("selection missing or changed index")
	}
	for _, schema := range s.Schemas() {
		if schema.Name == "host_clipboard" && (schema.ReadOnly || string(schema.Parameters) != canonical) {
			t.Fatal("provider schema changed")
		}
	}
	s.reset()
	r = surfaceQuery(t, s, `{"query":"host_clipboard"}`)
	if !slices.Equal(r.Local, []string{"host_clipboard"}) || len(r.Plugins) != 0 {
		t.Fatal("plugin text hijacked exact selection")
	}
	reg.Remove("host_clipboard")
	reg.Add(runtimeFixtureTool{name: "notebook_edit"})
	r = surfaceQuery(t, s, `{"query":"notebook_edit"}`)
	if !slices.Equal(r.Local, []string{"notebook_edit"}) || slices.Contains(s.DeferredLocalNames(), "host_clipboard") || slices.Contains(surfaceNames(s), "host_clipboard") {
		t.Fatal("stale selection after registry change")
	}
	r = surfaceQuery(t, s, `{"query":"lookup"}`)
	if !r.More || r.Next != 8 || r.Total != 12 || len(r.Plugins) != 8 {
		t.Fatalf("first plugin page: %+v", r)
	}
	r = surfaceQuery(t, s, `{"query":"lookup","offset":8}`)
	if r.More || r.Next != 12 || len(r.Plugins) != 8 || r.Plugins[7] != "mcp__demo__lookup_11" || !slices.Contains(surfaceNames(s), r.Plugins[7]) {
		t.Fatalf("second plugin page: %+v", r)
	}
	for _, name := range strings.Fields(surfaceRare)[:10] {
		if name != "host_clipboard" {
			r = surfaceQuery(t, s, fmt.Sprintf(`{"query":%q}`, name))
		}
	}
	if len(r.Local) != localWindow || len(r.Plugins) != pluginWindow || slices.Contains(surfaceNames(s), "notebook_edit") || !slices.IsSorted(surfaceNames(s)) {
		t.Fatal("window eviction or schema order changed")
	}
	s.reset()
	if got := surfaceQuery(t, s, `{}`); len(got.Local) != 0 || len(got.Plugins) != 0 || len(surfaceNames(s)) != len(strings.Fields(surfaceCore))+1 {
		t.Fatal("reset leaked selection or disabled focus")
	}
}

type surfaceResetProbe struct {
	runtimeFixtureTool
	reset func()
}

func (p surfaceResetProbe) Description() string {
	p.reset()
	return "Synthetic reset during discovery"
}

func TestFocusedSurfaceResetDuringDiscovery(t *testing.T) {
	reg, s := surfaceRegistry()
	s.EnableFocusedSurface()
	reg.Add(surfaceResetProbe{runtimeFixtureTool{name: "reset_probe"}, s.reset})
	if _, err := s.Execute(t.Context(), []byte(`{"query":"automation_create"}`)); err == nil {
		t.Fatal("search crossed a reset")
	}
	reg.Remove("reset_probe")
	if slices.Contains(surfaceNames(s), "automation_create") {
		t.Fatal("late result restored a selection")
	}
}

func TestFocusedSurfaceLocalGate(t *testing.T) {
	reg, _ := surfaceRegistry()
	reg.Add(surfaceProbe{runtimeFixtureTool{name: "host_clipboard"}, "Synthetic clipboard"})
	rt := NewRuntimeTools(reg)
	defer rt.Close()
	rt.catalog.EnableFocusedSurface()
	prov := testutil.NewMock("synthetic",
		testutil.Turn{ToolCalls: []provider.ToolCall{{Name: "tool_search", ID: "discover", Arguments: `{"query":"host_clipboard"}`}}},
		testutil.Turn{ToolCalls: []provider.ToolCall{{Name: "host_clipboard", ID: "write", Arguments: `{"text":"fixture"}`}}},
		testutil.Turn{Text: "Denied."})
	denied := false
	gate := workflowTestGate(func(_ context.Context, name string, args json.RawMessage, readOnly bool) (bool, string, error) {
		if name == "host_clipboard" {
			denied = !readOnly && string(args) == `{"text":"fixture"}`
			return false, "denied", nil
		}
		return true, "", nil
	})
	a := New(prov, reg, NewSession(""), Options{RuntimeTools: rt, Gate: gate}, event.Discard)
	if err := a.Run(workflowSession(), "synthetic"); err != nil {
		t.Fatal(err)
	}
	req := prov.Requests()
	isClipboard := func(s provider.ToolSchema) bool { return s.Name == "host_clipboard" }
	if len(req) != 3 || slices.ContainsFunc(req[0].Tools, isClipboard) || !slices.ContainsFunc(req[1].Tools, isClipboard) || !denied {
		t.Fatal("local discovery lost schema, arguments, or write permission gate")
	}
	a.SetSession(NewSession(""))
	if slices.ContainsFunc(a.toolSchemas(), isClipboard) {
		t.Fatal("local selection leaked across sessions")
	}
}
