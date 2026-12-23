package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/instruction"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

const (
	lifecycleWrite = `{"command":"Set-Content sample value","yield_time_ms":0}`
	lifecyclePoll  = `{"session_id":"cs_test"}`
	lifecycleLive  = `{"session_id":"cs_test","status":"running"}`
	lifecycleMore  = `{"session_id":"cs_test","status":"completed","exit_code":0,"has_more":true}`
	lifecycleDone  = `{"session_id":"cs_test","status":"completed","exit_code":0,"has_more":false}`
)

type lifecycleTool struct{ runtimeFixtureTool }

func (t lifecycleTool) ReadOnly() bool { return t.name == "job_output" }

func TestCommandLifecyclePendingCheck(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Add(lifecycleTool{runtimeFixtureTool{"exec_command", lifecycleLive, nil}})
	reg.Add(lifecycleTool{runtimeFixtureTool{"job_output", lifecycleDone, nil}})
	reg.Add(fakeTool{name: "edit_file"})
	a := New(nil, reg, NewSession(""), Options{
		ProjectChecks: []instruction.VerifyCheck{{Command: "go test ./..."}},
	}, event.Discard)
	edit := provider.ToolCall{Name: "edit_file", Arguments: `{"path":"a.go"}`}
	a.executeOne(t.Context(), edit)
	a.executeOne(t.Context(), provider.ToolCall{Name: "exec_command", Arguments: `{"command":"go test ./..."}`})
	if c := a.finalReadinessCheck(); !c.pendingCommand || c.missingProjectChecks != 1 || !strings.Contains(c.reason, "collect the pending project check") || strings.Contains(c.reason, `run "go test`) {
		t.Fatalf("unexpected relaunch advice: %+v", c)
	}
	a.executeOne(t.Context(), edit)
	a.executeOne(t.Context(), provider.ToolCall{Name: "job_output", Arguments: lifecyclePoll})
	if c := a.finalReadinessCheck(); c.pendingCommand || c.missingProjectChecks != 1 || !strings.Contains(c.reason, `run "go test`) {
		t.Fatalf("old launch re-dated after an edit: %+v", c)
	}
}

func TestCommandLifecycleWrite(t *testing.T) {
	reg := tool.NewRegistry()
	a := New(nil, reg, NewSession(""), Options{}, event.Discard)
	run := func(name, args, result string, err error) toolOutcome {
		reg.Add(lifecycleTool{runtimeFixtureTool{name, result, err}})
		return a.executeOne(t.Context(), provider.ToolCall{Name: name, Arguments: args})
	}
	start := func(output string) toolOutcome {
		return run("exec_command", lifecycleWrite, output, nil)
	}
	if got := start(lifecycleLive); got.errMsg != "" || len(a.repeatSuccessCounts) != 0 {
		t.Fatalf("launch counted as success: %+v", got)
	}
	if got := start(lifecycleLive); !got.blocked || !strings.Contains(got.output, "pending") {
		t.Fatalf("duplicate launch not redirected to pending session: %+v", got)
	}
	run("job_output", lifecyclePoll, `{"session_id":"cs_test","status":"failed","exit_code":1}`, errors.New("exit 1"))
	if len(a.repeatSuccessCounts) != 0 || a.evidence.PendingCommand("") {
		t.Fatal("failed launch left a write reservation or success")
	}
	if got := start(lifecycleMore); got.errMsg != "" || len(a.repeatSuccessCounts) != 0 {
		t.Fatalf("retry blocked or counted before final page: %+v", got)
	}
	if got := start(lifecycleLive); !got.blocked {
		t.Fatal("pending output allowed duplicate launch")
	}
	run("write_stdin", lifecyclePoll, lifecycleDone, nil)
	run("job_output", lifecyclePoll, lifecycleDone, nil)
	if got := start(strings.ReplaceAll(lifecycleDone, "cs_test", "cs_second")); got.errMsg != "" {
		t.Fatalf("replayed final page double-counted: %+v", got)
	}
	if got := start(lifecycleLive); !got.blocked || !strings.Contains(got.output, "already succeeded 2 times") {
		t.Fatalf("lost existing write guard: %+v", got)
	}
}

func TestCommandLifecycleFailedPages(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Add(lifecycleTool{runtimeFixtureTool{"exec_command", lifecycleLive, nil}})
	a := New(nil, reg, NewSession(""), Options{}, event.Discard)
	a.executeOne(t.Context(), provider.ToolCall{Name: "exec_command", Arguments: lifecycleWrite})
	poll := func(offset int, preview string, more bool) string {
		result := fmt.Sprintf(`{"session_id":"cs_test","status":"failed","exit_code":1,"offset":%d,"next_offset":%d,"has_more":%t,"output":"page"%s}`, offset, offset+4, more, preview)
		reg.Add(lifecycleTool{runtimeFixtureTool{"job_output", result, errors.New("exit 1")}})
		return a.executeBatch(t.Context(), []provider.ToolCall{{Name: "job_output", Arguments: lifecyclePoll}})[0]
	}
	for i := range 5 {
		got := poll(i*4, "", true)
		if strings.Contains(got, "[loop guard]") || !strings.Contains(got, "exit 1") || !strings.Contains(got, "page") {
			t.Fatalf("fresh diagnostic page %d: %s", i, got)
		}
	}
	if !a.evidence.PendingCommand("") || a.evidence.FailureCount() != 1 {
		t.Fatal("failed process should retain unread pages and one failure")
	}
	for i := 1; i <= 3; i++ {
		if got := poll(0, `,"unread_offset":20`, true); strings.Contains(got, "[loop guard]") != (i == 3) {
			t.Fatalf("replay %d: %s", i, got)
		}
	}
	if got := poll(20, "", false); strings.Contains(got, "[loop guard]") {
		t.Fatalf("last page is progress: %s", got)
	}
	if a.evidence.PendingCommand("") || a.evidence.FailureCount() != 1 || len(a.repeatSuccessCounts) != 0 {
		t.Fatal("draining a failed process must not duplicate or erase the failure")
	}
}

