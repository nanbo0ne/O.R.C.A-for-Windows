package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
)

func TestRuntimeInteractiveCommandEvidence(t *testing.T) {
	root := t.TempDir()
	reg := tool.NewRegistry()
	commands := builtin.NewCommandSessions(builtin.Workspace{Dir: root, WriteRoots: []string{root}, BashTimeout: 30 * time.Second}, nil)
	defer commands.Close()
	for _, op := range commands.Tools(ParentSession) {
		reg.Add(op)
	}
	step, ok := tool.LookupBuiltin("complete_step")
	if !ok {
		t.Fatal("missing complete_step")
	}
	reg.Add(step)
	rt := NewRuntimeTools(reg)
	defer rt.Close()
	a := New(nil, reg, NewSession(""), Options{RuntimeTools: rt}, event.Discard)
	ctx, cancel := context.WithTimeout(workflowSession(), 30*time.Second)
	defer cancel()
	cmd := "read line && printf '%040000d%s' 0 \"$line\""
	if runtime.GOOS == "windows" {
		cmd = "$line=[Console]::ReadLine(); [Console]::Write(('0'*40000)+$line)"
	}
	seq := 0
	execute := func(name string, args map[string]any) toolOutcome {
		t.Helper()
		seq++
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		return a.executeOne(ctx, provider.ToolCall{ID: fmt.Sprint(seq), Name: name, Arguments: string(raw)})
	}
	claim := func() toolOutcome {
		return execute("complete_step", map[string]any{"step": "check command", "result": "done", "evidence": []map[string]string{{"kind": "verification", "command": cmd, "summary": "ran"}}})
	}
	type result struct {
		Status, Output string
		Sequence       int
		ID             string `json:"session_id"`
		More           bool   `json:"has_more"`
		Offset         int    `json:"offset"`
		NextOffset     int    `json:"next_offset"`
		Archive        *struct {
			Ref   string
			From  int `json:"from_offset"`
			Bytes int
		}
	}
	want := strings.Repeat("0", 40000) + "verified"
	var output strings.Builder
	pages := 0
	page := func(name string, args map[string]any) result {
		t.Helper()
		got := execute(name, args)
		var r result
		pages++
		if got.errMsg != "" || json.Unmarshal([]byte(got.output), &r) != nil || r.ID == "" || r.Sequence != pages {
			t.Fatalf("%s page %d: %.250s (%s)", name, pages, got.output, got.errMsg)
		}
		if r.Offset != output.Len() {
			t.Fatalf("%s offset=%d, consumed=%d", name, r.Offset, output.Len())
		}
		// The process can exit between polls. An archived tail replaces the
		// inline page with a preview; recover it through the same tool permit.
		if arc := r.Archive; arc != nil {
			if arc.From != r.Offset || arc.Bytes <= 0 || arc.Bytes != len(want)-r.Offset || len(got.refs) != 1 || got.refs[0] != arc.Ref {
				t.Fatalf("bad command archive: %+v", arc)
			}
			for pos := 0; pos < arc.Bytes; {
				read := execute("read_tool_result", map[string]any{"ref": arc.Ref, "offset": pos})
				var part struct {
					Text         string
					Next         int `json:"next_offset"`
					EOF, Partial bool
				}
				if read.errMsg != "" || json.Unmarshal([]byte(read.output), &part) != nil || part.Partial || len(part.Text) == 0 ||
					part.Next != pos+len(part.Text) || part.Next > arc.Bytes || part.EOF != (part.Next == arc.Bytes) {
					t.Fatalf("bad archived page at %d: %.200s (%s)", pos, read.output, read.errMsg)
				}
				output.WriteString(part.Text)
				pos = part.Next
			}
		} else {
			output.WriteString(r.Output)
		}
		if r.NextOffset != output.Len() {
			t.Fatalf("%s next_offset=%d, consumed=%d", name, r.NextOffset, output.Len())
		}
		return r
	}
	r := page("exec_command", map[string]any{"command": cmd, "yield_time_ms": 0})
	if r.Status != "running" || claim().errMsg == "" {
		t.Fatal("premature proof before stdin")
	}
	id := r.ID
	r = page("write_stdin", map[string]any{"session_id": id, "chars": "verified\n", "close_stdin": true, "yield_time_ms": 0})
	for r.Status == "running" || r.More {
		if r.ID != id || pages > 32 {
			t.Fatalf("unexpected poll %.150s after %d pages", r.ID, pages)
		}
		r = page("job_output", map[string]any{"session_id": id, "yield_time_ms": 2000})
	}
	if r.Status != "completed" || output.String() != want {
		t.Fatalf("status=%s output bytes=%d", r.Status, output.Len())
	}
	if got := claim(); got.errMsg != "" || !strings.Contains(got.output, "host-verified 1") {
		t.Fatalf("missing host proof: %+v", got)
	}
}

func TestRuntimePermitTransitions(t *testing.T) {
	for _, mode := range []string{"allow", "deny", "session", "plan", "repeat"} {
		t.Run(mode, func(t *testing.T) {
			reg := tool.NewRegistry()
			rt := NewRuntimeTools(reg)
			defer rt.Close()
			reg.Add(runtimeFixtureTool{name: "probe", raw: "executed"})
			a := New(nil, reg, NewSession(""), Options{RuntimeTools: rt}, event.Discard)
			checks := 0
			next := workflowTestGate(func(context.Context, string, json.RawMessage, bool) (bool, string, error) {
				checks++
				if mode == "repeat" {
					a.SetGate(nil)
				}
				return mode != "deny", "second policy", nil
			})
			a.SetGate(workflowTestGate(func(context.Context, string, json.RawMessage, bool) (bool, string, error) {
				switch mode {
				case "session":
					a.SetSession(NewSession(""))
				case "plan":
					a.SetPlanMode(true)
				}
				a.SetGate(next)
				return true, "", nil
			}))
			got := a.executeOne(workflowSession(), provider.ToolCall{Name: "probe", Arguments: "{}"})
			if (got.output == "executed") != (mode == "allow") || got.blocked == (mode == "allow") {
				t.Fatalf("gate transition: %+v", got)
			}
			want := 1
			if mode == "session" || mode == "plan" {
				want = 0
			}
			if checks != want {
				t.Fatalf("replacement checks=%d; want %d", checks, want)
			}
		})
	}
}

func TestRuntimeConsumingToolsKeepProviderOrder(t *testing.T) {
	reg := tool.NewRegistry()
	calls := []provider.ToolCall{}
	for _, name := range []string{"job_output", "tool_search", "tool_search", "job_output"} {
		reg.Add(runtimeFixtureTool{name: name})
		calls = append(calls, provider.ToolCall{Name: name})
	}
	batches := partitionToolCalls(reg, calls)
	if len(batches) != len(calls) {
		t.Fatal("coalesced stateful reads")
	}
	for i, b := range batches {
		if b.parallel || b.start != i || b.end != i+1 {
			t.Fatalf("out-of-order consumption: %+v", b)
		}
	}
}
