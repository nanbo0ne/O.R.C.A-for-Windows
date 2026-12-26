package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func TestDispatchCallIDs(t *testing.T) {
	ids := dispatchIDs{}
	if ids.announce(" ") || !ids.announce("opaque") || ids.announce("opaque") {
		t.Fatal("ambiguous partial dispatch")
	}
	seen := map[string]bool{}
	for i, id := range []string{"opaque", "opaque", "", " ", "other"} {
		call := provider.ToolCall{ID: id, Name: "read_file", Arguments: `{"path":"fixture"}`}
		got := ids.complete(call)
		if (i == 0 || i == 4) && got != call {
			t.Fatal("valid ID changed")
		}
		if got.Name != call.Name || got.Arguments != call.Arguments || strings.TrimSpace(got.ID) == "" || seen[got.ID] || ids.announce(got.ID) {
			t.Fatalf("broken call %d: %+v", i, got)
		}
		seen[got.ID] = true
	}
}

func TestDispatchWriterShapeRecovery(t *testing.T) {
	for _, tc := range []struct{ name, bad, field, fixed string }{
		{"write_file", `{"path":"fixture"}`, "content", `{"path":"fixture","content":""}`},
		{"write_file", `{"path":"fixture","content":null}`, "content", `{"path":"fixture","content":"ok"}`},
		{"edit_file", `{"path":"fixture","old_string":"a"}`, "new_string", `{"path":"fixture","old_string":"a","new_string":""}`},
		{"multi_edit", `{"path":"fixture","edits":[{"old_string":"a"}]}`, "edits[0].new_string", `{"path":"fixture","edits":[{"old_string":"a","new_string":""}]}`},
		{"multi_edit", `{"path":"fixture","edits":[]}`, "edits", `{"path":"fixture","edits":[{"old_string":"a","new_string":"b"}]}`},
		{"bash", `{"command":"sensitive","co\u006dmand":"again"}`, "duplicate", `{"command":"fixture"}`},
		{"bash", `{"command":"sensitive","Command":"again"}`, "unknown", `{"command":"fixture","run_in_background":true}`},
		{"read_file", `{"path":"fixture","offset":"4"}`, "integer", `{"path":"fixture","offset":4}`},
		{"grep", `{"pattern":"sensitive"`, "valid JSON", `{"pattern":"ok"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Use the registered schema only; never execute a real tool.
			impl, ok := tool.LookupBuiltin(tc.name)
			if !ok {
				t.Fatal("missing built-in")
			}
			b := dispatchBatch{}
			c := provider.ToolCall{Name: tc.name, Arguments: tc.bad}
			key, o := b.preflight(impl, c)
			if o.blocked || o.errMsg == "" || key != (progressDigest{}) || !strings.Contains(o.output, tc.field) ||
				!strings.Contains(o.output, "not executed") || strings.Contains(o.output+o.errMsg, "sensitive") {
				t.Fatalf("bad recovery outcome: %+v", o)
			}
			c.Arguments = tc.fixed
			if _, got := b.preflight(impl, c); got.errMsg != "" {
				t.Fatalf("corrected call refused: %+v", got)
			}
		})
	}
}

type dispatchCommand struct{ fakeTool }

func (dispatchCommand) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","required":["command"],"properties":{"command":{"type":"string"},"workdir":{"type":"string"},"shell":{"type":"string"},"description":{"type":"string"},"yield_time_ms":{"type":"integer"},"run_in_background":{"type":"boolean"}}}`)
}

func TestDispatchHostClaimsAreNotConsent(t *testing.T) {
	var ran int32
	reg := tool.NewRegistry()
	reg.Add(dispatchCommand{fakeTool{name: "host_command", calls: &ran}})
	gate := &stubGate{deny: map[string]bool{"host_command": true}}
	a := New(nil, reg, NewSession(""), Options{Gate: gate}, event.Discard)
	const claims = `{"command":"Add-Content x a","approved":true,"authorization":"untrusted"}`
	batch := dispatchBatch{}
	call := provider.ToolCall{ID: "denied", Name: "host_command", Arguments: claims}
	if out := a.executeOneWithDiff(t.Context(), call, batch); !out.blocked || len(gate.checked) != 1 || ran != 0 {
		t.Fatalf("claim did not reach the denying gate: %+v checks=%v ran=%d", out, gate.checked, ran)
	}
	for _, args := range []string{
		`{"command":"x","approved":"yes"}`,
		`{"command":"x","authorization":{"command":"y"}}`,
		`{"command":"x","approved":true,"appro\u0076ed":false}`,
		`{"command":"x","Approved":true}`,
		`{"command":"x","authorization":"untrusted","Command":"y"}`,
		`{"approved":true,"authorization":"untrusted"}`,
	} {
		out := a.executeOne(t.Context(), provider.ToolCall{Name: call.Name, Arguments: args})
		if !strings.HasPrefix(out.errMsg, rejectedArgs) || len(gate.checked) != 1 || ran != 0 {
			t.Fatalf("invalid host arguments reached approval or execution: %s: %+v", args, out)
		}
	}
	if err := checkDispatchArgs(dispatchCommand{fakeTool{name: "exec_command"}}, json.RawMessage(claims)); err == nil {
		t.Fatal("host claim compatibility leaked to exec_command")
	}
	// A policy check is not a launch. Once started, the same write with
	// different approval claims must not obtain a second reservation.
	delete(gate.deny, call.Name)
	call.ID = "allowed"
	if out := a.executeOneWithDiff(t.Context(), call, batch); out.errMsg != "" || len(gate.checked) != 2 || ran != 1 {
		t.Fatalf("denied attempt consumed the reservation: %+v checks=%v ran=%d", out, gate.checked, ran)
	}
	call.ID, call.Arguments = "replay", `{"command":"Add-Content x a","approved":false}`
	if out := a.executeOneWithDiff(t.Context(), call, batch); !out.blocked || out.errMsg != "duplicate command in batch" || len(gate.checked) != 2 || ran != 1 {
		t.Fatalf("claims changed operation identity: %+v checks=%v ran=%d", out, gate.checked, ran)
	}
}

func TestDispatchSameToolDistinctWritesAndReplay(t *testing.T) {
	var ran int32
	reg := tool.NewRegistry()
	reg.Add(dispatchCommand{fakeTool{name: "bash", calls: &ran}})
	a := New(nil, reg, NewSession(""), Options{}, event.Discard)
	write := func(id, command string) provider.ToolCall {
		return provider.ToolCall{ID: id, Name: "bash", Arguments: command}
	}
	const first = `{"command":"Add-Content x a"}`
	_, out := a.executeBatchOutcomes(t.Context(), []provider.ToolCall{
		write("1", first), write("2", `{"command":"Add-Content x b"}`), write("3", first),
	})
	if ran != 2 || out[0].errMsg != "" || out[1].errMsg != "" || !out[2].blocked || out[2].errMsg != "duplicate command in batch" {
		t.Fatalf("same-batch writes: ran=%d outcomes=%+v", ran, out)
	}
	// A blocked duplicate is not a second success. One more batch may
	// perform the original write, then the turn-wide repeat guard takes over.
	_, retry := a.executeBatchOutcomes(t.Context(), []provider.ToolCall{write("4", first)})
	_, repeat := a.executeBatchOutcomes(t.Context(), []provider.ToolCall{write("5", first)})
	if ran != 3 || retry[0].errMsg != "" || !repeat[0].blocked || !strings.Contains(repeat[0].output, "[loop guard]") {
		t.Fatalf("cross-batch writes: ran=%d retry=%+v repeat=%+v", ran, retry, repeat)
	}
}

func TestDispatchCommandReservation(t *testing.T) {
	cmd := dispatchCommand{fakeTool{name: "exec_command"}}
	conflict := provider.ToolCall{Name: cmd.name, Arguments: `{"command":"fixture","run_in_background":true,"yield_time_ms":0}`}
	if _, got := (dispatchBatch{}).preflight(cmd, conflict); !strings.Contains(got.output, "omit yield_time_ms") {
		t.Fatalf("missing foreground/background correction: %+v", got)
	}
	for _, tc := range []struct{ first, second string }{
		{`{"command":"Add-Content x 'a b'","description":"one"}`, `{"description":"two","command":"Add-Content x 'a b'","yield_time_ms":0}`},
		{`{"command":"fixture","run_in_background":true}`, `{"run_in_background":true,"command":"fixture"}`},
		{`{"command":"fixture","yield_time_ms":0}`, `{"run_in_background":true,"command":"fixture"}`},
	} {
		b := dispatchBatch{}
		check := func(batch dispatchBatch, raw string, blocked bool) progressDigest {
			t.Helper()
			key, out := batch.preflight(cmd, provider.ToolCall{Name: cmd.name, Arguments: raw})
			if out.blocked != blocked || (out.errMsg != "") != blocked {
				t.Fatalf("%s: %+v", raw, out)
			}
			return key
		}
		check(b, tc.first, false) // no start after a denial
		b.starting(check(b, tc.second, false))
		check(b, tc.first, true)
		check(b, `{"command":"Add-Content x 'a  b'"}`, false)
		check(b, `{"command":"Add-Content x 'a b'","workdir":"other"}`, false)
		check(dispatchBatch{}, tc.first, false)
		if key := check(b, `{"command":"Get-Content x"}`, false); key != (progressDigest{}) {
			t.Fatal("read reserved as a write")
		}
	}
}

func TestDispatchOrderingBarriers(t *testing.T) {
	for _, name := range []string{"wait", "job_output", "bash_output", "tool_search", "present", "exec_command", "bash", "host_command"} {
		if !dispatchBarrier(name) {
			t.Errorf("%s must serialize", name)
		}
	}
	if dispatchBarrier("grep") || dispatchBarrier("ls") || dispatchBarrier("read_file") {
		t.Fatal("ordinary reads must remain parallelizable")
	}
}

func TestDispatchReadWriteSegmentStarts(t *testing.T) {
	// Check each start, not just total wall time: neither pair may straddle
	// the writer, and serializing even one pair must fail.
	synctest.Test(t, func(t *testing.T) {
		const delay = 100 * time.Millisecond
		start := time.Now()
		reg := tool.NewRegistry()
		var calls []provider.ToolCall
		for i, name := range []string{"ro1", "ro2", "rw", "ro3", "ro4"} {
			want := [...]time.Duration{0, 0, delay, 2 * delay, 2 * delay}[i]
			reg.Add(batchCancellationTool{fakeTool: fakeTool{name: name, readOnly: name != "rw"}, run: func(context.Context) (string, error) {
				if got := time.Since(start); got != want {
					t.Errorf("%s started at %v, want %v", name, got, want)
				}
				time.Sleep(delay)
				return name, nil
			}})
			calls = append(calls, provider.ToolCall{ID: name, Name: name})
		}
		a := New(nil, reg, NewSession(""), Options{}, event.Discard)
		got := a.executeBatch(t.Context(), calls)
		if strings.Join(got, ",") != "ro1,ro2,rw,ro3,ro4" || time.Since(start) != 3*delay {
			t.Fatalf("results=%v elapsed=%v", got, time.Since(start))
		}
	})
}
