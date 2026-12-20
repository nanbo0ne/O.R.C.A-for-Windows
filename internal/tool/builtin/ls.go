package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func init() { tool.RegisterBuiltin(listDir{}) }

// listDir lists a directory. workDir, when non-empty, is the directory a
// relative path resolves against (see resolveIn).
type listDir struct{ workDir string }

func (listDir) Name() string { return "ls" }

func (listDir) Description() string {
	return "List the entries of a directory. Directories are shown with a trailing slash; files show their byte size. Set recursive=true to list nested files depth-first (skips .git/node_modules). Continue on an unchanged tree using the returned after value."
}

func (listDir) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"Directory path (default \".\")"},"after":{"type":"string","description":"Exact cursor from the previous page."},"recursive":{"type":"boolean","description":"When true, recursively list nested files (default false)"}}}`)
}

func (listDir) ReadOnly() bool { return true }

func (l listDir) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	p := struct {
		Path      string `json:"path"`
		Recursive bool   `json:"recursive"`
		After     string `json:"after"`
	}{Path: "."}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &p); err != nil {
			return "", fmt.Errorf("invalid args: %w", err)
		}
	}
	if p.Path == "" {
		p.Path = "."
	}
	p.Path = resolveIn(l.workDir, p.Path)

	if err := ctx.Err(); err != nil {
		return "", err
	}
	page := listingPage{after: p.After}
	if p.Recursive {
		err := filepath.WalkDir(p.Path, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if path == p.Path {
				return nil
			}
			if d.IsDir() {
				switch d.Name() {
				case ".git", "node_modules", ".DS_Store", "__pycache__", ".idea", ".vscode":
					return filepath.SkipDir
				}
			}
			rel, err := filepath.Rel(p.Path, path)
			if err != nil {
				return err
			}
			if strings.Count(rel, string(os.PathSeparator)) > 50 {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if !page.append(filepath.ToSlash(rel), d) {
				return filepath.SkipAll
			}
			return nil
		})
		if err != nil {
			return "", fmt.Errorf("ls -R %s: %w", p.Path, err)
		}
		return page.text("(empty directory tree)")
	}

	entries, err := os.ReadDir(p.Path)
	if err != nil {
		return "", fmt.Errorf("ls %s: %w", p.Path, err)
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if !page.append(entry.Name(), entry) {
			break
		}
	}
	return page.text("(empty directory)")
}

const (
	listMaxEntries = 2000
	listMaxBytes   = 4 << 20
)

type listingPage struct {
	after, last string
	body        strings.Builder
	count       int
}

// The cursor is compared only with entries from this walk. Never resolve it as a path.
func (p *listingPage) append(rel string, entry os.DirEntry) bool {
	if p.after != "" {
		if p.after == rel {
			p.after = ""
		}
		return true
	}
	if p.count >= listMaxEntries || p.body.Len()+len(rel)+24 > listMaxBytes {
		cursor, _ := json.Marshal(p.last)
		fmt.Fprintf(&p.body, "... (truncated at %d entries; pass after=%s to continue)", p.count, cursor)
		return false
	}
	p.body.WriteString(rel)
	if entry.IsDir() {
		p.body.WriteByte('/')
	} else if info, err := entry.Info(); err == nil {
		fmt.Fprintf(&p.body, "\t%d", info.Size())
	} else {
		p.body.WriteString("\t-1")
	}
	p.body.WriteByte('\n')
	p.last = rel
	p.count++
	return true
}

func (p *listingPage) text(empty string) (string, error) {
	if p.after != "" {
		return "", fmt.Errorf("ls continuation not found; restart the listing on the current tree")
	}
	if p.body.Len() == 0 {
		return empty, nil
	}
	return p.body.String(), nil
}
