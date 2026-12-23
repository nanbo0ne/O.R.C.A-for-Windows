package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

type workflowRun struct {
	*WorkflowTool
	agent                *Agent
	plan                 *workflowPlan
	state                *workflowCheckpoint
	details              workflowDetails
	parent               string
	emitMu               sync.Mutex
	pauseMu              sync.Mutex
	progress             tool.ProgressFunc
	remainingVerifyBytes int64
	verified             map[string]os.FileInfo
	checked              map[string]string
	lastRestoredWriter   map[string]int
}

func (w *WorkflowTool) run(ctx context.Context, binding workflowBinding, p *workflowPlan, state *workflowCheckpoint) (string, error) {
	a := binding.agent
	parent, _, _, _ := CallContext(ctx)
	progress, _ := tool.ProgressFrom(ctx)
	r := &workflowRun{WorkflowTool: w, agent: a, plan: p, state: state, parent: parent, progress: progress}
	r.details.store = binding.store
	r.remainingVerifyBytes = workflowVerifyBudget
	r.verified = make(map[string]os.FileInfo)
	r.checked = make(map[string]string)
	width := p.Parallel
	if provider.SerialTaskTools(ctx) {
		width = 1
	}
	rows := make([]workflowItemResult, len(p.Items))
	for i, item := range p.Items {
		rows[i] = workflowItemResult{ID: item["id"].(string), Status: "pending"}
		m := state.get(rows[i].ID)
		if m.Pending != 0 {
			rows[i].Status = "uncertain"
			rows[i].Step = p.Steps[m.Pending-1].ID
		}
	}
	if p.Resume {
		if err := r.restoreDeliveries(ctx, rows); err != nil {
			return r.details.result(a, rows), err
		}
	}
	continueReviews := p.OnError == "continue" && !slices.ContainsFunc(p.Steps, func(s workflowStep) bool {
		return !s.readOnly
	})
	// Each wave drains before admitting more work. Only read-only plans have
	// width > 1. Keep presentation order independent of completion order.
	for start := 0; start < len(rows); start += width {
		if ctx.Err() != nil {
			break
		}
		end := min(start+width, len(rows))
		fatal := make([]error, end-start)
		run := func(i int) {
			row := &rows[i]
			if row.Status == "pending" && ctx.Err() == nil {
				fatal[i-start] = r.item(ctx, i, row)
			}
			r.notify(fmt.Sprintf("[%d/%d] %s: %s\n", i+1, len(rows), row.ID, row.Status))
		}
		if end-start > 1 {
			runParallel(start, end, run)
		} else {
			run(start)
		}
		r.details.collect(rows[:end])
		if binding.store != a.runtimeTools.store() {
			return r.details.result(a, rows), errors.New("workflow session or tool permissions changed")
		}
		for i := start; i < end; i++ {
			if err := fatal[i-start]; err != nil {
				return r.details.result(a, rows), err
			}
			if rows[i].Status == "uncertain" || rows[i].Status == "review" && !continueReviews {
				return r.details.result(a, rows), workflowFailure(ctx)
			}
		}
		if p.OnError == "stop" {
			if err := workflowBatchError(ctx, rows[start:end]); err != nil {
				return r.details.result(a, rows), err
			}
		}
	}
	err := workflowBatchError(ctx, rows)
	return r.details.result(a, rows), err
}

var errWorkflowDenied = errors.New("workflow incomplete; permission denied for one or more steps")

// Check the entire admitted batch: a refusal never masks another failure
// or a write whose delivery still needs review.
func workflowBatchError(ctx context.Context, rows []workflowItemResult) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var blocked error
	for _, row := range rows {
		switch {
		case row.Status == "done" || row.Status == "skipped":
		case row.Status == "blocked" && row.denied:
			blocked = errWorkflowDenied
		default:
			return workflowFailure(ctx)
		}
	}
	return blocked
}

func workflowFailure(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.New("workflow incomplete; manually review uncertain or changed outputs before any further writes")
}

