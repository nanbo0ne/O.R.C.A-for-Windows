package permission

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
)

func execArgs(shell, directory, command string) json.RawMessage {
	b, _ := json.Marshal(commandScope{Shell: shell, Workdir: directory, Command: command})
	return b
}

func TestExecCommandRestrictionsCrossShells(t *testing.T) {
	for _, rule := range []string{"Bash(block:*)", "bash(block *)", "host_command(block*)", "exec_command(block:*)"} {
		p := New("allow", []string{"exec_command", "Bash(block:*)"}, nil, []string{rule})
		g := NewGate(p, &scopeApprover{})
		g.Bypass = true
		for _, shell := range []string{"bash", "powershell", "pwsh", "cmd", ""} {
			for _, command := range []string{"block task", " block\targ ", "echo x; block task", "x && block task", "block task | y"} {
				args := execArgs(shell, "", command)
				subject, err := p.ApprovalSubject("exec_command", args)
				if err != nil || p.DecideSubject("exec_command", false, subject) != Deny {
					t.Fatalf("%s recheck accepted %s %s: %v", rule, shell, command, err)
				}
				if ok, _, err := g.Check(t.Context(), "exec_command", args, false); ok || err != nil {
					t.Fatalf("%s allowed %s %s: %v", rule, shell, command, err)
				}
			}
		}
	}
	p := New("allow", []string{"exec_command"}, []string{"host_command(review:*)"}, []string{"Bash(no:*)"})
	for _, tc := range []struct {
		command string
		want    Decision
	}{
		{"review task", Ask},
		{"REVIEW task", Ask},
		{"git reset --hard HEAD", Ask},
		{"echo hi; git clean -fd", Ask},
		{"review; no task", Deny},
		{"not-blocked", Allow},
	} {
		if d := p.Decide("exec_command", false, execArgs("powershell", ".", tc.command)); d != tc.want {
			t.Errorf("%q = %v, want %v", tc.command, d, tc.want)
		}
	}
}

func TestExecCommandAllowsAreShellBound(t *testing.T) {
	p := New("ask", []string{"Bash(go test:*)", "PowerShell(Get-Item:*)", "cmd(dir:*)", "host_command(build*)"}, nil, nil)
	p.WorkspaceDir = t.TempDir()
	for _, tc := range []struct {
		shell, workdir, command string
		want                    Decision
	}{
		{"bash", "", "go test ./...", Allow},
		{"powershell", "", "go test ./...", Ask},
		{"pwsh", "", "go test ./...", Ask},
		{"cmd", "", "go test ./...", Ask},
		{"", "", "go test ./...", Ask},
		{"bash", "other", "go test ./...", Ask},
		{"bash", "", "go test ./...; other", Ask},
		{"bash", "", "go testing", Ask},
		{"powershell", "", "Get-Item file", Allow},
		{"pwsh", "", "Get-Item file", Allow},
		{"bash", "", "Get-Item file", Ask},
		{"powershell", "", "Get-Item file | action", Ask},
		{"cmd", "", "dir path", Allow},
		{"cmd", "", "dir %input%", Ask},
		{"cmd", "", "build all", Ask},
		{"invalid", "", "go test ./...", Deny},
		{"bash", "../outside", "go test ./...", Deny},
	} {
		if d := p.Decide("exec_command", false, execArgs(tc.shell, tc.workdir, tc.command)); d != tc.want {
			t.Errorf("exec_command %+v = %v", tc, d)
		}
	}
}

