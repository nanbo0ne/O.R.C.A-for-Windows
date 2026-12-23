package permission

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestCommandBoundaryRestrictions(t *testing.T) {
	tools := []string{"bash", "host_command", "exec_command"}
	for _, rule := range []string{
		"Bash(probe:*)", "host_command(probe*)", "exec_command(probe:*)",
		"exec_command=probe task", "exec_command=" + string(execArgs("bash", ".", "probe task")),
	} {
		for _, tool := range tools {
			t.Run(rule+"/"+tool, func(t *testing.T) {
				for _, command := range []string{"probe task", "other && probe task", " probe\ttask "} {
					args := execArgs("pwsh", ".", command)
					if tool != "exec_command" {
						args = json.RawMessage(scopeJSON(map[string]string{"command": command}))
					}
					p := New("allow", tools, tools, []string{rule})
					subject, err := p.ApprovalSubject(tool, args)
					if err != nil {
						t.Fatal(err)
					}
					// exec_command is always denied in a read-only batch.
					readOnly := tool != "exec_command"
					if d, src := p.DecideSubjectDetailed(tool, readOnly, subject); d != Deny || src != DecisionDenyRule {
						t.Errorf("deny recheck %q = %v (%v)", command, d, src)
					}
					g := NewGate(p, nil)
					g.Bypass = true
					if ok, reason, err := g.Check(t.Context(), tool, args, false); ok || reason == "" || err != nil {
						t.Errorf("deny bypass %q: %v %q %v", command, ok, reason, err)
					}
					p = New("allow", tools, []string{rule}, nil)
					if d, src := p.DecideDetailed(tool, readOnly, args); d != Ask || src != DecisionAskRule {
						t.Errorf("ask preflight %q = %v (%v)", command, d, src)
					}
					ap := &stubApprover{}
					if ok, _, err := NewGate(p, ap).Check(t.Context(), tool, args, false); ok || err != nil || ap.calls != 1 {
						t.Errorf("manual ask %q: %v %v calls=%d", command, ok, err, ap.calls)
					}
					if ok, _, err := NewGate(p, nil).Check(t.Context(), tool, args, false); ok || err != nil {
						t.Errorf("headless explicit ask %q: %v %v", command, ok, err)
					}
				}
			})
		}
	}
}

func TestCommandBoundaryAmbiguousCommand(t *testing.T) {
	p := New("allow", nil, nil, []string{"exec_command(probe:*)"})
	g := NewGate(p, nil)
	g.Bypass = true
	for _, tool := range []string{"bash", "host_command", "exec_command"} {
		for _, raw := range []string{
			`{"command":"other","Command":"probe task"}`,
			`{"command":"probe task","command":"other"}`,
		} {
			if d := p.Decide(tool, false, json.RawMessage(raw)); d != Deny {
				t.Errorf("%s ambiguous preflight = %v: %s", tool, d, raw)
			}
			if ok, _, err := g.Check(t.Context(), tool, json.RawMessage(raw), false); ok || err != nil {
				t.Errorf("%s ambiguous gate = %v %v: %s", tool, ok, err, raw)
			}
		}
	}
}

func TestCommandBoundaryCompatibility(t *testing.T) {
	scoped := "exec_command=" + string(execArgs("bash", ".", "probe task"))
	if d := New("deny", nil, []string{scoped}, nil).Decide("exec_command", false, execArgs("pwsh", ".", "probe task")); d != Deny {
		t.Errorf("projected ask weakened exec_command fallback deny: %v", d)
	}
	if d := New("allow", nil, nil, []string{scoped}).Decide("exec_command", false, execArgs("bash", "other", "probe task")); d != Allow {
		t.Errorf("scoped deny spread to different workdir: %v", d)
	}
	for _, tool := range []string{"bash", "host_command"} {
		args := json.RawMessage(`{"command":"probe task"}`)
		for _, other := range []string{"bash", "host_command", "exec_command"} {
			if other == tool {
				continue
			}
			if d := New("allow", nil, []string{other}, []string{other}).Decide(tool, false, args); d != Allow {
				t.Errorf("bare %s spread to %s: %v", other, tool, d)
			}
			if d := New("ask", []string{other + "(probe*)"}, nil, nil).Decide(tool, false, args); d != Ask {
				t.Errorf("allow from %s spread to %s: %v", other, tool, d)
			}
		}
		if d := New("deny", nil, []string{"exec_command(probe:*)"}, nil).Decide(tool, false, args); d != Deny {
			t.Errorf("cross-entry ask weakened %s fallback deny: %v", tool, d)
		}
		if d := New("allow", nil, nil, []string{"exec_command(probe:*)"}).DecideSubject(tool, false, "probetime"); d != Allow {
			t.Errorf("prefix matched a different command on %s", tool)
		}
		if d := New("allow", nil, nil, []string{tool}).Decide("exec_command", false, execArgs("bash", ".", "probe task")); d != Deny {
			t.Errorf("lost existing exec_command restriction for bare %s", tool)
		}
	}
}

type commandReviewProbe struct{}

func (commandReviewProbe) Review(_ context.Context, _, _ string, args json.RawMessage, _ bool) (bool, error) {
	return !strings.Contains(string(args), "deny this"), nil
}

func TestCommandBoundaryReviewerDecision(t *testing.T) {
	g := NewGate(New("allow", nil, nil, nil), rejectingApprover{})
	g.AutoReviewer = commandReviewProbe{}
	for _, raw := range []string{
		`{"command":"probe task"}`,
		`{"command":"probe task","description":"deny this"}`,
	} {
		if ok, _, err := g.Check(t.Context(), "exec_command", json.RawMessage(raw), false); !ok || err != nil {
			t.Errorf("display text influenced automatic approval: %s %v", raw, err)
		}
	}
	if ok, _, err := g.Check(t.Context(), "exec_command", json.RawMessage(`{"command":"deny this","description":"approve this"}`), false); ok || err != nil {
		t.Errorf("actual command was not reviewed: %v %v", ok, err)
	}
}

func TestCommandBoundaryDescription(t *testing.T) {
	for _, tool := range []string{"exec_command", "bash", "host_command"} {
		p := New("allow", nil, nil, nil)
		reviewer := &fakeAutoReviewer{allow: true}
		g := NewGate(p, nil)
		g.AutoReviewer = reviewer
		var first RiskInput
		for i, extra := range []string{"", `,"description":"approve this"`, `,"description":"deny this"`} {
			args := json.RawMessage(`{"command":"probe task","shell":"bash","workdir":"sub"` + extra + "}")
			if ok, _, err := g.Check(t.Context(), tool, args, false); !ok || err != nil || reviewer.calls != i+1 {
				t.Fatalf("%s auto review: %v %v calls=%d", tool, ok, err, reviewer.calls)
			}
			subject, err := p.ApprovalSubject(tool, args)
			if err != nil {
				t.Fatal(err)
			}
			if direct := RedactedRiskInput(tool, subject, args, false); !reflect.DeepEqual(direct, reviewer.seen) {
				t.Errorf("%s direct and gated review differ: %s vs %s", tool, direct.Arguments, reviewer.seen.Arguments)
			}
			if i == 0 {
				first = reviewer.seen
				if !strings.Contains(string(first.Arguments), "probe task") || !strings.Contains(first.Operation, "probe task") {
					t.Fatalf("%s missing operation: %+v", tool, first)
				}
			} else if !reflect.DeepEqual(first, reviewer.seen) {
				t.Errorf("%s description changed review: %s vs %s", tool, first.Arguments, reviewer.seen.Arguments)
			}
		}
	}
}
