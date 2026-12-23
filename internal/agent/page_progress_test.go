package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func TestProgressCommandDescription(t *testing.T) {
	var p callProgress
	for i := 1; i <= 8; i++ {
		args := fmt.Sprintf(`{"command":"rg needle","workdir":"src","description":"PRIVATE use %d"}`, i)
		if i == 1 {
			args = `{"command":"rg needle","workdir":"src"}`
		}
		out := fmt.Sprintf(`{"session_id":"cs_%d","status":"completed","exit_code":0,"output":"unchanged"}`, i)
		got := p.observe([]provider.ToolCall{{Name: "exec_command", Arguments: args}}, []toolOutcome{{output: out}})
		if (got != "") != (i == 3 || i == 5 || i == 8) || strings.Contains(got, "PRIVATE") {
			t.Fatalf("description changed progress on pass %d: %q", i, got)
		}
	}
	p = callProgress{}
	for i := range 8 {
		args := fmt.Sprintf(`{"command":"rg needle","workdir":"src%d","description":"same"}`, i)
		out := `{"status":"completed","exit_code":0,"output":"unchanged"}`
		if got := p.observe([]provider.ToolCall{{Name: "exec_command", Arguments: args}}, []toolOutcome{{output: out}}); got != "" {
			t.Fatal("distinct working directories merged")
		}
	}
}

func TestProgressLargeRead(t *testing.T) {
	for _, store := range []bool{false, true} {
		t.Run(fmt.Sprintf("store=%t", store), func(t *testing.T) {
			reg := tool.NewRegistry()
			var rt *RuntimeTools
			if store {
				rt = NewRuntimeTools(reg)
				defer rt.Close()
			}
			a := New(nil, reg, NewSession(""), Options{RuntimeTools: rt}, event.Discard)
			var p callProgress
			calls := []provider.ToolCall{{Name: "read_file", Arguments: `{"path":"same"}`}}
			padding := strings.Repeat("a", 40<<10)
			var last string
			for i, mid := range []string{"A", "A", "B", "B", "B", "C"} {
				reg.Add(runtimeFixtureTool{name: "read_file", raw: padding + mid + padding})
				_, out := a.executeBatchOutcomes(t.Context(), calls)
				if !out[0].truncated || strings.Contains(out[0].output, mid+padding[:100]) {
					t.Fatal("fixture did not hide the changing middle")
				}
				if store {
					if len(out[0].refs) != 1 || out[0].refs[0] == last {
						t.Fatal("expected fresh preview reference")
					}
					last = out[0].refs[0]
				}
				if got := p.observe(calls, out); (got != "") != (i == 4) {
					t.Fatalf("pass %d: unexpected reminder %q", i, got)
				}
			}
		})
	}
}

func TestProgressReissuedPage(t *testing.T) {
	reg := tool.NewRegistry()
	rt := NewRuntimeTools(reg)
	defer rt.Close()
	a := New(nil, reg, NewSession(""), Options{RuntimeTools: rt}, event.Discard)
	var p callProgress
	padding := strings.Repeat("z", 48<<10)
	for i, mid := range []string{"a", "a", "b", "b", "b"} {
		reg.Add(runtimeFixtureTool{name: "read_file", raw: padding + mid + padding})
		calls := []provider.ToolCall{{Name: "read_file", Arguments: `{"path":"fixture"}`}}
		_, out := a.executeBatchOutcomes(t.Context(), calls)
		if got := p.observe(calls, out); got != "" || len(out[0].refs) != 1 {
			t.Fatalf("unexpected source reminder or missing ref at %d", i)
		}
		calls = []provider.ToolCall{{Name: "read_tool_result", Arguments: fmt.Sprintf(`{"ref":%q,"limit":8}`, out[0].refs[0])}}
		_, out = a.executeBatchOutcomes(t.Context(), calls)
		if got := p.observe(calls, out); (got != "") != (i == 4) {
			t.Fatalf("reissued page %d: %q", i, got)
		}
	}
}

