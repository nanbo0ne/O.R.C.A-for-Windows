package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/memory"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/promptprofile"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func TestPlannerProfileMemory(t *testing.T) {
	const index = "synthetic-private-index"
	const recall = "synthetic-turn-recall"
	mem := &memory.Set{Profile: memory.ProfileAssistant, Index: index}
	for _, profile := range []string{promptprofile.RuntimeProfileAssistant, promptprofile.RuntimeProfileOrca} {
		for _, enabled := range []bool{false, true} {
			input, mode := "synthetic task", "off"
			if enabled {
				input, mode = recall+"\n"+input, "on"
			}
			t.Run(profile+"/"+mode, func(t *testing.T) {
				planner := &mockProvider{name: "planner", chunks: []provider.Chunk{
					{Type: provider.ChunkText, Text: "plan"}, {Type: provider.ChunkDone},
				}}
				exec := &mockProvider{name: "executor", chunks: []provider.Chunk{
					{Type: provider.ChunkText, Text: "answer"}, {Type: provider.ChunkDone},
				}}
				reg := tool.NewRegistry()
				executor := New(exec, reg, NewSession("executor"), Options{}, event.Discard)
				seed := NewSession(PlannerPromptForProfile(profile, mem))
				coord := NewCoordinator(planner, seed, nil, reg, Options{}, executor, 0, event.Discard, nil)
				if err := coord.Run(context.Background(), input); err != nil {
					t.Fatal(err)
				}
				for _, p := range []*mockProvider{planner, exec} {
					if len(p.requests) == 0 || len(p.requests[0].Messages) == 0 {
						t.Fatalf("%s missing request", p.name)
					}
					req := p.requests[0]
					for _, m := range req.Messages {
						if strings.Contains(m.Content, index) || (m.Role == provider.RoleSystem && strings.Contains(m.Content, recall)) {
							t.Fatalf("%s leaked index or pinned recall", p.name)
						}
					}
					if strings.Contains(lastUser(req), recall) != enabled {
						t.Fatalf("%s did not preserve composed turn recall", p.name)
					}
				}
			})
		}
	}
	if got := PlannerPromptForProfile(promptprofile.RuntimeProfileCoding, mem); got != DefaultPlannerPrompt {
		t.Fatal("coding override pinned assistant memory")
	}
	project := &memory.Set{Profile: memory.ProfileSharedAgent, Index: "synthetic-project-rule"}
	if got := PlannerPromptForProfile(promptprofile.RuntimeProfileCoding, project); got != PlannerPromptWithContext(project.Block()) {
		t.Fatal("coding planner lost standing project context")
	}
}
