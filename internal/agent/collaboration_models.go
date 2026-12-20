package agent

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

type subagentModelChoice struct {
	Model   string   `json:"model"`
	Default bool     `json:"default,omitempty"`
	Efforts []string `json:"efforts,omitempty"`
}

type listSubagentModelsTool struct {
	owner   *collaborationTask
	choices []subagentModelChoice
}

// Snapshot only public routing identifiers and advertised reasoning levels.
// ResolveModel applies the same provider access policy as boot's task resolver.
// Do not construct providers, fetch metadata, read keys or probe availability.
func newListSubagentModels(owner *collaborationTask, cfg *config.Config) *listSubagentModelsTool {
	l := &listSubagentModelsTool{owner: owner, choices: []subagentModelChoice{}}
	if cfg == nil {
		return l
	}
	selected, _ := owner.effectiveProfile("", "")
	if selected == "" {
		selected = owner.baseModel
	}
	if entry, ok := cfg.ResolveModel(selected); ok {
		selected = entry.Name + "/" + entry.Model
	}
	seen := make(map[string]bool)
	for i := range cfg.Providers {
		p := &cfg.Providers[i]
		if p.Name == "" || strings.Contains(p.Name, "/") {
			continue
		}
		for _, model := range p.ChatModelList() {
			ref := p.Name + "/" + model
			if model == "" || seen[ref] || collaborationLabel(ref) != ref {
				continue
			}
			resolved, ok := cfg.ResolveModel(ref)
			if !ok || resolved.Name != p.Name || resolved.Model != model {
				continue
			}
			current := selected == ref
			if !current && owner.resolveProvider == nil {
				continue
			}
			seen[ref] = true
			choice := subagentModelChoice{Model: ref, Default: current}
			if owner.resolveProvider != nil {
				for _, level := range config.EffortCapabilityForEntry(resolved).Levels {
					if level != "" && level == collaborationLabel(level) && len(level) <= 32 && len(choice.Efforts) < 16 {
						choice.Efforts = append(choice.Efforts, level)
					}
				}
			}
			l.choices = append(l.choices, choice)
		}
	}
	sort.Slice(l.choices, func(i, j int) bool {
		a, b := l.choices[i], l.choices[j]
		if a.Default != b.Default {
			return a.Default
		}
		return a.Model < b.Model
	})
	return l
}

func (*listSubagentModelsTool) Name() string   { return "list_subagent_models" }
func (*listSubagentModelsTool) ReadOnly() bool { return true }
func (*listSubagentModelsTool) Schema() json.RawMessage {
	return json.RawMessage(collaborationPageSchema)
}
func (*listSubagentModelsTool) Description() string {
	return "List configured chat model references for task.model, the text-task default and configured effort choices. Not a live availability or credentials check."
}
func (l *listSubagentModelsTool) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	if _, _, err := l.owner.scope(ctx); err != nil {
		return "", err
	}
	query, err := parseCollaborationQuery(args)
	if err != nil {
		return "", err
	}
	return collaborationPage(ctx, query, l.choices)
}
