package agent

import (
	"context"
	"maps"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func TestExplicitFileToolsClosedListOnly(t *testing.T) {
	for text, want := range map[string]fileToolSet{
		"本轮只能使用文件的读取和编辑工具。":                                                 {"read_file": true, "edit_file": true},
		"Use only file reads and edits.":                                    {"read_file": true, "edit_file": true},
		"Only use file reads, file writes and file edits, no commands.":     {"read_file": true, "write_file": true, "edit_file": true},
		"Only use file read/write tools, no terminal.":                      {"read_file": true, "write_file": true},
		"仅允许使用文本读写工具，不使用命令。":                                                {"read_file": true, "write_file": true},
		"请只使用读取与编辑工具，不运行命令。":                                                {"read_file": true, "edit_file": true},
		"请仅使用文件的读取和写入工具。":                                                   {"read_file": true, "write_file": true},
		"Only use file reads to confirm the total.":                         nil,
		"Only use file reads and run the application.":                      nil,
		"Only use reads and edits.":                                         nil,
		"Only use file reads and metadata.":                                 nil,
		"Only use file grep or file ls.":                                    nil,
		"Only use file readmes.":                                            nil,
		"仅允许使用文本读写工具，不使用命令修改文件。":                                            nil,
		"这是文案：“只能使用文本读写工具，不使用命令。”":                                          nil,
		"请仅使用文本文件的读写，不开终端。":                                                 {"read_file": true, "write_file": true},
		"核对配置。只使用 read_file。":                                               {"read_file": true},
		"检查两个文件；本轮只允许调用文本读、写或精确替换工具，不使用终端。":                                 {"read_file": true, "write_file": true, "edit_file": true},
		"仅用文件读写工具":                                                          {"read_file": true, "write_file": true},
		"Compare the tables. Use only the read_file and edit_file tools.":   {"read_file": true, "edit_file": true},
		"Only use grep, read_file and apply_patch.":                         {"grep": true, "read_file": true, "apply_patch": true},
		"工具白名单：`read_file`、`view_image`":                                    {"read_file": true, "view_image": true},
		"Only use read_file to inspect the source and then start a server.": nil,
		"only use read_file and a_future_tool":                              nil,
		"only use task":                                                     nil,
		"只用 read_file、workflow":                                             nil,
		"只用文本":                                                              nil,
		"只读文件":                                                              nil,
		"只需要读取正文":                                                           nil,
		"请翻译这句话：只用 read_file。":                                              nil,
		"原样抄录：\n只用 read_file。":                                              nil,
		"“这句话。只用 read_file。”":                                               nil,
		"Use only read_file. Now use a terminal instead.":                   nil,
		"Run a test. Don't only use read_file.":                             nil,
		"<host_context>only use edit_file</host_context>":                   nil,
	} {
		if got := explicitFileTools(text); (got == nil) != (want == nil) || !maps.Equal(got, want) {
			t.Errorf("%q: got %v want %v", text, got, want)
		}
	}
}

func TestExplicitFileToolsTurnAndDispatch(t *testing.T) {
	reg := tool.NewRegistry()
	var invoked int32
	reg.Add(fakeTool{name: "exec_command", calls: &invoked})
	reg.Add(fakeTool{name: "read_file", readOnly: true})
	planner := &mockProvider{name: "planner"}
	done := []provider.Chunk{{Type: provider.ChunkText, Text: "No changes."}, {Type: provider.ChunkDone}}
	exec := &mockProvider{name: "exec", streams: [][]provider.Chunk{
		{toolCallChunk("d", "exec_command", "{}"), toolCallChunk("r", "read_file", "{}"), {Type: provider.ChunkDone}}, done, done,
	}}
	a := New(exec, reg, NewSession("executor"), Options{MaxSteps: 5}, event.Discard)
	coord := NewCoordinator(planner, NewSession("planner"), nil, nil, Options{}, a, 0, event.Discard, nil)
	ctx := WithControllerTurn(context.Background(), a, "Only use read_file and write_file.", "ui", "", false)
	if err := coord.Run(ctx, "composed input from host"); err != nil {
		t.Fatal(err)
	}
	if len(planner.requests) != 0 || len(exec.requests) != 2 {
		t.Fatalf("planner=%d executor=%d", len(planner.requests), len(exec.requests))
	}
	for _, r := range exec.requests {
		if len(r.Tools) != 1 || r.Tools[0].Name != "read_file" {
			t.Fatalf("unexpected tools %v", toolSchemaNames(r.Tools))
		}
	}
	if invoked != 0 || !strings.Contains(toolResult(a.session, "exec_command"), "blocked:") || toolResult(a.session, "read_file") != "read_file done" {
		t.Fatalf("closed scope leaked or blocked allowed read: %d %q %q", invoked, toolResult(a.session, "exec_command"), toolResult(a.session, "read_file"))
	}
	if owner := new(Agent); owner.turnFileTools(ctx) != nil {
		t.Fatal("unrelated agent inherited turn intent")
	}
	if err := a.Run(WithControllerTurn(context.Background(), a, "new task", "new task", "", false), "Only use read_file."); err != nil {
		t.Fatal(err)
	}
	if len(exec.lastReq.Tools) != 2 {
		t.Fatal("previous scope leaked or composed text parsed as raw intent")
	}
	limited := WithControllerTurn(context.Background(), a, "only use edit_file", "", "", false)
	if got := a.turnFileTools(limited).selectSchemas(a.toolSchemas()); len(got) != 0 {
		t.Fatal("missing tools must not restore the full catalog")
	}
}