func TestExecCommandExactGrant(t *testing.T) {
	p := New("ask", nil, nil, nil)
	p.WorkspaceDir = t.TempDir()
	ap := &scopeApprover{remember: true}
	g := NewGate(p, ap)
	var saved string
	g.OnRemember = func(rule string) { saved = rule }
	args := execArgs("bash", "sub", "go test ./one")
	if ok, _, err := g.Check(t.Context(), "exec_command", args, false); !ok || err != nil {
		t.Fatal(err)
	}
	subject, _ := p.ApprovalSubject("exec_command", args)
	if saved == "" || saved != SessionGrantKey("exec_command", subject) ||
		!RuleMatchesString(saved, "exec_command", subject) || g.Policy.Decide("exec_command", false, args) != Allow {
		t.Fatalf("grant %q failed", saved)
	}
	for _, changed := range []json.RawMessage{execArgs("pwsh", "sub", "go test ./one"), execArgs("bash", "sub", "go test ./two"),
		execArgs("bash", "other", "go test ./one")} {
		key, _ := p.ApprovalSubject("exec_command", changed)
		if RuleMatchesString(saved, "exec_command", key) || g.Policy.Decide("exec_command", false, changed) != Ask {
			t.Errorf("grant reused by %s", changed)
		}
	}
	for _, legacy := range []string{"exec_command", "Bash(go test:*)", "host_command"} {
		if RuleMatchesString(legacy, "exec_command", subject) {
			t.Errorf("unexpected session grant %s", legacy)
		}
	}
}

func TestSessionChannelsNoBypass(t *testing.T) {
	for _, tc := range []struct{ name, args, deny string }{
		{"write_stdin", `{"session_id":"one","chars":"fragment"}`, "bash(block:*)"},
		{"write_stdin", `{"session_id":"one","chars":"\n"}`, "exec_command(block*)"},
		{"write_stdin", `{"session_id":"one","close_stdin":true}`, "host_command"},
		{"write_stdin", `{"session_id":"one","stop":true}`, "job_kill"},
		{"write_stdin", `{"session_id":"one","stop":true}`, "kill_shell"},
		{"job_kill", `{"session_id":"one"}`, "host_kill_process"},
		{"job_kill", `{"session_id":"one"}`, "kill_shell(one)"},
		{"node_repl_exec", `{"code":"run()"}`, "bash(node:*)"},
		{"python_repl_exec", `{"code":"run()"}`, "exec_command"},
		{"node_repl_exec", `{"code":"blocked()","command":"unrelated"}`, "node_repl_exec(blocked*)"},
		{"python_repl_exec", `{"code":"blocked()","session_id":"allow"}`, "python_repl_exec(blocked*)"},
	} {
		args := json.RawMessage(tc.args)
		g := NewGate(New("allow", []string{tc.name}, nil, []string{tc.deny}), nil)
		g.Bypass = true
		if ok, _, err := g.Check(t.Context(), tc.name, args, false); ok || err != nil {
			t.Errorf("bypassed %s through %s %s", tc.deny, tc.name, args)
		}
		g = NewGate(New("ask", nil, nil, nil), &scopeApprover{remember: true})
		g.OnRemember = func(string) { t.Fatal("stateful grant persisted") }
		if ok, _, err := g.Check(t.Context(), tc.name, args, false); !ok || err != nil {
			t.Errorf("ordinary approval failed: %v", err)
		}
		if g.Policy.Decide(tc.name, false, args) != Ask || g.Policy.Decide(tc.name, true, args) != Deny {
			t.Fatalf("%s treated as reusable or read-only", tc.name)
		}
		subject, _ := g.Policy.ApprovalSubject(tc.name, args)
		if RuleMatchesString(tc.name, tc.name, subject) || SessionGrantKey(tc.name, subject) != "" || RememberRuleForScope(tc.name, subject) != "" {
			t.Fatalf("%s created a session grant", tc.name)
		}
	}
}

func TestSessionReviewRedaction(t *testing.T) {
	for name, raw := range map[string]string{
		"write_stdin":      `{"session_id":"one","chars":"private-value"}`,
		"python_repl_exec": `{"code":"print(1)","vars":{"input":"private-value"}}`,
		"node_repl_exec":   `{"code":"1","vars":{"input":"private-value"}}`,
	} {
		reviewer := &fakeAutoReviewer{allow: true}
		g := NewGate(New("allow", nil, nil, nil), nil)
		g.AutoReviewer = reviewer
		if ok, _, err := g.Check(t.Context(), name, json.RawMessage(raw), false); !ok || err != nil || reviewer.calls != 1 {
			t.Fatalf("review failed: %v", err)
		}
		if strings.Contains(reviewer.seen.Operation+string(reviewer.seen.Arguments), "private-value") {
			t.Fatalf("%s leaked runtime input", name)
		}
	}
}

type rememberApproval struct{}

