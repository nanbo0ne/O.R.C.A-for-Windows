package agent

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

type dispatchInvalidSchema struct{ runtimeFixtureTool }

func (dispatchInvalidSchema) Schema() json.RawMessage { return json.RawMessage(`{"type":`) }

func TestDispatchSearchExactAndBrokenPlugin(t *testing.T) {
	reg := tool.NewRegistry()
	const target = "mcp__fixture__read"
	reg.Add(runtimeFixtureTool{name: target})
	for i := range pluginWindow + 1 {
		reg.Add(runtimeFixtureTool{name: fmt.Sprintf("%s_%d", target, i)})
	}
	reg.Add(dispatchInvalidSchema{runtimeFixtureTool{name: "mcp__fixture__broken"}})
	search := NewToolSearch(reg)
	if _, err := search.Execute(t.Context(), []byte(`{"query":"mcp__fixture__read"}`)); err != nil || !slices.Equal(search.active, []string{target}) {
		t.Errorf("exact selection activated unrelated tools: %v %v", search.active, err)
	}
	got, err := search.Execute(t.Context(), []byte(`{"query":"broken","include_schema":true}`))
	if err != nil || !strings.Contains(got, `"total":0`) || !slices.Equal(search.active, []string{target}) {
		t.Errorf("broken schema poisoned selection: %v %v", search.active, err)
	}
	if _, err := json.Marshal(search.Schemas()); err != nil {
		t.Errorf("next provider request cannot be encoded: %v", err)
	}
	reg.Add(runtimeFixtureTool{name: "mcp__fixture__broken"})
	if _, err := search.Execute(t.Context(), []byte(`{"query":"broken","include_schema":true}`)); err != nil || !slices.Contains(search.active, "mcp__fixture__broken") {
		t.Fatal("repaired plugin not discoverable")
	}
	reg.Add(dispatchInvalidSchema{runtimeFixtureTool{name: target}})
	if _, err := search.Execute(t.Context(), []byte(`{}`)); err != nil || slices.Contains(search.active, target) {
		t.Fatal("broken replacement still reported as selected")
	}
}

func TestDispatchSearchInvalidSelectionAndRecovery(t *testing.T) {
	reg := tool.NewRegistry()
	for i := range pluginWindow + 2 {
		reg.Add(runtimeFixtureTool{name: fmt.Sprintf("mcp__fixture__lookup_%d", i)})
	}
	search := NewToolSearch(reg)
	for _, args := range []string{
		`{"query":"lookup","query":"lookup_1"}`, `{"Query":"lookup"}`,
		`{"query":"lookup","limit":0}`, `{"query":"lookup","offset":null}`,
		`{"query":"lookup","include_schema":"true"}`, `{"query":"lookup","extra":4}`,
	} {
		if _, err := search.Execute(t.Context(), []byte(args)); err == nil || len(search.active) != 0 {
			t.Errorf("ambiguous selection %s: err=%v active=%v", args, err, search.active)
		}
	}
	got, err := search.Execute(t.Context(), []byte(`{"query":"lookup_1","include_schema":true}`))
	if err != nil || len(search.active) != 1 || !strings.Contains(got, `"parameters"`) {
		t.Fatalf("corrected selection: %s %v", got, err)
	}
}

func TestDispatchDiscoveryProgress(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Add(runtimeFixtureTool{name: "read_file"})
	search := NewToolSearch(reg)
	var p callProgress
	run := func(args string) string {
		t.Helper()
		out, err := search.Execute(t.Context(), json.RawMessage(args))
		if err != nil {
			t.Fatal(err)
		}
		return p.observe([]provider.ToolCall{{Name: "tool_search", Arguments: args}}, []toolOutcome{{output: out}})
	}
	for i := 1; i <= 10; i++ {
		got := run(`{"query":"fixture_missing"}`)
		if (got != "") != (i == 3 || i == 5 || i == 8) || p.stalled() != (i == 10) {
			t.Fatalf("search pass %d: %q stalled=%v", i, got, p.stalled())
		}
	}
	if run(`{"query":"read_file","include_schema":true}`) != "" || p.stalled() {
		t.Fatal("new discovery must reset progress")
	}
}

func TestDispatchFailureIdentity(t *testing.T) {
	var u unchangedFailures
	fail := func(args string) {
		u.observe([]provider.ToolCall{{Name: "grep", Arguments: args}}, []toolOutcome{{errMsg: "bad offset"}})
	}
	for range 4 {
		fail(`{"pattern":"A","offset":9007199254740992}`)
		fail(`{ "offset":9007199254740992, "pattern":"\u0041" }`)
	}
	if u.count != 8 {
		t.Errorf("formatting reset identical failures: %d", u.count)
	}
	fail(`{"pattern":"A","offset":9007199254740993}`)
	if u.count != 1 {
		t.Fatal("distinct offset rounded away")
	}
}

func TestDispatchFailedShapeDoesNotSpin(t *testing.T) {
	var u unchangedFailures
	search := NewToolSearch(tool.NewRegistry())
	run := func(args string) {
		got, err := search.Execute(t.Context(), []byte(args))
		out := toolOutcome{output: got}
		if err != nil {
			out.errMsg = err.Error()
		}
		u.observe([]provider.ToolCall{{Name: "tool_search", Arguments: args}}, []toolOutcome{out})
	}
	for i := range 8 {
		run(fmt.Sprintf(`{"query":"fixture-%d","limit":"1"}`, i))
	}
	if !new(Agent).shouldWrapUp(&callProgress{}, u) {
		t.Fatal("cosmetic changes defeated the structural failure guard")
	}
	run(`{"query":false,"limit":1}`)
	if u.count != 1 {
		t.Fatal("different issue did not reset the count")
	}
	run(`{"query":"fixture","limit":1}`)
	if u.count != 0 {
		t.Fatal("valid request did not recover")
	}
}
