package builtin

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestApplyPatchWindowsJunction(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Use only literal relative names under the fixture directory. Junctions
	// do not require the extra Windows privilege used by os.Symlink.
	cmd := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", "junction", "real")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("junction unavailable: %v: %s", err, out)
	}
	real := patchSeed(t, dir, "real/file", "unchanged")
	if info, err := os.Stat(filepath.Join(dir, "junction", "file")); err != nil || info.Size() == 0 {
		t.Fatalf("invalid junction fixture: %v", err)
	}
	writer := NewApplyPatch(dir, nil)
	for _, body := range []string{"*** Delete File: junction/file", "*** Add File: junction/new\n+x"} {
		if _, err := writer.Execute(t.Context(), patchArgs(body)); err == nil {
			t.Fatal("followed a junction within the root")
		}
	}
	patchAssert(t, real, "unchanged")
	patchAbsent(t, filepath.Join(dir, "real", "new"))
}

func TestApplyPatchWindowsSharingViolation(t *testing.T) {
	dir := t.TempDir()
	a := patchSeed(t, dir, "first", "old")
	b := patchSeed(t, dir, "locked", "locked")
	name, err := syscall.UTF16PtrFromString(b)
	if err != nil {
		t.Fatal(err)
	}
	// A concurrent reader allows regular reads/writes but denies rename.
	handle, err := syscall.CreateFile(name, syscall.GENERIC_READ,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.CloseHandle(handle)
	args := patchArgs("*** Update File: first\n@@\n-old\n+new\n*** Delete File: locked")
	writer := NewApplyPatch(dir, nil)
	if _, err := writer.Execute(t.Context(), args); err == nil || !strings.Contains(err.Error(), "publish") {
		t.Fatalf("expected a publish failure, got %v", err)
	}
	patchAssert(t, a, "old")
	patchAssert(t, b, "locked")
	patchNoTemps(t, dir)
}
