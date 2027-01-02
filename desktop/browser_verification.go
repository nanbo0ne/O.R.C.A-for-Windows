package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/desktop/browserhost"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// Kind is a fixed diagnostic label, never response text or page content.
type browserVerificationError struct{ Kind string }

func (e *browserVerificationError) Error() string {
	return "browser completion is not confirmed by fresh evidence: " + e.Kind
}

type browserResponseError struct{ Kind string }

func (e *browserResponseError) Error() string { return "browser response rejected: " + e.Kind }

func browserCheckFinishReason(reason string) error {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "", "stop", "tool_calls":
		return nil
	case "length":
		return &browserResponseError{Kind: "output_limit"}
	case "content_filter":
		return &browserResponseError{Kind: "content_filter"}
	case "repetition_truncation":
		return &browserResponseError{Kind: "repetition_truncation"}
	default:
		return &browserResponseError{Kind: "abnormal_finish"}
	}
}

func requiresBrowserToolChoice(p provider.Provider) bool {
	c, ok := p.(interface{ RequiresBrowserToolChoice() bool })
	return ok && c.RequiresBrowserToolChoice()
}

// This schema is a return channel only. It is never exposed to the action loop.
var browserVerdictSchema = provider.ToolSchema{
	Name:        "browser_verdict",
	Description: "Report the independent verification result and the evidence for it. Missing or conflicting evidence means satisfied=false.",
	Parameters:  json.RawMessage(`{"type":"object","required":["satisfied","reason"],"properties":{"satisfied":{"type":"boolean"},"reason":{"type":"string","minLength":1,"maxLength":2048}},"additionalProperties":false}`),
}

func (h *browserRunHistory) verify(ctx context.Context, prov provider.Provider, evidence []provider.Message) error {
	if !requiresBrowserToolChoice(prov) {
		// In particular, a bound web conversation must retain its original prefix.
		evidence[0].Role = provider.RoleUser
		evidence[0].Content += ` Return exactly one JSON object with only these two keys: "satisfied" (a JSON boolean) and "reason" (a short nonempty string explaining outcome AND restrictions or missing evidence). No other keys, prose, markup, or tool calls.`
		body, calls, err := h.collect(ctx, prov, evidence, nil)
		if err != nil {
			return err
		}
		return browserVerifyVerdict(body, calls)
	}

	// Do not prime the judge with the actor's proposed success or its old observations.
	// Keep accounting, cancellation and replay protection bound to the same task.
	judge := browserRunHistory{conversation: h.conversation, parent: h.parent, calls: h.calls, effortSteps: h.effortSteps}
	evidence[0].Content += " Return exactly one browser_verdict call and no prose. You cannot take further actions."
	body, calls, err := judge.collect(ctx, prov, evidence, []provider.ToolSchema{browserVerdictSchema})
	h.effortSteps = judge.effortSteps
	if err != nil {
		return err
	}
	if strings.TrimSpace(body) != "" || len(calls) != 1 || calls[0].Name != browserVerdictSchema.Name {
		return &browserVerificationError{Kind: "invalid_verdict_call"}
	}
	if !json.Valid([]byte(calls[0].Arguments)) {
		return &browserVerificationError{Kind: "invalid_json"}
	}
	return browserVerifyVerdict(calls[0].Arguments, nil)
}

func browserVerifyVerdict(body string, calls []provider.ToolCall) error {
	fail := func(kind string) error { return &browserVerificationError{Kind: kind} }
	if len(calls) != 0 {
		return fail("unexpected_tool")
	}
	body = strings.TrimSpace(body)
	if body == "" {
		return fail("empty_response")
	}
	if len(body) > 4096 {
		return fail("verdict_too_large")
	}
	// Accept one complete JSON fence only, never extract a positive fragment
	// from prose/thinking or discard a contradictory trailing answer.
	if strings.HasPrefix(body, "```") {
		header, rest, ok := strings.Cut(body, "\n")
		header = strings.TrimSpace(header)
		if !ok || (header != "```json" && header != "```") || !strings.HasSuffix(rest, "\n```") {
			return fail("invalid_fence")
		}
		body = strings.TrimSpace(strings.TrimSuffix(rest, "\n```"))
	}
	if !strings.HasPrefix(body, "{") {
		return fail("non_json_response")
	}
	d := json.NewDecoder(strings.NewReader(body))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return fail("invalid_json")
	}
	seen := map[string]bool{}
	var satisfied *bool
	var reason string
	extra := false
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return fail("invalid_json")
		}
		if seen[key] {
			return fail("duplicate_field")
		}
		seen[key] = true
		switch key {
		case "satisfied":
			err = d.Decode(&satisfied)
		case "reason":
			err = d.Decode(&reason)
		default:
			// An extra key must not mask a later negative, duplicate or
			// malformed verdict. Do not retain or interpret its value.
			var discard json.RawMessage
			err = d.Decode(&discard)
			extra = true
		}
		if err != nil {
			return fail("invalid_json")
		}
	}
	if token, err := d.Token(); err != nil || token != json.Delim('}') {
		return fail("invalid_json")
	}
	if _, err := d.Token(); err != io.EOF {
		return fail("trailing_content")
	}
	if satisfied == nil || strings.TrimSpace(reason) == "" {
		return fail("missing_fields")
	}
	if len(reason) > 2048 {
		return fail("reason_too_large")
	}
	if !*satisfied {
		return fail("negative_evidence")
	}
	if extra {
		return fail("unknown_field")
	}
	return nil
}

const browserStaleReceipt = "The previous observation expired before dispatch; no action from that response was taken. Use the new observation to decide again with a new tool-call ID. Do not replay the discarded action."

func (s *browserService) replanStale(t *browserTask, callID string, err error) bool {
	if !errors.Is(err, browserhost.ErrStaleObservation) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.checkTaskLocked(t) != nil || t.budget.staleReplans >= browserMaxStaleReplans {
		return false
	}
	t.budget.staleReplans++
	if callID != "" {
		t.budget.seen["action:"+callID] = true
	}
	return true
}
