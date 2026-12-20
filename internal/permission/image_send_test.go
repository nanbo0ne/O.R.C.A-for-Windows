package permission

import (
	"encoding/json"
	"strings"
	"testing"
)

func sendArgs(model, endpoint string) json.RawMessage {
	m := map[string]any{
		"path": model, "destination_model": model,
		"images": []map[string]any{{"path": "synthetic-frame.png", "bytes": 12, "sha256": "synthetic-digest"}},
	}
	if endpoint != "" {
		m["destination_endpoint"] = endpoint
	}
	b, _ := json.Marshal(m)
	return b
}

func TestImageSendIsOneShot(t *testing.T) {
	const model = "selected/vision"
	legacy := []string{"image_send", "image_send(*)", "image_send(selected/vision)", "image_send=selected/vision"}
	p := New("ask", legacy, nil, nil)
	a := &scopeApprover{remember: true}
	g := NewGate(p, a)
	g.OnRemember = func(string) { t.Fatal("persisted an image export grant") }
	one := sendArgs(model, "https://one.invalid/v1")
	for i, args := range []json.RawMessage{
		[]byte(`{"path":"selected/vision"}`), sendArgs(model, ""),
		one, one, sendArgs(model, "https://two.invalid/v1"), sendArgs("second/vision", "https://one.invalid/v1"),
	} {
		subject, err := p.ApprovalSubject("image_send", args)
		if err != nil || p.Decide("image_send", false, args) != Ask || p.DecideSubject("image_send", false, subject) != Ask {
			t.Fatalf("step %d: %q %v", i, subject, err)
		}
		if ok, _, err := g.Check(t.Context(), "image_send", args, false); err != nil || !ok || len(a.subjects) != i+1 || a.subjects[i] != subject {
			t.Fatalf("step %d skipped a fresh approval: %v %v", i, ok, err)
		}
		if SessionGrantRuleForScope("image_send", subject) != "" || RememberRuleForScope("image_send", subject) != "" {
			t.Fatal("image_send became reusable")
		}
		for _, grant := range append(legacy, "image_send="+subject) {
			if RuleMatchesString(grant, "image_send", subject) {
				t.Fatalf("reused %q", grant)
			}
		}
	}
	s := a.subjects
	if s[0] != model || s[1] != model || s[2] != s[3] || s[2] == s[4] || s[2] == s[5] || len(g.Policy.Allow) != len(legacy) {
		t.Fatalf("unexpected destination scopes: %q", s)
	}
	g.Approver = rejectingApprover{}
	if ok, _, _ := g.Check(t.Context(), "image_send", one, false); ok {
		t.Fatal("reused a previous approval after refusal")
	}
}

func TestImageSendPolicyPrecedence(t *testing.T) {
	const tool = "image_send"
	args := sendArgs("selected/vision", "https://synthetic.invalid/v1")
	for _, rule := range []string{"image_send", "image_send(selected/vision)", "image_send(selected/*)", "image_send=selected/vision"} {
		p := New("allow", []string{tool}, []string{tool}, []string{rule})
		g := NewGate(p, &scopeApprover{remember: true})
		r := &fakeAutoReviewer{allow: true}
		g.AutoReviewer = r
		g.Bypass = true
		if ok, _, _ := g.Check(t.Context(), tool, args, false); ok || r.calls != 0 {
			t.Fatalf("bypassed %q", rule)
		}
		p.Deny = nil
		p.Ask = parseRules([]string{rule})
		g = NewGate(p, rejectingApprover{})
		g.AutoReviewer = r
		if ok, _, _ := g.Check(t.Context(), tool, args, false); ok || r.calls != 0 {
			t.Fatalf("auto-approved %q", rule)
		}
	}
	g := NewGate(New("ask", nil, nil, nil), nil)
	if ok, _, _ := g.Check(t.Context(), tool, args, false); ok {
		t.Fatal("headless ask exported an image")
	}
	g = NewGate(New("allow", []string{tool}, nil, nil), nil)
	g.Bypass = true
	if ok, _, _ := g.Check(t.Context(), tool, args, true); ok {
		t.Fatal("classified image_send as a reader")
	}
}

func TestImageSendRiskReview(t *testing.T) {
	const model = "provider/synthetic"
	args := sendArgs(model, "https://synthetic:private-value@example.invalid/v1?key=private-value")
	g := NewGate(New("allow", []string{"image_send"}, nil, nil), nil)
	reviewer := &fakeAutoReviewer{allow: true}
	g.AutoReviewer = reviewer
	for i := 1; i <= 2; i++ {
		if ok, _, err := g.Check(t.Context(), "image_send", args, false); !ok || err != nil || reviewer.calls != i {
			t.Fatalf("send %d not independently reviewed: %v", i, err)
		}
	}
	subject, err := g.Policy.ApprovalSubject("image_send", args)
	if err != nil || reviewer.seen.Operation != subject || !strings.Contains(subject, model) || reviewer.seen.ReadOnly {
		t.Fatalf("invalid review scope: %q %v", subject, err)
	}
	raw, _ := json.Marshal(reviewer.seen)
	for _, leak := range []string{"example.invalid", "private-value", "synthetic-frame", "synthetic-digest"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("export review leaked %s", leak)
		}
	}
}

func TestImageSendRejectsAmbiguousInput(t *testing.T) {
	g := NewGate(New("allow", []string{"image_send"}, nil, nil), nil)
	g.Bypass = true
	for _, raw := range []string{
		`{}`, `null`, `[]`, `{"path":""}`, `{"path":null}`, `{"path":"m","path":"n"}`,
		`{"path":"x","destination_model":"y"}`, `{"path":"m","Path":"n"}`,
		`{"path":"m","endpoint":"a","destination_endpoint":"b"}`,
		`{"path":"m","destination_endpoint_id":"https://synthetic.invalid"}`,
		`{"path":"m","endpoint_id":"sha256:short"}`,
		`{"path":"m","endpoint_id":null}`,
		`{"path":"m","fallback_from":"https://synthetic.invalid"}`,
		`{"destination_model":"m","destination_model":null}`,
		`{"path":"m","command":"mask"}`, `{"path":"m\nspoof"}`, `{"path":"https://secret.invalid"}`,
	} {
		args := json.RawMessage(raw)
		if g.Policy.Decide("image_send", false, args) != Deny {
			t.Errorf("accepted %s", raw)
		}
		if ok, _, _ := g.Check(t.Context(), "image_send", args, false); ok {
			t.Errorf("bypassed %s", raw)
		}
	}
}

func TestImageSendFrozenRoute(t *testing.T) {
	id := "sha256:" + strings.Repeat("ab", 32)
	p := New("ask", []string{"image_send"}, nil, []string{"image_send(deny/*)"})
	for _, field := range []string{"destination_endpoint_id", "endpoint_id"} {
		raw, _ := json.Marshal(map[string]string{"path": "selected/vision", "destination_model": "selected/vision",
			field: id, "fallback_from": "previous/vision"})
		subject, err := p.ApprovalSubject("image_send", raw)
		if err != nil || !strings.Contains(subject, id) || !strings.Contains(subject, "previous/vision") ||
			p.DecideSubject("image_send", false, subject) != Ask || SessionGrantKey("image_send", subject) != "" {
			t.Fatalf("lost frozen route: %s %v", subject, err)
		}
		if p.Decide("image_send", false, []byte(strings.ReplaceAll(string(raw), "selected/vision", "deny/vision"))) != Deny {
			t.Fatal("endpoint identity masked protected model")
		}
	}
}
