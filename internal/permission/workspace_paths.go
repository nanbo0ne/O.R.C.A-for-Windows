package permission

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
)

// Only the built-ins whose subject is one workspace path (or glob). In
// particular, never interpret command strings or arbitrary MCP data as paths.
func workspaceFileTool(name string) bool {
	switch name {
	case "read_file", "ls", "grep", "glob", "write_file", "edit_file", "multi_edit",
		"notebook_edit", "delete_range", "delete_symbol":
		return true
	}
	return false
}

// Match the built-ins' typed JSON decoding, including case-insensitive keys.
// An unrelated command, file_path or path must not mask the actual target.
func (p Policy) workspaceFileSubject(name string, args json.RawMessage) (string, error) {
	var in struct {
		Path     string `json:"path"`
		FilePath string `json:"file_path"`
		Pattern  string `json:"pattern"`
	}
	if len(args) != 0 && json.Unmarshal(args, &in) != nil {
		return "", errors.New("invalid file tool arguments")
	}
	if name == "glob" {
		return in.Pattern, nil
	}
	if in.Path != "" {
		return in.Path, nil
	}
	switch name {
	case "grep":
		// With no path the old subject was the regex. Retain explicit
		// restrictions on that string, but a root deny always beats an ask.
		if matchAny(p.Deny, name, in.Pattern) ||
			(matchAny(p.Ask, name, in.Pattern) && p.DecideSubject(name, true, ".") == Allow) {
			return in.Pattern, nil
		}
		return ".", nil
	case "ls":
		return ".", nil
	default:
		return in.FilePath, nil
	}
}

// The workflow accepts either separator, even on a non-Windows host. Fold
// those spellings for restrictions only, not for approval or persistence.
func restrictionPath(s string) string {
	return filepath.Clean(strings.ReplaceAll(s, "\\", "/"))
}

func (p Policy) restrictionAliases(subject string) []string {
	clean := restrictionPath(subject)
	if filepath.IsAbs(p.WorkspaceDir) && !filepath.IsAbs(clean) && !filepath.IsLocal(clean) {
		// A path can leave and re-enter the workspace. Derive a relative
		// alias only after fileAliases proves the joined path is inside.
		return append([]string{clean}, p.fileAliases(filepath.Join(p.WorkspaceDir, clean))...)
	}
	return p.fileAliases(clean)
}

func (p Policy) fileRestrictionMatches(rules []Rule, name, subject string, pathOnly bool) bool {
	var aliases []string
	for _, r := range rules {
		if !ruleToolMatches(r.Tool, name) || (pathOnly && r.Subject == "") {
			continue
		}
		if r.Subject == "" || (subject != "" && ruleSubjectMatches(r, subject)) {
			return true
		}
		if subject == "" {
			continue
		}
		if aliases == nil {
			aliases = p.restrictionAliases(subject)
		}
		r.Subject = restrictionPath(r.Subject)
		for _, alias := range aliases {
			// A glob target may itself contain '*'. It is data here;
			// don't let matchGlob consume a rule star as an equal byte.
			if !r.Literal {
				alias = strings.ReplaceAll(alias, "*", "\x00")
			}
			if fileRuleMatches(r, alias) {
				return true
			}
		}
	}
	return false
}

func (p Policy) decideWorkspaceFile(name string, readOnly bool, subject string) (Decision, DecisionSource) {
	if p.fileRestrictionMatches(p.Deny, name, subject, false) {
		return Deny, DecisionDenyRule
	}
	if p.fileRestrictionMatches(p.Ask, name, subject, false) {
		return Ask, DecisionAskRule
	}
	for _, r := range p.Allow {
		if !ruleToolMatches(r.Tool, name) || !ruleSubjectMatches(r, subject) {
			continue
		}
		// Require the original grant. A wildcard prefix before ".." must
		// also cover the resolved target, not just the untrusted spelling.
		if r.Subject == "" || !strings.Contains(subject, "..") || fileRuleMatches(r, restrictionPath(subject)) {
			return Allow, DecisionAllowRule
		}
	}
	if readOnly {
		return Allow, DecisionReadOnly
	}
	return p.Mode, DecisionFallback
}