func (r *workflowRun) item(ctx context.Context, index int, row *workflowItemResult) error {
	item := r.plan.Items[index]
	m := r.state.get(row.ID)
	reads := make(map[string]any)
	selected := make(map[string]any)
	for i, s := range r.plan.Steps {
		if !s.readOnly && i+1 <= m.Written {
			continue
		}
		row.Step = s.ID
		row.Status = "failed"
		args, err := r.arguments(s, item, reads)
		if err != nil {
			row.Error = err.Error()
			return nil
		}
		for attempt := 0; ; attempt++ {
			if err := ctx.Err(); err != nil {
				row.Status = "pending"
				return err
			}
			if err := r.wait(ctx); err != nil {
				row.Status = "pending"
				return err
			}
			callCtx := ctx
			projectFinal := i+1 == len(r.plan.Steps) && s.Select.active()
			var source workflowSource
			if projectFinal && s.readOnly {
				source.agent = r.agent
				callCtx = context.WithValue(ctx, workflowSourceKey{}, &source)
			}
			var stamp *workflowStamp
			if !s.readOnly {
				var target struct {
					Path    string `json:"path"`
					Content string `json:"content"`
				}
				if err := json.Unmarshal([]byte(args), &target); err != nil {
					return err
				}
				// A skipped later writer cannot restore its version after an
				// out-of-order overwrite. Check the resolved path before dispatch.
				if r.lastRestoredWriter[workflowTargetKey(target.Path)] > index {
					row.Status = "review"
					row.Error = "a later item already wrote this target; write not dispatched"
					return nil
				}
				reader := workflowStep{Tool: "read_file", readOnly: true}
				if _, ok := reader.lookup(r.reg); !ok {
					row.Status = "blocked"
					row.Error = "workflow delivery verifier unavailable"
					return nil
				}
				if !r.canVerifyWrite(s.Tool, target.Content) {
					if len(m.Inputs) != 0 {
						if err := r.state.put(row.ID, m); err != nil {
							return err
						}
					}
					return r.pauseVerification(ctx, row)
				}
				m.Pending = i + 1
				if err := r.state.put(row.ID, m); err != nil {
					return fmt.Errorf("checkpoint before write: %w", err)
				}
				stamp = &workflowStamp{run: r, path: target.Path}
				if s.Tool == "write_file" {
					stamp.expected = bytesHash([]byte(target.Content))
				}
				callCtx = context.WithValue(ctx, workflowStampKey{}, stamp)
			}
			outcome := r.call(callCtx, row.ID, s, args, attempt)
			if !s.readOnly {
				if stamp.changed {
					m.Pending = 0
					row.Status = "review"
					row.Error = "previous delivery changed during approval; write not dispatched"
					return r.state.put(row.ID, m)
				}
				if !outcome.blocked && outcome.errMsg != "" {
					row.Status = "uncertain"
					row.Error = outcome.errMsg
					return nil
				}
				m.Pending = 0
				var key, digest string
				if !outcome.blocked {
					m.Written = i + 1
					digest, err = r.verify(ctx, row.ID, s.ID, stamp.path, stamp)
					if err != nil {
						row.Status = "review"
						row.Error = "write executed but delivery could not be confirmed; do not replay"
						return r.state.put(row.ID, m)
					}
					key = workflowTargetKey(stamp.path)
					m.Done = i+1 == len(r.plan.Steps)
				}
				if err := r.state.commit(row.ID, m, key, digest); err != nil {
					row.Status = "uncertain"
					return fmt.Errorf("checkpoint after write: %w", err)
				}
				m = r.state.get(row.ID)
			}
			if outcome.blocked {
				row.Status = "blocked"
				// Only the host gate marker, never tool output or a refusal
				// after a failed read attempt. Report encoding clears Error.
				row.denied = attempt == 0 && outcome.errMsg == "blocked by permission policy"
				row.Error = outcome.errMsg
				return nil
			}
			if outcome.errMsg != "" {
				if s.readOnly && attempt < r.plan.Retries && ctx.Err() == nil {
					continue
				}
				row.Error = outcome.errMsg
				return nil
			}
			if s.readOnly && ctx.Err() != nil {
				row.Status = "pending"
				return ctx.Err()
			}
			var result any
			if projectFinal {
				var ok bool
				result, ok = r.finalProjection(row, s, outcome, source)
				if !ok {
					return nil
				}
			} else {
				if outcome.truncated || workflowPartial(s.Tool, outcome.output) {
					row.Truncated = true
					// A head+tail preview is not valid input to a downstream write.
					if s.readOnly && i+1 < len(r.plan.Steps) {
						row.Error = "truncated intermediate result; narrow the read"
						return nil
					}
				}
				result = s.project(outcome.output)
			}
			if s.readOnly {
				if s.lastUse > m.Written && !m.pinInput(i+1, result) {
					row.Status = "review"
					row.Error = "write input changed or missing from checkpoint; write not dispatched"
					return nil
				}
				reads[s.ID] = result
			}
			for _, id := range r.plan.Return {
				if id == s.ID {
					selected[id] = result
					// A projection of the full source never depends on a preview.
					if !projectFinal && outcome.truncated && r.details.store != nil {
						row.preview = outcome.output
					}
				}
			}
			break
		}
	}
	if !m.Done {
		m.Done = true
		if err := r.state.put(row.ID, m); err != nil {
			return fmt.Errorf("checkpoint item: %w", err)
		}
	}
	row.Step = ""
	row.Status = "done"
	row.Results = selected
	return nil
}

func (s workflowStep) project(text string) any {
	if s.Select.As == "count" {
		switch s.Tool {
		case "grep", "glob":
			if text == "(no matches)" {
				text = ""
			}
		case "read_file":
			// Real rows always start with the numbered line prefix.
			if text == "(empty file)" || (strings.HasPrefix(text, "(offset ") && strings.Contains(text, " is past EOF ")) {
				text = ""
			}
		}
	}
	return s.Select.project(text)
}

