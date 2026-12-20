package permission

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func syntheticEdit(change string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"id":"automation-1","revision":%q,%s}`, strings.Repeat("a", 64), change))
}

func TestAutomationEditAlwaysAsksWithoutGrant(t *testing.T) {
	const tool = "automation_edit"
	first := syntheticEdit(`"label":"Synthetic"`)
	for _, mode := range []string{"ask", "allow"} {
		t.Run(mode, func(t *testing.T) {
			legacy := []string{tool, tool + "(*)", tool + "=automation-1", tool + "=" + string(first)}
			p := New(mode, legacy, nil, nil)
			a := &scopeApprover{remember: true}
			reviewer := &fakeAutoReviewer{allow: true}
			g := NewGate(p, a)
			g.AutoReviewer = reviewer
			g.OnRemember = func(string) { t.Fatal("stored edit approval") }
			for i, args := range []json.RawMessage{first, first, syntheticEdit(`"interval_seconds":600`), first} {
				g.Bypass = i >= 2
				subject, err := p.ApprovalSubject(tool, args)
				if err != nil || subject != string(args) || p.Decide(tool, false, args) != Ask ||
					p.DecideSubject(tool, false, subject) != Ask {
					t.Fatalf("incomplete scope: %q %v", subject, err)
				}
				if ok, _, err := g.Check(t.Context(), tool, args, false); !ok || err != nil ||
					len(a.subjects) != i+1 || a.subjects[i] != subject || reviewer.calls != 0 {
					t.Fatalf("missing explicit approval at step %d: %v %v", i, ok, err)
				}
				if SessionGrantKey(tool, subject) != "" || RememberRuleForScope(tool, subject) != "" ||
					len(g.Policy.Allow) != len(legacy) {
					t.Fatal("created a reusable edit authorization")
				}
				for _, grant := range legacy {
					if RuleMatchesString(grant, tool, subject) {
						t.Fatalf("accepted legacy grant %q", grant)
					}
				}
			}
			g.Approver = rejectingApprover{}
			if ok, _, _ := g.Check(t.Context(), tool, first, false); ok {
				t.Fatal("refusal overridden by an old grant or bypass")
			}
			g.Approver = nil
			if ok, _, _ := g.Check(t.Context(), tool, first, false); ok {
				t.Fatal("edit allowed without an approver")
			}
		})
	}
}

func TestAutomationEditDenialsBeforeApproval(t *testing.T) {
	const tool = "automation_edit"
	args := syntheticEdit(`"daily_time":"12:05"`)
	for _, rule := range []string{tool, tool + "(automation-*)", tool + "=automation-1", tool + "=" + string(args)} {
		a := &scopeApprover{}
		g := NewGate(New("allow", []string{tool}, []string{tool}, []string{rule}), a)
		g.Bypass = true
		if ok, _, _ := g.Check(t.Context(), tool, args, false); ok || len(a.subjects) != 0 {
			t.Errorf("ignored deny %q", rule)
		}
	}
	if New("deny", []string{tool}, nil, nil).Decide(tool, false, args) != Deny ||
		New("allow", nil, nil, nil).Decide(tool, true, args) != Deny {
		t.Fatal("deny mode or read-only preflight allowed editing")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	g := NewGate(New("allow", nil, nil, nil), &scopeApprover{})
	if ok, _, err := g.Check(ctx, tool, args, false); ok || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled request: %v %v", ok, err)
	}
	if !RequiresExplicitApproval(tool) || RequiresExplicitApproval("automation_cancel") || RequiresExplicitApproval("automation_list") {
		t.Fatal("unexpected one-shot tool set")
	}
}

func TestAutomationEditRejectsAmbiguousApproval(t *testing.T) {
	a := &scopeApprover{}
	g := NewGate(New("allow", nil, nil, nil), a)
	g.Bypass = true
	for _, raw := range []json.RawMessage{
		[]byte(`{}`), []byte(`{"id":"automation-1","label":"Test"}`),
		syntheticEdit(`"id":"automation-2","label":"New"`),
		syntheticEdit(`"label":"New","Label":"Other"`),
		syntheticEdit(`"interval_seconds":600,"daily_time":"12:00"`),
		syntheticEdit(`"label":"New","status":"paused"`),
		syntheticEdit(`"label":"New","command":"synthetic"`),
		syntheticEdit(`"label":null`), syntheticEdit(`"label":"a\u202eb"`),
		syntheticEdit(`"weekly_time":"09:00"`),
	} {
		if ok, _, _ := g.Check(t.Context(), "automation_edit", raw, false); ok || len(a.subjects) != 0 {
			t.Fatalf("ambiguous edit reached approval: %s", raw)
		}
	}
}
