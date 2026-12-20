package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/diff"
	fileenc "github.com/nanbo0ne/O.R.C.A-for-Windows/internal/fileutil/encoding"
)

const (
	maxPatchBytes = 16 << 20
	maxPatchLines = 200000
)

type patchPlan []*patchTarget

type patchTarget struct {
	path, name string
	kind       diff.Kind
	dir        *os.Root // pinned existing parent, or deepest existing ancestor
	missing    []string
	info       os.FileInfo
	mode       os.FileMode
	raw, next  []byte
	old, new   string
}

func (plan patchPlan) close() {
	for _, t := range plan {
		t.dir.Close()
	}
}

func (plan patchPlan) changes() []diff.Change {
	changes := make([]diff.Change, 0, len(plan))
	for _, t := range plan {
		changes = append(changes, diff.Build(t.path, t.old, t.new, t.kind))
	}
	return changes
}

func (p applyPatch) prepare(ctx context.Context, args json.RawMessage) (_ patchPlan, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	files, err := parsePatch(args)
	if err != nil {
		return nil, err
	}
	var plan patchPlan
	defer func() {
		if err != nil {
			plan.close()
		}
	}()
	remaining := int64(maxPatchBytes)
	linesLeft := maxPatchLines
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		t, err := p.target(f.path, f.kind, plan)
		if err != nil {
			return nil, err
		}
		plan = append(plan, t)
		if f.kind == diff.Create {
			t.new, t.next = f.add, []byte(f.add)
			continue
		}
		t.info, t.raw, err = readPatchFile(t.dir, t.name, remaining)
		if err != nil {
			return nil, fmt.Errorf("read %q: %w", t.path, err)
		}
		remaining -= int64(len(t.raw))
		t.mode = t.info.Mode().Perm()
		enc, _ := fileenc.Detect(t.raw)
		t.old = string(fileenc.Decode(t.raw, enc))
		// Limit line-index memory independently of bytes (e.g. all LFs).
		linesLeft -= strings.Count(t.old, "\n") + 1
		if linesLeft < 0 {
			return nil, fmt.Errorf("patch exceeds %d source lines", maxPatchLines)
		}
		if enc == fileenc.LossyUTF8 || !utf8.ValidString(t.old) || strings.ContainsRune(t.old, 0) ||
			!bytes.Equal(fileenc.Encode(t.old, enc), t.raw) {
			return nil, fmt.Errorf("binary or lossy text encoding in %q", t.path)
		}
		if f.kind == diff.Delete {
			continue
		}
		if f.move != "" {
			t.kind = diff.Delete
			dest, err := p.target(f.move, diff.Create, plan)
			if err != nil {
				return nil, err
			}
			plan = append(plan, dest)
			dest.mode = t.mode
		}
		dest := plan[len(plan)-1]
		dest.new, err = applyPatchHunks(t.old, f.hunks)
		if err != nil {
			return nil, fmt.Errorf("update %q: %w", t.path, err)
		}
		dest.next = fileenc.Encode(dest.new, enc)
		if string(fileenc.Decode(dest.next, enc)) != dest.new {
			return nil, fmt.Errorf("cannot preserve encoding for %q", dest.path)
		}
	}
	return plan, nil
}

