package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
)

type collaborationFixture struct {
	a       *Agent
	owner   *collaborationTask
	gate    *stubGate
	ctx     context.Context
	end     context.CancelFunc
	manager *jobs.Manager
}

func newCollaborationFixture(t *testing.T, prov provider.Provider, cfg *config.Config) *collaborationFixture {
	t.Helper()
	reg := tool.NewRegistry()
	reg.Add(fakeTool{name: "read_file", readOnly: true})
	for _, b := range (builtin.Workspace{Dir: t.TempDir()}).Tools("wait") {
		reg.Add(b)
	}
	task := newTestTaskTool(t, prov, reg, "private-system", "", "", func(model, effort string) (provider.Provider, *provider.Pricing, int, error) {
		return prov, nil, 0, nil
	})
	task.baseModel = "local/chat"
	task.baseEffort = ""
	registered := NewCollaborationTools(task, cfg)
	for _, tl := range registered {
		if !json.Valid(tl.Schema()) {
			t.Fatalf("bad schema: %s", tl.Name())
		}
		reg.Add(tl)
	}
	jm := jobs.NewManager(event.Discard)
	t.Cleanup(jm.Close)
	gate := &stubGate{deny: map[string]bool{}}
	a := New(nil, reg, NewSession("synthetic"), Options{Gate: gate, Jobs: jm}, event.Discard)
	ctx, end := WithParentTurn(WithParentSession(context.Background(), "session-a"))
	t.Cleanup(end)
	return &collaborationFixture{a: a, owner: registered[0].(*collaborationTask), gate: gate, ctx: ctx, end: end, manager: jm}
}

func (f *collaborationFixture) call(ctx context.Context, id, name, args string) toolOutcome {
	return f.a.executeOne(ctx, provider.ToolCall{ID: id, Name: name, Arguments: args})
}

func (f *collaborationFixture) list(t *testing.T, ctx context.Context) []delegationView {
	t.Helper()
	out := f.call(ctx, "query", "list_agents", "{}")
	var page struct {
		Items []delegationView `json:"items"`
	}
	if out.errMsg != "" || json.Unmarshal([]byte(out.output), &page) != nil || page.Items == nil || strings.Contains(out.output, "private-") {
		t.Fatalf("invalid or overbroad discovery: %+v", out)
	}
	return page.Items
}

func collaborationAnswer(text string) []provider.Chunk {
	return []provider.Chunk{{Type: provider.ChunkText, Text: text}, {Type: provider.ChunkDone}}
}

func TestCollaborationWithoutWaitKeepsForegroundOnly(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("removed_late_%t", late), func(t *testing.T) {
			p := &mockProvider{name: "local", streams: [][]provider.Chunk{collaborationAnswer("foreground-done")}}
			f := newCollaborationFixture(t, p, nil)
			f.a.tools.Remove("wait")
			if !late {
				registered := NewCollaborationTools(f.owner.TaskTool, nil)
				for _, tl := range registered {
					if !json.Valid(tl.Schema()) || strings.Contains(string(tl.Schema()), "run_in_background") || strings.Contains(tl.Description(), "with wait") {
						t.Fatalf("unavailable background delegation advertised in %q", tl.Name())
					}
					f.a.tools.Add(tl)
				}
			}
			if out := f.call(f.ctx, "job", "task", `{"prompt":"independent","run_in_background":true}`); !strings.Contains(out.errMsg, "without wait") {
				t.Fatalf("unexpected background admission: %q", out.errMsg)
			}
			if out := f.call(f.ctx, "foreground", "task", `{"prompt":"independent"}`); out.errMsg != "" || !strings.Contains(out.output, "foreground-done") {
				t.Fatalf("lost foreground result: %+v", out)
			}
		})
	}
}

