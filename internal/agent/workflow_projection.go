package agent

import (
	"context"
	"encoding/json"
	"slices"
	"unicode/utf8"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

// Match the built-in read page budget. No side channel to the filesystem or
// result reader: capture just this authorized call, before presentation limits.
const workflowProjectionBytes = 4 << 20

type workflowSourceKey struct{}
type workflowSource struct {
	agent *Agent
	text  string
}

type workflowSourceReader struct {
	tool.Tool
	source *workflowSource
}

func (t *workflowSourceReader) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	text, err := t.Tool.Execute(ctx, args)
	if err == nil && len(text) > maxToolOutputBytes && len(text) <= workflowDetailBudget {
		t.source.text = text
	}
	// Evidence, hooks, truncation, storage and events still see the normal
	// result, not the projection. Never execute the tool a second time.
	return text, err
}

func (r *workflowRun) finalProjection(row *workflowItemResult, s workflowStep, out toolOutcome, source workflowSource) (any, bool) {
	text := out.output
	if out.truncated {
		text = source.text
	}
	if (!out.truncated || text != "") && len(text) <= workflowProjectionBytes &&
		utf8.ValidString(text) && !workflowPartial(s.Tool, text) {
		result := s.project(text)
		// A batch without a result store must not hold 128 multi-MiB strings.
		// Stored results are encoded and released at the end of each wave.
		limit := maxToolOutputBytes
		if r.details.store != nil {
			limit = workflowPageTarget
		}
		if projected, ok := result.(string); !ok || len(projected) <= limit {
			return result, true
		}
	}
	row.Status = "review"
	row.Truncated = true
	row.Error = "incomplete or oversized selection; review the source or narrow the read"
	if r.details.store != nil && slices.Contains(r.plan.Return, s.ID) {
		row.source = text
		row.Omitted = text == ""
	}
	return nil, false
}
