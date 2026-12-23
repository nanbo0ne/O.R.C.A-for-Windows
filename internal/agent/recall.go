package agent

import (
	"context"
	"slices"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/promptprofile"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

type controllerTurnKey struct{}

type controllerTurn struct {
	owner                       *Agent
	intent, display, automation string
	planMode                    bool
	files                       fileToolSet
	messageID                   string
}

func WithControllerTurn(ctx context.Context, owner *Agent, intent, display, automation string, planMode bool) context.Context {
	return context.WithValue(ctx, controllerTurnKey{}, controllerTurn{
		owner: owner, intent: intent, display: display, automation: automation, planMode: planMode,
		files: explicitFileTools(intent),
	})
}

func controllerTurnFor(ctx context.Context, a *Agent) (controllerTurn, bool) {
	t, ok := ctx.Value(controllerTurnKey{}).(controllerTurn)
	if !ok || t.owner != a || a == nil {
		return controllerTurn{}, false
	}
	return t, true
}

func (a *Agent) appendTurnInput(ctx context.Context, m provider.Message) context.Context {
	turn, ok := controllerTurnFor(ctx, a)
	if !ok {
		a.session.Add(m)
		return ctx
	}
	turn.messageID = a.session.addMessage(m, turn.display, true)
	return context.WithValue(ctx, controllerTurnKey{}, turn)
}

// Use the retained context's IDs, not text hashes or positions in the longer
// display timeline. Do not restore a previous body over an edited message.
func (s *Session) composedUsers(messages []provider.Message, current string) (map[int]string, int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.display == nil {
		return nil, -1
	}
	offset := len(messages) - len(s.display.ContextIDs) // legacy system slot
	if offset < 0 || offset > 1 {
		return nil, -1
	}
	byID := make(map[string]int)
	for i, id := range s.display.ContextIDs {
		if messages[i+offset].Role == provider.RoleUser && id != "" {
			byID[id] = i + offset
		}
	}
	users := make(map[int]string)
	index := -1
	for i := len(s.display.Entries) - 1; i >= 0 && len(byID) != 0; i-- {
		entry := &s.display.Entries[i]
		j, ok := byID[entry.ID]
		if !ok {
			continue
		}
		delete(byID, entry.ID)
		if entry.Composed && entry.Message.Role == provider.RoleUser && entry.Message.Content == messages[j].Content {
			users[j] = entry.DisplayText
			if entry.ID == current {
				index = j
			}
		}
	}
	return users, index
}

// VisibleContext never expands archived messages or reconstructs user input
// from escaped model text when the original is available.
func (s *Session) VisibleContext() ([]provider.Message, map[int]string) {
	msgs := s.Snapshot()
	users, _ := s.composedUsers(msgs, "")
	return msgs, users
}

func (a *Agent) projectTurn(ctx context.Context, messages []provider.Message) []provider.Message {
	turn, _ := controllerTurnFor(ctx, a)
	users, current := a.session.composedUsers(messages, turn.messageID)
	var clean []provider.Message
	for i, m := range messages {
		if m.Role != provider.RoleUser || !strings.Contains(m.Content, "<") {
			continue
		}
		if _, ok := users[i]; ok {
			continue
		}
		// Text alone cannot confer host provenance on legacy/imported input.
		text := promptprofile.LegacyUserContext(m.Content)
		if text != m.Content {
			if clean == nil {
				clean = slices.Clone(messages)
			}
			clean[i].Content = text
		}
	}
	if clean != nil {
		messages = clean
	}
	out := projectRecall(messages)
	if current >= 0 && turn.automation != "" {
		out = slices.Clone(out)
		out[current].Content = turn.automation + "\n\n" + out[current].Content
	}
	return out
}

// Project only retained history. If compaction drops a recall source, the
// next occurrence becomes the full copy automatically. Never touch storage,
// change message cardinality or fold goals, workflow state or user text.
func projectRecall(messages []provider.Message) []provider.Message {
	var previous string
	var out []provider.Message
	for i, m := range messages {
		if m.Role != provider.RoleUser {
			continue
		}
		frame, body := promptprofile.SplitRecall(m.Content)
		if frame == "" || previous != frame || strings.TrimSpace(body) == "" {
			previous = frame
			continue
		}
		if out == nil {
			out = slices.Clone(messages)
		}
		out[i].Content = body
	}
	if out == nil {
		return messages
	}
	return out
}
