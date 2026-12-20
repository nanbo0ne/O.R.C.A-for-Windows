package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/monitor"
)

func stdinMonitor(t *testing.T) (*tabEventSink, string) {
	t.Helper()
	a := &App{activeTabID: "synthetic", tabs: map[string]*WorkspaceTab{"synthetic": {}}}
	v, err := a.MonitorSubscribe("synthetic")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.MonitorUnsubscribe(v.Generation) })
	return &tabEventSink{app: a, tabID: "synthetic"}, v.Generation
}

func TestWorkMonitorStdinNeverReachesToolStore(t *testing.T) {
	sink, gen := stdinMonitor(t)
	for _, kind := range []event.Kind{event.ToolDispatch, event.ToolProgress, event.ToolResult} {
		for _, args := range []string{
			`{"session_id":"cs_sample","chars":"QA_PRIVATE_INPUT"}`,
			`{"CHARS":"QA_PRIVATE_INPUT"`,
			`{"chars":"QA_PRIVATE_INPUT` + strings.Repeat("a", 65536) + `"}`,
		} {
			call := event.Tool{ID: "input-call", Name: "write_stdin", Args: args, Output: "echo QA_PRIVATE_INPUT", Err: "QA_PRIVATE_INPUT"}
			sink.observeWorkMonitor(event.Event{Kind: kind, TurnID: "turn", Tool: call})
		}
	}
	check := func(snapshot monitor.Snapshot) {
		t.Helper()
		n := 0
		for _, entry := range snapshot.Entries {
			if entry.Kind != "tool" {
				continue
			}
			n++
			var item struct {
				ID, Name, Kind, Args, Output string
				Failed                       bool
			}
			if err := json.Unmarshal(entry.Data, &item); err != nil {
				t.Fatal(err)
			}
			if item.ID != "input-call" || item.Name != "write_stdin" || item.Kind == "" || !item.Failed ||
				!entry.Incomplete || item.Args != "[withheld]" || item.Output != "[withheld]" ||
				strings.Contains(string(entry.Data), "QA_PRIVATE_INPUT") {
				t.Fatalf("unsafe or unidentifiable tool record %d", n)
			}
		}
		if n != 9 {
			t.Fatalf("got %d tool entries, want 9", n)
		}
	}
	check(sink.app.monitorForTab(sink.tabID).Snapshot(0))
	check(sink.app.MonitorSnapshot(gen, 0))
}

func TestWorkMonitorStdinReplayRedactsOnlyInputCalls(t *testing.T) {
	sink, gen := stdinMonitor(t)
	const body = `{"model":"synthetic","messages":[
		{"role":"assistant","tool_calls":[
			{"id":"a","function":{"name":"write_stdin","arguments":"{\"chars\":\"QA_PRIVATE_INPUT\"}"}},
			{"id":"b","function":{"name":"job_output","arguments":"visible-args"}}]},
		{"role":"tool","tool_call_id":"a","content":"echo QA_PRIVATE_INPUT"},
		{"role":"tool","tool_call_id":"b","content":"visible-output"},
		{"role":"assistant","content":[{"type":"tool_use","id":"c","name":"write_stdin","input":{"chars":"QA_PRIVATE_INPUT"}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":"QA_PRIVATE_INPUT"}]}
	],"input":[
		{"type":"function_call","call_id":"d","name":"write_stdin","arguments":"QA_PRIVATE_INPUT..."},
		{"type":"function_call_output","call_id":"d","output":"QA_PRIVATE_INPUT"}
	]}`
	// Observe a replayable in-memory request; no transport or server is used.
	ctx := sink.WorkMonitorContext(context.Background(), "turn")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://synthetic.invalid/", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	monitor.ObserveHTTP(ctx, req)(200, nil)
	store := sink.app.monitorForTab(sink.tabID)
	before, _ := json.Marshal(store.Snapshot(0))
	for i := 0; i < 2; i++ {
		snapshot := sink.app.MonitorSnapshot(gen, 0)
		found := false
		for _, e := range snapshot.Entries {
			if e.Kind != "request" {
				continue
			}
			found = true
			data := string(e.Data)
			if !e.Incomplete || strings.Contains(data, "QA_PRIVATE_INPUT") || !strings.Contains(data, "write_stdin") ||
				!strings.Contains(data, "visible-output") || !strings.Contains(data, "visible-args") {
				t.Fatal("request replay leaked stdin or lost unrelated tool data")
			}
		}
		if !found || len(sink.app.MonitorSnapshot(gen, snapshot.Cursor).Entries) != 0 {
			t.Fatal("request or cursor missing")
		}
	}
	after, _ := json.Marshal(store.Snapshot(0))
	if string(before) != string(after) {
		t.Fatal("sanitizing a snapshot mutated shared store data")
	}
}
