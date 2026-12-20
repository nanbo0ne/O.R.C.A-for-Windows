package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

// NewCollaborationTools returns the existing task (with turn-local indexing),
// list_agents and list_subagent_models. Register this slice INSTEAD of adding
// task separately. Keep both lists out of subagent and planner registries.
// Follow-ups and collection remain normal, separately gated task/wait calls.
func NewCollaborationTools(task *TaskTool, cfg *config.Config) []tool.Tool {
	if task == nil || task.parentReg == nil {
		return nil
	}
	// Freeze the advertised schema before registration: the registry may
	// hold its read lock while rendering tools. Recheck before job admission.
	task.foregroundOnly = !task.canCollectBackground()
	owner := &collaborationTask{TaskTool: task, turns: make(map[collaborationScope][]delegation)}
	return []tool.Tool{owner, &listAgentsTool{owner}, newListSubagentModels(owner, cfg)}
}

type collaborationScope struct {
	session, turn, workspace string
	manager                  *jobs.Manager
}

type delegation struct {
	ref, callID, jobID, description string
	follow                          *taskFollowUp
}

type taskFollowUp struct {
	ContinueFrom string   `json:"continue_from"`
	Tools        []string `json:"tools,omitempty"`
	Model        string   `json:"model,omitempty"`
	Effort       string   `json:"effort,omitempty"`
	MaxSteps     int      `json:"max_steps,omitempty"`
}

type collaborationChildKey struct{}

type collaborationTask struct {
	*TaskTool
	mu    sync.Mutex
	turns map[collaborationScope][]delegation
}

func (t *collaborationTask) scope(ctx context.Context) (collaborationScope, context.Context, error) {
	if err := ctx.Err(); err != nil {
		return collaborationScope{}, nil, err
	}
	turn, lifetime := ParentTurn(ctx)
	call, _, _, ok := CallContext(ctx)
	registered, _ := t.parentReg.Get("task")
	if !ok || call == "" || turn == "" || lifetime == nil || lifetime.Err() != nil || registered != t || ctx.Value(collaborationChildKey{}) != nil {
		return collaborationScope{}, nil, errors.New("collaboration requires an active owning agent turn")
	}
	jm, _ := jobs.FromContext(ctx)
	return collaborationScope{ParentSession(ctx), turn, t.workspaceRoot, jm}, lifetime, nil
}

// Observe only this exact TaskTool's successful host envelope. Never scan
// conversation history, enumerate the shared store or drain the jobs manager.
func (t *collaborationTask) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	scope, lifetime, scopeErr := t.scope(ctx)
	out, err := t.TaskTool.Execute(context.WithValue(ctx, collaborationChildKey{}, true), raw)
	if err != nil || scopeErr != nil || lifetime.Err() != nil || scope.session == "" || scope.workspace == "" || t.transcripts == nil {
		return out, err
	}
	var p struct {
		Description string   `json:"description"`
		Background  bool     `json:"run_in_background"`
		Tools       []string `json:"tools"`
		Model       string   `json:"model"`
		Effort      string   `json:"effort"`
		Images      []string `json:"images"`
		MaxSteps    int      `json:"max_steps"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return out, nil
	}
	ref, job := delegationIDs(out, p.Description, p.Background)
	if ref == "" || (p.Background && scope.manager == nil) {
		return out, nil
	}
	callID, _, _, _ := CallContext(ctx)
	model, effort := t.effectiveProfileForImages(p.Model, p.Effort, len(p.Images) > 0)
	// Do not retain substrings of a potentially large answer or task label.
	if callID != strings.TrimSpace(callID) || len(callID) > 256 {
		return out, nil
	}
	entry := delegation{ref: strings.Clone(ref), callID: strings.Clone(callID), jobID: job, description: collaborationLabel(p.Description)}
	follow := taskFollowUp{ContinueFrom: entry.ref, Tools: p.Tools, Model: model, Effort: effort, MaxSteps: max(0, p.MaxSteps)}
	if follow.safe() {
		entry.follow = &follow
	}
	t.record(scope, lifetime, entry)
	return out, nil
}

func (a taskFollowUp) safe() bool {
	if a.Model != collaborationLabel(a.Model) || a.Effort != collaborationLabel(a.Effort) || len(a.Tools) > 128 {
		return false
	}
	for _, name := range a.Tools {
		if name == "" || name != collaborationLabel(name) {
			return false
		}
	}
	raw, err := json.Marshal(a)
	return err == nil && len(raw) <= 4096
}

// The job label and final answer can contain arbitrary model-supplied text.
// Match the complete known label, then read exactly the first host ref line.
// An unknown format only suppresses discovery; it never changes task's result.
func delegationIDs(out, label string, background bool) (ref, job string) {
	if background {
		rest, ok := strings.CutPrefix(out, `Started background task "task-`)
		if !ok {
			return "", ""
		}
		seq, rest, ok := strings.Cut(rest, `" (`)
		n, err := strconv.Atoi(seq)
		if !ok || err != nil || n < 1 || strconv.Itoa(n) != seq {
			return "", ""
		}
		if label == "" {
			label = "task"
		}
		out, ok = strings.CutPrefix(rest, label+").\n")
		if !ok {
			return "", ""
		}
		job = "task-" + seq
	}
	header, body, ok := strings.Cut(out, "\n")
	if !background && !strings.HasPrefix(body, "\nFinal answer:\n") {
		return "", ""
	}
	ref, found := strings.CutPrefix(header, "Subagent reference: ")
	if !ok || !found || len(ref) > 96 || len(ref) <= 3 || !validSubagentRef(ref) {
		return "", ""
	}
	return ref, job
}