func workflowPartial(name, text string) bool {
	// Match standalone final trailers, never a substring in a numbered
	// read_file line, a grep match (path:line:text), or a glob path.
	text = strings.TrimSuffix(text, "\n")
	i := strings.LastIndexByte(text, '\n')
	if i < 0 {
		return false
	}
	trailer := text[i+1:]
	switch name {
	case "read_file":
		return strings.HasPrefix(trailer, "[more lines below; pass offset=") && strings.HasSuffix(trailer, " to continue]") ||
			strings.HasPrefix(trailer, "[line truncated; pass offset=") && strings.HasSuffix(trailer, " to continue this line]")
	case "grep":
		// Includes a skipped oversized line, a read failure, or both.
		if strings.HasPrefix(trailer, "[grep incomplete: ") && strings.HasSuffix(trailer, "]") {
			return true
		}
		fallthrough
	case "glob", "ls":
		return strings.HasPrefix(trailer, "... (truncated at ") && strings.HasSuffix(trailer, ")")
	}
	return false
}

// The normal Agent loop invokes this host callback serially.
func (r *workflowRun) wait(ctx context.Context) error {
	if r.agent.pauseWait == nil {
		return ctx.Err()
	}
	r.pauseMu.Lock()
	defer r.pauseMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.agent.pauseWait(ctx); err != nil {
		return err
	}
	return ctx.Err()
}

func (r *workflowRun) notify(text string) {
	if r.progress != nil {
		r.emitMu.Lock()
		defer r.emitMu.Unlock()
		r.progress(text)
	}
}

func (r *workflowRun) emit(kind event.Kind, child event.Tool) {
	r.emitMu.Lock()
	defer r.emitMu.Unlock()
	r.agent.sink.Emit(event.Event{Kind: kind, Tool: child})
}

// executeOne is the only execution path. Its result already includes the
// plan/permission/hook decisions, snapshots, receipts and output processing.
// Don't add synthetic assistant/tool messages to the parent's transcript.
func (r *workflowRun) call(ctx context.Context, item string, s workflowStep, args string, attempt int) toolOutcome {
	child := event.Tool{ID: fmt.Sprintf("%s/%s/%s/%d", r.parent, item, s.ID, attempt+1), ParentID: r.parent, Name: s.Tool, Args: args, ReadOnly: s.readOnly}
	r.notify(fmt.Sprintf("%s/%s %s (%d)\n", item, s.ID, s.Tool, attempt+1))
	r.emit(event.ToolDispatch, child)
	start := time.Now()
	var out toolOutcome
	ctx = context.WithValue(ctx, workflowChildKey{}, s)
	if _, ok := r.agent.ToolForCall(ctx, s.Tool); !ok || r.agent.currentGate() == nil || r.agent.runtimeTools.store() != r.details.store {
		out = toolOutcome{blocked: true, errMsg: "workflow tool unavailable or replaced", output: "blocked: workflow tool unavailable or replaced"}
	} else if err := ctx.Err(); err != nil {
		out = toolOutcome{blocked: true, errMsg: err.Error(), output: err.Error()}
	} else {
		out = r.agent.executeOne(ctx, provider.ToolCall{ID: child.ID, Name: s.Tool, Arguments: args})
	}
	child.DurationMs = time.Since(start).Milliseconds()
	child.Output, child.Err, child.Truncated = out.output, out.errMsg, out.truncated
	r.emit(event.ToolResult, child)
	return out
}

type workflowItemResult struct {
	ID        string           `json:"id"`
	Status    string           `json:"status"`
	Step      string           `json:"step,omitempty"`
	Error     string           `json:"error,omitempty"`
	Results   map[string]any   `json:"results,omitempty"`
	Truncated bool             `json:"truncated,omitempty"`
	Omitted   bool             `json:"omitted,omitempty"`
	Read      *workflowReadRef `json:"read_tool_result,omitempty"`
	preview   string
	source    string
	denied    bool
}

func workflowResult(rows []workflowItemResult) string {
	report := workflowReport{Counts: workflowCounts(rows), Items: rows}
	// Reserve space for every item ID/status even at the maximum batch size.
	// Never let truncateToolOutput split the JSON, including its error prefix.
	remaining := maxToolOutputBytes - 1024
	for _, row := range rows {
		row.Results = nil
		row.Error = ""
		raw, _ := json.Marshal(row)
		remaining -= len(raw) + 1
	}
	for i, row := range rows {
		if len(row.Results) == 0 && row.Error == "" {
			continue
		}
		extra, _ := json.Marshal([]any{row.Results, row.Error})
		if len(extra)+32 > remaining {
			report.Omitted++
			rows[i].Results = nil
			rows[i].Error = ""
		} else {
			remaining -= len(extra) + 32
		}
	}
	raw, _ := json.Marshal(report)
	return string(raw)
}
