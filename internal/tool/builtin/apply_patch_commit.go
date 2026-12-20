package builtin

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/diff"
)

// Serialize the short publication/rollback window across workspace instances.
// Parsing, diff generation and host callbacks never run under this lock.
var patchCommit = make(chan struct{}, 1)

type patchWrite struct {
	*patchTarget
	tmp, backup string
	staged      os.FileInfo
	moved       os.FileInfo
	published   bool
}

type patchCreatedDir struct {
	parent *os.Root
	name   string
	info   os.FileInfo
}

func (plan patchPlan) commit(ctx context.Context) (err error) {
	select {
	case patchCommit <- struct{}{}:
		defer func() { <-patchCommit }()
	case <-ctx.Done():
		return ctx.Err()
	}
	for _, t := range plan {
		if err := t.validate(ctx); err != nil {
			return err
		}
	}
	var dirs []patchCreatedDir
	var writes []*patchWrite
	defer func() {
		undo := err != nil
		for _, w := range slices.Backward(writes) {
			if e := w.finish(undo); e != nil {
				err = errors.Join(err, fmt.Errorf("cleanup %q: %w", w.path, e))
			}
		}
		for _, d := range slices.Backward(dirs) {
			if undo {
				err = errors.Join(err, patchRemoveOwned(d.parent, d.name, d.info))
			}
			d.parent.Close()
		}
	}()
	for _, t := range plan {
		if err := ctx.Err(); err != nil {
			return err
		}
		if t.kind == diff.Modify && bytes.Equal(t.raw, t.next) {
			continue
		}
		w := &patchWrite{patchTarget: t}
		writes = append(writes, w)
		if err := w.stage(&dirs); err != nil {
			return fmt.Errorf("stage %q: %w", t.path, err)
		}
	}
	for _, w := range writes {
		if err := w.publish(ctx); err != nil {
			return fmt.Errorf("publish %q: %w", w.path, err)
		}
	}
	// A later publication may have taken time. Recheck earlier destinations
	// and originals before dropping the only rollback copies.
	for _, w := range writes {
		if err := ctx.Err(); err != nil {
			return err
		}
		if w.backup != "" {
			if err := w.checkOriginal(w.backup); err != nil {
				return err
			}
		}
		if w.published {
			if err := w.checkStaged(w.name); err != nil {
				return fmt.Errorf("recheck %q: %w", w.path, err)
			}
		} else if err := w.checkAbsent(); err != nil {
			return fmt.Errorf("recheck deletion %q: %w", w.path, err)
		}
	}
	return ctx.Err()
}

func (t *patchTarget) validate(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	parent := filepath.Dir(t.path)
	for range t.missing {
		parent = filepath.Dir(parent)
	}
	current, missing, err := patchParent(parent)
	if err != nil {
		return fmt.Errorf("recheck %q: %w", parent, err)
	}
	defer current.Close()
	before, err := t.dir.Stat(".")
	now, statErr := current.Stat(".")
	if err != nil || statErr != nil || len(missing) != 0 || !os.SameFile(before, now) {
		return fmt.Errorf("parent of %q changed during patch", t.path)
	}
	if t.kind == diff.Create {
		if err := t.checkAbsent(); err != nil {
			return fmt.Errorf("%q: %w", t.path, err)
		}
		return nil
	}
	return t.checkOriginal(t.name)
}

func (t *patchTarget) checkOriginal(name string) error {
	info, raw, err := readPatchFile(t.dir, name, int64(len(t.raw)))
	if err != nil || !patchSameFile(t.info, info) || !bytes.Equal(raw, t.raw) {
		return fmt.Errorf("%q changed since it was read; read it again", t.path)
	}
	return nil
}

