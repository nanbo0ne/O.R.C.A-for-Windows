package permission

import (
	"context"
	"encoding/json"
	"regexp"
	"sort"
	"strings"
)

type RiskLevel string

const (
	RiskLow    RiskLevel = "low"
	RiskMedium RiskLevel = "medium"
	RiskHigh   RiskLevel = "high"
)

// RiskInput is the deliberately small, redacted payload sent to an independent
// risk classifier. It never carries conversation history, tool schemas, images,
// or provider credentials.
type RiskInput struct {
	Tool            string          `json:"tool"`
	Operation       string          `json:"operation,omitempty"`
	Arguments       json.RawMessage `json:"arguments,omitempty"`
	ReadOnly        bool            `json:"read_only"`
	SecurityContext string          `json:"security_context"`

	// A host-only decision: do not send an ambiguous operation to the model.
	ManualReview bool `json:"-"`
}

type RiskAssessment struct {
	Level  RiskLevel `json:"level"`
	Reason string    `json:"reason"`
}

type RiskClassifier interface {
	Assess(context.Context, RiskInput) (RiskAssessment, error)
}

// AutoReviewer is the Gate-facing adapter. false means the call should continue
// to the ordinary interactive Approver; an error means preserve the historical
// auto-approval fallback and allow the call.
type AutoReviewer interface {
	Review(context.Context, string, string, json.RawMessage, bool) (bool, error)
}

const (
	maxRiskStringBytes = 512
	maxRiskArgsBytes   = 8 * 1024
)

var (
	riskSecretAssignment = regexp.MustCompile(`(?i)\b(api[_-]?key|access[_-]?token|auth(?:orization)?|bearer|password|passwd|secret|credential|cookie)\b["']?\s*[:=]\s*(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^\s,;]+)`)
	riskBearerToken      = regexp.MustCompile(`(?i)\bbearer\s+[a-z0-9._~+/=-]{8,}`)
	riskAPIKeyToken      = regexp.MustCompile(`(?i)\bsk-[a-z0-9_-]{8,}`)
)

