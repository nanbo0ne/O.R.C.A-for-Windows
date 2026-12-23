package permission

import (
	"encoding/json"
	"testing"
)

// These are inert approval inputs. No shell or executor is involved.
func commandApprovalArgs(tool, command string) json.RawMessage {
	if tool == "exec_command" {
		return execArgs("bash", ".", command)
	}
	return json.RawMessage(scopeJSON(map[string]string{"command": command}))
}

func TestCommandDangerApproval(t *testing.T) {
	for _, tool := range []string{"exec_command", "bash", "host_command"} {
		t.Run(tool, func(t *testing.T) {
			for _, command := range []string{"git reset --hard fixture", "echo fixture && GIT\tCLEAN -fd"} {
				args := commandApprovalArgs(tool, command)
				p := New("allow", []string{tool}, nil, nil)
				subject, err := p.ApprovalSubject(tool, args)
				if err != nil {
					t.Fatal(err)
				}
				if d, src := p.DecideSubjectDetailed(tool, false, subject); d != Ask || src != DecisionAskRule {
					t.Errorf("%q cached allow displaced manual review: %v (%v)", command, d, src)
				}
				if ok, reason, err := NewGate(p, nil).Check(t.Context(), tool, args, false); ok || reason == "" || err != nil {
					t.Errorf("%q missing approver: %v %q %v", command, ok, reason, err)
				}
				ap := &stubApprover{allow: true, remember: true}
				review := &fakeAutoReviewer{allow: true}
				g := NewGate(New("allow", nil, nil, nil), ap)
				g.AutoReviewer = review
				g.OnRemember = func(rule string) { t.Errorf("remembered dangerous command: %q", rule) }
				for i := 1; i <= 2; i++ {
					if ok, _, err := g.Check(t.Context(), tool, args, false); !ok || err != nil || ap.calls != i || review.calls != 0 {
						t.Errorf("%q call %d: allow=%v err=%v approvals=%d automatic=%d", command, i, ok, err, ap.calls, review.calls)
					}
				}
				if d := New("deny", []string{tool}, nil, nil).Decide(tool, false, args); d != Deny {
					t.Errorf("%q deny mode returned %v", command, d)
				}
				g = NewGate(New("ask", nil, nil, nil), rejectingApprover{})
				g.Bypass = true
				if ok, _, err := g.Check(t.Context(), tool, args, false); !ok || err != nil {
					t.Errorf("YOLO did not bypass ask: %v %v", ok, err)
				}
				g.Policy = New("allow", nil, nil, []string{"exec_command(git:*)", "exec_command(GIT:*)"})
				if ok, _, err := g.Check(t.Context(), tool, args, false); ok || err != nil {
					t.Errorf("YOLO bypassed explicit deny: %v %v", ok, err)
				}
			}
		})
	}
}

func TestCommandApprovalNeverCached(t *testing.T) {
	for _, tool := range []string{"exec_command", "bash", "host_command"} {
		t.Run(tool, func(t *testing.T) {
			for _, command := range []string{"git push --force fixture", "GIT RESET --hard fixture", "one && two", "probe password=synthetic"} {
				args := commandApprovalArgs(tool, command)
				p := New("ask", nil, nil, nil)
				subject, err := p.ApprovalSubject(tool, args)
				if err != nil {
					t.Fatal(err)
				}
				if SessionGrantKey(tool, subject) != "" || RememberRuleForScope(tool, subject) != "" ||
					RuleMatchesString(tool, tool, subject) || RuleMatchesString(tool+"="+subject, tool, subject) {
					t.Errorf("reusable permission for %q", command)
				}
				ap := &stubApprover{allow: true, remember: true}
				g := NewGate(p, ap)
				g.OnRemember = func(string) { t.Errorf("persisted %q", command) }
				for range 2 {
					if ok, _, err := g.Check(t.Context(), tool, args, false); !ok || err != nil {
						t.Fatalf("one-shot approval failed: %v %v", ok, err)
					}
				}
				if ap.calls != 2 || len(g.Policy.Allow) != 0 {
					t.Errorf("approval cached for %q", command)
				}
			}
		})
	}
}

func TestCommandApprovalUsesActualCommand(t *testing.T) {
	args := json.RawMessage(`{"command":"git reset --hard fixture","extra":1e500}`)
	for _, tool := range []string{"exec_command", "bash", "host_command"} {
		p := New("allow", []string{tool}, nil, nil)
		if d := p.Decide(tool, false, args); d == Allow {
			t.Errorf("%s lost dangerous command during subject extraction", tool)
		}
		if ok, _, err := NewGate(p, nil).Check(t.Context(), tool, args, false); ok || err != nil {
			t.Errorf("%s allowed without review: %v %v", tool, ok, err)
		}
		g := NewGate(New("deny", nil, nil, nil), nil)
		g.Bypass = true
		if ok, _, err := g.Check(t.Context(), tool, commandApprovalArgs(tool, "git reset --hard fixture"), false); ok || err != nil {
			t.Errorf("%s ignored deny-mode danger restriction: %v %v", tool, ok, err)
		}
	}
}

func TestCommandApprovalHeadless(t *testing.T) {
	for _, tool := range []string{"exec_command", "bash", "host_command"} {
		args := commandApprovalArgs(tool, "probe task")
		for _, g := range []*Gate{
			NewGate(New("allow", nil, []string{tool}, nil), nil),
			{Policy: New("allow", nil, nil, nil), AutoReviewer: &fakeAutoReviewer{allow: false}},
		} {
			if ok, reason, err := g.Check(t.Context(), tool, args, false); ok || reason == "" || err != nil {
				t.Errorf("%s missing manual review: %v %q %v", tool, ok, reason, err)
			}
		}
		if ok, _, err := NewGate(New("ask", nil, nil, nil), nil).Check(t.Context(), tool, args, false); !ok || err != nil {
			t.Errorf("%s changed ordinary headless fallback: %v %v", tool, ok, err)
		}
	}
}