func (p applyPatch) target(path string, kind diff.Kind, plan patchPlan) (*patchTarget, error) {
	abs, err := filepath.Abs(resolveIn(p.workDir, path))
	if err != nil {
		return nil, err
	}
	// Accept the configured workspace alias itself, but never a different
	// symlink leading into a writable root. Fail closed if no roots resolved.
	var canonical string
	for i, root := range p.roots {
		for _, base := range []string{p.aliases[i], root} {
			if rel, err := filepath.Rel(base, abs); err == nil && filepath.IsLocal(rel) && rel != "." {
				canonical = filepath.Join(root, rel)
				break
			}
		}
		if canonical != "" {
			break
		}
	}
	if canonical == "" || strings.HasPrefix(filepath.VolumeName(canonical), `\\`) {
		return nil, fmt.Errorf("path %q is outside the writable workspace", path)
	}
	if err := confine(p.roots, abs); err != nil {
		return nil, err
	}
	for _, prev := range plan {
		if within(prev.path, canonical) || within(canonical, prev.path) {
			return nil, fmt.Errorf("overlapping patch paths %q and %q", prev.path, canonical)
		}
	}
	t := &patchTarget{path: canonical, name: filepath.Base(canonical), kind: kind}
	t.dir, t.missing, err = patchParent(filepath.Dir(canonical))
	if err != nil {
		return nil, fmt.Errorf("parent of %q: %w", canonical, err)
	}
	if kind == diff.Create {
		err = t.checkAbsent()
	} else if len(t.missing) != 0 {
		err = os.ErrNotExist
	}
	if err != nil {
		t.dir.Close()
		return nil, fmt.Errorf("path %q: %w", canonical, err)
	}
	return t, nil
}

func (t *patchTarget) checkAbsent() error {
	name := t.name
	if len(t.missing) > 0 {
		name = t.missing[0]
	}
	_, err := t.dir.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("destination already exists: %s", name)
}

func patchParent(abs string) (*os.Root, []string, error) {
	anchor := filepath.VolumeName(abs) + string(filepath.Separator)
	dir, err := os.OpenRoot(anchor)
	if err != nil {
		return nil, nil, err
	}
	parts := strings.Split(strings.TrimPrefix(abs, anchor), string(filepath.Separator))
	var missing []string
	for i, part := range parts {
		if part == "" {
			continue
		}
		child, err := patchOpenDir(dir, part)
		if errors.Is(err, os.ErrNotExist) {
			missing = parts[i:]
			break
		}
		dir.Close()
		if err != nil {
			return nil, nil, err
		}
		dir = child
	}
	info, err := dir.Stat(".")
	if err != nil || info.Mode().Perm()&0o222 == 0 {
		dir.Close()
		return nil, nil, fmt.Errorf("directory not writable: %w", os.ErrPermission)
	}
	return dir, missing, nil
}

func patchOpenDir(dir *os.Root, part string) (*os.Root, error) {
	before, err := dir.Lstat(part)
	if err != nil {
		return nil, err
	}
	if !before.IsDir() || patchIsLink(before) {
		return nil, fmt.Errorf("%q is not a directory or is a link/reparse point", part)
	}
	child, err := dir.OpenRoot(part)
	if err != nil {
		return nil, err
	}
	opened, err := child.Stat(".")
	after, statErr := dir.Lstat(part)
	if err != nil || statErr != nil || patchIsLink(after) ||
		!os.SameFile(before, opened) || !os.SameFile(before, after) {
		child.Close()
		return nil, fmt.Errorf("directory %q changed during validation", part)
	}
	return child, nil
}

func readPatchFile(dir *os.Root, name string, limit int64) (os.FileInfo, []byte, error) {
	info, err := dir.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() || patchIsLink(info) {
		return nil, nil, fmt.Errorf("expected a regular file, not a link or device")
	}
	if info.Mode().Perm()&0o222 == 0 {
		return nil, nil, fmt.Errorf("read-only file: %w", os.ErrPermission)
	}
	if info.Size() > limit {
		return nil, nil, fmt.Errorf("patch exceeds %d bytes of source files", maxPatchBytes)
	}
	// Replacement by directory entry alone could bypass a file ACL. Check
	// actual write access as well as the DOS/Unix mode, without truncating.
	f, err := dir.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) || !patchSingleLink(f, opened) {
		return nil, nil, fmt.Errorf("file changed or has multiple links")
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, nil, err
	}
	after, err := dir.Lstat(name)
	if err != nil || !patchSameFile(opened, after) || int64(len(raw)) != opened.Size() {
		return nil, nil, fmt.Errorf("file changed during read")
	}
	return opened, raw, nil
}

func patchSameFile(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Mode() == b.Mode() && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}
