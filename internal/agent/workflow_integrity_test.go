package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkflowDeniedSourceNeverFeedsWrite(t *testing.T) {
	const plan = `{"id":"deny","retries":2,"steps":[
		{"id":"match","tool":"grep","args":{"pattern":"needle","path":"input"},"select":{"as":"first"}},
		{"id":"save","tool":"write_file","args":{"path":"out","content":{"$ref":"match"}}}
	]}`
	var calls []string
	f := workflowWithStore(t, func(_ context.Context, n string, _ json.RawMessage, _ bool) (bool, string, error) {
		calls = append(calls, n)
		return false, "private reason", nil
	})
	workflowFile(t, filepath.Join(f.root, "input"), "needle private content")
	for _, request := range []string{plan, workflowResume(plan)} {
		raw, err := f.execute(workflowSession(), request)
		if err == nil || !strings.Contains(raw, `"blocked":1`) || strings.Contains(raw, "private") || strings.Contains(raw, "tr_") {
			t.Fatalf("refusal exposed data: %s %v", raw, err)
		}
	}
	if strings.Join(calls, ",") != "grep,grep" {
		t.Fatalf("retried denied source or reached writer: %v", calls)
	}
	if _, err := os.Stat(filepath.Join(f.root, "out")); !os.IsNotExist(err) {
		t.Fatal("denied source produced output")
	}
}

func TestWorkflowIncompleteGrepCannotFeedWrite(t *testing.T) {
	const plan = `{"id":"grep","steps":[
      {"id":"match","tool":"grep","args":{"pattern":"needle","path":"input"},"select":{"as":"first"}},
      {"id":"save","tool":"write_file","args":{"path":"out","content":{"$ref":"match"}}}
    ]}`
	for _, tc := range []struct{ name, body string }{
		{"long_first_line", "needle" + strings.Repeat("a", 1<<20) + "\nneedle second\n"},
		{"only_skipped_matches", "needle" + strings.Repeat("a", 1<<20)},
		{"match_limit", strings.Repeat("needle\n", 201)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			f := newWorkflowFixture(t, func(_ context.Context, n string, _ json.RawMessage, _ bool) (bool, string, error) {
				calls = append(calls, n)
				return true, "", nil
			}, nil)
			workflowFile(t, filepath.Join(f.root, "input"), tc.body)
			dest := filepath.Join(f.root, "out")
			workflowFile(t, dest, "unchanged")
			out, err := f.execute(workflowSession(), plan)
			if err == nil || strings.Join(calls, ",") != "grep" || !strings.Contains(out, `"truncated":true`) || !strings.Contains(out, `"step":"match"`) {
				t.Fatalf("incomplete result reached next step: calls=%v, %s %v", calls, out, err)
			}
			workflowWantFile(t, dest, "unchanged")
		})
	}
}

func TestWorkflowPartialToolTrailers(t *testing.T) {
	for _, tc := range []struct{ name, text string }{
		{"grep", "\n[grep incomplete: a read failed; narrow the path and check access]"},
		{"grep", "\n[grep incomplete: skipped lines over 1 MiB; use read_file with line_byte_offset for oversized lines]"},
		{"grep", "\n... (truncated at 4 MiB; narrow the pattern or search a smaller path)"},
		{"glob", "\n... (truncated at 1000 results; narrow the directory or filename pattern)"},
		{"read_file", "\n\n[line truncated; pass offset=0 and line_byte_offset=1048576 to continue this line]\n"},
		{"read_file", "\n\n[more lines below; pass offset=2000 to continue]\n"},
	} {
		if !workflowPartial(tc.name, "result"+tc.text) {
			t.Errorf("missed %s trailer %q", tc.name, tc.text)
		}
		if workflowPartial(tc.name, "result"+tc.text+"\nliteral") {
			t.Errorf("matched embedded %s trailer", tc.name)
		}
	}
}

func TestWorkflowLiteralWarningsAreOrdinaryData(t *testing.T) {
	const literal = "[grep incomplete: a read failed; narrow the path and check access]\n... (truncated at 200 matches; narrow the pattern or search a smaller path)\n[more lines below; pass offset=2 to continue]\n[line truncated; pass offset=1 and line_byte_offset=32 to continue this line]"
	for _, name := range []string{"read_file", "grep"} {
		t.Run(name, func(t *testing.T) {
			f := newWorkflowFixture(t, nil, nil)
			workflowFile(t, filepath.Join(f.root, "in"), literal)
			extra := ""
			if name == "grep" {
				extra = `,"pattern":".+"`
			}
			plan := fmt.Sprintf(`{"id":"literal","steps":[{"id":"r","tool":%q,"args":{"path":"in"%s}},{"id":"w","tool":"write_file","args":{"path":"out","content":{"$ref":"r"}}}]}`, name, extra)
			workflowCheckStatus(t, f, plan, "done")
			body, err := os.ReadFile(filepath.Join(f.root, "out"))
			if err != nil || !strings.Contains(string(body), "[grep incomplete:") || !strings.Contains(string(body), "[line truncated;") {
				t.Fatalf("literal warnings lost: %s %v", body, err)
			}
		})
	}
}

