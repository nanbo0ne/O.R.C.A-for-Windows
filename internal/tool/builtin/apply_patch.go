package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/diff"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

type applyPatch struct {
	workDir string
	roots   []string
	aliases []string
}

// NewApplyPatch binds apply_patch like Workspace.Tools. The caller owns
// registration, permission checks and the per-call pre-edit hook.
func NewApplyPatch(workDir string, writeRoots []string) tool.Tool {
	if workDir == "" {
		workDir = "."
	}
	if len(writeRoots) == 0 {
		writeRoots = []string{workDir}
	}
	p := applyPatch{workDir: workDir}
	for _, root := range writeRoots {
		if abs, err := filepath.Abs(root); root != "" && err == nil {
			if real := realRoots([]string{abs}); len(real) == 1 {
				p.aliases = append(p.aliases, abs)
				p.roots = append(p.roots, real[0])
			}
		}
	}
	return p
}

func (applyPatch) Name() string   { return "apply_patch" }
func (applyPatch) ReadOnly() bool { return false }

func (applyPatch) Description() string {
	return "Apply a text patch between *** Begin Patch and *** End Patch. Use *** Add File: path (+lines), *** Delete File: path, or *** Update File: path with optional *** Move to: path. Use @@ hunks with exact context (space), removed (-) and added (+) lines. Add and move destinations must not exist."
}

func (applyPatch) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"patch":{"type":"string","description":"Complete *** Begin Patch ... *** End Patch text"}},"required":["patch"],"additionalProperties":false}`)
}

type patchPreEditKey struct{}

// WithPatchPreEdit binds a guard to this invocation only. After validation,
// compare the whole set with previously read/approved versions, then snapshot
// each change. Return an error to veto the entire patch before any disk writes.
func WithPatchPreEdit(ctx context.Context, before func([]diff.Change) error) context.Context {
	return context.WithValue(ctx, patchPreEditKey{}, before)
}

// PreviewChanges describes the entire patch. A move is a delete plus a create
// so checkpoint restore can recover both paths independently.
func (p applyPatch) PreviewChanges(args json.RawMessage) ([]diff.Change, error) {
	plan, err := p.prepare(context.Background(), args)
	if err != nil {
		return nil, err
	}
	defer plan.close()
	return plan.changes(), nil
}

// Preview supports the existing single-file interface without presenting a
// misleading partial diff or checkpoint for multi-file operations.
func (p applyPatch) Preview(args json.RawMessage) (diff.Change, error) {
	paths, err := PatchPaths(args)
	if err != nil {
		return diff.Change{}, err
	}
	if len(paths) != 1 {
		return diff.Change{}, fmt.Errorf("multi-file patch requires PreviewChanges")
	}
	changes, err := p.PreviewChanges(args)
	if err != nil {
		return diff.Change{}, err
	}
	return changes[0], nil
}

func (p applyPatch) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	plan, err := p.prepare(ctx, args)
	if err != nil {
		return "", err
	}
	defer plan.close()
	if before, _ := ctx.Value(patchPreEditKey{}).(func([]diff.Change) error); before != nil {
		if err := before(plan.changes()); err != nil {
			return "", err
		}
	}
	if err := plan.commit(ctx); err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("Applied patch:")
	for _, target := range plan {
		fmt.Fprintf(&b, "\n%s %s", target.kind, target.path)
	}
	return b.String(), nil
}