func TestProgressIncompleteCommands(t *testing.T) {
	calls := []provider.ToolCall{{Name: "exec_command", Arguments: `{"command":"ls"}`}}
	for _, field := range []string{`"partial":true`, `"archive":{"ref":"tr_a"}`, `"total_dropped_bytes":7`, `"stdin_pending_bytes":3`} {
		var p callProgress
		result := `{"status":"completed","exit_code":0,"output":"preview",` + field + "}"
		for range 8 {
			if got := p.observe(calls, []toolOutcome{{output: result}}); got != "" {
				t.Fatalf("incomplete result compared as full content: %s", field)
			}
		}
	}
}

func TestProgressResultPages(t *testing.T) {
	reg := tool.NewRegistry()
	rt := NewRuntimeTools(reg)
	defer rt.Close()
	a := New(nil, reg, NewSession(""), Options{RuntimeTools: rt}, event.Discard)
	ref, ok := rt.store().Retain(strings.Repeat("x", 8192))
	if !ok {
		t.Fatal("missing synthetic ref")
	}
	var p callProgress
	for i, offset := range []int{0, 8, 16, 16, 16, 24, 9001, 9002, 9003, 9003, 9003} {
		calls := []provider.ToolCall{{Name: "read_tool_result", Arguments: fmt.Sprintf(`{"ref":%q,"offset":%d,"limit":8}`, ref, offset)}}
		results, out := a.executeBatchOutcomes(t.Context(), calls)
		if i < 6 && (len(out[0].refs) != 1 || !strings.Contains(results[0], `"text":"xxxxxxxx"`)) {
			t.Fatal("missing referenced page")
		}
		if (out[0].errMsg != "") != (i >= 6) || strings.Contains(results[0], "[loop guard]") != (i == 10) {
			t.Fatalf("incorrect page failure handling at pass %d", i)
		}
		if got := p.observe(calls, out); (got != "") != (i == 4) {
			t.Fatalf("pass %d: unexpected page reminder %q", i, got)
		}
	}
}

func TestProgressPageFailureTarget(t *testing.T) {
	signature := func(name, args string) string {
		s, ok := batchStormSignature([]provider.ToolCall{{Name: name, Arguments: args}}, []toolOutcome{{errMsg: "out of range"}})
		if !ok || strings.Contains(s, "PRIVATE") {
			t.Fatal("missing signature or retained sensitive target")
		}
		return s
	}
	for _, tc := range []struct{ name, a, b string }{
		{"read_tool_result", `{"ref":"PRIVATE-a","offset":1}`, `{"ref":"PRIVATE-b","offset":1}`},
		{"read_tool_result", `{"offset":9007199254740992}`, `{"offset":9007199254740993}`},
		{"read_file", `{"path":"a","line_byte_offset":1}`, `{"path":"a","line_byte_offset":2}`},
		{"job_output", `{"session_id":"s1"}`, `{"session_id":"s2"}`},
		{"job_output", `{"session_id":"s1"}`, `{"session_id":"s1","offset":0}`},
		{"glob", `{"after":"a"}`, `{"after":"b"}`},
	} {
		if signature(tc.name, tc.a) == signature(tc.name, tc.b) {
			t.Fatalf("%s combined distinct pages", tc.name)
		}
	}
	if signature("job_output", `{"session_id":"s1","offset":4}`) != signature("job_output", `{"offset":4, "session_id":"s1","yield_time_ms":5}`) {
		t.Fatal("non-cursor changes defeated the storm guard")
	}
}

