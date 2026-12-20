package agent

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func TestRuntimeBatchDoesNotPublishEvictedReferences(t *testing.T) {
	reg := tool.NewRegistry()
	large := strings.Repeat("x", 3584<<10)
	var calls []provider.ToolCall
	for i := range 5 {
		name := fmt.Sprintf("fixture_%d", i)
		reg.Add(runtimeFixtureTool{name: name, raw: large})
		calls = append(calls, provider.ToolCall{ID: name, Name: name, Arguments: "{}"})
	}
	rt := NewRuntimeTools(reg)
	defer rt.Close()
	a := New(nil, reg, NewSession(""), Options{RuntimeTools: rt}, event.Discard)
	results, outcomes := a.executeBatchOutcomes(t.Context(), calls)
	live := rt.store().LiveRefs()
	if len(live) != 4 {
		t.Fatalf("expected 4 of 5 large outputs to fit, got %d", len(live))
	}
	for i, o := range outcomes {
		if o.errMsg != "" || len(o.refs) != 1 || o.output != results[i] {
			t.Fatalf("output %d not tracked: err=%s refs=%v", i, o.errMsg, o.refs)
		}
		ref := o.refs[0]
		if strings.Contains(results[i], ref) != live[ref] || strings.Contains(results[i], "do not repeat side effects") == live[ref] {
			t.Fatalf("mislabeled ref in result %d", i)
		}
	}
}

func TestRuntimeDiskResumeExpiresOnlyOnModelWire(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Add(runtimeFixtureTool{name: "output_fixture", raw: strings.Repeat("fixture ", 24000)})
	rt := NewRuntimeTools(reg)
	defer rt.Close()
	p := testutil.NewMock("synthetic",
		testutil.Turn{ToolCalls: []provider.ToolCall{{Name: "output_fixture", ID: "large", Arguments: "{}"}}},
		testutil.Turn{Text: "First result"},
		testutil.Turn{Text: "Continued after opening saved session"})
	a := New(p, reg, NewSession(""), Options{RuntimeTools: rt}, event.Discard)
	if err := a.Run(workflowSession(), "start"); err != nil {
		t.Fatal(err)
	}
	find := func(msgs []provider.Message) provider.Message {
		t.Helper()
		for _, m := range msgs {
			if m.Role == provider.RoleTool && m.ToolCallID == "large" {
				return m
			}
		}
		t.Fatal("missing tool message")
		return provider.Message{}
	}
	file := filepath.Join(t.TempDir(), "synthetic.jsonl")
	if err := a.Session().Save(file); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadSession(file)
	if err != nil {
		t.Fatal(err)
	}
	saved := find(loaded.Snapshot())
	if len(saved.ToolResultRefs) != 1 || !strings.Contains(saved.Content, saved.ToolResultRefs[0]) {
		t.Fatal("saved record has no matching handle")
	}
	a.SetSession(loaded)
	if err := a.Run(workflowSession(), "continue"); err != nil {
		t.Fatal(err)
	}
	req := p.Requests()
	if len(req) != 3 {
		t.Fatalf("unexpected requests: %d", len(req))
	}
	first, next := find(req[1].Messages), find(req[2].Messages)
	if len(first.ToolResultRefs) != 0 || len(next.ToolResultRefs) != 0 || first.Content != saved.Content ||
		strings.Contains(next.Content, saved.ToolResultRefs[0]) || !strings.Contains(next.Content, "expired: do not repeat side effects") {
		t.Fatal("model received local metadata or a stale handle")
	}
	if original := find(a.Session().Snapshot()); original.Content != saved.Content || len(original.ToolResultRefs) != 1 {
		t.Fatal("rewrote saved transcript")
	}
}

func TestRuntimeResumeMarksExpiredHandlesOnRequestCopyOnly(t *testing.T) {
	reg := tool.NewRegistry()
	rt := NewRuntimeTools(reg)
	defer rt.Close()
	a := New(nil, reg, NewSession(""), Options{RuntimeTools: rt}, event.Discard)
	ref, ok := rt.store().Retain("a synthetic report page")
	if !ok {
		t.Fatal("retain")
	}
	body := fmt.Sprintf(`{"reports":[{"read_tool_result":{"ref":%q,"offset":0}}]}`, ref)
	data, err := json.Marshal([]provider.Message{
		{Role: provider.RoleTool, Name: "workflow", Content: body, ToolResultRefs: publishedRefs(rt.store(), body)},
		{Role: provider.RoleTool, Name: "read_file", Content: body},
		{Role: provider.RoleUser, Content: body, ToolResultRefs: []string{ref}},
		{Role: provider.RoleTool, Content: body, ToolResultRefs: []string{"", "reports", "tr_bad"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var saved []provider.Message
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if got := a.withCurrentResultRefs(saved); got[0].Content != body {
		t.Fatal("live result changed")
	}
	a.ResetToolState()
	got := a.withCurrentResultRefs(saved)
	if got[0].Content == body || !json.Valid([]byte(got[0].Content)) || strings.Contains(got[0].Content, ref) || saved[0].Content != body {
		t.Fatal("invalid history replay")
	}
	for _, m := range got[1:] {
		if m.Content != body {
			t.Fatal("untrusted or unrelated content rewritten")
		}
	}
}
