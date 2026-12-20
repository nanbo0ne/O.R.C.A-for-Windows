package permission

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func projectedScope(t *testing.T, name, args string) delegationScope {
	t.Helper()
	raw := json.RawMessage(args)
	subject, err := New("ask", nil, nil, nil).ApprovalSubject(name, raw)
	var s delegationScope
	if err != nil || len(subject) > 512 || json.Unmarshal([]byte(subject), &s) != nil || s.Kind != name {
		t.Fatalf("invalid %s projection: %q (%v)", name, subject, err)
	}
	risk := RedactedRiskInput(name, "PRIVATE-selector", raw, false)
	if strings.Contains(subject, "PRIVATE") || strings.Contains(scopeJSON(risk), "PRIVATE") {
		t.Fatalf("private field escaped: %s / %+v", subject, risk)
	}
	safe := s
	safe.Label = ""
	if risk.Operation != scopeJSON(safe) {
		t.Fatalf("risk input should retain only operations and counts: %+v", risk)
	}
	return s
}

func TestDelegationTaskProjection(t *testing.T) {
	s := projectedScope(t, "task", `{
		"description":"Task-42 Inspect module", "prompt":"PRIVATE-instructions", "continue_from":"PRIVATE-id",
		"images":["PRIVATE-image"],"tools":["read_file","grep","read_file"],
		"run_in_background":true,"max_steps":8,"model":"PRIVATE-model"
	}`)
	if s.Label != "Task-42 Inspect module" || !s.Background || s.MaxSteps != 8 || s.Images != 1 || !s.Resume ||
		s.Access != "read" || s.Inherited || !slices.Equal(s.Operations, []string{"read_file", "grep"}) {
		t.Fatalf("task: %+v", s)
	}
	for _, args := range []string{`{"prompt":"PRIVATE"}`, `{"tools":[]}`} {
		if s := projectedScope(t, "task", args); !s.Inherited || s.Access != "possible" {
			t.Fatalf("empty tool list inherits capabilities: %+v", s)
		}
	}
	s = projectedScope(t, "task", `{"tools":["read_file","exec_command","PRIVATE-plugin"]}`)
	if s.Access != "possible" || !slices.Equal(s.Operations, []string{"read_file", "exec_command", "other"}) {
		t.Fatalf("ambiguous capabilities: %+v", s)
	}
	s = projectedScope(t, "task", `{"tools":[`+strings.Repeat(`"PRIVATE-plugin",`, 4096)+`"apply_patch","bash"]}`)
	if s.Access != "write" || len(s.Operations) != 3 {
		t.Fatalf("late write lost: %+v", s)
	}
}

func TestDelegationWorkflowProjection(t *testing.T) {
	s := projectedScope(t, "workflow", `{
		"id":"batch-42","resume":true,"parallel":1,"retries":1,
		"items":[{"name":"PRIVATE-first"},{"name":"PRIVATE-second"}],
		"steps":[{"id":"PRIVATE-stage","tool":"read_file","args":{"file_path":"PRIVATE-path"}},
			{"id":"save","tool":"write_file","args":{"file_path":"result.txt","content":"PRIVATE-body"}},
			{"id":"verify","tool":"read_file","args":{"file_path":"result.txt"}}]
	}`)
	if s.Label != "batch-42" || !s.Resume || s.Parallel != 1 || s.Retries != 1 ||
		s.Items != 2 || s.Steps != 3 || s.Access != "write" ||
		!slices.Equal(s.Operations, []string{"read_file", "write_file"}) {
		t.Fatalf("workflow: %+v", s)
	}
	s = projectedScope(t, "workflow", `{"steps":[{"tool":"ls"}]}`)
	if s.Items != 1 || s.Parallel != 1 || s.Access != "read" || s.Steps != 1 {
		t.Fatalf("default batch: %+v", s)
	}
	s = projectedScope(t, "workflow", `{"items":[{},{}],"parallel":2,"steps":[{"id":"list","tool":"ls","args":{}}]}`)
	if s.Items != 2 || s.Parallel != 2 || s.Access != "read" {
		t.Fatalf("parallel reads: %+v", s)
	}
}