func (w *patchWrite) stage(dirs *[]patchCreatedDir) error {
	for _, part := range w.missing {
		err := w.dir.Mkdir(part, 0o755)
		if err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		child, openErr := patchOpenDir(w.dir, part)
		if openErr != nil {
			return openErr
		}
		if err == nil {
			info, statErr := child.Stat(".")
			if statErr != nil {
				child.Close()
				return statErr
			}
			*dirs = append(*dirs, patchCreatedDir{w.dir, part, info})
		} else {
			w.dir.Close()
		}
		w.dir = child
	}
	w.missing = nil
	tmp := ".orca-patch-" + rand.Text()
	mode := w.mode
	if mode == 0 {
		mode = 0o644 // new file: respect umask
	}
	f, err := w.dir.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	w.tmp = tmp
	if w.kind != diff.Delete {
		_, err = f.Write(w.next)
		if err == nil && w.mode != 0 {
			err = f.Chmod(w.mode)
		}
	}
	info, statErr := f.Stat()
	w.staged = info
	err = errors.Join(err, statErr, f.Close())
	if err != nil {
		return err
	}
	// Publishing and restoring use no-clobber hard links. Verify support on
	// this filesystem before moving ANY original out of the way.
	if w.kind != diff.Create {
		probe := tmp + ".old"
		if err := w.dir.Link(tmp, probe); err != nil {
			return fmt.Errorf("cannot make recovery link: %w", err)
		}
		return patchRemoveOwned(w.dir, probe, w.staged)
	}
	return nil
}

func (w *patchWrite) publish(ctx context.Context) error {
	if err := w.validate(ctx); err != nil {
		return err
	}
	if w.kind != diff.Create {
		backup := ".orca-patch-" + rand.Text() + ".old"
		if _, err := w.dir.Lstat(backup); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("recovery name unavailable")
		}
		if err := w.dir.Rename(w.name, backup); err != nil {
			return err
		}
		w.backup = backup
		moved, err := w.dir.Lstat(backup)
		if err != nil {
			return err
		}
		w.moved = moved
		// Validate what we actually moved, closing the race between the
		// last version check and rename. A mismatched file is restored.
		if err := w.checkOriginal(backup); err != nil {
			return err
		}
	}
	if w.kind != diff.Delete {
		if err := w.checkStaged(w.tmp); err != nil {
			return err
		}
		if err := w.dir.Link(w.tmp, w.name); err != nil {
			return err
		}
		w.published = true
	}
	return nil
}

func (w *patchWrite) checkStaged(name string) error {
	entry, err := w.dir.Lstat(name)
	if err != nil || patchIsLink(entry) || !os.SameFile(w.staged, entry) {
		return fmt.Errorf("file identity changed: %s", name)
	}
	f, err := w.dir.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(w.staged, info) || info.Mode() != w.staged.Mode() {
		return fmt.Errorf("file identity changed: %s", name)
	}
	raw, err := io.ReadAll(io.LimitReader(f, int64(len(w.next))+1))
	if err != nil || !bytes.Equal(raw, w.next) {
		return fmt.Errorf("file content changed: %s", name)
	}
	return nil
}

func patchRemoveOwned(dir *os.Root, name string, owner os.FileInfo) error {
	info, err := dir.Lstat(name)
	if err != nil {
		return err
	}
	if owner == nil || !os.SameFile(info, owner) || patchIsLink(info) {
		return fmt.Errorf("refusing to remove changed path %q", name)
	}
	return dir.Remove(name)
}

func (w *patchWrite) finish(undo bool) error {
	var err error
	// Never remove a published file or link an unrelated inode into the
	// workspace if another process has taken the backup's place.
	if undo && w.backup != "" {
		info, statErr := w.dir.Lstat(w.backup)
		if statErr != nil || patchIsLink(info) || w.moved == nil || !os.SameFile(w.moved, info) {
			undo = false
			err = fmt.Errorf("rollback stopped: recovery file %q missing or replaced", w.backup)
			w.backup = ""
		}
	}
	if undo && w.published {
		if err = w.checkStaged(w.name); err == nil {
			err = patchRemoveOwned(w.dir, w.name, w.staged)
		}
	}
	if w.backup != "" {
		var restoreErr error
		if undo {
			restoreErr = w.dir.Link(w.backup, w.name)
		}
		if restoreErr == nil {
			restoreErr = patchRemoveOwned(w.dir, w.backup, w.moved)
		}
		if restoreErr != nil {
			recovery := filepath.Join(filepath.Dir(w.path), w.backup)
			err = errors.Join(err, fmt.Errorf("original retained at %q: %w", recovery, restoreErr))
		}
	}
	if w.tmp != "" {
		err = errors.Join(err, patchRemoveOwned(w.dir, w.tmp, w.staged))
	}
	return err
}
