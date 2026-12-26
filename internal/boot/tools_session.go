package boot

import (
	"context"
	"encoding/json"
	"runtime"
	"slices"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/hosttools"
)

func trackingToolsEnabled(enabled []string) bool {
	return len(enabled) == 0 || (slices.Contains(enabled, "todo_write") && slices.Contains(enabled, "complete_step"))
}

// installSessionTools binds stateful tools to this controller. The coding
// allowlist and Work's native-host switch remain independent boundaries.
func installSessionTools(reg *tool.Registry, cfg *config.Config, ws builtin.Workspace, sessionDir string, coding bool, host []tool.Tool, task *agent.TaskTool, gate agent.Gate) *agent.RuntimeTools {
	r := agent.NewRuntimeTools(reg)
	runtime := hosttools.RuntimeManagerFromTools(host)
	_, shell := reg.Get("bash")
	_, native := reg.Get("host_command")
	enabled := cfg.Tools.Enabled
	allowed := func(name string) bool { return len(enabled) == 0 || slices.Contains(enabled, name) }
	// A todo cannot transition to completed without the companion receipt.
	// An explicit allowlist must never implicitly grant the missing tool.
	if !trackingToolsEnabled(enabled) {
		reg.Remove("todo_write")
	}
	var commands *builtin.CommandSessions
	if allowed("exec_command") && (coding || native) {
		commands = builtin.NewCommandSessions(ws, cfg.EnvironmentSlice())
		r.DrainCommands = commands.DrainCompleted
		for _, t := range commands.Tools(agent.ParentSession) {
			reg.Add(t)
		}
	}
	if _, write := reg.Get("write_file"); write {
		if _, edit := reg.Get("edit_file"); edit && allowed("apply_patch") {
			reg.Add(builtin.NewApplyPatch(ws.Dir, ws.WriteRoots))
		}
	}
	if allowed("load_workspace_dependencies") && (commands != nil || shell || native || runtime != nil) {
		reg.Add(hosttools.NewWorkspaceDependencies(ws.Dir))
	}
	if _, ok := reg.Get("read_file"); ok {
		view := mediaImageTool(cfg, task)
		if allowed("present") {
			reg.Add(hosttools.NewPresentTool(ws.Dir, gate))
		}
		if allowed("view_image") {
			reg.Add(view)
		}
		if _, ok := reg.Get("document_extract"); ok && allowed("read_pdf") {
			reg.Add(hosttools.NewReadPDFTool(ws.Dir, gate, view))
		}
		if sessionDir != "" && allowed("workflow") {
			reg.Add(agent.NewWorkflowTool(reg, sessionDir, ws.Dir))
		}
	}
	r.BindContext = func(ctx context.Context, name string, g agent.Gate) context.Context {
		if name == "read_pdf" || name == "present" {
			return hosttools.WithWorkspaceReadGate(ctx, g)
		}
		if runtime != nil {
			return runtime.BindContext(ctx, name, g)
		}
		return ctx
	}
	r.ResetProcesses = func() {
		if commands != nil {
			commands.Reset()
		}
		if runtime != nil {
			runtime.Reset()
		}
	}
	r.CloseProcesses = func() {
		if commands != nil {
			commands.Close()
		}
		if runtime != nil {
			_ = runtime.Close()
		}
	}
	return r
}

func sessionToolGuidance(reg *tool.Registry) string {
	return toolGuidanceForPlatform(reg, runtime.GOOS)
}

func toolGuidanceForPlatform(reg *tool.Registry, platform string) string {
	var lines []string
	has := func(name string) bool { _, ok := reg.Get(name); return ok }
	add := func(line string, tools ...string) {
		for _, name := range tools {
			if !has(name) {
				return
			}
		}
		lines = append(lines, "- "+line)
	}
	add("Prefer visible tools. Missing schema: tool_search by exact name (limit:1) or short keywords. Use the next model request's schema. Empty queries list only; metadata grants no authority.", "tool_search")
	add("Search snippets are leads, not verified page contents.", "web_search")
	add("Known text file: read_file by literal path (spaces/brackets intact), no directory scan.", "read_file")
	var locate []string
	for _, op := range []struct{ name, purpose string }{{"glob", "paths"}, {"ls", "directory"}, {"grep", "text"}} {
		if has(op.name) {
			locate = append(locate, op.name+" for "+op.purpose)
		}
	}
	if len(locate) > 0 {
		add("For unknown locations prefer " + strings.Join(locate, ", ") + " over shell. Reuse paths and complete matches.")
	}
	add("edit_file: replacements.", "edit_file")
	add("write_file: new files or scripts.", "write_file")
	add("apply_patch: coordinated text edits after inspection.", "apply_patch")
	add("Unknown runtime paths: load_workspace_dependencies once.", "load_workspace_dependencies")
	if platform == "windows" {
		add("Windows: exec_command with PowerShell, workdir and -LiteralPath where supported.", "exec_command")
	} else {
		add("exec_command: use workdir and native shell quoting for builds and batches.", "exec_command")
	}
	add("Archives: check unsafe paths and collisions, batch into separate new folders and verify counts.", "exec_command")
	if cmd, ok := reg.Get("exec_command"); ok && supportsBackground(cmd) {
		add("Long finite noninteractive exec_command: run_in_background:true, omit yield_time_ms. For accepted job_id let a supporting host resume on completion; verify results. No polling, sleeps, relaunch or assumed wake for other processes.")
	}
	add("Foreground session_id: job_output(wait:true) until finite runs exit; drain has_more without offset. Check exit_code and total_dropped_bytes. Don't loop on interactive or persistent jobs.", "job_output", "exec_command")
	add("write_stdin: foreground input.", "write_stdin")
	add("job_list: recover foreground IDs.", "job_list")
	add("job_kill: cancel a foreground session.", "job_kill")
	add("Truncation or archive.ref: read_tool_result by ref and offset or search, never rerun for output.", "read_tool_result")
	add("workflow: batch allowed local steps; parallel reads only. Resume a checkpoint with resume:true and identical id, items and steps.", "workflow")
	add("view_image: approved originals only; metadata is not pixels. Never reroute denied images.", "view_image")
	add("read_pdf: page ranges, text unless layout or pixels matter.", "read_pdf")
	add("Use complete_step only for an existing todo with matching title or number and evidence before completion. Otherwise finish directly after verification.", "todo_write", "complete_step")
	add("task: delegate independent work with clear scope. Reuse continue_from and verify results.", "task")
	add("Check list_subagent_models before overrides.", "task", "list_subagent_models")
	if has("wait") {
		add("Collect pending subagent results with wait using their job IDs.", "task")
	} else {
		add("Delegate in the foreground only.", "task")
	}
	add("list_agents: recover references, including foreground runs.", "list_agents")
	add("present: requested file links only, not content verification. Do not call it for a fixed-format answer.", "present")
	return strings.Join(lines, "\n")
}

// Only the command schema is authoritative. A similarly named task option
// or an example in a description does not enable detached commands.
func supportsBackground(cmd tool.Tool) bool {
	var schema struct {
		Properties map[string]struct{ Type string } `json:"properties"`
	}
	return json.Unmarshal(cmd.Schema(), &schema) == nil && schema.Properties["run_in_background"].Type == "boolean"
}
