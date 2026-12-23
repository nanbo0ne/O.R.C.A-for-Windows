// Package memory implements Orca's persistent memory. It mirrors Claude Code's
// two-layer model while honoring O.R.C.A's cache-first architecture:
//
//   - Hierarchical doc memory: ORCA.md / AGENTS.md files discovered from the
//     user config dir and up the project tree, with "@path" imports. This is the
//     analog of CLAUDE.md.
//   - Auto-memory store: per-project fact files with frontmatter plus a MEMORY.md
//     index, which the model maintains via the `remember` tool (see store.go).
//
// All of it folds into the durable system-prompt prefix exactly once at boot
// (see Compose), so it rides DeepSeek's automatic prefix cache at zero per-turn
// cost. Mid-session changes never mutate that prefix; they take effect through
// the controller's transient tail-injection and fold into the prefix on the next
// session.
package memory

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

// Scope labels where a doc source was discovered, so the assembled block can
// attribute each chunk and callers (e.g. the `#` quick-add picker) can offer
// meaningful targets.
type Scope string

const (
	ScopeUser     Scope = "user"     // ~/.config/orca/ORCA.md
	ScopeAncestor Scope = "ancestor" // an ORCA.md above the project root
	ScopeProject  Scope = "project"  // ./ORCA.md (committed, shared)
	ScopeLocal    Scope = "local"    // ./ORCA.local.md (personal, git-ignored)
)

// docNames are the recognized memory filenames at each level, in load order.
// ORCA.md is canonical; the old filename remains readable for migration.
// When several distinct files exist in one directory, all load (each labeled with
// its source path), so a repo already carrying an AGENTS.md / CLAUDE.md is picked
// up without renaming. New docs are created as AGENTS.md (the universal
// convention) — see defaultDocName / Set.DocPath.
var docNames = []string{"ORCA.md", "DEEPSEEK_ORCA.md", "AGENTS.md", "CLAUDE.md"}

// localNames are the personal, git-ignored overrides, highest precedence.
var localNames = []string{"ORCA.local.md", "DEEPSEEK_ORCA.local.md", "AGENTS.local.md", "CLAUDE.local.md"}

// defaultDocName / defaultLocalName are the filenames a fresh doc is created as
// when a directory has none yet: AGENTS.md is the widely-shared convention, so a
// new project's memory is portable to other agent tools out of the box.
const (
	defaultDocName   = "ORCA.md"
	defaultLocalName = "ORCA.local.md"
)

// maxImportDepth bounds "@path" import recursion (matches Claude Code's limit).
const maxImportDepth = 5

// Source is one loaded memory file with provenance and @import-expanded body.
type Source struct {
	Path  string
	Scope Scope
	Body  string
}

// Direct documents and transitive imports have separate, session-wide limits.
// An import tree cannot consume the space reserved for higher-priority docs.
const (
	docBytes    = 48 << 10
	importBytes = 16 << 10
	maxImports  = 64
)

type discovery struct {
	seen                         docSeen
	docs                         []Source
	remaining, imports, attempts int
	warning                      string
}

func discoverDocs(cwd, userDir string) ([]Source, string) {
	d := discovery{remaining: docBytes, imports: importBytes, attempts: maxImports}
	if userDir != "" {
		d.loadFrom(userDir, userDir, docNames, ScopeUser)
	}
	chain := ancestorsToRoot(cwd)
	for _, dir := range chain {
		scope := ScopeAncestor
		if sameDir(dir, cwd) {
			scope = ScopeProject
		}
		d.loadFrom(chain[0], dir, docNames, scope)
	}
	d.loadFrom(chain[0], cwd, localNames, ScopeLocal)
	if config.IsolatedProfileEnabled() {
		state := config.ProjectStatePath(cwd)
		d.loadFrom(state, state, docNames, ScopeProject)
		d.loadFrom(state, state, localNames, ScopeLocal)
	}
	return d.docs, d.warning
}

func (d *discovery) loadFrom(root, dir string, names []string, scope Scope) {
	for _, name := range names {
		path := filepath.Join(dir, name)
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			continue
		}
		body, info, err := readDocument(root, path, &d.remaining)
		if err != nil {
			if d.warning == "" {
				d.warning = "Memory incomplete: " + string(scope) + " " + name + " (" + err.Error() + "). Confirm missing constraints before affected work."
			}
			continue
		}
		if body == "" || !d.seen.add(info) {
			continue
		}
		body = d.expand(root, dir, body, []os.FileInfo{info})
		d.docs = append(d.docs, Source{Path: path, Scope: scope, Body: body})
	}
}

var (
	errBoundary = errors.New("blocked or unreadable document")
	errBudget   = errors.New("document budget exceeded")
)

// Check both the requested path and the resolved target. Reopen relative to
// the trusted root, so swapping a child link cannot redirect the actual read.
func readDocument(root, path string, budget *int) (string, os.FileInfo, error) {
	if *budget <= 0 {
		return "", nil, errBudget
	}
	f, info, err := openDocument(root, path)
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	if info.Size() > int64(*budget) {
		return "", nil, errBudget
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(*budget)+1))
	*budget -= len(b)
	if err != nil {
		return "", nil, errBoundary
	}
	if *budget < 0 {
		return "", nil, errBudget
	}
	return strings.TrimSpace(string(b)), info, nil
}

