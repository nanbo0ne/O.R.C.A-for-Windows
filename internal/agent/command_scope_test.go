package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/instruction"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
)

func TestCommandScopeProjectCheck(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Add(fakeTool{name: "edit_file"})
	reg.Add(lifecycleTool{runtimeFixtureTool{"exec_command", lifecycleLive, nil}})
	reg.Add(lifecycleTool{runtimeFixtureTool{"job_output", lifecycleDone, nil}})
	a := New(nil, reg, NewSession(""), Options{
		ProjectChecks: []instruction.VerifyCheck{{Command: "go test ./..."}},
	}, event.Discard)
	run := func(name, args string) {
		t.Helper()
		if out := a.executeOne(t.Context(), provider.ToolCall{Name: name, Arguments: args}); out.errMsg != "" {
			t.Fatal(out.errMsg)
		}
	}
	run("edit_file", `{"path":"a/demo.go"}`)
	run("exec_command", `{"command":"go test ./...","workdir":"b"}`)
	if c := a.finalReadinessCheck(); !c.pendingCommand || !strings.Contains(c.reason, `run "go test ./..."`) {
		t.Errorf("unrelated pending command treated as project check: %+v", c)
	}
	run("job_output", lifecyclePoll)
	if c := a.finalReadinessCheck(); c.missingProjectChecks != 1 || c.pendingCommand {
		t.Errorf("unrelated subdirectory passed project check: %+v", c)
	}
	run("exec_command", `{"command":"go test ./...","workdir":"."}`)
	run("job_output", lifecyclePoll)
	if c := a.finalReadinessCheck(); c.reason != "" {
		t.Fatal(c.reason)
	}
}

func TestCommandScopeWriteInvalidatesChecks(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Add(fakeTool{name: "edit_file"})
	reg.Add(lifecycleTool{runtimeFixtureTool{"exec_command", lifecycleDone, nil}})
	a := New(nil, reg, NewSession(""), Options{
		ProjectChecks: []instruction.VerifyCheck{{Command: "verify"}},
	}, event.Discard)
	a.executeOne(t.Context(), provider.ToolCall{Name: "edit_file", Arguments: `{"path":"a.go"}`})
	run := func(command string) {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"command": command})
		if out := a.executeOne(t.Context(), provider.ToolCall{Name: "exec_command", Arguments: string(raw)}); out.errMsg != "" {
			t.Fatal(out.errMsg)
		}
	}
	run("verify")
	run("unknown-read --version")
	if c := a.finalReadinessCheck(); c.reason != "" {
		t.Fatal(c.reason)
	}
	run("Set-Content a.go changed")
	if c := a.finalReadinessCheck(); c.missingProjectChecks != 1 {
		t.Errorf("pre-write check survived: %+v", c)
	}
	writer, ok := a.evidence.LatestSuccessfulWriteIndex([]string{"a.go"})
	if !ok || a.evidence.HasSuccessfulCommandAfter("verify", writer) || a.evidence.HasSuccessfulWrite([]string{"other.go"}) {
		t.Error("wrong project write boundary")
	}
	run("verify")
	if c := a.finalReadinessCheck(); c.reason != "" {
		t.Fatal(c.reason)
	}
}

func TestCommandScopeEquivalentPendingWrites(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	m := builtin.NewCommandSessions(builtin.Workspace{Dir: root}, nil)
	defer m.Close()
	exec := m.Tools()[0]
	a := New(nil, tool.NewRegistry(), NewSession(""), Options{}, event.Discard)
	const command = "Add-Content sample 'a  b'"
	call := func(dir, text string) provider.ToolCall {
		raw, _ := json.Marshal(map[string]string{"command": text, "workdir": dir})
		return provider.ToolCall{Name: "exec_command", Arguments: string(raw)}
	}
	first := call("", command)
	key, ok := repeatSuccessSignature(first, exec)
	if !ok {
		t.Fatal("missing write key")
	}
	a.evidence.RecordCommandResult(first.Name, json.RawMessage(first.Arguments), lifecycleLive, nil, key)
	for _, dir := range []string{".", root, "sub/.."} {
		if _, blocked := a.repeatedSuccessBlock(call(dir, command), exec); !blocked {
			t.Errorf("duplicate launch accepted for %q", dir)
		}
	}
	for _, other := range []provider.ToolCall{call("sub", command), call("", "Add-Content sample 'a b'")} {
		if _, blocked := a.repeatedSuccessBlock(other, exec); blocked {
			t.Error("distinct write blocked")
		}
	}
}
