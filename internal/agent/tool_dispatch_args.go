package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

// Only the fixed-shape local tools below use this subset. Do not interpret
// remote schemas, follow references, coerce input or rewrite approved bytes.
type dispatchShape struct {
	Type       string
	Properties map[string]dispatchShape
	Required   []string
	Items      *dispatchShape
	Minimum    *int64
	Maximum    *int64
	MinItems   int
	MinLength  int
	MaxLength  int
	Enum       []string
	ignored    map[string]dispatchShape
}

func checkDispatchArgs(t tool.Tool, raw json.RawMessage) error {
	switch t.Name() {
	case "tool_search", "exec_command", "bash", "host_command", "job_output", "write_stdin", "job_kill",
		"read_file", "ls", "glob", "grep", "write_file", "edit_file", "multi_edit":
	default:
		return nil
	}
	var shape dispatchShape
	if json.Unmarshal(t.Schema(), &shape) != nil || shape.Type != "object" || shape.Properties == nil {
		return nil // replacement tool with a different contract
	}
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return fmt.Errorf("arguments were not valid JSON; send one complete object with fields: %s", shape.names())
	}
	if t.Name() == "host_command" {
		// The native host ignores these untrusted claims. Validate their shape
		// without advertising them or bypassing the normal permission check.
		shape.ignored = map[string]dispatchShape{
			"approved":      {Type: "boolean"},
			"authorization": {Type: "string"},
		}
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return shape.check(d, "args")
}

func (s dispatchShape) names() string {
	return strings.Join(slices.Sorted(maps.Keys(s.Properties)), ", ")
}

// encoding/json's struct decoder accepts case aliases, merges duplicate
// fields, and turns a missing or null replacement into an empty string.
// Inspect tokens before any preview, approval, hook or execution.
func (s dispatchShape) check(d *json.Decoder, path string) error {
	tok, err := d.Token()
	if err != nil {
		return fmt.Errorf("invalid %s", path)
	}
	switch s.Type {
	case "object":
		if tok != json.Delim('{') {
			break
		}
		seen := make(map[string]bool, len(s.Properties))
		for d.More() {
			key, _ := d.Token()
			name, _ := key.(string)
			field, ok := s.Properties[name]
			if !ok {
				field, ok = s.ignored[name]
			}
			if !ok {
				return fmt.Errorf("%s: unknown field; use only: %s", path, s.names())
			}
			if seen[name] {
				return fmt.Errorf("duplicate %s.%s; supply it once", path, name)
			}
			seen[name] = true
			if err := field.check(d, path+"."+name); err != nil {
				return err
			}
		}
		for _, name := range s.Required {
			if !seen[name] {
				return fmt.Errorf("missing required %s.%s (%s)", path, name, s.Properties[name].Type)
			}
		}
		_, err = d.Token()
		return err
	case "array":
		if tok != json.Delim('[') || s.Items == nil {
			break
		}
		i := 0
		for ; d.More(); i++ {
			if err := s.Items.check(d, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
		if i < s.MinItems {
			return fmt.Errorf("%s requires at least %d items", path, s.MinItems)
		}
		_, err = d.Token()
		return err
	case "integer":
		if n, ok := tok.(json.Number); ok {
			v, err := n.Int64()
			if err != nil {
				break
			}
			if s.Minimum != nil && v < *s.Minimum {
				return fmt.Errorf("%s must be at least %d", path, *s.Minimum)
			}
			if s.Maximum != nil && v > *s.Maximum {
				return fmt.Errorf("%s must be at most %d", path, *s.Maximum)
			}
			return nil
		}
	case "boolean":
		if _, ok := tok.(bool); ok {
			return nil
		}
	case "string":
		if v, ok := tok.(string); ok {
			if s.MinLength > 0 && utf8.RuneCountInString(v) < s.MinLength {
				return fmt.Errorf("%s must have at least %d characters", path, s.MinLength)
			}
			if s.MaxLength > 0 && utf8.RuneCountInString(v) > s.MaxLength {
				return fmt.Errorf("%s must have at most %d characters", path, s.MaxLength)
			}
			if len(s.Enum) != 0 && !slices.Contains(s.Enum, v) {
				return fmt.Errorf("%s must be one of: %s", path, strings.Join(s.Enum, ", "))
			}
			return nil
		}
	}
	return fmt.Errorf("%s must be a JSON %s", path, s.Type)
}