func openDocument(root, path string) (*os.File, os.FileInfo, error) {
	root, path = absOf(root), absOf(path)
	if !localDocument(root, path) || !config.ProfileDiscoveryAllowed(path) {
		return nil, nil, errBoundary
	}
	base, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, nil, errBoundary
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil || !localDocument(base, target) || !config.ProfileDiscoveryAllowed(target) {
		return nil, nil, errBoundary
	}
	before, err := os.Stat(target)
	if err != nil || !before.Mode().IsRegular() {
		return nil, nil, errBoundary
	}
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return nil, nil, errBoundary
	}
	f, err := os.OpenInRoot(base, rel)
	if err != nil {
		return nil, nil, errBoundary
	}
	info, err := f.Stat()
	if err != nil || !os.SameFile(before, info) {
		f.Close()
		return nil, nil, errBoundary
	}
	return f, info, nil
}

func localDocument(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil || !filepath.IsLocal(rel) || strings.Contains(rel, ":") {
		return false
	}
	for _, part := range strings.Split(strings.ToLower(filepath.ToSlash(rel)), "/") {
		if part == ".git" || part == ".orca" || part == ".deepseek-orca" || part == ".env" || strings.HasPrefix(part, ".env.") {
			return false
		}
	}
	return true
}

// docSeen tracks physical files already loaded during discovery. Paths are not
// enough here: AGENTS.md may be a symlink to CLAUDE.md, and both should fold into
// the system prompt only once while preserving the first discovered source path.
type docSeen struct {
	infos []os.FileInfo
}

func (s *docSeen) add(info os.FileInfo) bool {
	for _, prev := range s.infos {
		if os.SameFile(prev, info) {
			return false
		}
	}
	s.infos = append(s.infos, info)
	return true
}

// ancestorsToRoot returns the directory chain from the project root down to cwd,
// outermost first. The project root is the nearest ancestor containing a .git
// entry (inclusive of cwd); if none is found the chain is just cwd, so discovery
// never wanders above an un-versioned working directory.
func ancestorsToRoot(cwd string) []string {
	abs := absOf(cwd)
	root := gitRoot(abs)
	if root == "" {
		return []string{abs}
	}
	var chain []string
	for dir := abs; ; dir = filepath.Dir(dir) {
		chain = append(chain, dir)
		if sameDir(dir, root) {
			break
		}
		if parent := filepath.Dir(dir); parent == dir {
			break // filesystem root reached without matching git root
		}
	}
	// chain is cwd→root; reverse to root→cwd.
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	return chain
}

// gitRoot returns the nearest ancestor of dir (inclusive) that contains a .git
// entry, or "" if none exists up to the filesystem root.
func gitRoot(dir string) string {
	for {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// Track only the current ancestry: two independent branches may legitimately
// include the same file. Budget warnings never echo a blocked absolute path.
func (d *discovery) expand(root, dir, body string, stack []os.FileInfo) string {
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		target, ok := importTarget(line)
		if !ok {
			continue
		}
		if d.attempts == 0 {
			lines[i] = ""
			d.warning = "Memory incomplete: import count limit reached. Confirm missing constraints before affected work."
			continue
		}
		d.attempts--
		if len(stack) > maxImportDepth {
			lines[i] = "[memory import skipped: depth limit]"
			continue
		}
		path := resolvePath(target, dir)
		content, info, err := readDocument(root, path, &d.imports)
		if err != nil {
			lines[i] = "[memory import skipped: " + err.Error() + "]"
			continue
		}
		seen := docSeen{infos: stack}
		if !seen.add(info) {
			lines[i] = "[memory import skipped: import cycle]"
			continue
		}
		lines[i] = d.expand(root, filepath.Dir(path), content, seen.infos)
	}
	return strings.Join(lines, "\n")
}

// importTarget reports whether a line is an import directive ("@<path>", the only
// token on the line) and returns the path. A bare "@" or an "@word" that is
// clearly prose (no path separator and no dot) is ignored, so ordinary
// "@mentions" in memory text aren't mistaken for imports.
func importTarget(line string) (string, bool) {
	t := strings.TrimSpace(line)
	if !strings.HasPrefix(t, "@") || len(t) == 1 {
		return "", false
	}
	if strings.ContainsAny(t, " \t") {
		return "", false // more than one token: not an import directive
	}
	p := t[1:]
	if !strings.ContainsAny(p, "/\\") && !strings.Contains(p, ".") {
		return "", false
	}
	return p, true
}

// resolvePath turns an import token into a filesystem path: ~ expands to home,
// absolute paths pass through, everything else is relative to baseDir.
func resolvePath(p, baseDir string) string {
	if strings.HasPrefix(p, "~") {
		if home, err := os.UserHomeDir(); err == nil {
			rest := strings.TrimLeft(p[1:], "/\\")
			return filepath.Join(home, rest)
		}
	}
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(baseDir, p)
}

// absOf returns the absolute form of p, falling back to a cleaned p on error so
// the value is still usable as a stable map key.
func absOf(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return filepath.Clean(p)
}

// sameDir reports whether two paths denote the same directory.
func sameDir(a, b string) bool { return absOf(a) == absOf(b) }
