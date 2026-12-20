package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// A progress checkpoint belongs to this transcript. It cannot change the
// user's /goal, schedule another turn, or authorize an action.
type goalCheckpoint struct {
	Objective string `json:"objective,omitempty"`
	Revision  int    `json:"revision"`
	Status    string `json:"status"`
	Progress  string `json:"progress,omitempty"`
}

func (g goalCheckpoint) active() bool {
	return g.Status == "running" || g.Status == "blocked"
}

func (s *Session) latestGoal() goalCheckpoint {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureDisplayLocked()
	// The display timeline retains successful receipts even when the model's
	// working context was compacted. Rewinding the timeline rewinds progress.
	for i := len(s.display.Entries) - 1; i >= 0; i-- {
		e := &s.display.Entries[i]
		m := &e.Message
		if e.Kind != "message" || e.ToolStatus != "done" || e.ToolError != "" || m.Role != provider.RoleTool || m.ToolCallID == "" || (m.Name != "create_goal" && m.Name != "update_goal") || len(m.Content) > 24<<10 {
			continue
		}
		var g goalCheckpoint
		if json.Unmarshal([]byte(m.Content), &g) == nil && g.Revision > 0 && g.Objective != "" && (g.active() || g.Status == "completed" || g.Status == "cancelled") {
			return g
		}
	}
	return goalCheckpoint{Status: "none"}
}

type goalBatchKey struct{}
type goalBatch struct {
	sync.Mutex
	current goalCheckpoint
}

// Tool receipts are appended after the entire batch. Keep serial updates
// visible to later calls in that same batch, including parallel readers.
func withGoalBatch(ctx context.Context, session *Session, calls []provider.ToolCall) context.Context {
	for _, call := range calls {
		switch call.Name {
		case "create_goal", "get_goal", "update_goal":
			if session != nil {
				return context.WithValue(ctx, goalBatchKey{}, &goalBatch{current: session.latestGoal()})
			}
		}
	}
	return ctx
}

type goalTool string

func (g goalTool) Name() string   { return string(g) }
func (g goalTool) ReadOnly() bool { return g == "get_goal" }
func (g goalTool) Description() string {
	switch g {
	case "create_goal":
		return "Record one requested objective and progress in this conversation. This is a checkpoint, not permission to continue, a schedule, or a change to the user's goal mode."
	case "get_goal":
		return "Read the latest conversation progress checkpoint and revision, including after resuming. Status none means no checkpoint."
	default:
		return "Update a conversation checkpoint with its current revision and verified progress. Mark completed only after validating deliverables. This does not control automatic continuation."
	}
}
func (g goalTool) Schema() json.RawMessage {
	switch g {
	case "get_goal":
		return json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)
	case "create_goal":
		return json.RawMessage(`{"type":"object","properties":{"objective":{"type":"string","minLength":1,"maxLength":1024},"progress":{"type":"string","maxLength":2048}},"required":["objective"],"additionalProperties":false}`)
	default:
		return json.RawMessage(`{"type":"object","properties":{"revision":{"type":"integer","minimum":1},"status":{"enum":["running","blocked","completed","cancelled"],"type":"string"},"progress":{"type":"string","minLength":1,"maxLength":2048}},"required":["revision","status","progress"],"additionalProperties":false}`)
	}
}
func (g goalTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	b, _ := ctx.Value(goalBatchKey{}).(*goalBatch)
	if b == nil {
		return "", errors.New("goal tools require an active conversation")
	}
	var args map[string]json.RawMessage
	if json.Unmarshal(raw, &args) != nil || args == nil {
		return "", errors.New("expected goal arguments object")
	}
	for k := range args {
		if g == "create_goal" && (k == "objective" || k == "progress") || g == "update_goal" && (k == "revision" || k == "status" || k == "progress") {
			continue
		}
		return "", errors.New("unknown goal field")
	}
	var input goalCheckpoint
	if err := json.Unmarshal(raw, &input); err != nil {
		return "", err
	}
	input.Objective = strings.TrimSpace(input.Objective)
	input.Progress = strings.TrimSpace(input.Progress)
	if utf8.RuneCountInString(input.Objective) > 1024 || utf8.RuneCountInString(input.Progress) > 2048 {
		return "", errors.New("checkpoint too long")
	}
	b.Lock()
	defer b.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	prev := b.current
	switch g {
	case "get_goal":
	case "create_goal":
		if prev.active() {
			return "", errors.New("there is an active checkpoint; use get_goal then update_goal")
		}
		if input.Objective == "" {
			return "", errors.New("objective required")
		}
		input.Status = "running"
	case "update_goal":
		if !prev.active() {
			return "", errors.New("no active checkpoint to update")
		}
		if prev.Revision != input.Revision {
			return "", fmt.Errorf("stale revision; current revision is %d, read get_goal before updating", prev.Revision)
		}
		if (!input.active() && input.Status != "completed" && input.Status != "cancelled") || input.Progress == "" {
			return "", errors.New("valid status and progress required")
		}
		input.Objective = prev.Objective
	default:
		return "", errors.New("unknown goal operation")
	}
	if g != "get_goal" {
		input.Revision = prev.Revision + 1
		b.current = input
	}
	data, err := json.Marshal(b.current)
	return string(data), err
}
