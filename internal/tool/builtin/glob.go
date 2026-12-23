package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func init() { tool.RegisterBuiltin(globTool{}) }

// globTool matches files by pattern. workDir, when non-empty, is the directory
// a relative pattern resolves against (see resolveIn).
type globTool struct{ workDir string }

func (globTool) Name() string { return "glob" }

func (globTool) Description() string {
	return "Find files matching a glob pattern (e.g. \"*.go\", \"internal/*/*.go\", \"**/*.test.ts\"). Supports shell metacharacters * ? [] and the recursive ** pattern. Continue with the returned after path on an unchanged tree."
}

func (globTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"pattern":{"type":"string","description":"One pattern with * ? [] or recursive **. No brace expansion. Prefer **/name.ext for a known basename; repeat after the file tree changes."},"after":{"type":"string","description":"Exact continuation path from the previous page, not a search root."}},"required":["pattern"]}`)
}

func (globTool) ReadOnly() bool { return true }

const (
	globMaxResults = 1000
	globMaxBytes   = 4 << 20
)

func (g globTool) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	var p struct {
		Pattern string `json:"pattern"`
		After   string `json:"after"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return "", fmt.Errorf("invalid args: %w", err)
	}
	if p.Pattern == "" {
		return "", fmt.Errorf("pattern is required")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// Save the original pattern before resolveIn prepends workDir, so the
	// simple-filename recursive-fallback check below works on the raw input
	// — not the already-joined absolute path that always contains separators.
	rawPattern := p.Pattern
	p.Pattern = resolveIn(g.workDir, p.Pattern)
	p.Pattern = filepath.FromSlash(p.Pattern) // models emit "/" (see Description); WalkDir/Match compare OS-native paths

	// If the pattern contains **, use recursive matching via filepath.WalkDir.
	if strings.Contains(p.Pattern, "**") {
		return globRecursive(ctx, p.Pattern, p.After)
	}

	// For patterns without **, try the direct pattern first. If no matches are
	// found and the pattern is a simple filename (no path separator), retry
	// with a recursive walk (equivalent to "**/<pattern>") so the tool finds
	// files anywhere in the tree — the common case where the model only knows
	// a filename but not its exact location. Uses the raw pattern (before
	// resolveIn) so a workspace root doesn't mask a simple "*.go".
	matches, err := globDirect(ctx, p.Pattern, p.After)
	if err != nil {
		return "", fmt.Errorf("glob %q: %w", p.Pattern, err)
	}
	if len(matches) == 0 && !strings.ContainsAny(rawPattern, "/\\") {
		return globRecursive(ctx, filepath.Join(g.workDir, "**", rawPattern), p.After)
	}
	results := globResults{after: p.After}
	for _, match := range matches {
		if !results.add(match) {
			break
		}
	}
	return results.page()
}

// For a literal directory plus a wildcard basename, keep only the next
// lexical page and a lookahead name, even in very large directories.
// Leave wildcard directories and POSIX escape handling to filepath.Glob.
func globDirect(ctx context.Context, pattern, after string) ([]string, error) {
	dir, base := filepath.Split(pattern)
	if !strings.ContainsAny(base, "*?[") || strings.ContainsAny(dir, "*?[") ||
		(filepath.Separator != '\\' && strings.Contains(pattern, "\\")) {
		return filepath.Glob(pattern)
	}
	if _, err := filepath.Match(base, ""); err != nil {
		return nil, err
	}
	dir = filepath.Clean(dir)
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return nil, nil // same missing-directory semantics as filepath.Glob
	}
	d, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	// Retain the cursor for exact validation before emitting the next page.
	var cursor string
	if after != "" && filepath.Dir(after) == dir {
		cursor = filepath.Base(after)
	}
	defer d.Close()
	var names []string
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		batch, err := d.Readdirnames(256)
		for _, name := range batch {
			if ok, _ := filepath.Match(base, name); ok && name >= cursor {
				names = append(names, name)
			}
		}
		if len(names) > globMaxResults+2 {
			sort.Strings(names)
			clear(names[globMaxResults+2:])
			names = names[:globMaxResults+2]
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(names)
	for i, name := range names {
		names[i] = filepath.Join(dir, name)
	}
	return names, nil
}

