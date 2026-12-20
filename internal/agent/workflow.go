package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/resultstore"
)

// WorkflowTool is scoped to one host registry. A filtered subagent registry
// cannot use a parent's workflow, even if it inherits the tool by mistake.
type WorkflowTool struct {
	reg        *tool.Registry
	sessionDir string
	root       string
}

var _ tool.Tool = (*WorkflowTool)(nil)

// NewWorkflowTool takes host-owned paths, never paths from the model. Register
// it on reg before exposing that registry to the agent.
func NewWorkflowTool(reg *tool.Registry, sessionDir, workspaceRoot string) *WorkflowTool {
	return &WorkflowTool{reg: reg, sessionDir: sessionDir, root: workspaceRoot}
}

type workflowContextKey struct{}
type workflowChildKey struct{}
type workflowBinding struct {
	agent *Agent
	store *resultstore.Store
}

// WithWorkflowContext must be called only for workflow in executeOne, after
// the outer call has passed admission and withCallContext has been installed.
func (a *Agent) WithWorkflowContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, workflowContextKey{}, workflowBinding{agent: a, store: a.runtimeTools.store()})
}

func (*WorkflowTool) Name() string { return "workflow" }

// Never let the normal batch scheduler run a workflow alongside other calls.
func (*WorkflowTool) ReadOnly() bool { return false }

func (*WorkflowTool) Description() string {
	return `Run ordered local steps per item. For N similar files use ONE call with N items and ONE shared step, not N steps (only the last step returns by default). Filter lines locally with step.select.contains, not read_file args. Example: {"items":[{"id":"a","src":"a.log"},{"id":"b","src":"b.log"}],"steps":[{"id":"hits","tool":"read_file","args":{"path":{"$ref":"item.src"}},"select":{"contains":"ERROR"}}],"parallel":2}
Use {"$ref":"item.src"} or {"$ref":"earlierReadID"} as whole values. Only reads retry or run in parallel. Writes require a new id and a read_file delivery check. After a budget pause use resume:true with identical session, id, items and steps. Completed writes are checked, never replayed. Review changed inputs or uncertain outputs manually. Read-only resumes recompute all items. Use read_tool_result for reports[].read_tool_result; retry omitted reads in smaller batches. No shell, task, network, interactive or nested tools.`
}

func (*WorkflowTool) Schema() json.RawMessage {
	return json.RawMessage(`{
 "type":"object","additionalProperties":false,"required":["steps"],
 "properties":{
  "id":{"type":"string","pattern":"^[a-zA-Z0-9_-]{1,64}$","description":"Session checkpoint key; required for writes or resume."},
  "resume":{"type":"boolean"},
  "items":{"type":"array","minItems":1,"maxItems":128,"items":{"type":"object","required":["id"],"properties":{"id":{"type":"string","pattern":"^[a-zA-Z0-9_-]{1,64}$"}}},"description":"Each item has a unique id and named input values. Omit for a single item."},
  "steps":{"type":"array","minItems":1,"maxItems":16,"items":{"type":"object","additionalProperties":false,"required":["id","tool","args"],"properties":{
    "id":{"type":"string","pattern":"^[a-zA-Z0-9_-]{1,64}$"},
    "tool":{"type":"string","enum":["read_file","ls","glob","grep","write_file","edit_file","multi_edit"]},
    "args":{"type":"object","description":"Normal tool arguments, workspace paths only. read_file accepts offset, line_byte_offset and limit; grep accepts offset; glob and ls accept the after cursor from their previous page. Whole-value references only, no interpolation."},
    "select":{"type":"object","additionalProperties":false,"properties":{"contains":{"type":"string"},"limit":{"type":"integer","minimum":1,"maximum":1000},"as":{"type":"string","enum":["text","first","count"]}},"description":"Filter complete result lines by literal substring, then limit, then project. Final selections require a complete source up to 4 MiB. On review, read_tool_result retrieves the available source, not a complete count. Default: original tool text."}
  }}},
  "parallel":{"type":"integer","minimum":1,"maximum":4,"description":"Concurrent items for read-only workflows; defaults to 1."},
  "retries":{"type":"integer","minimum":0,"maximum":2,"description":"Additional attempts for failed unblocked reads."},
  "on_error":{"type":"string","enum":["stop","continue"],"description":"Continue processes later items after ordinary failures or incomplete read-only selections. In plans with writes, review or uncertain status always stops the batch."},
  "return":{"type":"array","items":{"type":"string"},"description":"Step IDs to return per item. Defaults to the last step. [] returns statuses and totals only."}
 }
}`)
}

func (w *WorkflowTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	binding, _ := ctx.Value(workflowContextKey{}).(workflowBinding)
	a := binding.agent
	parent, _, _, ok := CallContext(ctx)
	if !ok || parent == "" || a == nil || a.tools == nil || a.tools != w.reg || a.currentGate() == nil || a.session == nil || ctx.Value(workflowChildKey{}) != nil {
		return "", errors.New("workflow requires its owning agent, active tool call and permission gate")
	}
	if current, ok := a.tools.Get(w.Name()); !ok || current != w || a.planMode.Load() || binding.store != a.runtimeTools.store() {
		return "", errors.New("workflow is not enabled in this agent or mode")
	}
	plan, err := w.parse(raw)
	if err != nil {
		return "", fmt.Errorf("workflow: %w", err)
	}
	state, err := w.openCheckpoint(ParentSession(ctx), plan)
	if err != nil {
		return "", fmt.Errorf("workflow checkpoint: %w", err)
	}
	defer state.close()
	// Do not confer dispatch authority on any child.
	ctx = context.WithValue(ctx, workflowContextKey{}, workflowBinding{})
	return w.run(ctx, binding, plan, state)
}
