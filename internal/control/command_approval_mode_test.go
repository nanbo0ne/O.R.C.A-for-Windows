package control

import (
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
)

func TestRelaxingApprovalPreservesCommandAndUnreadOutput(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	reg := tool.NewRegistry()
	rt := agent.NewRuntimeTools(reg)
	commands := builtin.NewCommandSessions(builtin.Workspace{Dir: t.TempDir(), BashTimeout: 25 * time.Second}, nil)
	rt.ResetProcesses, rt.CloseProcesses = commands.Reset, commands.Close
	defer rt.Close()
	for _, op := range commands.Tools() {
		reg.Add(op)
	}
	executor := agent.New(nil, reg, agent.NewSession("synthetic"), agent.Options{RuntimeTools: rt}, event.Discard)
	c := New(Options{Runner: executor, Executor: executor, Policy: permission.New("ask", nil, nil, nil)})
	defer c.Close()
	c.EnableInteractiveApproval()
	c.SetToolApprovalMode(ToolApprovalAsk)
	call := func(name string, args map[string]any) string {
		t.Helper()
		op, ok := reg.Get(name)
		if !ok {
			t.Fatal(name)
		}
		payload, _ := json.Marshal(args)
		out, err := op.Execute(ctx, payload)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return out
	}
	cmd := "read -r reply && echo reply:$reply"
	if runtime.GOOS == "windows" {
		cmd = "$reply = [Console]::ReadLine(); Write-Output ('reply:' + $reply)"
	}
	var res struct {
		SessionID string `json:"session_id"`
	}
	out := call("exec_command", map[string]any{"command": cmd, "yield_time_ms": 0})
	if err := json.Unmarshal([]byte(out), &res); err != nil || res.SessionID == "" {
		t.Fatalf("start: %s", out)
	}
	c.SetToolApprovalMode(ToolApprovalAuto)
	if !strings.Contains(call("job_list", map[string]any{}), res.SessionID) {
		t.Fatal("switch to Auto discarded the running command")
	}
	input := call("write_stdin", map[string]any{"session_id": res.SessionID, "chars": "synthetic\n", "close_stdin": true, "yield_time_ms": 0})
	c.SetToolApprovalMode(ToolApprovalYolo)
	out = call("job_output", map[string]any{"session_id": res.SessionID, "yield_time_ms": 10000, "offset": 0})
	if !strings.Contains(input+out, "reply:synthetic") {
		t.Fatalf("lost output after switching to full access: %s / %s", input, out)
	}
	c.SetToolApprovalMode(ToolApprovalAsk)
	if strings.Contains(call("job_list", map[string]any{}), res.SessionID) {
		t.Fatal("tightening permissions retained command output")
	}
}
