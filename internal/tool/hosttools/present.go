package hosttools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

type presentTool struct {
	dir  string
	gate agent.Gate
}

func NewPresentTool(dir string, gate agent.Gate) tool.Tool { return presentTool{dir, gate} }
func (presentTool) Name() string                           { return "present" }
func (presentTool) ReadOnly() bool                         { return true }
func (presentTool) Description() string {
	return "Return Markdown links for final local workspace files. Metadata only; does not open, upload or validate contents. Skip for exact output requests. Include links only when the user's requested format permits them."
}
func (presentTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"paths":{"type":"array","minItems":1,"maxItems":20,"items":{"type":"string","minLength":1,"maxLength":1024}}},"required":["paths"]}`)
}

type deliveryFile struct {
	Path     string `json:"path"`
	Size     int64  `json:"bytes"`
	Markdown string `json:"markdown"`
}

func (t presentTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var p struct{ Paths []string }
	if err := json.Unmarshal(raw, &p); err != nil {
		return "", err
	}
	if len(p.Paths) == 0 || len(p.Paths) > 20 {
		return "", fmt.Errorf("provide 1 to 20 workspace file paths")
	}
	files := make([]deliveryFile, 0, len(p.Paths))
	for i, path := range p.Paths {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		file, err := t.file(ctx, path)
		if err != nil {
			return "", fmt.Errorf("file %d: %w", i+1, err)
		}
		files = append(files, file)
	}
	b, err := json.Marshal(map[string]any{"files": files})
	return string(b), err
}

func (t presentTool) file(ctx context.Context, name string) (deliveryFile, error) {
	var empty deliveryFile
	if len([]rune(name)) > 1024 || strings.IndexFunc(name, func(c rune) bool {
		return unicode.IsControl(c) || unicode.Is(unicode.Cf, c) || c == '\u2028' || c == '\u2029'
	}) != -1 {
		return empty, fmt.Errorf("invalid file name")
	}
	root, rel, err := localSourcePath(t.dir, name)
	if err != nil {
		return empty, err
	}
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if strings.HasPrefix(part, ".") || strings.TrimRight(part, " .") != part {
			return empty, fmt.Errorf("hidden or ambiguous delivery path")
		}
	}
	if err := approveWorkspaceRead(ctx, t.gate, root, rel, "present", false); err != nil {
		return empty, err
	}
	full := filepath.Join(root, rel)
	if !config.ProfileDiscoveryAllowed(full) {
		return empty, fmt.Errorf("file is in a protected profile")
	}
	parent, err := openLocalParent(filepath.Dir(full))
	if err != nil {
		return empty, err
	}
	defer parent.Close()
	base := filepath.Base(rel)
	before, err := parent.Lstat(base)
	if err != nil || !before.Mode().IsRegular() || localFileLink(before) {
		return empty, fmt.Errorf("expected a regular workspace file")
	}
	f, err := parent.Open(base)
	if err != nil {
		return empty, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(before, info) || !info.Mode().IsRegular() || !localSingleFile(f, info) {
		return empty, fmt.Errorf("file changed during verification or has multiple links")
	}
	// Keep the target workspace-relative. Escape each segment separately so a
	// name containing spaces, #, parentheses or '%' survives Markdown intact.
	path := filepath.ToSlash(rel)
	parts := strings.Split(path, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	var label strings.Builder
	for _, c := range base {
		if strings.ContainsRune("\\[]*_~<>\x60$&", c) {
			label.WriteByte('\\')
		}
		label.WriteRune(c)
	}
	markdown := "[" + label.String() + "](#orca-file/" + strings.Join(parts, "/") + ")"
	return deliveryFile{Path: path, Size: info.Size(), Markdown: markdown}, ctx.Err()
}
