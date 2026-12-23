package permission

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"
)

func scopedTool(name string) bool {
	switch name {
	case "apply_patch", "exec_command", "write_stdin", "job_kill",
		"node_repl_exec", "python_repl_exec", "view_image", "read_pdf", "image_send", "automation_edit":
		return true
	}
	return false
}

// ApprovalSubject produces the scope for policy preflight and approval
// rechecks. Do not use the legacy single-key Subject for these tools.
func (p Policy) ApprovalSubject(name string, args json.RawMessage) (string, error) {
	if delegationTool(name) {
		subject, _, _ := p.delegationCall(name, false, args)
		return subject, nil
	}
	if workspaceFileTool(name) {
		return p.workspaceFileSubject(name, args)
	}
	if legacyCommandTool(name) {
		// Decode only the executed field. Unrelated values (e.g. a number
		// outside float64 range) must not erase the command from review.
		var input struct {
			Command string `json:"command"`
		}
		if !unambiguousScopeArgs(args) || json.Unmarshal(args, &input) != nil {
			return "", errors.New("ambiguous command arguments")
		}
		return input.Command, nil
	}
	if !scopedTool(name) {
		return Subject(args), nil
	}
	// The dedicated parsers already check duplicate keys.
	if name != "image_send" && name != "apply_patch" && name != "automation_edit" && !unambiguousScopeArgs(args) {
		return "", errors.New("ambiguous approval arguments")
	}
	switch name {
	case "automation_edit":
		p, err := ParseAutomationArgs(args, true)
		if err != nil {
			return "", err
		}
		return scopeJSON(p), nil
	case "image_send":
		return imageSendSubject(args)
	case "apply_patch":
		if p.PatchPaths == nil {
			return "", errors.New("apply_patch path resolver not configured")
		}
		paths, err := p.PatchPaths(args)
		if err != nil || !validPaths(paths) {
			return "", errors.New("invalid apply_patch paths")
		}
		paths = slices.Clone(paths)
		for i := range paths {
			paths[i] = p.fileSubject(paths[i])
		}
		return scopeJSON(paths), nil
	case "view_image", "read_pdf":
		var file struct{ Path string }
		if json.Unmarshal(args, &file) != nil || !validPaths([]string{file.Path}) {
			return "", errors.New("missing file path")
		}
		return p.fileSubject(file.Path), nil
	case "exec_command":
		var cmd commandScope
		if json.Unmarshal(args, &cmd) != nil || !cmd.valid() {
			return "", errors.New("invalid command scope")
		}
		if cmd.Workdir == "" {
			cmd.Workdir = "."
		}
		cmd.Workdir = p.fileSubject(cmd.Workdir)
		return scopeJSON(cmd), nil
	default:
		return sessionSubject(name, args)
	}
}

// encoding/json struct fields are case-insensitive. Require unique lower-case
// top-level argument names so a map, risk reviewer and typed executor cannot
// select different command, code or path values. Nested REPL variables are data.
func unambiguousScopeArgs(args json.RawMessage) bool {
	if !utf8.Valid(args) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(args))
	if first, _ := d.Token(); first != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	var value json.RawMessage
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok || key != strings.ToLower(key) || seen[key] || d.Decode(&value) != nil {
			return false
		}
		seen[key] = true
	}
	// The typed json.Unmarshal below checks the closing delimiter and EOF.
	return true
}

func scopeJSON(v any) string {
	data, _ := json.Marshal(v) // only concrete JSON-safe scope types
	return string(data)
}

func validPaths(paths []string) bool {
	return len(paths) != 0 && !slices.ContainsFunc(paths, func(path string) bool {
		return strings.TrimSpace(path) == "" || strings.ContainsAny(path, "\r\n\x00")
	})
}

func (p Policy) fileSubject(path string) string {
	if filepath.IsAbs(p.WorkspaceDir) && !filepath.IsAbs(path) {
		return filepath.Join(p.WorkspaceDir, path)
	}
	return filepath.Clean(path)
}

// Only a complete, exact scope may be persisted. Stateful calls depend on
// interpreter history or an open process: even identical text is not reusable.
func scopedGrant(name, subject string) string {
	switch name {
	case "image_send", "automation_edit":
		return "" // one call only, even when the displayed scope is unchanged
	case "apply_patch":
		var paths []string
		if json.Unmarshal([]byte(subject), &paths) != nil || !validPaths(paths) {
			return ""
		}
	case "exec_command":
		var cmd commandScope
		if json.Unmarshal([]byte(subject), &cmd) != nil || !cmd.valid() ||
			cmd.Workdir == "" || cmd.Shell == "" || !cmd.cacheable() {
			return ""
		}
	case "view_image", "read_pdf":
		if !validPaths([]string{subject}) || subject != strings.TrimSpace(subject) {
			return ""
		}
	default:
		return ""
	}
	return name + "=" + subject
}

