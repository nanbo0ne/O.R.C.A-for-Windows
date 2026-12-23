package skill

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

const (
	headerBudget = 16 << 10
	skillBudget  = 256 << 10 // one selected playbook including all references
)

var (
	errSkillBoundary = errors.New("skill path blocked or unreadable")
	errSkillBudget   = errors.New("skill and references exceed size budget; not loaded")
)

func readHeader(f *os.File) (string, error) {
	r := bufio.NewReader(io.LimitReader(f, headerBudget+1))
	var header strings.Builder
	for {
		line, err := r.ReadString('\n')
		marker := strings.TrimSpace(strings.TrimPrefix(line, "\uFEFF")) == "---"
		if header.Len() == 0 && !marker {
			return "", nil
		}
		if header.Len()+len(line) > headerBudget {
			return "", errors.New("frontmatter exceeds size budget")
		}
		closing := marker && header.Len() != 0
		header.WriteString(line)
		if closing {
			return header.String(), nil
		}
		if err != nil {
			return "", errors.New("incomplete frontmatter")
		}
	}
}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(rel) && !strings.Contains(rel, ":")
}

// Global skill links are user-managed. Project conventions must not redirect
// discovery outside the workspace; separately configured roots remain usable.
func (s *Store) resolveSkillPath(path string, scope Scope) (string, error) {
	if !config.ProfileDiscoveryAllowed(path) {
		return "", errSkillBoundary
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil || !config.ProfileDiscoveryAllowed(target) {
		return "", errSkillBoundary
	}
	if scope == ScopeGlobal {
		return target, nil
	}
	roots := s.customPaths
	if scope == ScopeProject {
		roots = []string{s.projectRoot}
		if config.IsolatedProfileEnabled() {
			roots = append(roots, config.ProjectStatePath(s.projectRoot, SkillsDirname))
		}
	}
	for _, root := range roots {
		if !within(root, path) {
			continue
		}
		base, err := filepath.EvalSymlinks(root)
		if err == nil && within(base, target) {
			return target, nil
		}
	}
	return "", errSkillBoundary
}

func (s *Store) openSkill(path string, scope Scope) (*os.File, string, error) {
	target, err := s.resolveSkillPath(path, scope)
	if err != nil {
		return nil, "", err
	}
	info, err := os.Stat(target)
	if err != nil || !info.Mode().IsRegular() {
		return nil, "", errSkillBoundary
	}
	f, err := os.Open(target)
	if err != nil {
		return nil, "", errSkillBoundary
	}
	opened, err := f.Stat()
	again, check := s.resolveSkillPath(path, scope)
	if err != nil || check != nil || again != target || !os.SameFile(info, opened) {
		f.Close()
		return nil, "", errSkillBoundary
	}
	return f, target, nil
}

func readLimited(f *os.File, remaining *int) (string, error) {
	b, err := io.ReadAll(io.LimitReader(f, int64(*remaining)+1))
	if err != nil {
		return "", errSkillBoundary
	}
	*remaining -= len(b)
	if *remaining < 0 {
		return "", errSkillBudget
	}
	return string(b), nil
}

func (s *Store) read(name string) (Skill, error) {
	entry, ok := s.metadata(name)
	if !ok {
		return Skill{}, fmt.Errorf("unknown skill %q — available: %s", name, availableNames(s))
	}
	if entry.Scope == ScopeBuiltin {
		return entry, nil
	}
	f, target, err := s.openSkill(entry.Path, entry.Scope)
	if err != nil {
		return Skill{}, err
	}
	defer f.Close()
	remaining := skillBudget
	raw, err := readLimited(f, &remaining)
	if err != nil {
		return Skill{}, err
	}
	stem := strings.TrimSuffix(filepath.Base(entry.Path), filepath.Ext(entry.Path))
	directory := filepath.Base(entry.Path) == SkillFile
	if directory {
		stem = filepath.Base(filepath.Dir(entry.Path))
	}
	sk := parseSkill(entry.Path, stem, entry.Scope, raw)
	if sk.Name != entry.Name || sk.RunAs != entry.RunAs {
		return Skill{}, errors.New("skill changed during discovery; refresh skills")
	}
	if directory {
		sk.Body, err = loadReferences(filepath.Dir(target), sk.Body, remaining)
		if err != nil {
			return Skill{}, err
		}
	}
	return sk, nil
}

// The resolved playbook directory, not the whole project or home, owns
// references. Reject an incomplete playbook instead of executing a prefix.
func loadReferences(dir, body string, remaining int) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", errSkillBoundary
	}
	defer root.Close()
	refs := filepath.Join(dir, "references")
	if !config.ProfileDiscoveryAllowed(refs) {
		return "", errSkillBoundary
	}
	f, err := root.Open("references")
	if os.IsNotExist(err) {
		return body, nil
	}
	if err != nil {
		return "", errSkillBoundary
	}
	defer f.Close()
	entries, err := f.ReadDir(1025)
	if err != nil && err != io.EOF {
		return "", errSkillBoundary
	}
	if len(entries) > 1024 {
		return "", errSkillBudget
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.EqualFold(filepath.Ext(e.Name()), ".md") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	var b strings.Builder
	b.WriteString(body)
	for _, name := range names {
		rel := filepath.Join("references", name)
		if !config.ProfileDiscoveryAllowed(filepath.Join(dir, rel)) {
			return "", errSkillBoundary
		}
		info, err := root.Stat(rel)
		if err != nil || !info.Mode().IsRegular() {
			return "", errSkillBoundary
		}
		file, err := root.Open(rel)
		if err != nil {
			return "", errSkillBoundary
		}
		content, err := readLimited(file, &remaining)
		file.Close()
		if err != nil {
			return "", err
		}
		if content = strings.TrimSpace(content); content != "" {
			b.WriteString("\n\n## Reference: " + strings.TrimSuffix(name, filepath.Ext(name)) + "\n\n" + content)
			if b.Len() > skillBudget {
				return "", errSkillBudget
			}
		}
	}
	return b.String(), nil
}