func TestDelegationPrivateOrUnknownScope(t *testing.T) {
	for _, label := range []string{"PRIVATE prompt", "PRIVATE   Prompt", "api_key PRIVATE", "sk-PRIVATE", "ghp_PRIVATE",
		"PRIVATE\ntext", "PRIVATE\u202etext", "PRIVATE.txt/else", "PRIVATE" + strings.Repeat("x", 60)} {
		args := scopeJSON(map[string]any{"description": label, "prompt": "PRIVATE prompt"})
		if s := projectedScope(t, "task", args); s.Label != "" {
			t.Fatalf("unsafe label: %+v", s)
		}
	}
	if s := projectedScope(t, "workflow", `{"id":"token_PRIVATE","steps":[{"tool":"grep"}]}`); s.Label != "" {
		t.Fatalf("unsafe ID: %+v", s)
	}
	for _, name := range []string{"task", "workflow"} {
		for _, args := range []string{`{"PRIVATE":`, `{"tools":42,"steps":42}`,
			`{"prompt":"` + strings.Repeat("z", 256<<10) + `","tools":["read_file"],"steps":[{"tool":"ls"}]}`} {
			if s := projectedScope(t, name, args); s.Access != "possible" || s.Label != "" || len(s.Operations) != 0 {
				t.Fatalf("unknown scope: %+v", s)
			}
		}
	}
}

type delegationApprover struct {
	allow    bool
	subjects []string
	previews []string
}

type delegationReview struct {
	auto  bool
	input RiskInput
}

func (r *delegationReview) Review(_ context.Context, name, subject string, args json.RawMessage, ro bool) (bool, error) {
	r.input = RedactedRiskInput(name, subject, args, ro)
	return r.auto, nil
}

func TestDelegationAutoReviewAndManualFallback(t *testing.T) {
	for name, args := range map[string]json.RawMessage{
		"task":     json.RawMessage(`{"description":"Inspect","prompt":"PRIVATE","tools":["read_file"]}`),
		"workflow": json.RawMessage(`{"id":"Inspect","steps":[{"id":"list","tool":"ls","args":{"path":"PRIVATE"}}]}`),
	} {
		a := &delegationApprover{}
		r := &delegationReview{auto: true}
		g := NewGate(New("allow", nil, nil, nil), a)
		g.AutoReviewer = r
		for _, tc := range []struct {
			auto, manual bool
			prompts      int
		}{{true, false, 0}, {false, false, 1}, {false, true, 2}} {
			r.auto, a.allow = tc.auto, tc.manual
			ok, _, err := g.Check(context.Background(), name, args, false)
			if err != nil || ok != (tc.auto || tc.manual) || len(a.subjects) != tc.prompts {
				t.Fatalf("%s approval flow: %v %v %+v", name, ok, err, tc)
			}
			input := scopeJSON(r.input)
			if strings.Contains(input, "PRIVATE") || strings.Contains(input, "Inspect") || !strings.Contains(r.input.Operation, "operations") {
				t.Fatalf("unexpected risk data: %s", input)
			}
		}
		if !strings.Contains(a.subjects[0], "Inspect") || strings.Contains(a.subjects[0], "PRIVATE") {
			t.Fatalf("manual preview: %v", a.subjects)
		}
	}
}

func (a *delegationApprover) Approve(_ context.Context, _, subject string, args json.RawMessage) (bool, bool, error) {
	a.subjects = append(a.subjects, subject)
	a.previews = append(a.previews, string(args))
	return a.allow, true, nil // a legacy client requesting persistent permission
}

