package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
)

func TestRuntimeChildApproval(t *testing.T) {
	for _, change := range []string{"deny", "revoke", "approve"} {
		t.Run(change, func(t *testing.T) {
			root := t.TempDir()
			reg := tool.NewRegistry()
			ws := builtin.Workspace{Dir: root, WriteRoots: []string{root}}
			for _, op := range ws.Tools("write_file") {
				reg.Add(op)
			}
			rt := NewRuntimeTools(reg)
			defer rt.Close()
			p := testutil.NewMock("child",
				testutil.Turn{ToolCalls: []provider.ToolCall{{Name: "write_file", ID: "write", Arguments: `{"path":"child.txt","content":"fixture"}`}}},
				testutil.Turn{Text: "result"})
			reg.Add(newTestTaskTool(t, p, reg, "test", "", "", nil))
			var a *Agent
			checked := 0
			gate := workflowTestGate(func(_ context.Context, name string, _ json.RawMessage, _ bool) (bool, string, error) {
				if name == "write_file" {
					checked++
					if change == "revoke" {
						a.SetPlanMode(true)
					}
					return change != "deny", "user declined", nil
				}
				return true, "", nil
			})
			a = New(nil, reg, NewSession(""), Options{Gate: gate, RuntimeTools: rt}, event.Discard)
			outcome := a.executeOne(workflowSession(), provider.ToolCall{Name: "task", ID: "delegate", Arguments: `{"prompt":"write fixture","tools":["write_file"]}`})
			if checked != 1 {
				t.Fatalf("child did not ask exactly once (%d): %s", checked, outcome.errMsg)
			}
			b, err := os.ReadFile(filepath.Join(root, "child.txt"))
			if change == "approve" {
				if err != nil || string(b) != "fixture" {
					t.Fatalf("approved file: %q, %v", b, err)
				}
			} else if !os.IsNotExist(err) {
				t.Fatal("an unapproved child changed the workspace")
			}
		})
	}
}

type childReadback struct {
	provider.Provider
	ref      string
	readback bool
}

func (p *childReadback) Stream(ctx context.Context, r provider.Request) (<-chan provider.Chunk, error) {
	var turn testutil.Turn
	switch last := r.Messages[len(r.Messages)-1]; last.Role {
	case provider.RoleUser:
		turn.ToolCalls = []provider.ToolCall{{ID: "big", Name: "large", Arguments: "{}"}}
	case provider.RoleTool:
		if last.ToolCallID == "big" {
			p.ref = regexp.MustCompile("tr_[a-f0-9]{32}").FindString(last.Content)
			turn.ToolCalls = []provider.ToolCall{{Name: "read_tool_result", ID: "search", Arguments: fmt.Sprintf(`{"ref":%q,"search":"middle-marker","limit":20}`, p.ref)}}
		} else {
			p.readback = strings.Contains(last.Content, "middle-marker")
			turn.Text = "verified"
		}
	}
	return testutil.NewMock("child", turn).Stream(ctx, r)
}

func TestRuntimeChildReferenceIsPrivate(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Add(runtimeFixtureTool{name: "large", raw: strings.Repeat("a", 24000) + "middle-marker" + strings.Repeat("z", 24000)})
	rt := NewRuntimeTools(reg)
	defer rt.Close()
	p := &childReadback{Provider: testutil.NewMock("child")}
	reg.Add(newTestTaskTool(t, p, reg, "test", "", "", nil))
	a := New(nil, reg, NewSession(""), Options{RuntimeTools: rt}, event.Discard)
	out := a.executeOne(workflowSession(), provider.ToolCall{Name: "task", ID: "delegate", Arguments: `{"prompt":"verify","tools":["large"]}`})
	if out.errMsg != "" || p.ref == "" || !p.readback {
		t.Fatalf("child readback failed: %s", out.errMsg)
	}
	read := a.executeOne(workflowSession(), provider.ToolCall{Name: "read_tool_result", ID: "outside", Arguments: fmt.Sprintf(`{"ref":%q}`, p.ref)})
	if read.errMsg == "" {
		t.Fatal("child reference leaked to parent")
	}
}