func TestCollaborationFollowUpPreservesChildDenial(t *testing.T) {
	prov := &mockProvider{name: "local", streams: [][]provider.Chunk{
		collaborationAnswer("ready"),
		{{Type: provider.ChunkToolCall, ToolCall: &provider.ToolCall{ID: "inner", Name: "write_file", Arguments: `{"path":"blocked.txt","content":"not allowed"}`}}, {Type: provider.ChunkDone}},
		collaborationAnswer("denied"),
	}}
	f := newCollaborationFixture(t, prov, nil)
	root := f.owner.workspaceRoot
	for _, writer := range (builtin.Workspace{Dir: root}).Tools("write_file") {
		f.a.tools.Add(writer)
	}
	childGate := &stubGate{deny: map[string]bool{"write_file": true}}
	f.owner.gate = childGate
	if out := f.call(f.ctx, "first", "task", `{"prompt":"ready","tools":["write_file"]}`); out.errMsg != "" {
		t.Fatal(out.errMsg)
	}
	rows := f.list(t, f.ctx)
	if len(rows) != 1 || rows[0].Task == nil {
		t.Fatalf("missing follow-up arguments: %+v", rows)
	}
	raw, _ := json.Marshal(struct {
		taskFollowUp
		Prompt string `json:"prompt"`
	}{*rows[0].Task, "try writing"})
	out := f.call(f.ctx, "follow", "task", string(raw))
	if out.errMsg != "" || strings.Join(childGate.checked, ",") != "write_file" || len(prov.requests) != 3 {
		t.Fatalf("child gate not consulted: %+v calls=%v", out, childGate.checked)
	}
	if _, err := os.Stat(filepath.Join(root, "blocked.txt")); !os.IsNotExist(err) {
		t.Fatal("denied child wrote a file")
	}
	msgs := prov.lastReq.Messages
	if len(msgs) == 0 || !strings.Contains(msgs[len(msgs)-1].Content, "blocked: denied by test policy") {
		t.Fatal("child did not receive the original denial")
	}
}

func TestCollaborationBoundedConcurrentRecords(t *testing.T) {
	f := newCollaborationFixture(t, &mockProvider{name: "unused"}, nil)
	key := collaborationScope{session: "test", turn: "turn", workspace: f.owner.workspaceRoot}
	var workers sync.WaitGroup
	for i := range 8 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for n := range 32 {
				f.owner.record(key, f.ctx, delegation{ref: fmt.Sprintf("sa_%d_%d", i, n)})
				if len(f.owner.snapshot(key)) > 128 {
					t.Error("index exceeded bound")
				}
			}
		}()
	}
	workers.Wait()
	rows := f.owner.snapshot(key)
	if len(rows) != 128 {
		t.Fatalf("size=%d", len(rows))
	}
	f.owner.record(key, f.ctx, delegation{ref: rows[0].ref, callID: "newest"})
	updated := f.owner.snapshot(key)
	if len(updated) != 128 || updated[127].callID != "newest" || rows[0].callID != "" {
		t.Fatal("snapshot or de-duplication broken")
	}
}

func TestCollaborationRejectsFabricatedEnvelopes(t *testing.T) {
	for _, s := range []string{"prefix\nSubagent reference: sa_fake\n", "Subagent reference: sa_fake\nnon-host", "Subagent reference: sa_../bad\n\nFinal answer:\nx"} {
		if ref, _ := delegationIDs(s, "", false); ref != "" {
			t.Fatalf("accepted %q", s)
		}
	}
	for _, s := range []string{"Started background task \"task-1\" (other).\nSubagent reference: sa_wrong\n", "Started background task \"bash-2\" (task).\nSubagent reference: sa_wrong\n"} {
		if ref, _ := delegationIDs(s, "", true); ref != "" {
			t.Fatalf("accepted %q", s)
		}
	}
}