// Command descriptions are model-authored display labels, not evidence for
// an automatic reviewer. Keep the original args for the interactive preview.
func reviewArgs(tool string, args json.RawMessage) json.RawMessage {
	if tool != "exec_command" && !legacyCommandTool(tool) {
		return args
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(args, &fields) != nil {
		return args
	}
	for key := range fields {
		if strings.EqualFold(key, "description") {
			delete(fields, key)
		}
	}
	return json.RawMessage(scopeJSON(fields))
}

// RedactedRiskInput converts raw tool arguments into the only payload the risk
// model may see. Sensitive fields are replaced by markers and large/binary image
// content is omitted before the request is built.
func RedactedRiskInput(toolName, subject string, args json.RawMessage, readOnly bool) RiskInput {
	out := RiskInput{
		Tool:            truncateRiskString(strings.TrimSpace(toolName)),
		ReadOnly:        readOnly,
		SecurityContext: "Host deny and explicit ask rules were evaluated before this automatic review.",
	}
	if delegationTool(toolName) {
		// Never send prompts, step arguments, inline records or identifiers
		// to the review model, including on malformed older calls.
		scope := summarizeDelegation(toolName, args)
		scope.Label = ""
		out.Operation = scopeJSON(scope)
		return out
	}
	if toolName == "image_send" {
		// The verified model and optional display fingerprint are enough.
		// Do not forward the endpoint, image manifest or attachment bytes.
		safe, err := imageSendSubject(args)
		if err == nil {
			out.Operation = redactRiskString(safe)
		}
		return out
	}
	if IsFileMutationTool(toolName) {
		return mutationRiskInput(out, subject, args)
	}
	out.Operation = riskOperation(toolName, subject)
	if len(args) == 0 {
		return out
	}
	args = reviewArgs(toolName, args)
	var raw any
	if err := json.Unmarshal(args, &raw); err != nil {
		raw = map[string]any{"raw": redactRiskString(string(args))}
	}
	if fields, ok := raw.(map[string]any); ok {
		for key := range fields {
			if (toolName == "write_stdin" && strings.EqualFold(key, "chars")) ||
				((toolName == "node_repl_exec" || toolName == "python_repl_exec") && strings.EqualFold(key, "vars")) {
				fields[key] = "[REDACTED]"
			}
		}
	}
	redacted := redactRiskValue(raw, "")
	b, err := json.Marshal(redacted)
	if err != nil {
		return out
	}
	if len(b) > maxRiskArgsBytes {
		b, _ = json.Marshal(map[string]any{
			"summary": "arguments omitted after redaction because the payload was too large",
			"keys":    riskTopLevelKeys(redacted),
		})
	}
	out.Arguments = b
	return out
}

// Approval scopes carry JSON-escaped source text. Decode before redaction:
// otherwise a quoted credential may survive in Operation even when the
// matching field in Arguments has been fully redacted.
func riskOperation(toolName, subject string) string {
	switch toolName {
	case "exec_command", "node_repl_exec", "python_repl_exec", "write_stdin", "job_kill":
		var fields map[string]any
		if json.Unmarshal([]byte(subject), &fields) == nil && fields != nil {
			return truncateRiskString(scopeJSON(redactRiskValue(fields, "")))
		}
	}
	return redactRiskString(subject)
}

func redactRiskValue(value any, key string) any {
	if riskImageKey(key) {
		return "[OMITTED_IMAGE]"
	}
	if riskSensitiveKey(key) {
		return "[REDACTED]"
	}
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for childKey, child := range typed {
			out[childKey] = redactRiskValue(child, childKey)
		}
		return out
	case []any:
		limit := len(typed)
		if limit > 32 {
			limit = 32
		}
		out := make([]any, 0, limit+1)
		for i := 0; i < limit; i++ {
			out = append(out, redactRiskValue(typed[i], key))
		}
		if len(typed) > limit {
			out = append(out, "[TRUNCATED]")
		}
		return out
	case string:
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(typed)), "data:image/") {
			return "[OMITTED_IMAGE]"
		}
		return redactRiskString(typed)
	default:
		return value
	}
}

func riskSensitiveKey(key string) bool {
	key = normalizeRiskKey(key)
	for _, marker := range []string{"apikey", "accesstoken", "authtoken", "authorization", "bearer", "password", "passwd", "secret", "credential", "cookie"} {
		if strings.Contains(key, marker) {
			return true
		}
	}
	return false
}

func riskImageKey(key string) bool {
	key = normalizeRiskKey(key)
	for _, marker := range []string{"image", "screenshot", "base64", "datauri"} {
		if strings.Contains(key, marker) {
			return true
		}
	}
	return false
}

func normalizeRiskKey(key string) string {
	key = strings.ToLower(strings.TrimSpace(key))
	return strings.NewReplacer("_", "", "-", "", ".", "", " ", "").Replace(key)
}

func redactRiskString(value string) string {
	value = strings.TrimSpace(value)
	// Match the complete token before an Authorization assignment can
	// consume just the word Bearer and leave the credential behind.
	value = riskBearerToken.ReplaceAllString(value, "Bearer [REDACTED]")
	value = riskSecretAssignment.ReplaceAllString(value, "$1=[REDACTED]")
	value = riskAPIKeyToken.ReplaceAllString(value, "[REDACTED_KEY]")
	if strings.Contains(strings.ToLower(value), "data:image/") {
		return "[OMITTED_IMAGE]"
	}
	return truncateRiskString(value)
}

func truncateRiskString(value string) string {
	if len(value) <= maxRiskStringBytes {
		return value
	}
	return value[:maxRiskStringBytes] + "...[TRUNCATED]"
}

func riskTopLevelKeys(value any) []string {
	m, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) > 32 {
		keys = keys[:32]
	}
	return keys
}
