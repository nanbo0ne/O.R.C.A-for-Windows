package permission

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
)

type commandScope struct {
	Shell   string `json:"shell"`
	Workdir string `json:"workdir"`
	Command string `json:"command"`
}

func (c commandScope) valid() bool {
	switch c.Shell {
	case "", "bash", "cmd", "powershell", "pwsh":
	default:
		return false
	}
	return strings.TrimSpace(c.Command) != "" && !strings.ContainsRune(c.Command, 0) &&
		!strings.ContainsAny(c.Workdir, "\r\n\x00") &&
		(c.Workdir == "" || filepath.IsAbs(c.Workdir) || filepath.IsLocal(c.Workdir))
}

func (c commandScope) protected() bool {
	for _, part := range commandParts(c.Command) {
		if BashDangerWarning(part) != "" || BashDangerWarning(strings.ToLower(part)) != "" {
			return true
		}
	}
	return false
}

// Splitting only adds deny/ask candidates. Never reconstruct an allow from
// pieces of shell input, or use a Bash prefix to authorize another shell.
func commandParts(command string) []string {
	parts := []string{strings.TrimSpace(command)}
	if command != parts[0] {
		parts = append(parts, command)
	}
	for _, part := range strings.FieldsFunc(command, func(r rune) bool {
		return strings.ContainsRune(";|&\r\n`()", r)
	}) {
		if normalized := strings.Join(strings.Fields(part), " "); normalized != "" && normalized != parts[0] {
			parts = append(parts, normalized)
		}
	}
	return parts
}

func shellRule(tool string) string {
	tool = strings.ToLower(tool)
	switch tool {
	case "powershell", "pwsh":
		return "powershell"
	case "bash", "cmd", "exec_command", "host_command":
		return tool
	}
	return ""
}

func commandMatch(r Rule, command string, fold bool) bool {
	if fold {
		r.Subject, command = strings.ToLower(r.Subject), strings.ToLower(command)
	}
	if ruleSubjectMatches(r, command) {
		return true
	}
	base, prefix := bashPrefixBase(r.Subject)
	return !r.Literal && prefix && (command == base || strings.HasPrefix(command, base+" "))
}

func (c commandScope) restricted(rules []Rule, subject string) bool {
	parts := commandParts(c.Command)
	for _, r := range rules {
		switch shellRule(r.Tool) {
		case "":
			continue
		case "bash", "host_command", "exec_command":
			// Cross-entry restrictions apply to every exec_command shell.
		default:
			if c.Shell != "" && shellRule(c.Shell) != shellRule(r.Tool) {
				continue
			}
		}
		if r.Tool == "exec_command" && r.Literal && subject == r.Subject {
			return true
		}
		for _, command := range parts {
			if commandMatch(r, command, c.Shell != "bash") {
				return true
			}
		}
	}
	return false
}

func (p Policy) decideCommand(c commandScope, subject string) (Decision, DecisionSource) {
	switch {
	case c.restricted(p.Deny, subject):
		return Deny, DecisionDenyRule
	case c.restricted(p.Ask, subject):
		return Ask, DecisionAskRule
	case c.protected():
		if p.Mode == Deny {
			return Deny, DecisionFallback
		}
		return Ask, DecisionAskRule
	}
	for _, r := range p.Allow {
		if r.Tool == "exec_command" && (r.Subject == "" || (r.Literal && r.Subject == subject)) {
			return Allow, DecisionAllowRule
		}
		if c.Shell == "" || shellRule(r.Tool) != shellRule(c.Shell) || r.Subject == "" ||
			c.Workdir != p.fileSubject(".") || containsShellSyntax(c.Command) ||
			strings.ContainsAny(c.Command, "\r^%") {
			continue
		}
		if commandMatch(r, c.Command, false) {
			return Allow, DecisionAllowRule
		}
	}
	return p.Mode, DecisionFallback
}

type sessionScope struct {
	ID    string `json:"session_id,omitempty"`
	Input int    `json:"input_bytes,omitempty"`
	EOF   bool   `json:"close_stdin,omitempty"`
	Stop  bool   `json:"stop,omitempty"`
	Code  string `json:"code,omitempty"`
	Reset bool   `json:"reset,omitempty"`
	Vars  int    `json:"variable_count,omitempty"`
}

func (s sessionScope) valid(name string) bool {
	switch name {
	case "write_stdin", "job_kill":
		return s.ID != "" && s.Input >= 0 && (name != "job_kill" || s.Stop) &&
			(!s.Stop || (s.Input == 0 && !s.EOF))
	default:
		return s.Reset || strings.TrimSpace(s.Code) != "" || s.Vars > 0
	}
}

func sessionSubject(name string, args json.RawMessage) (string, error) {
	// Do not accept model-supplied input_bytes or expose stdin/REPL variables
	// in persisted approval events. The host manager owns session identity.
	var a struct {
		ID    string            `json:"session_id"`
		Chars string            `json:"chars"`
		EOF   bool              `json:"close_stdin"`
		Stop  bool              `json:"stop"`
		Code  string            `json:"code"`
		Reset bool              `json:"reset"`
		Vars  map[string]string `json:"vars"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", err
	}
	s := sessionScope{Code: a.Code, Reset: a.Reset, Vars: len(a.Vars)}
	if name == "write_stdin" || name == "job_kill" {
		s = sessionScope{ID: a.ID, Input: len(a.Chars), EOF: a.EOF, Stop: name == "job_kill" || a.Stop}
	}
	if !s.valid(name) {
		return "", errors.New("invalid session approval scope")
	}
	return scopeJSON(s), nil
}

func (s sessionScope) restricted(name string, rules []Rule) bool {
	repl := name == "node_repl_exec" || name == "python_repl_exec"
	for _, r := range rules {
		// Input may complete an earlier command, and interpreters can spawn
		// commands indirectly. A partial string match cannot enforce a shell
		// restriction here. A pure poll or reset executes no new input.
		if (s.Input != 0 || s.EOF || s.Code != "" || s.Vars != 0) && shellRule(r.Tool) != "" {
			return true
		}
		if (s.Input != 0 || s.EOF) && r.Tool == "write_stdin" {
			return true
		}
		if s.Stop && (r.Tool == "kill_shell" || r.Tool == "job_kill" || r.Tool == "host_kill_process") &&
			ruleSubjectMatches(r, s.ID) {
			return true
		}
		if !repl && r.Tool == "job_output" && ruleSubjectMatches(r, s.ID) {
			return true
		}
		if r.Tool == name && (ruleSubjectMatches(r, s.ID) || ruleSubjectMatches(r, s.Code)) {
			return true
		}
	}
	return false
}

func (p Policy) decideSession(name, subject string) (Decision, DecisionSource) {
	var s sessionScope
	if json.Unmarshal([]byte(subject), &s) != nil || !s.valid(name) || scopeJSON(s) != subject || s.restricted(name, p.Deny) {
		return Deny, DecisionDenyRule
	}
	if s.restricted(name, p.Ask) {
		return Ask, DecisionAskRule
	}
	// Static allow rules can opt into an individual tool, never a sibling
	// interpreter, a shell prefix, or a generic session approval.
	if matchAny(p.Allow, name, s.Code) || matchAny(p.Allow, name, s.ID) {
		return Allow, DecisionAllowRule
	}
	return p.Mode, DecisionFallback
}
