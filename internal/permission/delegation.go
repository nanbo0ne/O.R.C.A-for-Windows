package permission

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

func delegationTool(name string) bool { return name == "task" || name == "workflow" }

// Match policy against the original selector, not the display string: e.g.
// task(*) must not start granting previously subjectless calls. A queued
// prompt retains restrictive decisions without carrying the private selector.
func (p Policy) delegationCall(name string, readOnly bool, raw json.RawMessage) (string, Decision, DecisionSource) {
	selector := Subject(raw)
	decision, source := p.decideRules(name, readOnly, selector)
	scope := summarizeDelegation(name, raw)
	if selector != "" && (source == DecisionAskRule || source == DecisionDenyRule) {
		scope.Restricted = decision.String()
	}
	return scopeJSON(scope), decision, source
}

func (p Policy) recheckDelegation(name string, readOnly bool, subject string) (Decision, DecisionSource) {
	var scope delegationScope
	if !strings.HasPrefix(subject, `{"delegation":`) || json.Unmarshal([]byte(subject), &scope) != nil || scope.Kind != name {
		return p.decideRules(name, readOnly, subject)
	}
	d, source := p.decideRules(name, readOnly, "")
	if scope.Restricted == "deny" || source == DecisionDenyRule {
		return Deny, DecisionDenyRule
	}
	if scope.Restricted == "ask" {
		return Ask, DecisionAskRule
	}
	return d, source
}

// A display projection, never an authorization key. Neither the prompt nor
// paths resolved from workflow items and prior reads can be bound by a label.
type delegationScope struct {
	Kind       string   `json:"delegation"`
	Access     string   `json:"access"`
	Label      string   `json:"label,omitempty"`
	Operations []string `json:"operations,omitempty"`
	Inherited  bool     `json:"inherited,omitempty"`
	Background bool     `json:"background,omitempty"`
	Images     int      `json:"images,omitempty"`
	MaxSteps   int      `json:"max_steps,omitempty"`
	Items      int      `json:"items,omitempty"`
	Steps      int      `json:"steps,omitempty"`
	Parallel   int      `json:"parallel,omitempty"`
	Retries    int      `json:"retries,omitempty"`
	Resume     bool     `json:"resume,omitempty"`
	Restricted string   `json:"restricted,omitempty"`
}

var (
	delegationLabel  = regexp.MustCompile(`^[\pL\pN _.,()\[\]-]+$`)
	delegationSecret = regexp.MustCompile(`(?i)(?:token|api[ _-]?key|secret|passwd|password|bearer|auth|credential|cookie|private[ _-]?key|(?:^|[^a-z0-9])sk[-_]|gh[opusr]_|github_pat_|glpat-|akia|xox[baprs]-|[a-z0-9_-]{24,}|[0-9]{9,}|\x{5bc6}\x{7801}|\x{5bc6}\x{94a5}|\x{4ee4}\x{724c}|\x{53e3}\x{4ee4})`)
)

func safeDelegationLabel(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 112 || utf8.RuneCountInString(s) > 48 || !delegationLabel.MatchString(s) ||
		riskSensitiveKey(s) || delegationSecret.MatchString(s) {
		return ""
	}
	return s
}

func (s *delegationScope) operation(tool string) {
	switch {
	case tool == "read_file" || tool == "ls" || tool == "grep" || tool == "glob":
	case IsFileMutationTool(tool):
		s.Access = "write"
	default:
		if tool != "bash" && tool != "host_command" && tool != "exec_command" {
			tool = "other" // custom names can contain arbitrary private text
		}
		if s.Access != "write" {
			s.Access = "possible"
		}
	}
	if !slices.Contains(s.Operations, tool) {
		s.Operations = append(s.Operations, tool)
	}
}

func summarizeDelegation(name string, raw json.RawMessage) delegationScope {
	unknown := delegationScope{Kind: name, Access: "possible"}
	if len(raw) > 256<<10 || !utf8.Valid(raw) {
		return unknown
	}
	s := delegationScope{Kind: name, Access: "read"}
	if name == "task" {
		var in struct {
			Description string
			Prompt      string
			Tools       []string
			Images      []json.RawMessage
			Background  bool   `json:"run_in_background"`
			MaxSteps    int    `json:"max_steps"`
			Continue    string `json:"continue_from"`
			Fork        string `json:"fork_from"`
		}
		if json.Unmarshal(raw, &in) != nil {
			return unknown
		}
		s.Label = safeDelegationLabel(in.Description)
		if s.Label != "" && in.Prompt != "" {
			normalize := func(v string) string { return strings.ToLower(strings.Join(strings.Fields(v), " ")) }
			if prompt := normalize(in.Prompt); prompt != "" && strings.Contains(normalize(s.Label), prompt) {
				s.Label = ""
			}
		}
		s.Background, s.Images = in.Background, len(in.Images)
		s.Resume = in.Continue != "" || in.Fork != ""
		if in.MaxSteps > 0 && in.MaxSteps <= 1_000_000 {
			s.MaxSteps = in.MaxSteps
		}
		if len(in.Tools) == 0 {
			s.Inherited, s.Access = true, "possible"
		}
		for _, tool := range in.Tools {
			s.operation(tool)
		}
		return s
	}
	var in struct {
		ID                string
		Items             []json.RawMessage
		Steps             []struct{ Tool string }
		Parallel, Retries int
		Resume            bool
	}
	in.Parallel = 1
	if json.Unmarshal(raw, &in) != nil || len(in.Steps) == 0 || len(in.Steps) > 16 ||
		(in.Items != nil && len(in.Items) == 0) || len(in.Items) > 128 ||
		in.Parallel < 1 || in.Parallel > 4 || in.Retries < 0 || in.Retries > 2 {
		return unknown
	}
	s.Label = safeDelegationLabel(in.ID)
	s.Items, s.Steps = len(in.Items), len(in.Steps)
	if in.Items == nil {
		s.Items = 1
	}
	s.Parallel, s.Retries, s.Resume = in.Parallel, in.Retries, in.Resume
	for _, step := range in.Steps {
		s.operation(step.Tool)
	}
	return s
}
