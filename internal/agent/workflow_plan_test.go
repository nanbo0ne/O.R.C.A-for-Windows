package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

const workflowReadPlan = `{"steps":[{"id":"r","tool":"ls","args":{}}]}`

func TestWorkflowRequiresHostAuthority(t *testing.T) {
	f := newWorkflowFixture(t, nil, nil)
	if f.w.ReadOnly() || !json.Valid(f.w.Schema()) {
		t.Fatal("workflow must expose a valid writer schema")
	}
	if _, err := f.w.Execute(workflowSession(), []byte(workflowReadPlan)); err == nil {
		t.Fatal("standalone workflow accepted")
	}
	if _, err := f.w.Execute(f.a.WithWorkflowContext(workflowSession()), []byte(workflowReadPlan)); err == nil {
		t.Fatal("call context not required")
	}
	sub := New(nil, FilterRegistry(f.a.tools, nil), NewSession("sub"), Options{Gate: f.a.gate}, nil)
	ctx := withCallContext(workflowSession(), "sub-call", sub.sink, nil)
	if _, err := f.w.Execute(sub.WithWorkflowContext(ctx), []byte(workflowReadPlan)); err == nil {
		t.Fatal("subagent inherited workflow authority")
	}
	f.a.SetPlanMode(true)
	if _, err := f.execute(workflowSession(), workflowReadPlan); err == nil {
		t.Fatal("plan mode permitted workflow")
	}
	f.a.SetPlanMode(false)
	if _, err := f.execute(context.Background(), workflowEditPlan); err == nil {
		t.Fatal("persisted write accepted without a session")
	}
	f.a.SetGate(nil)
	if _, err := f.execute(workflowSession(), workflowReadPlan); err == nil {
		t.Fatal("missing gate accepted")
	}
}

type workflowImposter struct{ tool.Tool }

func TestWorkflowRegistryChangeAndPause(t *testing.T) {
	f := newWorkflowFixture(t, func(context.Context, string, json.RawMessage, bool) (bool, string, error) {
		t.Fatal("tool ran after registry replacement")
		return false, "", nil
	}, nil)
	f.a.SetPauseWait(func(ctx context.Context) error {
		original, _ := f.a.tools.Get("ls")
		f.a.tools.Add(workflowImposter{original})
		return nil
	})
	out, err := f.execute(workflowSession(), workflowReadPlan)
	if err == nil || !strings.Contains(out, `"status":"blocked"`) {
		t.Fatalf("replacement accepted: %q %v", out, err)
	}
	ctx := context.WithValue(workflowSession(), workflowChildKey{}, workflowStep{Tool: "ls", readOnly: true})
	if _, ok := f.a.ToolForCall(ctx, "ls"); ok {
		t.Fatal("replaced child tool accepted")
	}
	if _, ok := f.a.ToolForCall(ctx, "read_file"); ok {
		t.Fatal("different child tool accepted")
	}
	if _, ok := f.a.ToolForCall(workflowSession(), "ls"); !ok {
		t.Fatal("ordinary lookup changed")
	}
}

func TestWorkflowIncompleteReadNeverWritten(t *testing.T) {
	for _, test := range []struct{ name, src, extra string }{
		{"pagination", "one\ntwo", `,"limit":1`},
		{"agent_truncation", strings.Repeat("x", maxToolOutputBytes+1), ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newWorkflowFixture(t, nil, nil)
			workflowFile(t, filepath.Join(f.root, "input"), test.src)
			dest := filepath.Join(f.root, "result")
			workflowFile(t, dest, "unchanged")
			in := `{"id":"partial","steps":[{"id":"read","tool":"read_file","args":{"path":"input"` + test.extra + `}},{"id":"write","tool":"write_file","args":{"path":"result","content":{"$ref":"read"}}}]}`
			out, err := f.execute(workflowSession(), in)
			if err == nil || !strings.Contains(out, `"truncated":true`) || f.a.evidence.HasSuccessfulWrite([]string{dest}) {
				t.Fatalf("partial result written: %s %v", out, err)
			}
			workflowWantFile(t, dest, "unchanged")
		})
	}
}

func TestWorkflowOrderedResultsAndNoMatches(t *testing.T) {
	f := newWorkflowFixture(t, nil, nil)
	workflowFile(t, filepath.Join(f.root, "data.txt"), "one\ntwo\nthree")
	in := `{"steps":[
        {"id":"path","tool":"glob","args":{"pattern":"*.txt"},"select":{"as":"first"}},
        {"id":"missing","tool":"grep","args":{"pattern":"missing","path":{"$ref":"path"}},"select":{"as":"count"}},
        {"id":"lines","tool":"read_file","args":{"path":{"$ref":"path"},"offset":{"$ref":"missing"}},"select":{"limit":2,"as":"count"}}
    ],"return":["missing","lines"]}`
	out, err := f.execute(workflowSession(), in)
	if err != nil || !strings.Contains(out, `"missing":0`) || !strings.Contains(out, `"lines":2`) || strings.Contains(out, "data.txt") {
		t.Fatalf("%q %v", out, err)
	}
}