func (t *collaborationTask) record(key collaborationScope, lifetime context.Context, d delegation) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if lifetime.Err() != nil {
		return
	}
	rows, exists := t.turns[key]
	if !exists {
		context.AfterFunc(lifetime, func() {
			t.mu.Lock()
			delete(t.turns, key)
			t.mu.Unlock()
		})
	}
	for i, old := range rows {
		if old.ref == d.ref {
			rows = append(rows[:i], rows[i+1:]...)
			break
		}
	}
	const maxDelegations = 128
	if len(rows) == maxDelegations {
		rows = rows[1:]
	}
	t.turns[key] = append(rows, d)
}

func (t *collaborationTask) snapshot(key collaborationScope) []delegation {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]delegation(nil), t.turns[key]...)
}

const collaborationPageSchema = `{"type":"object","additionalProperties":false,"properties":{"offset":{"type":"integer","minimum":0},"limit":{"type":"integer","minimum":1,"maximum":32}}}`

type collaborationQuery struct {
	Offset int `json:"offset"`
	Limit  int `json:"limit"`
}

func parseCollaborationQuery(args json.RawMessage) (collaborationQuery, error) {
	opts := collaborationQuery{Limit: 16}
	if len(args) > 0 {
		if len(args) > 512 {
			return opts, errors.New("query too large")
		}
		dec := json.NewDecoder(strings.NewReader(string(args)))
		dec.DisallowUnknownFields()
		if !json.Valid(args) || strings.TrimSpace(string(args)) == "null" || dec.Decode(&opts) != nil {
			return opts, errors.New("expected only offset and limit")
		}
	}
	if opts.Offset < 0 || opts.Limit < 1 || opts.Limit > 32 {
		return opts, errors.New("expected offset >= 0 and limit 1-32")
	}
	return opts, nil
}

func collaborationPage[T any](ctx context.Context, opts collaborationQuery, items []T) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	start := min(opts.Offset, len(items))
	end := min(start+opts.Limit, len(items))
	for {
		page := struct {
			Items []T `json:"items"`
			Next  int `json:"next_offset,omitempty"`
		}{Items: items[start:end]}
		if end < len(items) {
			page.Next = end
		}
		data, err := json.Marshal(page)
		if err != nil {
			return "", err
		}
		if len(data) <= maxToolOutputBytes {
			return string(data), nil
		}
		if end-start <= 1 {
			return "", fmt.Errorf("collaboration entry at offset %d too large", start)
		}
		end = start + (end-start)/2
	}
}
