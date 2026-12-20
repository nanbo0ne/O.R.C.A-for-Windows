package builtin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/diff"
)

func TestApplyPatchPreflight(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	writer := NewApplyPatch(dir, nil)
	orig := patchSeed(t, dir, "a", "original\n")
	other := patchSeed(t, dir, "b", "ctx\nrepeat\nrepeat\n")
	remote := patchSeed(t, outside, "outside", "unrelated")
	readOnly := patchSeed(t, dir, "readonly", "read only")
	if err := os.Chmod(readOnly, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(readOnly, 0o644) })
	patchSeed(t, dir, "binary", "x\x00y")
	patchSeed(t, dir, "lossy", "\xff\xfeA")
	for name, tail := range map[string]string{
		"ambiguous":       "*** Update File: b\n@@\n-repeat\n+z",
		"anchor missing":  "*** Update File: b\n@@ nope\n-ctx\n+z",
		"wrong end":       "*** Update File: b\n@@\n-ctx\n+z\n*** End of File",
		"missing":         "*** Delete File: missing",
		"read only":       "*** Delete File: readonly",
		"binary":          "*** Delete File: binary",
		"lossy":           "*** Delete File: lossy",
		"existing add":    "*** Add File: b\n+x",
		"existing move":   "*** Update File: b\n*** Move to: binary",
		"outside delete":  "*** Delete File: " + remote,
		"outside move":    "*** Update File: b\n*** Move to: " + filepath.Join(outside, "new"),
		"outside add":     "*** Add File: " + filepath.Join(outside, "new") + "\n+X",
		"directory":       "*** Delete File: " + dir,
		"file as parent":  "*** Add File: b/sub\n+Y",
		"prefix conflict": "*** Add File: deeper\n+X",
		"alias":           "*** Delete File: " + orig,
		"out of order":    "*** Update File: b\n@@\n-repeat\n repeat\n@@\n-ctx\n+X",
	} {
		t.Run(name, func(t *testing.T) {
			body := "*** Update File: a\n@@\n-original\n+changed\n*** Add File: deeper/sub\n+Y\n"
			args := patchArgs(body + tail)
			ctx := WithPatchPreEdit(t.Context(), func([]diff.Change) error {
				t.Fatal("invalid batch reached checkpoint")
				return nil
			})
			if _, err := writer.Execute(ctx, args); err == nil {
				t.Fatal("invalid batch accepted")
			}
			patchAssert(t, orig, "original\n")
			patchAssert(t, other, "ctx\nrepeat\nrepeat\n")
			patchAssert(t, remote, "unrelated")
			patchAssert(t, readOnly, "read only")
			patchAbsent(t, filepath.Join(dir, "deeper"))
			patchAbsent(t, filepath.Join(outside, "new"))
			patchNoTemps(t, dir)
		})
	}
}

func TestApplyPatchWorkspaceRoots(t *testing.T) {
	dir, extra := t.TempDir(), t.TempDir()
	a := patchSeed(t, dir, "a", "old")
	b := filepath.Join(extra, "b")
	args := patchArgs("*** Update File: a\n*** Move to: " + b)
	for _, roots := range [][]string{{extra}, {""}} {
		if _, err := NewApplyPatch(dir, roots).Execute(t.Context(), args); err == nil {
			t.Fatalf("accepted unwritable root set %q", roots)
		}
	}
	patchAssert(t, a, "old")
	patchAbsent(t, b)
	if runtime.GOOS != "windows" {
		if err := os.Chmod(a, 0o751); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := NewApplyPatch(dir, []string{dir, extra}).Execute(t.Context(), args); err != nil {
		t.Fatal(err)
	}
	patchAssert(t, b, "old")
	patchAbsent(t, a)
	if info, err := os.Stat(b); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o751) {
		t.Fatalf("move permissions: %v, %v", info, err)
	}
}

func TestApplyPatchLinks(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	external := patchSeed(t, outside, "external", "untouched")
	local := patchSeed(t, dir, "local", "untouched")
	writer := NewApplyPatch(dir, nil)
	for _, test := range []struct {
		name, target, body string
		link               func(string, string) error
	}{
		{"hard", external, "*** Delete File: hard", os.Link},
		{"file", external, "*** Delete File: file", os.Symlink},
		{"internal", local, "*** Delete File: internal", os.Symlink},
		{"escape", outside, "*** Add File: escape/new\n+x", os.Symlink},
		{"dangling", filepath.Join(outside, "new"), "*** Add File: dangling\n+x", os.Symlink},
	} {
		t.Run(test.name, func(t *testing.T) {
			link := filepath.Join(dir, test.name)
			if err := test.link(test.target, link); err != nil {
				t.Skipf("link not available: %v", err)
			}
			if _, err := writer.Execute(t.Context(), patchArgs(test.body)); err == nil {
				t.Fatal("followed a link")
			}
			if _, err := os.Lstat(link); err != nil {
				t.Error(err)
			}
			patchAssert(t, external, "untouched")
			patchAssert(t, local, "untouched")
			patchAbsent(t, filepath.Join(outside, "new"))
		})
	}
}

func TestApplyPatchPreEditConflict(t *testing.T) {
	for _, name := range []string{"veto", "stale", "new destination", "cancel"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			first := patchSeed(t, dir, "first", "unchanged")
			path := patchSeed(t, dir, "a", "old")
			args := patchArgs("*** Delete File: first\n*** Update File: a\n*** Move to: b\n@@\n-old\n+new")
			want := "old"
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			veto := errors.New("version rejected")
			called := false
			ctx = WithPatchPreEdit(ctx, func(changes []diff.Change) error {
				called = true
				switch name {
				case "veto":
					return veto
				case "stale":
					info, err := os.Stat(path)
					if err != nil {
						t.Fatal(err)
					}
					want = "XYZ"
					patchSeed(t, dir, "a", want)
					if err := os.Chtimes(path, time.Now(), info.ModTime()); err != nil {
						t.Fatal(err)
					}
				case "new destination":
					patchSeed(t, dir, "b", "another writer")
				case "cancel":
					cancel()
				}
				return nil
			})
			_, err := NewApplyPatch(dir, nil).Execute(ctx, args)
			if !called || err == nil || (name == "veto" && !errors.Is(err, veto)) ||
				(name == "cancel" && !errors.Is(err, context.Canceled)) {
				t.Fatalf("called = %v, result = %v", called, err)
			}
			patchAssert(t, first, "unchanged")
			patchAssert(t, path, want)
			if name == "new destination" {
				patchAssert(t, filepath.Join(dir, "b"), "another writer")
			} else {
				patchAbsent(t, filepath.Join(dir, "b"))
			}
			patchNoTemps(t, dir)
		})
	}
}

func TestApplyPatchConcurrent(t *testing.T) {
	dir := t.TempDir()
	path := patchSeed(t, dir, "a", "old")
	args := patchArgs("*** Update File: a\n@@\n-old\n+new")
	start := make(chan struct{})
	var ready atomic.Int32
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ctx = WithPatchPreEdit(ctx, func([]diff.Change) error {
		if ready.Add(1) == 2 {
			close(start)
		}
		select {
		case <-start:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	done := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := NewApplyPatch(dir, nil).Execute(ctx, args)
			done <- err
		}()
	}
	first, second := <-done, <-done
	if (first == nil) == (second == nil) {
		t.Fatalf("wanted one winner, got %v, %v", first, second)
	}
	patchAssert(t, path, "new")
	patchNoTemps(t, dir)
}
