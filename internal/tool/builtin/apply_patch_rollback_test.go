package builtin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Run an external action at the first cancellation checkpoint after a known
// publication. This exercises real filesystem rollback without sleeps, global
// test hooks or dependencies on platform-specific file locking.
type patchInterruption struct {
	context.Context
	when string
	fire func()
}

func (c *patchInterruption) Err() error {
	if c.fire != nil {
		if _, err := os.Lstat(c.when); err == nil {
			c.fire()
			c.fire = nil
		}
	}
	return c.Context.Err()
}

func TestApplyPatchRollback(t *testing.T) {
	for _, interrupt := range []string{"cancel", "colliding add", "modified later source", "modified published file"} {
		t.Run(interrupt, func(t *testing.T) {
			dir := t.TempDir()
			update := patchSeed(t, dir, "update", "old\r\n")
			deleted := patchSeed(t, dir, "deleted", "restore")
			source := patchSeed(t, dir, "source", "source")
			later := patchSeed(t, dir, "later", "later")
			added := filepath.Join(dir, "sub", "nested", "added")
			dest := filepath.Join(dir, "moved")
			end := filepath.Join(dir, "end")
			args := patchArgs(`*** Update File: update
@@
-old
+new
*** Delete File: deleted
*** Update File: source
*** Move to: moved
*** Add File: sub/nested/added
+created
*** Delete File: later
*** Add File: end
+last`)
			base, cancel := context.WithCancel(t.Context())
			defer cancel()
			ctx := &patchInterruption{Context: base, when: added}
			ctx.fire = func() {
				patchAssert(t, update, "new\r\n")
				patchAbsent(t, deleted)
				patchAbsent(t, source)
				patchAssert(t, dest, "source")
				switch interrupt {
				case "cancel":
					cancel()
				case "colliding add":
					patchSeed(t, dir, "end", "external")
				case "modified later source":
					patchSeed(t, dir, "later", "external")
				case "modified published file":
					patchSeed(t, dir, "update", "external")
				}
			}
			_, err := NewApplyPatch(dir, nil).Execute(ctx, args)
			if ctx.fire != nil || err == nil {
				t.Fatalf("interruption not handled: %v", err)
			}
			if interrupt == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatalf("lost cancellation: %v", err)
			}
			patchAssert(t, deleted, "restore")
			patchAssert(t, source, "source")
			patchAbsent(t, filepath.Join(dir, "sub"))
			patchAbsent(t, dest)
			if interrupt == "colliding add" {
				patchAssert(t, end, "external")
			} else {
				patchAbsent(t, end)
			}
			if interrupt == "modified later source" {
				patchAssert(t, later, "external")
			} else {
				patchAssert(t, later, "later")
			}
			if interrupt == "modified published file" {
				patchAssert(t, update, "external")
				recovery, _ := filepath.Glob(filepath.Join(dir, ".orca-patch-*.old"))
				if len(recovery) != 1 || !strings.Contains(err.Error(), filepath.Base(recovery[0])) {
					t.Fatalf("missing recovery path: %v, %v", recovery, err)
				}
				patchAssert(t, recovery[0], "old\r\n")
			} else {
				patchAssert(t, update, "old\r\n")
				patchNoTemps(t, dir)
			}
		})
	}
}

func TestApplyPatchRecoveryFileReplaced(t *testing.T) {
	dir := t.TempDir()
	path := patchSeed(t, dir, "target", "old")
	saved := filepath.Join(dir, "saved")
	marker := filepath.Join(dir, "marker")
	ctx := &patchInterruption{Context: t.Context(), when: marker}
	var backup string
	ctx.fire = func() {
		names, err := filepath.Glob(filepath.Join(dir, ".orca-patch-*.old"))
		if err != nil || len(names) != 1 {
			t.Fatalf("expected one backup: %v, %v", names, err)
		}
		backup = names[0]
		if err := os.Rename(backup, saved); err != nil {
			t.Fatal(err)
		}
		patchSeed(t, dir, filepath.Base(backup), "unrelated")
	}
	args := patchArgs("*** Update File: target\n@@\n-old\n+new\n*** Add File: marker\n+test")
	_, err := NewApplyPatch(dir, nil).Execute(ctx, args)
	if err == nil || !strings.Contains(err.Error(), "rollback stopped") {
		t.Fatalf("expected recovery warning, got %v", err)
	}
	patchAssert(t, saved, "old")
	patchAssert(t, path, "new")
	patchAssert(t, backup, "unrelated")
	patchAbsent(t, marker)
}