func TestDelegationApprovalIsNeverAGrant(t *testing.T) {
	for name, args := range map[string]string{
		"task":     `{"description":"Review","prompt":"PRIVATE-first","tools":["read_file"]}`,
		"workflow": `{"id":"batch","steps":[{"tool":"edit_file","args":{"new_string":"PRIVATE-first"}}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			a := &delegationApprover{allow: true}
			g := NewGate(New("ask", nil, nil, []string{"Edit(protected/*)"}), a)
			g.OnRemember = func(rule string) { t.Fatalf("unexpected remember: %q", rule) }
			for _, call := range []string{args, strings.ReplaceAll(args, "first", "second")} {
				if ok, _, err := g.Check(context.Background(), name, json.RawMessage(call), false); err != nil || !ok {
					t.Fatalf("manual approval: %v %v", ok, err)
				}
			}
			if len(a.subjects) != 2 || a.subjects[0] == "" || a.subjects[0] != a.subjects[1] ||
				strings.Contains(a.subjects[0], "PRIVATE") || !slices.Equal(a.subjects, a.previews) || len(g.Policy.Allow) != 0 {
				t.Fatalf("approval reuse or raw preview: %+v", a)
			}
			for _, s := range []string{"", a.subjects[0], "legacy"} {
				if SessionGrantKey(name, s) != "" || SessionGrantRuleForScope(name, s) != "" || RememberRuleForScope(name, s) != "" ||
					RuleMatchesString(name, name, s) || RuleMatchesString(name+"="+s, name, s) {
					t.Fatalf("reusable grant: %s %q", name, s)
				}
			}
			a.allow = false
			if ok, _, err := g.Check(context.Background(), name, json.RawMessage(args), false); err != nil || ok || len(a.subjects) != 3 {
				t.Fatalf("refusal ignored: %v %v", ok, err)
			}
			if ok, _, _ := g.Check(context.Background(), "edit_file", json.RawMessage(`{"file_path":"protected/example"}`), false); ok || len(a.subjects) != 3 {
				t.Fatal("child deny changed")
			}
		})
	}
}

func TestDelegationPolicyDoesNotMatchDisplayText(t *testing.T) {
	for _, name := range []string{"task", "workflow"} {
		args := json.RawMessage(`{"prompt":"PRIVATE", "steps":[{"tool":"ls"}]}`)
		for _, tc := range []struct {
			p    Policy
			want Decision
		}{
			{New("ask", []string{name + "(*)"}, nil, nil), Ask},
			{New("allow", nil, []string{name + "(*)"}, []string{name + "(*)"}), Allow},
			{New("ask", []string{name}, nil, nil), Allow},
			{New("allow", []string{name}, []string{name}, nil), Ask},
			{New("allow", []string{name}, []string{name}, []string{name}), Deny},
		} {
			subject, err := tc.p.ApprovalSubject(name, args)
			if err != nil || tc.p.Decide(name, false, args) != tc.want || tc.p.DecideSubject(name, false, subject) != tc.want {
				t.Fatalf("policy drift: %s %s %+v", name, subject, tc)
			}
			a := &delegationApprover{}
			g := NewGate(tc.p, a)
			g.Bypass = tc.want == Deny
			if ok, _, err := g.Check(context.Background(), name, args, false); err != nil || ok != (tc.want == Allow) || (len(a.subjects) == 1) != (tc.want == Ask) {
				t.Fatalf("gate drift: %s %v %+v", name, ok, tc)
			}
		}
		p := New("ask", []string{name + "(allowed)"}, []string{name + "(PRIVATE-review)"}, []string{name + "(PRIVATE-denied)"})
		for path, want := range map[string]Decision{"PRIVATE-review": Ask, "PRIVATE-denied": Deny, "allowed": Allow} {
			raw := json.RawMessage(scopeJSON(map[string]string{"path": path}))
			subject, _ := p.ApprovalSubject(name, raw)
			if strings.Contains(subject, "PRIVATE") || p.Decide(name, false, raw) != want {
				t.Fatalf("legacy selector lost: %s %s", name, subject)
			}
			queued := p
			queued.Mode = Allow
			if got := queued.DecideSubject(name, false, subject); got != want {
				t.Fatalf("queue recheck: %s %s got %s want %s", name, subject, got, want)
			}
		}
	}
}