func (p Policy) decideScoped(name string, readOnly bool, subject string) (Decision, DecisionSource) {
	// None of the process tools or patch operations are valid in a read-only
	// batch, including an empty stdin poll. job_output is the read-only poll.
	if readOnly && name != "view_image" && name != "read_pdf" {
		return Deny, DecisionDenyRule
	}
	switch name {
	case "automation_edit":
		return p.decideAutomationEdit(subject)
	case "image_send":
		return p.decideImageSend(subject)
	case "apply_patch":
		var paths []string
		if json.Unmarshal([]byte(subject), &paths) != nil || !validPaths(paths) {
			return Deny, DecisionDenyRule
		}
		return p.decideFiles(name, subject, paths, false)
	case "view_image", "read_pdf":
		if !validPaths([]string{subject}) {
			return Deny, DecisionDenyRule
		}
		return p.decideFiles(name, subject, []string{subject}, readOnly)
	case "exec_command":
		var cmd commandScope
		if json.Unmarshal([]byte(subject), &cmd) != nil || !cmd.valid() || cmd.Workdir == "" || scopeJSON(cmd) != subject {
			return Deny, DecisionDenyRule
		}
		decision, source := p.decideCommand(cmd, subject)
		return p.restrictCommand(cmd, decision, source)
	default:
		return p.decideSession(name, subject)
	}
}

func (p Policy) fileAliases(path string) []string {
	path = filepath.Clean(path)
	aliases := []string{path}
	if filepath.IsAbs(p.WorkspaceDir) {
		if filepath.IsAbs(path) {
			if rel, err := filepath.Rel(p.WorkspaceDir, path); err == nil && filepath.IsLocal(rel) {
				aliases = append(aliases, rel)
			}
		} else {
			aliases = append(aliases, filepath.Join(p.WorkspaceDir, path))
		}
	}
	return aliases
}

func fileRuleMatches(r Rule, path string) bool {
	if r.Subject == "" {
		return true
	}
	r.Subject, path = filepath.ToSlash(filepath.Clean(r.Subject)), filepath.ToSlash(path)
	if runtime.GOOS == "windows" {
		r.Subject, path = strings.ToLower(r.Subject), strings.ToLower(path)
	}
	return ruleSubjectMatches(r, path)
}

// An individual writer's restrictions also bind apply_patch; its allow list
// does not authorize other operations such as deleting or moving that file.
// Likewise read_file permission alone cannot approve a vision request.
func matchFileScope(rules []Rule, name, scope string, paths []string, restrict bool) bool {
	for _, r := range rules {
		tool := canonicalRuleTool(r.Tool)
		applies := ruleToolMatches(tool, name)
		if restrict && name == "apply_patch" {
			applies = applies || IsFileMutationTool(tool)
		} else if restrict {
			applies = applies || tool == "read_file"
		}
		if !applies {
			continue
		}
		if name == "apply_patch" && tool == name && r.Literal && strings.HasPrefix(r.Subject, "[") {
			if r.Subject == scope {
				return true
			}
			if !restrict && json.Valid([]byte(r.Subject)) {
				continue // an exact batch grant is never a single filename
			}
		}
		for _, path := range paths {
			if fileRuleMatches(r, path) {
				return true
			}
		}
	}
	return false
}

func (p Policy) decideFiles(name, scope string, paths []string, ro bool) (Decision, DecisionSource) {
	var ask, fallback bool
	for _, path := range paths {
		aliases := p.fileAliases(path)
		switch {
		case matchFileScope(p.Deny, name, scope, aliases, true):
			return Deny, DecisionDenyRule
		case matchFileScope(p.Ask, name, scope, aliases, true):
			ask = true
		case !matchFileScope(p.Allow, name, scope, aliases, false):
			fallback = true
		}
	}
	// Keep checking past an ask or a missing allow. Only a fully covered
	// batch can skip fallback review; no prefix is independently approved.
	switch {
	case fallback && !ro && p.Mode == Deny:
		return Deny, DecisionFallback
	case ask:
		return Ask, DecisionAskRule
	case !fallback:
		return Allow, DecisionAllowRule
	case ro:
		return Allow, DecisionReadOnly
	default:
		return p.Mode, DecisionFallback
	}
}
