package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
)

// Built-in file tools use json.Unmarshal, where e.g. an omitted string
// defaults to "". That is not an acceptable implicit overwrite or deletion.
func (s workflowStep) checkArgs(args map[string]any) error {
	for k, v := range args {
		switch {
		case k == "path" && s.Tool != "glob",
			k == "pattern" && (s.Tool == "glob" || s.Tool == "grep"),
			k == "after" && (s.Tool == "glob" || s.Tool == "ls"),
			k == "content" && s.Tool == "write_file",
			(k == "old_string" || k == "new_string") && s.Tool == "edit_file":
			if _, ok := v.(string); !ok {
				return fmt.Errorf("invalid %s", k)
			}
		case s.Tool == "grep" && k == "offset",
			s.Tool == "read_file" && (k == "offset" || k == "line_byte_offset" || k == "limit"):
			n, ok := v.(json.Number)
			i, err := n.Int64()
			if !ok || err != nil || i < 0 || i > 1<<30 || (k == "limit" && i > 10000) {
				return fmt.Errorf("invalid %s", k)
			}
		case k == "recursive" && s.Tool == "ls":
			if _, ok := v.(bool); !ok {
				return errors.New("invalid recursive flag")
			}
		case k == "edits" && s.Tool == "multi_edit":
			edits, ok := v.([]any)
			if !ok || len(edits) == 0 || len(edits) > 64 {
				return errors.New("expected 1-64 edits")
			}
			for _, entry := range edits {
				edit, _ := entry.(map[string]any)
				old, _ := edit["old_string"].(string)
				_, hasNew := edit["new_string"].(string)
				_, replaceAll := edit["replace_all"].(bool)
				if old == "" || !hasNew || !(len(edit) == 2 || (len(edit) == 3 && replaceAll)) {
					return errors.New("invalid multi_edit entry")
				}
			}
		default:
			return fmt.Errorf("unexpected %s argument %q", s.Tool, k)
		}
	}
	if s.Tool == "grep" || s.Tool == "glob" {
		if pattern, _ := args["pattern"].(string); pattern == "" {
			return errors.New("missing pattern")
		}
	}
	if s.Tool != "grep" && s.Tool != "ls" && s.Tool != "glob" {
		if path, _ := args["path"].(string); path == "" {
			return errors.New("missing path")
		}
	}
	if (s.Tool == "write_file" && args["content"] == nil) ||
		(s.Tool == "edit_file" && (args["old_string"] == nil || args["old_string"] == "" || args["new_string"] == nil)) ||
		(s.Tool == "multi_edit" && args["edits"] == nil) {
		return errors.New("missing writer arguments")
	}
	return nil
}

func (w *WorkflowTool) arguments(s workflowStep, item, reads map[string]any) (string, error) {
	args, err := s.resolve(item, reads)
	if err != nil {
		return "", err
	}
	key := "path"
	if s.Tool == "glob" {
		key = "pattern"
	}
	target, _ := args[key].(string)
	absolute, err := w.workspacePath(target, s.Tool == "glob")
	if err != nil {
		return "", err
	}
	// A top-level item reference may point directly at the immutable inputs.
	args = maps.Clone(args)
	args[key] = absolute
	raw, err := json.Marshal(args)
	if err != nil || len(raw) > workflowMaxInput {
		return "", errors.New("invalid or oversized tool arguments")
	}
	return string(raw), nil
}

// Resolve against the host workspace even when a CLI registry happens to be
// cwd-bound. The tool's own sandbox and the agent gate still apply afterward.
func (w *WorkflowTool) workspacePath(target string, glob bool) (string, error) {
	bad := errors.New("workflow requires a local, non-linked workspace path")
	if !filepath.IsAbs(w.root) || strings.HasPrefix(filepath.ToSlash(w.root), "//") ||
		strings.HasPrefix(filepath.ToSlash(target), "//") || strings.ContainsAny(target, "\x00\r\n") {
		return "", bad
	}
	if target == "" {
		target = "."
	}
	if filepath.IsAbs(target) {
		rel, err := filepath.Rel(w.root, target)
		if err != nil {
			return "", bad
		}
		target = rel
	}
	if !filepath.IsLocal(target) || strings.Contains(target, ":") {
		return "", bad
	}
	path := filepath.Clean(w.root)
	wildcard := false
	for _, part := range strings.FieldsFunc(target, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == "." {
			continue
		}
		name := strings.ToLower(part)
		if part == ".." || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") ||
			name == ".git" || name == ".ssh" || name == ".orca" || name == ".aws" || name == ".env" || strings.HasPrefix(name, ".env.") {
			return "", bad
		}
		path = filepath.Join(path, part)
		if w.sessionDir != "" {
			if rel, err := filepath.Rel(w.sessionDir, path); err == nil && filepath.IsLocal(rel) {
				return "", bad
			}
		}
		wildcard = wildcard || strings.ContainsAny(part, "*?[")
		if wildcard {
			if !glob {
				return "", bad
			}
			continue
		}
		fi, err := os.Lstat(path)
		if err != nil && !os.IsNotExist(err) {
			return "", bad
		}
		if err == nil && !fi.IsDir() && !fi.Mode().IsRegular() {
			return "", bad
		}
	}
	return path, nil
}