func (rememberApproval) Approve(context.Context, string, string, json.RawMessage) (bool, bool, error) {
	return true, true, nil
}

func TestConcurrentScopedGrants(t *testing.T) {
	p := New("ask", nil, nil, nil)
	p.PatchPaths = policyPaths
	g := NewGate(p, rememberApproval{})
	g.OnRemember = func(string) {}
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			args := policyArgs("common", strings.Repeat("x", i+1))
			if ok, _, err := g.Check(t.Context(), "apply_patch", args, false); !ok || err != nil {
				t.Errorf("approval failed: %v", err)
			}
		})
	}
	wg.Wait()
	if len(g.Policy.Allow) != 12 || g.Policy.Decide("apply_patch", false, policyArgs("unrelated")) != Ask {
		t.Fatalf("unexpected grants: %+v", g.Policy.Allow)
	}
}

type cancelAfterApproval struct{ cancel context.CancelFunc }

func (a cancelAfterApproval) Approve(context.Context, string, string, json.RawMessage) (bool, bool, error) {
	a.cancel()
	return true, true, nil
}

func TestScopedApprovalLifetime(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	g := NewGate(New("ask", nil, nil, nil), cancelAfterApproval{cancel})
	g.OnRemember = func(string) { t.Fatal("canceled grant persisted") }
	args := execArgs("bash", ".", "go test ./one")
	for range 2 {
		if ok, _, err := g.Check(ctx, "exec_command", args, false); ok || err != context.Canceled {
			t.Fatalf("canceled approval returned %v %v", ok, err)
		}
	}
	g = NewGate(New("allow", nil, nil, nil), nil)
	g.AutoReviewer = &fakeAutoReviewer{allow: false}
	if ok, _, err := g.Check(t.Context(), "exec_command", args, false); ok || err != nil {
		t.Fatalf("missing approver after review: %v, %v", ok, err)
	}
	g.AutoReviewer = nil
	g.Policy = New("allow", nil, []string{"Bash(go test:*)"}, nil)
	if ok, _, err := g.Check(t.Context(), "exec_command", args, false); ok || err != nil {
		t.Fatalf("headless call bypassed explicit ask: %v, %v", ok, err)
	}
}

func TestScopedCommandNotPersisted(t *testing.T) {
	p := New("ask", nil, nil, nil)
	for _, cmd := range []string{"git reset --hard HEAD", "build a; build b", "tool token password=synthetic"} {
		s, err := p.ApprovalSubject("exec_command", execArgs("powershell", ".", cmd))
		if err != nil || SessionGrantKey("exec_command", s) != "" || RememberRuleForScope("exec_command", s) != "" {
			t.Errorf("unexpected persistent command rule: %q, %v", cmd, err)
		}
	}
}

func TestSessionDataAndControlAreDistinct(t *testing.T) {
	p := New("allow", nil, nil, []string{"Bash(block:*)"})
	for _, tc := range []struct {
		tool, args string
		want       Decision
	}{
		{"write_stdin", `{"session_id":"one"}`, Allow},
		{"write_stdin", `{"session_id":"one","chars":"part"}`, Deny},
		{"write_stdin", `{"session_id":"one","stop":true,"chars":"part"}`, Deny},
		{"write_stdin", `{"session_id":"one","close_stdin":true}`, Deny},
		{"python_repl_exec", `{"reset":true}`, Allow},
		{"python_repl_exec", `{"reset":true,"vars":{"x":"synthetic"}}`, Deny},
		{"node_repl_exec", `{"vars":{"x":"synthetic"}}`, Deny},
	} {
		if got := p.Decide(tc.tool, false, []byte(tc.args)); got != tc.want {
			t.Errorf("%s %s: got %v, want %v", tc.tool, tc.args, got, tc.want)
		}
	}
	review := New("ask", nil, nil, nil)
	args := json.RawMessage(`{"vars":{"x":"synthetic"}}`)
	if s, err := review.ApprovalSubject("node_repl_exec", args); err != nil || strings.Contains(s, "synthetic") || review.Decide("node_repl_exec", false, args) != Ask {
		t.Fatalf("variable-only scope %q %v", s, err)
	}
}
