package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

const (
	workflowMaxInput = 128 << 10
	workflowMaxCalls = 512
)

var workflowIdentifier = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

type workflowPlan struct {
	ID       string           `json:"id"`
	Resume   bool             `json:"resume"`
	Items    []map[string]any `json:"items"`
	Steps    []workflowStep   `json:"steps"`
	Parallel int              `json:"parallel"`
	Retries  int              `json:"retries"`
	OnError  string           `json:"on_error"`
	Return   []string         `json:"return"`
}

type workflowStep struct {
	ID       string         `json:"id"`
	Tool     string         `json:"tool"`
	Args     map[string]any `json:"args"`
	Select   workflowSelect `json:"select"`
	readOnly bool
	lastUse  int // last writer depending on this read, 1-based
}

var workflowOperations = []workflowStep{
	{Tool: "read_file", readOnly: true}, {Tool: "ls", readOnly: true}, {Tool: "glob", readOnly: true}, {Tool: "grep", readOnly: true},
	{Tool: "write_file"}, {Tool: "edit_file"}, {Tool: "multi_edit"},
}

type workflowSelect struct {
	Contains string `json:"contains"`
	Limit    *int   `json:"limit,omitempty"`
	As       string `json:"as"`
}

// Reject ambiguous objects before decoding: encoding/json otherwise merges
// duplicate keys and accepts case-insensitive aliases, even for writer args.
func checkWorkflowJSON(d *json.Decoder, depth int) error {
	tok, err := d.Token()
	if err != nil || tok == nil || depth > 16 {
		return errors.New("invalid, null or too deeply nested value")
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	keys := make(map[string]bool)
	for d.More() {
		if delim == '{' {
			k, err := d.Token()
			name, ok := k.(string)
			if err != nil || !ok || (name != "$ref" && !workflowIdentifier.MatchString(name)) || keys[strings.ToLower(name)] {
				return errors.New("invalid or duplicate object key")
			}
			keys[strings.ToLower(name)] = true
		}
		if err := checkWorkflowJSON(d, depth+1); err != nil {
			return err
		}
	}
	_, err = d.Token()
	return err
}

func (w *WorkflowTool) parse(raw json.RawMessage) (*workflowPlan, error) {
	if len(raw) > workflowMaxInput || !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, errors.New("expected one JSON object of at most 128 KiB")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := checkWorkflowJSON(d, 0); err != nil {
		return nil, err
	}
	p := &workflowPlan{Parallel: 1, OnError: "stop"}
	d = json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	d.DisallowUnknownFields()
	if err := d.Decode(p); err != nil {
		return nil, err
	}
	if p.ID != "" && !workflowIdentifier.MatchString(p.ID) || p.Resume && p.ID == "" {
		return nil, errors.New("invalid or missing checkpoint id")
	}
	if p.Items == nil {
		p.Items = []map[string]any{{"id": "one"}}
	}
	if len(p.Items) < 1 || len(p.Items) > 128 || len(p.Steps) < 1 || len(p.Steps) > 16 ||
		p.Parallel < 1 || p.Parallel > 4 || p.Retries < 0 || p.Retries > 2 ||
		(p.OnError != "stop" && p.OnError != "continue") {
		return nil, errors.New("expected 1-128 items, 1-16 steps, parallel 1-4, retries 0-2 and on_error stop or continue")
	}
	items := make(map[string]bool)
	for _, item := range p.Items {
		id, _ := item["id"].(string)
		if !workflowIdentifier.MatchString(id) || items[id] {
			return nil, errors.New("each inline item needs a distinct valid id")
		}
		items[id] = true
	}

	seen := make(map[string]bool)
	reads := make(map[string]any)
	calls := 0
	for i := range p.Steps {
		step := &p.Steps[i]
		if !workflowIdentifier.MatchString(step.ID) || step.ID == "item" || seen[step.ID] || step.Args == nil {
			return nil, fmt.Errorf("step %d needs a distinct id (not item) and args", i+1)
		}
		seen[step.ID] = true
		var allowed bool
		for _, op := range workflowOperations {
			if step.Tool == op.Tool {
				step.readOnly, allowed = op.readOnly, true
				break
			}
		}
		if !allowed {
			return nil, fmt.Errorf("tool %q is not allowed in workflow", step.Tool)
		}
		if step.readOnly {
			calls += 1 + p.Retries
		} else {
			if p.ID == "" || p.Parallel != 1 {
				return nil, errors.New("writes require a checkpoint id and parallel=1")
			}
			reader := workflowStep{Tool: "read_file", readOnly: true}
			if _, ok := reader.lookup(w.reg); !p.Resume && !ok {
				return nil, errors.New("writes require the built-in read_file for delivery checks")
			}
			calls++
		}
		if _, ok := step.lookup(w.reg); !ok {
			return nil, fmt.Errorf("built-in %q is unavailable or replaced in this registry", step.Tool)
		}
		sel := step.Select
		if (sel.Limit != nil && (*sel.Limit < 1 || *sel.Limit > 1000)) || (sel.As != "" && sel.As != "text" && sel.As != "first" && sel.As != "count") {
			return nil, fmt.Errorf("invalid select for %s", step.ID)
		}
		// Resolve all static inputs before the first side effect. Placeholders
		// stand in only for earlier reads, never writes, future steps or code.
		for _, item := range p.Items {
			var err error
			if p.Resume {
				// A now-linked output must receive an explicit review status.
				// Dispatch and verification both revalidate actual paths.
				_, err = step.resolve(item, reads)
			} else {
				_, err = w.arguments(*step, item, reads)
			}
			if err != nil {
				return nil, fmt.Errorf("item %s step %s: %w", item["id"], step.ID, err)
			}
		}
		if step.readOnly {
			reads[step.ID] = "read-result"
			if sel.As == "count" {
				reads[step.ID] = json.Number("1")
			}
		}
	}
	if calls*len(p.Items) > workflowMaxCalls {
		return nil, fmt.Errorf("workflow exceeds %d possible calls", workflowMaxCalls)
	}
	p.markWriteInputs()
	if p.Return == nil {
		p.Return = []string{p.Steps[len(p.Steps)-1].ID}
	}
	for _, id := range p.Return {
		if !seen[id] {
			return nil, fmt.Errorf("unknown or repeated return id %q", id)
		}
		delete(seen, id)
	}
	return p, nil
}

// Follow references backwards, including chained reads and nested multi_edit
// arguments. Changes to unrelated reads must not invalidate a resumed writer.
func (p *workflowPlan) markWriteInputs() {
	last := make(map[string]int)
	var visit func(any, int)
	visit = func(v any, writer int) {
		switch x := v.(type) {
		case map[string]any:
			if ref, ok := x["$ref"].(string); ok {
				last[ref] = max(last[ref], writer)
				return
			}
			for _, arg := range x {
				visit(arg, writer)
			}
		case []any:
			for _, arg := range x {
				visit(arg, writer)
			}
		}
	}
	for i := len(p.Steps) - 1; i >= 0; i-- {
		s := &p.Steps[i]
		writer := i + 1
		if s.readOnly {
			s.lastUse = last[s.ID]
			writer = s.lastUse
		}
		if writer != 0 {
			visit(s.Args, writer)
		}
	}
}

// ToolForCall replaces a.tools.Get in executeOne. Check the exact value that
// will be invoked, not just the registry entry seen during preflight.
func (a *Agent) ToolForCall(ctx context.Context, name string) (tool.Tool, bool) {
	step, child := ctx.Value(workflowChildKey{}).(workflowStep)
	if !child {
		return a.tools.Get(name)
	}
	if name != step.Tool {
		return nil, false
	}
	t, ok := step.lookup(a.tools)
	if !ok {
		return nil, false
	}
	if probe, _ := ctx.Value(workflowProbeKey{}).(*workflowProbe); probe != nil {
		if step.Tool != "read_file" || !step.readOnly || probe.run.agent != a {
			return nil, false
		}
		return &workflowProbeReader{Tool: t, probe: probe}, true
	}
	if stamp, _ := ctx.Value(workflowStampKey{}).(*workflowStamp); stamp != nil {
		preview, ok := t.(tool.Previewer)
		if !ok || step.readOnly || stamp.run.agent != a {
			return nil, false
		}
		return &workflowStampedWriter{Tool: t, Previewer: preview, stamp: stamp}, true
	}
	if source, _ := ctx.Value(workflowSourceKey{}).(*workflowSource); source != nil {
		if !step.readOnly || !step.Select.active() || source.agent != a {
			return nil, false
		}
		return &workflowSourceReader{Tool: t, source: source}, true
	}
	return t, true
}

func (s workflowStep) lookup(reg *tool.Registry) (tool.Tool, bool) {
	registered, ok := reg.Get(s.Tool)
	builtin, found := tool.LookupBuiltin(s.Tool)
	if !found || !ok || reflect.TypeOf(registered) != reflect.TypeOf(builtin) || registered.ReadOnly() != s.readOnly {
		return nil, false
	}
	return registered, true
}

// Values from inputs and tool output are data. A substituted object is never
// interpreted a second time, even if it contains a literal "$ref" key.
func (s workflowStep) resolve(item, reads map[string]any) (map[string]any, error) {
	remaining := workflowMaxInput
	var expand func(any) (any, error)
	expand = func(v any) (any, error) {
		switch x := v.(type) {
		case map[string]any:
			if ref, ok := x["$ref"]; ok {
				key, ok := ref.(string)
				if !ok || len(x) != 1 {
					return nil, errors.New("expected a single string $ref")
				}
				val, found := reads[key]
				if field, ok := strings.CutPrefix(key, "item."); ok {
					val, found = item[field]
				}
				if !found {
					return nil, fmt.Errorf("unknown item field or prior read %q", key)
				}
				encoded, err := json.Marshal(val)
				remaining -= len(encoded)
				if err != nil || remaining < 0 {
					return nil, errors.New("expanded arguments too large")
				}
				return val, nil
			}
			out := make(map[string]any, len(x))
			for k, y := range x {
				value, err := expand(y)
				if err != nil {
					return nil, err
				}
				out[k] = value
			}
			return out, nil
		case []any:
			out := make([]any, len(x))
			for i, y := range x {
				value, err := expand(y)
				if err != nil {
					return nil, err
				}
				out[i] = value
			}
			return out, nil
		}
		return v, nil
	}
	args, err := expand(s.Args)
	if err != nil {
		return nil, err
	}
	obj, ok := args.(map[string]any)
	if !ok {
		return nil, errors.New("args must resolve to an object")
	}
	if err := s.checkArgs(obj); err != nil {
		return nil, err
	}
	return obj, nil
}

func (s workflowSelect) active() bool {
	return s.Contains != "" || s.Limit != nil || s.As == "first" || s.As == "count"
}

func (s workflowSelect) project(text string) any {
	if !s.active() {
		return text
	}
	var out strings.Builder
	count := 0
	for line := range strings.Lines(text) {
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if strings.Contains(line, s.Contains) {
			if s.As != "count" {
				if count != 0 {
					out.WriteByte('\n')
				}
				out.WriteString(line)
			}
			count++
			if s.As == "first" || s.Limit != nil && count >= *s.Limit {
				break
			}
		}
	}
	if s.As == "count" {
		return json.Number(fmt.Sprint(count))
	}
	return out.String()
}
