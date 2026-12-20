package boot

import (
	"slices"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/hosttools"
)

// An allowlist entry for the Orca broker is not a grant to read local history.
func enabledHistoryTools(cfg *config.Config) (search, read bool) {
	if !cfg.ToolLibrary.ConversationSearchEnabled {
		return false, false
	}
	names := cfg.Tools.Enabled
	if len(names) == 0 {
		return true, true
	}
	return slices.Contains(names, "conversation_search"), slices.Contains(names, hosttools.ConversationHistoryReadName)
}

// Before the split, conversation_read restrictions also protected locators.
// Keep those restrictions without broadening grants or rewriting user config.
func inheritHistoryReadRestrictions(policy *permission.Policy) {
	extend := func(rules []permission.Rule) []permission.Rule {
		for _, rule := range rules {
			if rule.Tool == "conversation_read" {
				rule.Tool = hosttools.ConversationHistoryReadName
				rules = append(rules, rule)
			}
		}
		return rules
	}
	policy.Deny = extend(policy.Deny)
	policy.Ask = extend(policy.Ask)
}
