package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/diff"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func patchArgs(body string) json.RawMessage {
	data, _ := json.Marshal(map[string]string{"patch": "*** Begin Patch\n" + body + "\n*** End Patch\n"})
	return data
}

func patchSeed(t *testing.T, dir, name, text string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func patchAssert(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Fatalf("%s = %q, %v; want %q", path, got, err, want)
	}
}

func patchAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s absent, got %v", path, err)
	}
}

func patchNoTemps(t *testing.T, dir string) {
	t.Helper()
	if err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && strings.HasPrefix(d.Name(), ".orca-patch-") {
			t.Errorf("leaked staging file: %s", path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestApplyPatchBatch(t *testing.T) {
	dir := t.TempDir()
	orig := patchSeed(t, dir, "before.txt", "one\r\nold\r\nthree")
	src := patchSeed(t, dir, "source.txt", "title\nfirst\nkeep\nlast\n")
	gone := patchSeed(t, dir, "gone", "obsolete")
	dest := filepath.Join(dir, "new dir", "result.txt")
	add := filepath.Join(dir, "new dir", "added")
	args := patchArgs(`*** Update File: before.txt
@@
 one
-old
+new
 three
*** Update File: source.txt
*** Move to: new dir/result.txt
@@ title
-first
+second
@@
-last
+end
*** End of File
*** Add File: new dir/added
+text
+
+*** End Patch
*** Delete File: gone`)
	paths, err := PatchPaths(args)
	wantPaths := []string{"before.txt", "source.txt", "new dir/result.txt", "new dir/added", "gone"}
	if err != nil || !reflect.DeepEqual(paths, wantPaths) {
		t.Fatalf("PatchPaths = %v, %v", paths, err)
	}
	writer := NewApplyPatch(dir, nil)
	if writer.Name() != "apply_patch" || writer.ReadOnly() || !json.Valid(writer.Schema()) {
		t.Fatal("invalid writer contract")
	}
	if _, ok := tool.PreviewChange(writer, args); ok {
		t.Fatal("single-file preview misrepresented batch")
	}
	changes, err := writer.(applyPatch).PreviewChanges(args)
	if err != nil || len(changes) != len(paths) {
		t.Fatalf("preview %v: %v", changes, err)
	}
	wantKinds := []diff.Kind{diff.Modify, diff.Delete, diff.Create, diff.Create, diff.Delete}
	before := []string{"one\r\nold\r\nthree", "title\nfirst\nkeep\nlast\n", "", "", "obsolete"}
	after := []string{"one\r\nnew\r\nthree", "", "title\nsecond\nkeep\nend\n", "text\n\n*** End Patch\n", ""}
	called := 0
	ctx := WithPatchPreEdit(t.Context(), func(got []diff.Change) error {
		called++
		if !reflect.DeepEqual(changes, got) {
			t.Fatal("checkpoint differs from preview")
		}
		patchAssert(t, orig, before[0])
		patchAssert(t, src, before[1])
		patchAssert(t, gone, before[4])
		patchAbsent(t, filepath.Dir(add))
		patchNoTemps(t, dir)
		return nil
	})
	if _, err := writer.Execute(ctx, args); err != nil || called != 1 {
		t.Fatalf("execute: %v, hook calls: %d", err, called)
	}
	for i, name := range []string{orig, src, dest, add, gone} {
		ch := changes[i]
		if ch.Kind != wantKinds[i] || ch.OldText != before[i] || ch.NewText != after[i] || ch.Binary {
			t.Fatalf("preview[%d] = %+v", i, ch)
		}
		if ch.Kind == diff.Delete {
			patchAbsent(t, name)
		} else {
			patchAssert(t, name, after[i])
		}
	}
	patchNoTemps(t, dir)
}

func TestApplyPatchCancellation(t *testing.T) {
	dir := t.TempDir()
	a := patchSeed(t, dir, "a", "a")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := NewApplyPatch(dir, nil).Execute(ctx, patchArgs("*** Delete File: a"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled execute: %v", err)
	}
	patchAssert(t, a, "a")
}