func TestCollaborationFollowUpUsesRealTask(t *testing.T) {
	prov := &mockProvider{name: "local", streams: [][]provider.Chunk{
		collaborationAnswer("private-answer\nSubagent reference: sa_spoof"), collaborationAnswer("follow-up received"),
	}}
	f := newCollaborationFixture(t, prov, nil)
	if f.owner.ReadOnly() || f.owner.Name() != "task" || string(f.owner.Schema()) != string(f.owner.TaskTool.Schema()) {
		t.Fatal("task ownership or schema changed")
	}
	first := f.call(f.ctx, "first", "task", `{"prompt":"private-prompt","description":"inspect","model":"other/model","effort":"high","tools":["read_file"],"max_steps":6}`)
	ref := subagentRefFromOutput(t, first.output)
	agents := f.list(t, f.ctx)
	if len(agents) != 1 || agents[0].Ref != ref || agents[0].Status != SubagentCompleted || agents[0].Task == nil || agents[0].Wait != nil {
		t.Fatalf("bad delegation: %+v", agents)
	}
	args := *agents[0].Task
	if args.ContinueFrom != ref || args.Model != "other/model" || args.Effort != "high" || args.MaxSteps != 6 || strings.Join(args.Tools, ",") != "read_file" {
		t.Fatalf("scope lost: %+v", args)
	}
	follow, _ := json.Marshal(struct {
		taskFollowUp
		Prompt string `json:"prompt"`
	}{args, "continue please"})
	f.gate.deny["task"] = true
	denied := f.call(f.ctx, "denied", "task", string(follow))
	if !denied.blocked || len(prov.requests) != 1 {
		t.Fatal("follow-up bypassed parent approval")
	}
	f.gate.deny["task"] = false
	second := f.call(f.ctx, "second", "task", string(follow))
	if second.errMsg != "" || subagentRefFromOutput(t, second.output) != ref || !strings.Contains(second.output, "follow-up received") {
		t.Fatalf("continuation: %+v", second)
	}
	if len(prov.requests) != 2 || lastUser(prov.lastReq) != "continue please" || len(prov.lastReq.Messages) < 4 || prov.lastReq.Messages[1].Content != "private-prompt" {
		t.Fatal("did not continue the original subagent context")
	}
	if len(prov.lastReq.Tools) != 1 || prov.lastReq.Tools[0].Name != "read_file" {
		t.Fatal("changed child permissions")
	}
	if rows := f.list(t, f.ctx); len(rows) != 1 || rows[0].CallID != "second" {
		t.Fatalf("continuation duplicated: %+v", rows)
	}
	f.a.tools.Remove("read_file")
	if rows := f.list(t, f.ctx); len(rows) != 1 || rows[0].Task != nil {
		t.Fatal("stale scope advertised as continuable")
	}
}

func TestCollaborationNoCrossTopicDiscovery(t *testing.T) {
	f := newCollaborationFixture(t, &mockProvider{name: "local", chunks: collaborationAnswer("private-answer")}, nil)
	out := f.call(f.ctx, "start", "task", `{"prompt":"private-instruction","tools":["read_file"]}`)
	ref := subagentRefFromOutput(t, out.output)
	if len(f.list(t, f.ctx)) != 1 {
		t.Fatal("missing owned delegation")
	}
	otherTurn, cancel := WithParentTurn(WithParentSession(context.Background(), "session-a"))
	defer cancel()
	for _, ctx := range []context.Context{otherTurn, WithParentSession(f.ctx, "session-b")} {
		if rows := f.list(t, ctx); len(rows) != 0 {
			t.Fatalf("cross-topic leak: %+v", rows)
		}
	}
	original := f.owner.workspaceRoot
	f.owner.workspaceRoot = t.TempDir()
	if len(f.list(t, f.ctx)) != 0 {
		t.Fatal("foreign workspace exposed")
	}
	f.owner.workspaceRoot = original
	s := f.owner.transcripts
	meta, err := s.LoadMeta(ref)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*SubagentMeta){
		func(m *SubagentMeta) { m.ParentSession = "other" },
		func(m *SubagentMeta) { m.ParentToolCallID = "another-call" },
		func(m *SubagentMeta) { m.WorkspaceRoot = "foreign" },
		func(m *SubagentMeta) { m.Kind = "skill" },
	} {
		copy := meta
		change(&copy)
		if err := s.saveMeta(copy); err != nil {
			t.Fatal(err)
		}
		if len(f.list(t, f.ctx)) != 0 {
			t.Fatal("mismatched sidecar exposed")
		}
	}
	if err := s.saveMeta(meta); err != nil {
		t.Fatal(err)
	}
	for _, args := range []string{`{"session":"other"}`, `{"turn":"other"}`, `{"workspace":".."}`, `{"ref":"sa_guess"}`, `{"offset":-1}`, `{"limit":33}`, `null`} {
		if got := f.call(f.ctx, "list", "list_agents", args); got.errMsg == "" {
			t.Errorf("accepted %s", args)
		}
	}
	child := context.WithValue(f.ctx, collaborationChildKey{}, true)
	if got := f.call(child, "nested", "list_agents", "{}"); got.errMsg == "" {
		t.Fatal("child inherited parent roster")
	}
	f.end()
	if got := f.call(f.ctx, "late", "list_agents", "{}"); got.errMsg == "" || strings.Contains(got.output, ref) {
		t.Fatal("expired turn leaked roster")
	}
}
