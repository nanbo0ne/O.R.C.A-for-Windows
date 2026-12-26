package boot

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/promptprofile"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
)

type guidanceCommand struct {
	profileTestTool
	schema string
}

func (c guidanceCommand) Schema() json.RawMessage { return json.RawMessage(c.schema) }

const detachedSchema = `{"type":"object","properties":{"run_in_background":{"type":"boolean"}}}`

func TestGuidanceCommandModes(t *testing.T) {
	for _, tc := range []struct {
		name, schema string
		background   bool
	}{
		{"absent", `{"type":"object","description":"run_in_background:true"}`, false},
		{"wrong type", `{"type":"object","properties":{"run_in_background":{"type":"string"}}}`, false},
		{"enabled", detachedSchema, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := tool.NewRegistry()
			reg.Add(guidanceCommand{profileTestTool{"task"}, detachedSchema})
			reg.Add(guidanceCommand{profileTestTool{"exec_command"}, tc.schema})
			reg.Add(profileTestTool{"job_output"})
			for _, os := range []string{"windows", "linux", "darwin"} {
				guide := toolGuidanceForPlatform(reg, os)
				if strings.Contains(guide, "PowerShell") != (os == "windows") {
					t.Fatalf("incorrect platform guidance for %s", os)
				}
				for _, key := range []string{"run_in_background:true", "noninteractive", "job_id", "yield_time_ms", "resume on completion"} {
					if strings.Contains(guide, key) != tc.background {
						t.Errorf("incorrect %s guidance for %s", os, key)
					}
				}
				for _, key := range []string{"session_id", "job_output", "wait:true", "has_more", "exit_code", "total_dropped_bytes"} {
					if !strings.Contains(guide, key) {
						t.Errorf("missing foreground guidance for %s", key)
					}
				}
			}
		})
	}
}

func TestGuidanceNativeCommandSchema(t *testing.T) {
	cmd := builtin.NewCommandSessions(builtin.Workspace{Dir: t.TempDir()}, nil)
	defer cmd.Close()
	reg := tool.NewRegistry()
	for _, entry := range cmd.Tools(agent.ParentSession) {
		reg.Add(entry)
	}
	// Check the provider-facing schema without starting a process.
	for _, schema := range reg.Schemas() {
		if schema.Name != "exec_command" {
			continue
		}
		var args struct{ Properties map[string]json.RawMessage }
		if err := json.Unmarshal(schema.Parameters, &args); err != nil {
			t.Fatal(err)
		}
		_, detached := args.Properties["run_in_background"]
		guide := sessionToolGuidance(reg)
		if strings.Contains(guide, "run_in_background:true") != detached || !strings.Contains(guide, "job_output(wait:true)") {
			t.Fatal("command guide disagrees with the registered native schema")
		}
		t.Logf("native command background flag=%t", detached)
		return
	}
	t.Fatal("missing native command")
}

func TestGuidancePartialCatalog(t *testing.T) {
	reg := tool.NewRegistry()
	for _, name := range []string{"grep", "edit_file", "job_list", "web_fetch", "task"} {
		reg.Add(profileTestTool{name})
	}
	has := func(name string) bool { _, ok := reg.Get(name); return ok }
	spec := promptprofile.SystemSpec{
		Profile: promptprofile.RuntimeProfileAssistant, ToolGuide: sessionToolGuidance(reg),
		Routing: config.BuildToolRoutingPolicy(config.DefaultToolLibrarySettings(), true, has),
	}
	sys := spec.BuildForTools(has)
	for _, want := range []string{"grep for text", "edit_file", "job_list", "web_fetch only", "foreground only"} {
		if !strings.Contains(sys, want) {
			t.Errorf("missing available guidance for %s", want)
		}
	}
	for _, name := range []string{"glob", "ls for directory", "write_file", "job_kill", "exec_command", "job_output", "web_search", "tool_search", "list_subagent_models", "with wait"} {
		if strings.Contains(sys, name) {
			t.Errorf("suggested absent tool: %s", name)
		}
	}
}