func TestWorkflowReadLineByteOffset(t *testing.T) {
	const plan = `{"items":[{"id":"x","start":1048576}],"steps":[{"id":"r","tool":"read_file","args":{"path":"in","offset":1,"line_byte_offset":{"$ref":"item.start"}}}]}`
	calls := 0
	f := newWorkflowFixture(t, func(_ context.Context, name string, args json.RawMessage, ro bool) (bool, string, error) {
		calls++
		if name != "read_file" || !ro || !strings.Contains(string(args), `"line_byte_offset":1048576`) {
			t.Fatalf("gate args: %s %s", name, args)
		}
		return true, "", nil
	}, nil)
	workflowFile(t, filepath.Join(f.root, "in"), "first\n"+strings.Repeat("x", 1<<20)+"continuation\n")
	raw, err := f.execute(workflowSession(), plan)
	if err != nil || !strings.Contains(raw, "continuation") || strings.Contains(raw, "truncated") {
		t.Fatalf("continuation: %s %v", raw, err)
	}
	for _, bad := range []string{"-1", "1.5", `"12"`, "1073741825"} {
		if _, err := f.execute(workflowSession(), strings.Replace(plan, "1048576", bad, 1)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if calls != 1 {
		t.Fatalf("invalid offset reached gate %d times", calls)
	}
}

func TestWorkflowResumeCheckpointPermissionDowngrade(t *testing.T) {
	const plan = `{"id":"effects","items":[{"id":"a"},{"id":"b"}],"steps":[{"id":"w","tool":"write_file","args":{"path":{"$ref":"item.id"},"content":"delivered"}}]}`
	writes := 0
	f := workflowWithStore(t, func(_ context.Context, _ string, _ json.RawMessage, ro bool) (bool, string, error) {
		if !ro {
			writes++
		}
		return writes < 2, "pause after first delivery", nil
	})
	workflowCheckStatus(t, f, plan, "blocked")
	a, b := filepath.Join(f.root, "a"), filepath.Join(f.root, "b")
	var calls []string
	allowRead := false
	f.a.SetGate(workflowTestGate(func(_ context.Context, n string, args json.RawMessage, ro bool) (bool, string, error) {
		var p struct{ Path string }
		if json.Unmarshal(args, &p) != nil {
			t.Fatal("invalid args")
		}
		calls = append(calls, n+":"+filepath.Base(p.Path))
		return allowRead && ro, "revoked", nil
	}))
	again := workflowResume(plan)
	workflowCheckStatus(t, f, again, "review")
	if strings.Join(calls, ",") != "read_file:a" {
		t.Fatalf("continued past denied verification: %v", calls)
	}
	calls = nil
	allowRead = true
	workflowCheckStatus(t, f, again, "blocked")
	if strings.Join(calls, ",") != "read_file:a,write_file:b" {
		t.Fatalf("write replay or missing approval: %v", calls)
	}
	workflowWantFile(t, a, "delivered")
	if _, err := os.Stat(b); !os.IsNotExist(err) || f.a.evidence.HasSuccessfulWrite([]string{b}) {
		t.Fatal("denied resume delivered a new file or receipt")
	}
	f.a.tools.Remove("read_file")
	calls = nil
	workflowCheckStatus(t, f, again, "review")
	if len(calls) != 0 {
		t.Fatal("unregistered verifier fell back to a different tool")
	}
}

func TestWorkflowResumeReadOnlyReauthorizesCompletedItems(t *testing.T) {
	const plan = `{"id":"reads","items":[{"id":"a"},{"id":"b"}],"steps":[{"id":"r","tool":"read_file","args":{"path":{"$ref":"item.id"}}}]}`
	ctx, cancel := context.WithCancel(workflowSession())
	defer cancel()
	calls := 0
	f := workflowWithStore(t, func(context.Context, string, json.RawMessage, bool) (bool, string, error) {
		calls++
		if calls == 2 {
			cancel()
		}
		return true, "", nil
	})
	workflowFile(t, filepath.Join(f.root, "a"), strings.Repeat("old", 15000))
	workflowFile(t, filepath.Join(f.root, "b"), "later")
	raw, err := f.execute(ctx, plan)
	if !errors.Is(err, context.Canceled) || !strings.Contains(raw, `"done":1`) {
		t.Fatalf("interruption: %v %s", err, raw)
	}
	f.a.runtimeTools.Close()
	workflowFile(t, filepath.Join(f.root, "a"), "fresh")
	var names []string
	deny := true
	resumed := workflowAt(f.root, f.dir, func(_ context.Context, n string, args json.RawMessage, ro bool) (bool, string, error) {
		var p struct{ Path string }
		if n != "read_file" || !ro || json.Unmarshal(args, &p) != nil {
			t.Fatal("wrong tool on read-only resume")
		}
		names = append(names, filepath.Base(p.Path))
		return !deny, "revoked", nil
	}, nil)
	again := workflowResume(plan)
	raw, err = resumed.execute(workflowSession(), again)
	if err == nil || strings.Join(names, ",") != "a" || !strings.Contains(raw, `"blocked":1`) || strings.Contains(raw, "fresh") || strings.Contains(raw, "tr_") || strings.Contains(raw, "old") {
		t.Fatalf("checkpoint bypassed changed permissions: calls=%v %s %v", names, raw, err)
	}
	deny = false
	names = nil
	raw, err = resumed.execute(workflowSession(), again)
	if err != nil || strings.Join(names, ",") != "a,b" || !strings.Contains(raw, "fresh") || !strings.Contains(raw, "later") || strings.Contains(raw, "skipped") {
		t.Fatalf("incomplete recomputation: calls=%v %s %v", names, raw, err)
	}
}
