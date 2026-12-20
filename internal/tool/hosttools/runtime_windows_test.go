//go:build windows

package hosttools

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWorkspaceDependenciesWindowsPaths(t *testing.T) {
	for _, unsafe := range []string{`\\server\share\bin`, `\\?\C:\bin`, `C:bin`, `\bin`} {
		if localAbsolute(unsafe) {
			t.Errorf("non-local or ambiguous search entry: %s", unsafe)
		}
	}
	root := t.TempDir()
	if !insideWorkspace(root, strings.ToUpper(filepath.Join(root, "bin", "python.exe"))) || insideWorkspace(root, root+"-other") {
		t.Fatal("case-insensitive path boundary mismatch")
	}
	syntheticProgram(t, root, "python")
	// Simulate a search entry already resolved through a directory alias.
	local := localPrograms{root: root, dirs: []string{strings.ToUpper(root)}}
	if p := local.find(t.Context(), "python"); p != "" {
		t.Fatalf("selected workspace executable: %s", p)
	}
}

func TestRuntimeWindowsJobReapsDescendant(t *testing.T) {
	_, item := runtimeFixture(t, runtimeSamples[0])
	const code = `import subprocess, sys
child = subprocess.Popen([sys.executable, "-I", "-c", "import time; time.sleep(10)"],
    stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
    creationflags=subprocess.CREATE_NO_WINDOW)
print(child.pid)`
	result, err := submit(t.Context(), item, replInput{Code: code})
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.ParseUint(result, 10, 32)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	if status, err := windows.WaitForSingleObject(h, 0); err != nil || status != uint32(windows.WAIT_TIMEOUT) {
		t.Fatalf("synthetic child not running: %v %v", status, err)
	}
	checkREPL(t, t.Context(), item, replInput{Reset: true}, "Interpreter reset.")
	if status, err := windows.WaitForSingleObject(h, 2000); err != nil || status != windows.WAIT_OBJECT_0 {
		t.Fatalf("reset did not reap synthetic descendant: %v %v", status, err)
	}
}