// Fixed synthetic catalog: measure only the stable prefix, not user settings,
// memory, skills, transient reminders or provider-specific token counts.
func TestGuidanceStablePrefix(t *testing.T) {
	for _, profile := range []string{RuntimeProfileCoding, RuntimeProfileAssistant, RuntimeProfileOrca} {
		t.Run(profile, func(t *testing.T) {
			names := `ask todo_write complete_step exec_command write_stdin job_list job_output job_kill
				read_file edit_file write_file apply_patch ls glob grep view_image web_search web_fetch present
				read_tool_result task wait workflow load_workspace_dependencies document_inspect document_extract read_pdf
				conversation_search conversation_history_read browser_task browser_status automation_create automation_list
				automation_edit automation_cancel automation_view host_command host_clipboard host_system_info host_open_app
				host_list_processes host_kill_process node_repl_exec python_repl_exec notify_user install_source install_skill
				list_skills read_skill run_skill create_goal update_goal get_goal remember forget computer_task clock
				list_agents list_subagent_models thread_list research`
			if profile == RuntimeProfileCoding {
				names += " bash bash_output kill_shell explore review security_review"
			} else {
				names += " artifact_create artifact_edit artifact_preview artifact_validate"
			}
			if profile == RuntimeProfileOrca {
				names += " conversation_dispatch conversation_wait conversation_list conversation_read automation_history"
			}
			reg := tool.NewRegistry()
			for _, name := range strings.Fields(names) {
				reg.Add(profileTestTool{name: name})
			}
			search := agent.NewToolSearch(reg)
			reg.Add(search)
			search.EnableFocusedSurface()
			before := reg.Names()
			has := func(name string) bool { _, ok := reg.Get(name); return ok }
			spec := promptprofile.SystemSpec{
				Profile: profile, Tracking: config.TaskTrackingPolicy,
				Routing:  config.BuildToolRoutingPolicy(config.DefaultToolLibrarySettings(), profile != RuntimeProfileCoding, has),
				Language: config.ActiveLanguagePolicy, Vision: config.BuildVisionPolicy(false),
				Deferred: search.DeferredLocalNames(), ToolGuide: sessionToolGuidance(reg),
			}
			prefix := spec.BuildForTools(has)
			visible := search.Schemas()
			t.Logf("prefix_bytes=%d guide_bytes=%d registered=%d visible=%d deferred=%d",
				len(prefix), len(spec.ToolGuide), len(before), len(visible), len(spec.Deferred))
			if !slices.Equal(before, reg.Names()) || len(visible)+len(spec.Deferred) != len(before) {
				t.Fatal("prompt assembly changed the catalog or lost a schema")
			}
			if _, err := search.Execute(t.Context(), []byte(`{"query":"list_agents","limit":1}`)); err != nil {
				t.Fatal(err)
			}
			spec.Deferred = search.DeferredLocalNames()
			if len(search.Schemas()) != len(visible)+1 || prefix != spec.BuildForTools(has) || spec.ToolGuide != sessionToolGuidance(reg) {
				t.Fatal("unstable prompt")
			}
			if strings.Contains(prefix, "conversation_dispatch") != (profile == RuntimeProfileOrca) {
				t.Fatal("broker instructions leaked or missing")
			}
			reg.Add(guidanceCommand{profileTestTool{"exec_command"}, detachedSchema})
			spec.ToolGuide = sessionToolGuidance(reg)
			background := spec.BuildForTools(has)
			t.Logf("background_prefix_bytes=%d extra_bytes=%d", len(background), len(background)-len(prefix))
			baseline := map[string]int{RuntimeProfileCoding: 8537, RuntimeProfileAssistant: 8654, RuntimeProfileOrca: 10834}
			if !strings.Contains(background, "run_in_background:true") || len(background) > baseline[profile] {
				t.Fatal("missing background guidance or exceeded the 3.0.26 fixture budget")
			}
		})
	}
}
