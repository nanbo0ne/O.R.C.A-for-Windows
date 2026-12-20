package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

type listAgentsTool struct{ owner *collaborationTask }

func (*listAgentsTool) Name() string            { return "list_agents" }
func (*listAgentsTool) ReadOnly() bool          { return true }
func (*listAgentsTool) Schema() json.RawMessage { return json.RawMessage(collaborationPageSchema) }
func (l *listAgentsTool) Description() string {
	const summary = "List this turn's recent persisted task delegations, newest first. For a completed agent use task.continue_from to send a follow-up with the original scope. No history, live message injection or job output."
	if l.owner.foregroundOnly {
		return summary
	}
	return summary + " Each wait object is arguments for wait to collect a background job."
}

func (t *TaskTool) canCollectBackground() bool {
	waiting, ok := t.parentReg.Get("wait")
	builtin, found := tool.LookupBuiltin("wait")
	return ok && found && reflect.TypeOf(waiting) == reflect.TypeOf(builtin)
}

type delegationView struct {
	Ref         string          `json:"ref"`
	CallID      string          `json:"call_id,omitempty"`
	Description string          `json:"description,omitempty"`
	Status      SubagentStatus  `json:"status"`
	Model       string          `json:"model,omitempty"`
	Wait        *delegationWait `json:"wait,omitempty"`
	Task        *taskFollowUp   `json:"task,omitempty"`
}

type delegationWait struct {
	JobIDs []string `json:"job_ids"`
}

func (l *listAgentsTool) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	t := l.owner
	key, lifetime, err := t.scope(ctx)
	if err != nil {
		return "", err
	}
	if key.session == "" || key.workspace == "" || t.transcripts == nil {
		return "", errors.New("list_agents requires a persisted parent session and workspace")
	}
	query, err := parseCollaborationQuery(args)
	if err != nil {
		return "", err
	}
	canWait := key.manager != nil && !t.foregroundOnly && t.canCollectBackground()
	entries := t.snapshot(key)
	rows := make([]delegationView, 0, len(entries))
	for i := len(entries) - 1; i >= 0; i-- {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if row, ok := t.view(key, entries[i], canWait); ok {
			rows = append(rows, row)
			if len(rows)-query.Offset > query.Limit {
				break
			}
		}
	}
	if lifetime.Err() != nil {
		return "", lifetime.Err()
	}
	return collaborationPage(ctx, query, rows)
}

func collaborationFile(path string, maxBytes int64) bool {
	if config.ValidateProfileDataPath(path) != nil {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0 && (maxBytes == 0 || info.Size() <= maxBytes)
}

// Only consult a known sidecar. No transcript content or job output is read,
// and an unavailable or foreign entry is indistinguishable from an absent one.
func (t *collaborationTask) view(key collaborationScope, d delegation, canWait bool) (delegationView, bool) {
	s := t.transcripts
	if !collaborationFile(s.metaPath(d.ref), 256<<10) {
		return delegationView{}, false
	}
	meta, err := s.LoadMeta(d.ref)
	if err != nil || meta.Ref != d.ref || meta.Kind != "task" || meta.Name != "task" ||
		meta.ParentSession != key.session || meta.WorkspaceRoot != key.workspace || meta.ParentToolCallID != d.callID {
		return delegationView{}, false
	}
	switch meta.Status {
	case SubagentRunning, SubagentFailed, SubagentCompleted:
	default:
		return delegationView{}, false
	}
	row := delegationView{Ref: d.ref, Status: meta.Status, CallID: collaborationLabel(d.callID), Description: d.description}
	if canWait && d.jobID != "" {
		row.Wait = &delegationWait{[]string{d.jobID}}
	}
	if meta.Status != SubagentCompleted || d.follow == nil || !collaborationFile(s.sessionPath(d.ref), 0) {
		return row, true
	}
	s.mu.Lock()
	busy := s.locked[d.ref]
	s.mu.Unlock()
	if busy {
		return row, true
	}

	// Recreate a text follow-up without carrying images or the old prompt.
	// The real task call still revalidates and locks the transcript itself.
	args := *d.follow
	model, effort := t.effectiveProfile(args.Model, args.Effort)
	model, effort = t.effectiveIdentity(model, effort)
	spec := SubagentSpec{Kind: "task", Name: "task", WorkspaceRoot: key.workspace, ParentSession: key.session, SystemPrompt: t.sysPrompt,
		Model: model, Effort: effort, Registry: t.buildSubReg(args.Tools)}
	if validateMeta(meta, spec) != nil {
		return row, true
	}
	row.Model = collaborationLabel(model)
	row.Task = &args
	return row, true
}

func collaborationLabel(s string) string {
	if len(s) > 160 || !utf8.ValidString(s) || strings.IndexFunc(s, unicode.IsControl) >= 0 ||
		strings.Contains(s, "://") || strings.ContainsAny(s, "?#@\\") {
		return ""
	}
	return strings.TrimSpace(s)
}
