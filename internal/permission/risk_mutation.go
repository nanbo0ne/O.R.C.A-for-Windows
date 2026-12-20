package permission

import (
	"encoding/json"
	"regexp"
	"strings"
)

// The same child write can come directly from the model or contain material
// substituted by workflow from a local read. Never forward free-form fields,
// even unknown keys, malformed JSON, patch context or notebook aliases.
func mutationRiskInput(out RiskInput, subject string, args json.RawMessage) RiskInput {
	out.ManualReview = true
	if len(subject) > maxRiskStringBytes || len(args) > 8<<20 || !unambiguousScopeArgs(args) {
		return out
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(args, &fields) != nil {
		return out
	}
	paths := []string{subject}
	if out.Tool == "apply_patch" {
		// The host's parser, not a second interpretation of the patch body,
		// supplies all original and destination paths.
		if json.Unmarshal([]byte(subject), &paths) != nil || scopeJSON(paths) != subject {
			return out
		}
	} else {
		var path string
		if json.Unmarshal(fields["path"], &path) != nil || path != subject {
			return out
		}
	}
	if !validPaths(paths) {
		return out
	}
	for _, path := range paths {
		if redactRiskString(path) != path || sensitiveMutationTarget.MatchString(path) {
			return out
		}
	}

	out.Operation = subject
	meta := struct {
		Targets int  `json:"target_count"`
		Bytes   int  `json:"argument_bytes"`
		Omitted bool `json:"body_omitted"`
	}{len(paths), len(args), true}
	out.Arguments, _ = json.Marshal(meta)
	out.ManualReview = !reviewableMutation(out.Tool, fields)
	return out
}

var sensitiveMutationTarget = regexp.MustCompile(`(?i)(?:^|[/\\])(?:\.env(?:\..*)?|\.ssh|\.aws|\.gnupg|credentials?|secrets?|id_rsa|id_ed25519)(?:[/\\.]|$)|\.(?:pem|p12|pfx|key)$`)
var sensitiveMutationText = regexp.MustCompile(`(?i)(?:token|password|passwd|secret|api[_-]?key|credential|cookie|\x{5bc6}\x{7801}|\x{5bc6}\x{94a5}|\x{4ee4}\x{724c})["']?\s*[:=]|private key-----|data:image/|\x00`)

func ordinaryMutationText(text string) bool {
	return strings.TrimSpace(text) != "" && !sensitiveMutationText.MatchString(text) &&
		!riskSecretAssignment.MatchString(text) && !riskBearerToken.MatchString(text) && !riskAPIKeyToken.MatchString(text)
}

// Refuse automatic clearance when metadata cannot describe the impact.
// Check the decoded text locally; never send a sample, even on an error.
func reviewableMutation(tool string, fields map[string]json.RawMessage) bool {
	safeText := func(raw json.RawMessage) bool {
		var text string
		return json.Unmarshal(raw, &text) == nil && ordinaryMutationText(text)
	}
	switch tool {
	case "write_file":
		// Missing content also decodes to an empty, potentially truncating write.
		return len(fields) == 2 && safeText(fields["content"])
	case "edit_file":
		return len(fields) == 3 && safeText(fields["old_string"]) && safeText(fields["new_string"])
	case "multi_edit":
		var edits []json.RawMessage
		if len(fields) != 2 || json.Unmarshal(fields["edits"], &edits) != nil || len(edits) == 0 {
			return false
		}
		for _, raw := range edits {
			var edit map[string]json.RawMessage
			if !unambiguousScopeArgs(raw) || json.Unmarshal(raw, &edit) != nil ||
				!safeText(edit["old_string"]) || !safeText(edit["new_string"]) ||
				!(len(edit) == 2 || len(edit) == 3 && string(edit["replace_all"]) == "false") {
				return false
			}
		}
		return true
	case "apply_patch":
		body := fields["patch"]
		if body == nil {
			body = fields["input"]
		}
		var patch string
		if len(fields) != 1 || json.Unmarshal(body, &patch) != nil || !ordinaryMutationText(patch) {
			return false
		}
		// Only consider bounded additions/replacements. The host parser has
		// already checked syntax and resolved the actual paths.
		patch = strings.TrimSpace(strings.ReplaceAll(patch, "\r\n", "\n"))
		return strings.HasPrefix(patch, "*** Begin Patch\n") && strings.HasSuffix(patch, "\n*** End Patch") &&
			strings.Contains(patch, "\n+") && !strings.Contains(patch, "*** Delete File: ") && !strings.Contains(patch, "*** Move to: ")
	default:
		// Deletions and executable notebook cells require a human decision.
		return false
	}
}