type globResults struct {
	matches []string
	after   string
	bytes   int
	cut     bool
}

func (r *globResults) add(path string) bool {
	if r.after != "" {
		if path == r.after {
			r.after = ""
		}
		return true
	}
	if len(r.matches) >= globMaxResults || r.bytes+len(path)+1 > globMaxBytes {
		r.cut = true
		return false
	}
	r.matches = append(r.matches, path)
	r.bytes += len(path) + 1
	return true
}

func (r *globResults) page() (string, error) {
	if r.after != "" {
		return "", fmt.Errorf("glob continuation not found; restart the search on the current tree")
	}
	return r.text(), nil
}

func (r *globResults) text() string {
	if len(r.matches) == 0 && !r.cut {
		return "(no matches)"
	}
	// WalkDir uses directory-entry order, not full path order.
	var cursor string
	if r.cut && len(r.matches) > 0 {
		path, _ := json.Marshal(r.matches[len(r.matches)-1])
		cursor = "pass after=" + string(path) + " to continue, or "
	}
	sort.Strings(r.matches)
	out := strings.Join(r.matches, "\n")
	if r.cut {
		out += fmt.Sprintf("\n... (truncated at %d results; %snarrow the directory or filename pattern)", len(r.matches), cursor)
	}
	return out
}

// globRecursive handles patterns containing ** by walking the filesystem.
// It splits the pattern at ** to get a root prefix and a suffix to match
// against each file path found during the walk. Accepts a context so the
// walk can be interrupted on cancellation.
func globRecursive(ctx context.Context, pattern, after string) (string, error) {
	// Split on ** to find the root directory and the remaining pattern.
	parts := strings.SplitN(pattern, "**", 2)
	root := parts[0]
	// If root doesn't end with a separator, walk from its parent or "."
	// so we don't miss files at that level.
	if root == "" {
		root = "."
	}
	// Ensure root is a clean directory path.
	root = filepath.Clean(root)

	// Check root exists.
	if info, err := os.Stat(root); err != nil {
		return "", fmt.Errorf("glob %q: %w", pattern, err)
	} else if !info.IsDir() {
		return "(no matches)", nil
	}

	suffix := ""
	if len(parts) > 1 {
		suffix = strings.TrimPrefix(parts[1], string(os.PathSeparator))
	}

	results := globResults{after: after}

	if err := filepath.WalkDir(root, results.visit(ctx, root, suffix)); err != nil {
		return "", fmt.Errorf("glob %q: %w", pattern, err)
	}
	return results.page()
}

func (r *globResults) visit(ctx context.Context, root, suffix string) fs.WalkDirFunc {
	pattern := strings.Split(suffix, string(os.PathSeparator))
	return func(path string, d os.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err() // abort promptly on cancel — a huge tree is interruptible
		}
		if err != nil {
			// A partial walk must not be projected as a complete list or count.
			return err
		}
		if d.IsDir() {
			if skipWalkDir(root, path, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if suffix != "" {
			// Match the path against root + any-subdir + suffix.
			// Try matching the path relative to root against the suffix pattern.
			rel, rerr := filepath.Rel(root, path)
			if rerr != nil {
				return rerr
			}
			if !matchGlobSuffix(rel, pattern) {
				return nil
			}
		}
		if !r.add(path) {
			return filepath.SkipAll
		}
		return nil
	}
}

// The walk root already consumed the first **. Each later ** may consume
// zero or more whole components. Retry only the most recent wildcard, so
// multiple recursive segments never branch into an exponential search.
func matchGlobSuffix(path string, pattern []string) bool {
	if len(pattern) == 1 {
		matched, _ := filepath.Match(pattern[0], filepath.Base(path))
		return matched
	}
	parts := strings.Split(path, string(os.PathSeparator))
	i, j := 0, 0
	retry, consumed := 0, 0 // implicit leading **
	for i < len(parts) {
		if j < len(pattern) {
			if pattern[j] == "**" {
				j++
				retry, consumed = j, i
				continue
			}
			if matched, _ := filepath.Match(pattern[j], parts[i]); matched {
				i++
				j++
				continue
			}
		}
		consumed++
		i, j = consumed, retry
	}
	for j < len(pattern) && pattern[j] == "**" {
		j++
	}
	return j == len(pattern)
}