func TestIdlePollPacing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var p idlePolls
		poll := []provider.ToolCall{{Name: "job_output", Arguments: `{"session_id":"cs_test","wait":false}`}}
		short := []provider.ToolCall{{Name: "job_output", Arguments: `{"session_id":"cs_test","yield_time_ms":10}`}}
		empty := []toolOutcome{{output: lifecycleLive}}
		for i, ms := range []int{0, 0, 250, 500, 1000, 2000, 2000} {
			start := time.Now()
			calls := poll
			if i%2 != 0 {
				calls = short
			}
			id := p.before(t.Context(), calls)
			if delay := time.Since(start); delay != time.Duration(ms)*time.Millisecond {
				t.Fatalf("poll %d waited %v, want %dms", i, delay, ms)
			}
			p.after(id, empty)
		}
		time.Sleep(1500 * time.Millisecond)
		start := time.Now()
		p.before(t.Context(), poll)
		if time.Since(start) != 500*time.Millisecond {
			t.Fatal("elapsed time not deducted")
		}
		p.after("cs_test", empty)
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(10*time.Millisecond, cancel)
		start = time.Now()
		p.before(ctx, poll)
		if time.Since(start) != 10*time.Millisecond {
			t.Fatal("cancellation did not interrupt pacing")
		}
		for _, calls := range [][]provider.ToolCall{
			{{Name: "job_output", Arguments: `{"session_id":"other"}`}},
			{{Name: "job_output", Arguments: `{"session_id":"cs_test","yield_time_ms":0}`}},
			{{Name: "job_output", Arguments: `{"session_id":"cs_test","wait":true}`}},
			{{Name: "job_output", Arguments: `{"session_id":"cs_test","offset":0}`}},
			{{Name: "write_stdin", Arguments: lifecyclePoll}},
			{poll[0], {Name: "write_stdin", Arguments: lifecyclePoll}},
		} {
			start = time.Now()
			p.before(t.Context(), calls)
			if time.Since(start) != 0 {
				t.Fatal("delayed a different, interactive or explicitly timed operation")
			}
		}
		for _, raw := range []string{
			lifecycleMore, lifecycleDone,
			`{"session_id":"cs_test","status":"running","output":"new"}`,
			`{"session_id":"cs_test","status":"running","stdin_pending_bytes":1}`,
			`{"session_id":"cs_test","status":"running","dropped_bytes":1}`,
			`{"session_id":"cs_test","status":"running","partial":true}`,
		} {
			p.after("cs_test", empty)
			p.after("cs_test", empty)
			p.after("cs_test", []toolOutcome{{output: raw}})
			if p.streak != 0 {
				t.Fatalf("did not reset for %s", raw)
			}
		}
	})
}

func TestIdlePollRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reg := tool.NewRegistry()
		reg.Add(lifecycleTool{runtimeFixtureTool{"exec_command", lifecycleLive, nil}})
		reg.Add(lifecycleTool{runtimeFixtureTool{"job_output", lifecycleLive, nil}})
		reg.Add(lifecycleTool{runtimeFixtureTool{"write_stdin", lifecycleDone, nil}})
		prov := &scriptedProvider{name: "fixture", turns: [][]provider.Chunk{
			{toolCallChunk("launch", "exec_command", lifecycleWrite), {Type: provider.ChunkDone}},
			{toolCallChunk("a", "job_output", lifecyclePoll), {Type: provider.ChunkDone}},
			{toolCallChunk("b", "job_output", lifecyclePoll), {Type: provider.ChunkDone}},
			{toolCallChunk("c", "job_output", lifecyclePoll), {Type: provider.ChunkDone}},
			{{Type: provider.ChunkText, Text: "premature"}, {Type: provider.ChunkDone}},
			{toolCallChunk("finish", "write_stdin", lifecyclePoll), {Type: provider.ChunkDone}},
			{{Type: provider.ChunkText, Text: "finished"}, {Type: provider.ChunkDone}},
		}}
		a := New(prov, reg, NewSession(""), Options{MaxSteps: 8}, event.Discard)
		start := time.Now()
		if err := a.Run(t.Context(), "synthetic"); err != nil {
			t.Fatal(err)
		}
		if time.Since(start) != 250*time.Millisecond || prov.call != 7 || len(toolResults(a.session, "job_output")) != 3 ||
			!sessionHasUserMessageContaining(a.session, "foreground command") || a.evidence.PendingCommand("") {
			t.Fatalf("bad pacing or command state: elapsed=%v calls=%d", time.Since(start), prov.call)
		}
	})
}
