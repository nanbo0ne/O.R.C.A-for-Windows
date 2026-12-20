package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

type historyFixture struct {
	dir, current string
	meta         agent.BranchMeta
	tool         automationHistoryTool
}

func newHistoryFixture(t *testing.T) historyFixture {
	t.Helper()
	home := isolateDesktopUserDirs(t)
	root := config.BotWorkspaceDir()
	dir := config.ProjectSessionDir(root)
	for _, path := range []string{root, dir} {
		if rel, err := filepath.Rel(home, path); err != nil || !filepath.IsLocal(rel) || rel == "." {
			t.Fatal("fixture must stay in the isolated test profile")
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	current := filepath.Join(dir, "current.jsonl")
	meta := agent.BranchMeta{
		Scope: scopeAutomation, WorkspaceRoot: root, TopicID: "synthetic-main",
		CreatedAt: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	h := historyFixture{
		dir: dir, current: current, meta: meta,
		tool: automationHistoryTool{topicID: meta.TopicID, currentPath: func() string { return current }},
	}
	meta.CreatedAt = meta.CreatedAt.Add(time.Hour)
	h.record(t, "current", meta, `{"role":"user","content":"private-current"}`)
	return h
}

func writeHistoryFixture(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (h historyFixture) record(t *testing.T, name string, meta agent.BranchMeta, body string) string {
	t.Helper()
	path := filepath.Join(h.dir, name+".jsonl")
	raw, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	writeHistoryFixture(t, agent.BranchMetaPath(path), string(raw))
	if body != "" {
		writeHistoryFixture(t, path, body)
	}
	return path
}

func TestAutomationHistoryLegacyRecordsStayScoped(t *testing.T) {
	h := newHistoryFixture(t)
	for name, mutate := range map[string]func(*agent.BranchMeta){
		"rootless":    func(m *agent.BranchMeta) { m.WorkspaceRoot = "" },
		"foreign":     func(m *agent.BranchMeta) { m.WorkspaceRoot += "-other" },
		"relative":    func(m *agent.BranchMeta) { m.WorkspaceRoot = "." },
		"traversal":   func(m *agent.BranchMeta) { m.WorkspaceRoot += "/child/.." },
		"other-topic": func(m *agent.BranchMeta) { m.TopicID = "other" },
		"blank-topic": func(m *agent.BranchMeta) { m.TopicID = "" },
		"old-global":  func(m *agent.BranchMeta) { m.Scope = "global" },
		"project":     func(m *agent.BranchMeta) { m.Scope = "project" },
		"wrong-id":    func(m *agent.BranchMeta) { m.ID = "unrelated" },
		"later":       func(m *agent.BranchMeta) { m.CreatedAt = m.CreatedAt.Add(2 * time.Hour) },
	} {
		m := h.meta
		mutate(&m)
		h.record(t, name, m, `{"role":"user","content":"private-`+name+`"}`)
	}
	ambiguous := h.record(t, "duplicate", h.meta, `{"role":"user","content":"private-duplicate"}`)
	raw, err := json.Marshal(h.meta)
	if err != nil {
		t.Fatal(err)
	}
	writeHistoryFixture(t, agent.BranchMetaPath(ambiguous), `{"workspace_root":"other",`+string(raw[1:]))
	h.record(t, "broken", h.meta, `{"role":"user","content":"private-truncated"}{`)
	h.record(t, "broken-display", h.meta, `{"role":"user","content":"private-invalid","_orca_display":{"version":1,"contextIds":[]}}`)
	h.record(t, "legacy", h.meta, `{"role":"user","content":"older"}
{"role":"system","content":"private-system"}
{"role":"tool","content":"private-tool"}
{"role":"assistant","content":"Newest For Legacy"}`)
	out, err := h.tool.Execute(t.Context(), json.RawMessage(`{}`))
	if err != nil || strings.Contains(out, "private-") || !strings.Contains(out, "older") || !strings.Contains(out, "Newest For Legacy") {
		t.Fatalf("unexpected legacy history: %s, %v", out, err)
	}
	out, err = h.tool.Execute(t.Context(), json.RawMessage(`{"query":"  legacy  ","limit":1}`))
	if err != nil || !strings.Contains(out, "Newest For Legacy") || strings.Contains(out, "older") {
		t.Fatalf("filter changed: %s, %v", out, err)
	}
}

func TestAutomationHistoryCurrentBinding(t *testing.T) {
	h := newHistoryFixture(t)
	h.record(t, "old", h.meta, `{"role":"assistant","content":"earlier"}`)
	other := h.meta
	other.WorkspaceRoot += "-other"
	foreign := h.record(t, "foreign", other, `{"role":"user","content":"foreign"}`)
	unbound := filepath.Join(h.dir, "unbound.jsonl")
	writeHistoryFixture(t, unbound, `{"role":"user","content":"unbound"}`)
	for _, path := range []string{
		"", "current.jsonl", unbound, foreign, filepath.Join(t.TempDir(), "current.jsonl"),
		filepath.Join(h.dir, "nested", "current.jsonl"), h.dir + "/child/../current.jsonl",
	} {
		tool := h.tool
		tool.currentPath = func() string { return path }
		if out, err := tool.Execute(t.Context(), nil); !errors.Is(err, errAutomationHistoryScope) || out != "" {
			t.Fatalf("accepted unbound current path: %q, %v", out, err)
		}
	}
	for _, topic := range []string{"", " ", "other", " " + h.meta.TopicID} {
		tool := h.tool
		tool.topicID = topic
		if out, err := tool.Execute(t.Context(), nil); err == nil || out != "" {
			t.Fatalf("accepted unbound topic %q: %q", topic, out)
		}
	}
	tool := h.tool
	tool.currentPath = nil
	if out, err := tool.Execute(t.Context(), nil); err == nil || out != "" {
		t.Fatalf("accepted missing current path: %q", out)
	}
	calls := 0
	tool.currentPath = func() string {
		calls++
		if calls == 1 {
			return h.current
		}
		return foreign
	}
	if out, err := tool.Execute(t.Context(), nil); err == nil || out != "" {
		t.Fatalf("released results after a conversation change: %q", out)
	}
}

func TestAutomationHistoryFirstTurnAndOldSidecar(t *testing.T) {
	h := newHistoryFixture(t)
	m := h.meta
	m.CreatedAt = m.CreatedAt.Add(2 * time.Hour)
	path := h.record(t, "new", m, "")
	h.tool.currentPath = func() string { return path }
	root, err := json.Marshal(filepath.ToSlash(h.meta.WorkspaceRoot))
	if err != nil {
		t.Fatal(err)
	}
	for name, stamp := range map[string]time.Time{"old": h.meta.CreatedAt, "newer": m.CreatedAt.Add(time.Hour)} {
		legacy := h.record(t, name, h.meta, `{"role":"user","content":"legacy plain row `+name+`"}`)
		writeHistoryFixture(t, agent.BranchMetaPath(legacy), `{"scope":"`+scopeAutomation+`","topic_id":"synthetic-main","workspace_root":`+string(root)+`,"extra":1}`)
		if err := os.Chtimes(legacy, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	out, err := h.tool.Execute(t.Context(), nil)
	if err != nil || !strings.Contains(out, "legacy plain row old") || !strings.Contains(out, "private-current") || strings.Contains(out, "newer") {
		t.Fatalf("missing valid earlier history for first turn: %s, %v", out, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("query must not create the new segment: %v", err)
	}
}

func TestAutomationHistoryRejectsLinkedRecords(t *testing.T) {
	for _, tc := range []struct {
		name    string
		link    func(string, string) error
		sidecar bool
	}{
		{"hardlink-data", os.Link, false},
		{"hardlink-meta", os.Link, true},
		{"symlink-data", os.Symlink, false},
		{"symlink-meta", os.Symlink, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHistoryFixture(t)
			h.record(t, "valid", h.meta, `{"role":"assistant","content":"expected"}`)
			source := filepath.Join(t.TempDir(), "outside")
			dest := filepath.Join(h.dir, "linked.jsonl")
			const body = `{"role":"user","content":"private-linked"}`
			if tc.sidecar {
				raw, err := json.Marshal(h.meta)
				if err != nil {
					t.Fatal(err)
				}
				writeHistoryFixture(t, source, string(raw))
				writeHistoryFixture(t, dest, body)
				dest = agent.BranchMetaPath(dest)
			} else {
				writeHistoryFixture(t, source, body)
				h.record(t, "linked", h.meta, "")
			}
			if err := tc.link(source, dest); err != nil {
				t.Skipf("test filesystem does not allow %s: %v", tc.name, err)
			}
			out, err := h.tool.Execute(t.Context(), nil)
			if err != nil || strings.Contains(out, "private-") || !strings.Contains(out, "expected") {
				t.Fatalf("unexpected history with linked file: %s, %v", out, err)
			}
		})
	}
}

func TestAutomationHistoryRejectsAmbiguousFilters(t *testing.T) {
	tool := automationHistoryTool{topicID: "synthetic-main", currentPath: func() string {
		t.Fatal("invalid or canceled query reached storage")
		return ""
	}}
	for _, arg := range []string{
		`null`, `[]`, `{}{}`, `{"query":1}`, `{"query":null}`, `{"query":"a","query":""}`,
		`{"Query":"a"}`, `{"limit":0}`, `{"limit":21}`, `{"limit":"1"}`, `{"limit":null}`,
		`{"topic_id":"other"}`, `{"workspace_root":"."}`, `{"path":"outside"}`,
	} {
		if out, err := tool.Execute(t.Context(), json.RawMessage(arg)); err == nil || out != "" {
			t.Fatalf("accepted %s", arg)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if out, err := tool.Execute(ctx, nil); !errors.Is(err, context.Canceled) || out != "" {
		t.Fatalf("canceled query: %q, %v", out, err)
	}
}

func TestAutomationHistoryRechecksSelectedRecords(t *testing.T) {
	h := newHistoryFixture(t)
	path := h.record(t, "old", h.meta, `{"role":"user","content":"old"}`)
	scope, err := h.tool.openHistory()
	if err != nil {
		t.Fatal(err)
	}
	defer scope.dir.Close()
	selectOne := func() automationSegment {
		t.Helper()
		segments, err := scope.earlierSegments(t.Context())
		if err != nil || len(segments) != 1 {
			t.Fatalf("selected %d segments: %v", len(segments), err)
		}
		return segments[0]
	}
	segment := selectOne()
	writeHistoryFixture(t, path, `{"role":"user","content":"changed after selection"}`)
	if got := scope.messages(t.Context(), segment); len(got) != 0 {
		t.Fatal("read a changed record using a stale selection")
	}
	segment = selectOne()
	meta := h.meta
	meta.WorkspaceRoot += "-other"
	h.record(t, "old", meta, "")
	if got := scope.messages(t.Context(), segment); len(got) != 0 {
		t.Fatal("read a record moved to another workspace")
	}
}
