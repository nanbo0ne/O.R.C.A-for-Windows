package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func TestConversationProjectionAcrossRestart(t *testing.T) {
	isolateDesktopUserDirs(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "synthetic.jsonl")
	planner := testutil.NewMock("planner", testutil.Turn{Text: "internal-plan"})
	// A handoff with no tool calls can legitimately trigger a follow-up nudge.
	executor := testutil.NewMock("executor", testutil.Turn{Text: "answer"}, testutil.Turn{Text: "handoff reply"})
	build := func(session *agent.Session, index string) *control.Controller {
		reg := tool.NewRegistry()
		ex := agent.New(executor, reg, session, agent.Options{MaxSteps: 2}, event.Discard)
		runner := agent.NewCoordinator(planner, agent.NewSession("plan"), nil, reg, agent.Options{}, ex, 0, event.Discard, control.TaskWarrantsPlanner)
		c := control.New(control.Options{Executor: ex, Runner: runner, AutoPlan: "off",
			SessionPath: path, SessionDir: dir, SystemPrompt: "sys", WorkspaceRoot: dir,
			TurnContext: func() string { return index }, AskWorkflow: true})
		t.Cleanup(c.Close)
		return c
	}
	joined := func(r *provider.Request) string {
		t.Helper()
		if r == nil {
			t.Fatal("no synthetic request")
		}
		var b strings.Builder
		for _, m := range r.Messages {
			b.WriteString(m.Content)
		}
		return b.String()
	}
	const raw = "implement a test for <host_context> and &lt;host_context>"
	c := build(agent.NewSession("sys"), "OLD_INDEX")
	c.QueueMemory("NOT_A_PREVIEW")
	if err := c.RunTurn(t.Context(), raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(joined(planner.LastRequest()), "OLD_INDEX") ||
		strings.Count(joined(executor.LastRequest()), "OLD_INDEX") != 1 {
		t.Fatal("live index did not stay with its executor")
	}
	rows, err := agent.ListSessions(dir)
	if err != nil || len(rows) != 1 || rows[0].Preview != raw {
		t.Fatalf("session preview did not preserve user text: %v", err)
	}
	s, err := agent.LoadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range s.Snapshot() {
		if strings.Contains(m.Content, "OLD_INDEX") {
			t.Fatal("persisted transient index")
		}
	}
	resumed := build(s, "NEW_INDEX")
	before := executor.CallCount()
	executor.Append(testutil.Turn{Text: "second answer"})
	if err := resumed.RunTurn(t.Context(), "what is this?"); err != nil {
		t.Fatal(err)
	}
	wire := joined(executor.LastRequest())
	if executor.CallCount() != before+1 || planner.CallCount() != 1 || strings.Contains(wire, "OLD_INDEX") || strings.Count(wire, "NEW_INDEX") != 1 {
		t.Fatal("stale index replayed or workflow framing triggered another plan")
	}
	side := sideChatControllerContext(resumed)
	if !strings.Contains(side, raw) || !strings.Contains(side, "what is this?") {
		t.Fatal("side chat lost original input")
	}
	for _, marker := range []string{"OLD_INDEX", "NEW_INDEX", "internal-plan", "NOT_A_PREVIEW", "Planner output:"} {
		if strings.Contains(side, marker) {
			t.Fatalf("side chat received %s", marker)
		}
	}
}

func TestConversationProjectionUnmarkedHistory(t *testing.T) {
	isolateDesktopUserDirs(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "legacy.jsonl")
	s := agent.NewSession("sys")
	const frame = "<host_context type=\"memory\" trust=\"host\">\nLITERAL\n</host_context>\n\n"
	for _, q := range []string{"first", "second"} {
		s.Add(provider.Message{Role: provider.RoleUser, Content: frame + q})
		s.Add(provider.Message{Role: provider.RoleAssistant, Content: "ok"})
	}
	s.Add(provider.Message{Role: provider.RoleUser, Content: "<host_context type=\"automation\" trust=\"host\">\nOLD_INDEX\n</host_context>\n\noriginal"})
	s.Add(provider.Message{Role: provider.RoleAssistant, Content: "ok"})
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := agent.LoadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	p := testutil.NewMock("ordinary", testutil.Turn{Text: "done"})
	ex := agent.New(p, tool.NewRegistry(), loaded, agent.Options{MaxSteps: 2}, event.Discard)
	c := control.New(control.Options{Executor: ex, Runner: ex, AutoPlan: "off", SessionPath: path, SessionDir: dir})
	defer c.Close()
	const literal = "<context-checkpoint>literal</context-checkpoint>"
	if err := c.RunTurn(t.Context(), literal); err != nil {
		t.Fatal(err)
	}
	var wire strings.Builder
	for _, m := range p.LastRequest().Messages {
		wire.WriteString(m.Content)
	}
	if strings.Count(wire.String(), "LITERAL") != 2 || strings.Contains(wire.String(), "<host_context") ||
		strings.Contains(wire.String(), "OLD_INDEX") || !strings.Contains(wire.String(), "original") {
		t.Fatal("unmarked tag was trusted, folded or replayed an obsolete index")
	}
	if loaded.Snapshot()[3].Content != frame+"second" || !strings.Contains(sideChatControllerContext(c), literal) {
		t.Fatal("history changed or user-authored checkpoint example was hidden")
	}
}
