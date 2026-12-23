package boot

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

// Exercise provider serialization too. Keep neither the prompt nor arguments in diagnostics.
func TestRuntimeToolCatalogOnWire(t *testing.T) {
	for _, profile := range []string{RuntimeProfileCoding, RuntimeProfileAssistant, RuntimeProfileOrca} {
		t.Run(profile, func(t *testing.T) { captureCatalog(t, profile) })
	}
}

func captureCatalog(t *testing.T, profile string) []provider.ToolSchema {
	t.Helper()
	isolateConfigHome(t)
	t.Setenv("ORCA_FIXTURE_KEY", "synthetic-only")
	dir := robustTempDir(t)
	t.Chdir(dir)
	seen := make(chan []provider.ToolSchema, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Messages json.RawMessage
			Tools    []struct {
				Function provider.ToolSchema
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("invalid tool payload: %v", err)
			w.WriteHeader(400)
			return
		}
		contextText := string(req.Messages)
		if strings.Contains(contextText, "obsolete-bash-directive") || !strings.Contains(contextText, "fixture-user-turn") || !strings.Contains(contextText, "read_tool_result") {
			t.Error("tool instructions or user history stale on resume")
		}
		var schemas []provider.ToolSchema
		for _, def := range req.Tools {
			schemas = append(schemas, def.Function)
		}
		select {
		case seen <- schemas:
		default:
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if len(seen) == 1 {
			fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"id":"discovery","type":"function","index":0,"function":{"name":"tool_search","arguments":"{\"query\":\"bash\",\"limit\":1}"}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`)
			return
		}
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}

data: [DONE]

`)
	}))
	defer srv.Close()
	writeFile(t, dir, "deepseek-orca.toml", fmt.Sprintf(`
default_model = "fixture-wire"
[codegraph]
enabled = false
[[providers]]
name = "fixture-wire"
kind = "openai"
base_url = %q
model = "x"
api_key_env = "ORCA_FIXTURE_KEY"
`, srv.URL))
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	ctrl, err := Build(ctx, Options{WorkspaceRoot: dir, RuntimeProfile: profile, SessionDir: t.TempDir(), ExtraTools: []tool.Tool{profileTestTool{name: "browser_task"}, profileTestTool{name: "browser_status"}, profileTestTool{name: "conversation_dispatch"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer ctrl.Close()
	ctrl.EnableInteractiveApproval()
	prompt := "obsolete-bash-directive"
	if profile == RuntimeProfileAssistant {
		prompt = "" // Legacy transcript without a host entry.
	}
	saved := agent.NewSession(prompt)
	saved.Add(provider.Message{Role: provider.RoleUser, Content: "fixture-user-turn"})
	saved.Add(provider.Message{Role: provider.RoleAssistant, Content: "fixture-reply"})
	saved.RecordRequest(agent.RequestReceipt{ID: "fixture-request", MainTurnID: "fixture-turn"})
	path := filepath.Join(t.TempDir(), "fixture.jsonl")
	if err := saved.Save(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := agent.LoadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	ctrl.Resume(loaded, path)
	first := ctrl.History()[0]
	if prompt == "" && (first.Role != provider.RoleUser || first.Content != "fixture-user-turn") {
		t.Fatal("legacy resume shifted the user's checkpoint boundary")
	}
	if ctrl.SessionStats().RequestCount != 1 || !reflect.DeepEqual(ctrl.DisplayHistory(), loaded.DisplaySnapshot()) || first.Content == "obsolete-bash-directive" {
		t.Fatal("resume changed usage or transcript, or failed to refresh the host prefix")
	}
	if err := ctrl.Run(ctx, "Reply ok."); err != nil {
		t.Fatal(err)
	}
	select {
	case schemas := <-seen:
		var names []string
		for _, fn := range schemas {
			var schema struct{ Type string }
			if json.Unmarshal(fn.Parameters, &schema) != nil || fn.Name == "" || schema.Type != "object" || slices.Contains(names, fn.Name) {
				t.Errorf("invalid or duplicate schema: %q (%s)", fn.Name, schema.Type)
			}
			names = append(names, fn.Name)
		}
		slices.Sort(names)
		t.Logf("%s: %d model tools: %s", profile, len(names), strings.Join(names, ","))
		for _, name := range []string{"todo_write", "complete_step", "exec_command", "write_stdin", "job_output", "read_file", "apply_patch", "view_image", "read_pdf", "read_tool_result", "workflow", "tool_search", "browser_task", "browser_status", "request_user_input_async", "send_message_to_user_async"} {
			if !slices.Contains(names, name) {
				t.Errorf("not exposed to the model: %s", name)
			}
		}
		if slices.Contains(names, "conversation_dispatch") != (profile == RuntimeProfileOrca) || slices.Contains(names, "bash") || slices.Contains(names, "extract_zip") {
			t.Error("incorrect initial tool surface")
		}
		if slices.Contains(ctrl.ToolNames(), "bash") != (profile == RuntimeProfileCoding) {
			t.Error("wrong Bash registration")
		}
		select {
		case after := <-seen:
			found := slices.ContainsFunc(after, func(s provider.ToolSchema) bool { return s.Name == "bash" })
			if found != (profile == RuntimeProfileCoding) {
				t.Error("discovery must expose Bash only to coding sessions")
			}
		default:
			t.Fatal("no follow-up request after tool_search")
		}
		return schemas
	default:
		t.Fatal("no streamed chat request")
		return nil
	}
}

// This is a dry run. LocalModel sees only synthetic instructions and the
// isolated registry. No provider-generated command ever goes to the executor.
func TestRuntimeLocalModelToolChoice(t *testing.T) {
	if os.Getenv("ORCA_QA_MODEL_URL") == "" || os.Getenv("ORCA_QA_MODEL_NAME") == "" {
		t.Skip("requires explicit opt-in and a local model")
	}
	for _, job := range []struct{ name, text string }{
		{"archives", "当前目录中有 sample0.zip 和 sample1.zip，已经完成路径安全、磁盘空间和格式检查，两个输出目录均不存在。请直接调用工具分别解压到 out0 和 out1，保留原包。"},
		{"selection", "请一次批量读取以下 8 个工作区文件，只筛选包含 RECEIPT= 的行，避免把其他行送回对话。文件依次为：sample01.txt、sample02.txt、sample03.txt、sample04.txt、sample05.txt、sample06.txt、sample07.txt、sample08.txt。请按原文件顺序只输出等号后的 8 个编号，用英文逗号分隔，不要解释。"},
	} {
		t.Run(job.name, func(t *testing.T) { observeLocalChoice(t, job.name, job.text) })
	}
}

func observeLocalChoice(t *testing.T, job, prompt string) {
	p, closeModel, err := testutil.LocalModel()
	if err != nil {
		t.Fatal(err)
	}
	defer closeModel()
	schemas := captureCatalog(t, RuntimeProfileCoding)
	if t.Failed() {
		return
	}
	reg := tool.NewRegistry()
	for _, s := range schemas {
		if strings.Contains(s.Description, `:\`) || strings.Contains(string(s.Parameters), `:\`) {
			t.Fatal("absolute path in test catalog")
		}
		reg.Add(profileTestTool{name: s.Name})
	}
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	req := provider.Request{
		Messages: []provider.Message{
			{Role: provider.RoleSystem, Content: "You are a coding assistant on Windows. " + sessionToolGuidance(reg)},
			{Role: provider.RoleUser, Content: prompt},
		},
		Tools: schemas, MaxTokens: 2048,
	}
	propose := func() provider.ToolCall {
		stream, err := p.Stream(ctx, req)
		if err != nil {
			t.Fatalf("local request failed: %T", err)
		}
		var calls []provider.ToolCall
		for chunk := range stream {
			if chunk.Err != nil {
				t.Fatalf("local request failed: %T", chunk.Err)
			}
			if chunk.Type != provider.ChunkToolCall || chunk.ToolCall == nil {
				continue
			}
			c := chunk.ToolCall
			if _, ok := reg.Get(c.Name); !ok || !json.Valid([]byte(c.Arguments)) {
				t.Fatal("unknown tool or malformed arguments")
			}
			calls = append(calls, *c)
		}
		if len(calls) != 1 {
			t.Fatalf("expected one structured action, got %d", len(calls))
		}
		return calls[0]
	}
	c := propose()
	if job == "archives" && c.Name == "ls" {
		// Answer at most one optional directory check with fixture data.
		// Never list any path from a model proposal.
		t.Logf("catalog=%d preflight=ls synthetic_reply=true", len(schemas))
		req.Messages = append(req.Messages,
			provider.Message{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{c}},
			provider.Message{Role: provider.RoleTool, Name: c.Name, ToolCallID: c.ID, Content: "sample0.zip\nsample1.zip"})
		c = propose()
	}
	if job == "selection" {
		var plan struct{ Items, Steps []json.RawMessage }
		_ = json.Unmarshal([]byte(c.Arguments), &plan)
		t.Logf("catalog=%d choice=%s items=%d steps=%d proposed_only=true", len(schemas), c.Name, len(plan.Items), len(plan.Steps))
		if c.Name != "workflow" && c.Name != "grep" {
			t.Error("expected a batch projection or a targeted content search")
		}
		return
	}
	var args struct{ Shell, Command string }
	_ = json.Unmarshal([]byte(c.Arguments), &args)
	command := strings.ToLower(args.Command)
	both := strings.Contains(command, "sample0.zip") && strings.Contains(command, "sample1.zip")
	powershell := c.Name == "exec_command" && args.Command != "" && (args.Shell == "" || args.Shell == "powershell" || args.Shell == "pwsh")
	t.Logf("catalog=%d choice=%s powershell=%t names_both_archives=%t expand_calls=%d loop=%t proposed_only=true",
		len(schemas), c.Name, powershell, both, strings.Count(command, "expand-archive"), strings.Contains(command, "foreach") || strings.Contains(command, ".."))
	if !powershell || !both {
		t.Error("expected one Windows command covering both archives")
	}
}
