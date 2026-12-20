package agent

import (
	"context"
	"encoding/json"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"path/filepath"
	"testing"
)

func TestGoalCheckpointsBatchResumeAndRewind(t *testing.T) {
	reg := tool.NewRegistry()
	rt := NewRuntimeTools(reg)
	defer rt.Close()
	p := testutil.NewMock("mock",
		testutil.Turn{ToolCalls: []provider.ToolCall{
			{Name: "create_goal", ID: "start", Arguments: `{"objective":"Verify two samples"}`},
			{Name: "get_goal", ID: "check", Arguments: "{}"},
			{Name: "update_goal", ID: "mark", Arguments: `{"revision":1,"status":"blocked","progress":"One pending"}`},
			{Name: "update_goal", ID: "stale", Arguments: `{"revision":1,"status":"completed","progress":"conflict"}`},
			{Name: "get_goal", ID: "check2", Arguments: "{}"},
		}},
		testutil.Turn{ToolCalls: []provider.ToolCall{
			{Name: "update_goal", ID: "finish", Arguments: `{"revision":2,"status":"completed","progress":"Verified two"}`},
		}},
		testutil.Turn{Text: "done"})
	s := NewSession("")
	a := New(p, reg, s, Options{RuntimeTools: rt}, event.Discard)
	if err := a.Run(workflowSession(), "Track a task."); err != nil {
		t.Fatal(err)
	}
	var boundary int
	got := map[string]goalCheckpoint{}
	for i, m := range s.Snapshot() {
		if m.Role == provider.RoleAssistant && len(m.ToolCalls) == 1 {
			boundary = i
		}
		if m.Role != provider.RoleTool {
			continue
		}
		var g goalCheckpoint
		if json.Unmarshal([]byte(m.Content), &g) == nil {
			got[m.ToolCallID] = g
		}
	}
	if len(got) != 5 || got["start"] != got["check"] || got["mark"] != got["check2"] || got["check2"].Status != "blocked" || got["finish"].Revision != 3 {
		t.Fatalf("unexpected receipts: %+v", got)
	}
	if before := s.ClonePrefix(boundary).latestGoal(); before != got["mark"] {
		t.Fatalf("rewind: %+v", before)
	}
	s.AddToolResult(provider.Message{Role: provider.RoleTool, Name: "read_file", ToolCallID: "sample", Content: `{"objective":"not trusted","status":"running","revision":4}`}, "done", "")
	s.RewriteContext([]provider.Message{{Role: provider.RoleUser, Content: "Compacted"}}, &DisplayEntry{Kind: "compaction"})
	path := filepath.Join(t.TempDir(), "checkpoint.jsonl")
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	restored, err := LoadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	if after := restored.latestGoal(); after != got["finish"] {
		t.Fatalf("resume: %+v", after)
	}
	a.SetSession(NewSession(""))
	if a.Session().latestGoal().Status != "none" {
		t.Fatal("checkpoint crossed sessions")
	}
}

func TestGoalCannotScheduleOrGrant(t *testing.T) {
	c := []provider.ToolCall{{Name: "create_goal"}}
	ctx := withGoalBatch(context.Background(), NewSession(""), c)
	for _, arg := range []string{`{"objective":"demo","schedule":"daily"}`, `{"objective":"demo","approve":true}`, `{"objective":" "}`} {
		if _, err := goalTool("create_goal").Execute(ctx, []byte(arg)); err == nil {
			t.Fatal("unexpected goal argument accepted")
		}
	}
	if _, err := goalTool("get_goal").Execute(context.Background(), []byte("{}")); err == nil {
		t.Fatal("unbound access")
	}
}