func TestCommandLifecycleReadiness(t *testing.T) {
	for _, tc := range []struct {
		name, result string
		maxSteps     int
		wantCalls    int
	}{
		{"waiting-input", lifecycleLive, 0, 3},
		{"unread", lifecycleMore, 0, 3},
		{"last-step", lifecycleLive, 2, 2},
		{"finished", lifecycleDone, 0, 2},
		{"background", "started", 0, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name, args := "exec_command", lifecycleWrite
			if tc.name == "background" {
				name, args = "bash", `{"command":"fixture","run_in_background":true}`
			}
			reg := tool.NewRegistry()
			reg.Add(lifecycleTool{runtimeFixtureTool{name, tc.result, nil}})
			prov := &scriptedProvider{name: "test", turns: [][]provider.Chunk{
				{toolCallChunk("launch", name, args), {Type: provider.ChunkDone}},
				{{Type: provider.ChunkText, Text: "answer"}, {Type: provider.ChunkDone}},
				{{Type: provider.ChunkText, Text: "still waiting for input"}, {Type: provider.ChunkDone}},
			}}
			var warned bool
			sink := event.FuncSink(func(e event.Event) {
				if e.Kind == event.Notice && e.Text == readinessUnverifiedNotice {
					warned = true
				}
			})
			a := New(prov, reg, NewSession(""), Options{MaxSteps: tc.maxSteps}, sink)
			if err := a.Run(t.Context(), "synthetic"); err != nil {
				t.Fatal(err)
			}
			if prov.call != tc.wantCalls || warned != (tc.result == lifecycleLive || tc.result == lifecycleMore) {
				t.Fatalf("calls=%d warned=%v", prov.call, warned)
			}
			if sessionHasUserMessageContaining(a.session, "job_output") != (tc.wantCalls == 3) ||
				sessionHasUserMessageContaining(a.session, "Set-Content") {
				t.Fatal("unexpected or unsafe collection reminder")
			}
		})
	}
}

func TestCommandLifecycleCollectOrStop(t *testing.T) {
	for _, op := range []string{"job_output", "write_stdin", "job_kill", "stop"} {
		t.Run(op, func(t *testing.T) {
			name, args, result := op, lifecyclePoll, lifecycleDone
			if op == "stop" {
				name, args = "write_stdin", `{"session_id":"cs_test","stop":true}`
			}
			stopped := op == "stop" || op == "job_kill"
			if stopped {
				result = `{"session_id":"cs_test","status":"stopped","has_more":true}`
			}
			reg := tool.NewRegistry()
			reg.Add(lifecycleTool{runtimeFixtureTool{"exec_command", lifecycleLive, nil}})
			reg.Add(lifecycleTool{runtimeFixtureTool{name, result, nil}})
			prov := &scriptedProvider{name: "test", turns: [][]provider.Chunk{
				{toolCallChunk("launch", "exec_command", lifecycleWrite), {Type: provider.ChunkDone}},
				{{Type: provider.ChunkText, Text: "premature"}, {Type: provider.ChunkDone}},
				{toolCallChunk("finish", name, args), {Type: provider.ChunkDone}},
				{{Type: provider.ChunkText, Text: "reported"}, {Type: provider.ChunkDone}},
			}}
			a := New(prov, reg, NewSession(""), Options{MaxSteps: 5}, event.Discard)
			if err := a.Run(t.Context(), "synthetic"); err != nil {
				t.Fatal(err)
			}
			if prov.call != 4 || a.evidence.PendingCommand("") || a.evidence.HasSuccessfulCommand("Set-Content sample value") == stopped {
				t.Fatalf("calls=%d pending=%v stopped=%v", prov.call, a.evidence.PendingCommand(""), stopped)
			}
		})
	}
}

func TestCommandLifecycleCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reg := tool.NewRegistry()
	reg.Add(lifecycleTool{runtimeFixtureTool{"exec_command", lifecycleLive, nil}})
	prov := &scriptedProvider{name: "test", turns: [][]provider.Chunk{
		{toolCallChunk("launch", "exec_command", lifecycleWrite), {Type: provider.ChunkDone}},
	}}
	sink := event.FuncSink(func(e event.Event) {
		if e.Kind == event.ToolResult {
			cancel()
		}
	})
	a := New(prov, reg, NewSession(""), Options{MaxSteps: 3}, sink)
	if err := a.Run(ctx, "synthetic"); !errors.Is(err, context.Canceled) || prov.call != 1 {
		t.Fatalf("cancel: err=%v calls=%d", err, prov.call)
	}
}