func TestWorkflowRejectsForbiddenAndReplacedToolsBeforeDispatch(t *testing.T) {
	f := newWorkflowFixture(t, func(context.Context, string, json.RawMessage, bool) (bool, string, error) {
		t.Fatal("invalid plan dispatched a tool")
		return false, "", nil
	}, nil)
	for _, name := range []string{"workflow", "task", "ask", "bash", "web_fetch", "mcp__server__run", "todo_write", "complete_step", "remember", "read_skill", "browser", "host_command", "run_skill", "unknown"} {
		in := fmt.Sprintf(`{"id":"blocked","steps":[{"id":"w","tool":"write_file","args":{"path":"marker","content":"bad"}},{"id":"x","tool":%q,"args":{}}]}`, name)
		if _, err := f.execute(workflowSession(), in); err == nil {
			t.Errorf("accepted %q", name)
		}
	}
	original, _ := f.a.tools.Get("ls")
	f.a.tools.Remove("ls")
	if _, err := f.execute(workflowSession(), workflowReadPlan); err == nil {
		t.Fatal("missing ls exposed")
	}
	f.a.tools.Add(workflowImposter{original})
	if _, err := f.execute(workflowSession(), workflowReadPlan); err == nil {
		t.Fatal("plugin impersonated ls")
	}
	if _, err := os.Stat(filepath.Join(f.root, "marker")); !os.IsNotExist(err) {
		t.Fatal("preflight was not atomic")
	}
}

func TestWorkflowLimitsAndInputValidation(t *testing.T) {
	f := newWorkflowFixture(t, nil, nil)
	bad := []string{
		"{}", workflowReadPlan + workflowReadPlan,
		`{"steps":[]}`, `{"steps":null}`, `{"steps":[],"steps":[{"id":"a","tool":"ls","args":{}}]}`,
		`{"steps":[{"id":"a","tool":"ls","args":{"path":"x","Path":"y"}}]}`,
		`{"steps":[{"id":"s","tool":"ls","args":{"path":{"$ref":"late"}}},{"id":"late","tool":"ls","args":{}}]}`,
		`{"steps":[{"id":"a","tool":"ls","args":{}},{"id":"a","tool":"ls","args":{}}]}`,
		`{"steps":[{"id":"a","tool":"ls","args":{"path":{"$ref":"item.missing"}}}]}`,
		`{"steps":[{"id":"a","tool":"ls","args":{"path":{"$ref":"item.id","eval":"x"}}}]}`,
		`{"steps":[{"id":"a","tool":"write_file","args":{"path":"x","content":"unsafe"}}]}`,
		`{"id":"empty","steps":[{"id":"a","tool":"write_file","args":{"path":"x"}}]}`,
		`{"id":"empty","steps":[{"id":"a","tool":"multi_edit","args":{"path":"x","edits":[{"old_string":"z"}]}}]}`,
		`{"id":"no","steps":[{"id":"a","tool":"write_file","args":{"path":"x","content":"text"}},{"id":"b","tool":"ls","args":{"path":{"$ref":"a"}}}]}`,
		strings.Repeat(" ", workflowMaxInput) + workflowReadPlan,
		strings.Replace(workflowEditPlan, `"id":"batch"`, `"id":"batch","parallel":2`, 1),
	}
	for _, field := range []string{`"id":"../file"`, `"id":"x:y"`, `"manifest":"a.json"`, `"items":"entries.json"`, `"items":[]`, `"items":[{"id":"a"},{"id":"a"}]`, `"resume":true`, `"parallel":5`, `"parallel":0`, `"retries":3`, `"return":["other"]`, `"script":"x"`} {
		bad = append(bad, "{"+field+","+workflowReadPlan[1:])
	}
	for i, raw := range bad {
		if _, err := f.w.parse([]byte(raw)); err == nil {
			t.Errorf("invalid plan %d accepted", i)
		}
	}
	for _, path := range []string{"../escape", "x:stream", "../a/../b", "file.", "folder /file", ".git/config", ".env", ".ssh/key", "//host/share/test", filepath.Join(f.dir, "foreign")} {
		if _, err := f.w.workspacePath(path, false); err == nil {
			t.Errorf("unsafe path accepted: %s", path)
		}
	}
}

func TestWorkflowResultStaysParseable(t *testing.T) {
	rows := make([]workflowItemResult, 128)
	for i := range rows {
		rows[i] = workflowItemResult{ID: fmt.Sprintf("%064d", i), Step: strings.Repeat("a", 64), Status: "failed", Error: strings.Repeat("<", maxToolOutputBytes)}
	}
	out := workflowResult(rows)
	if len(out) >= maxToolOutputBytes || !json.Valid([]byte(out)) || !strings.Contains(out, `"omitted":128`) || !strings.Contains(out, rows[127].ID) {
		t.Fatalf("invalid bounded report, size=%d", len(out))
	}
}
