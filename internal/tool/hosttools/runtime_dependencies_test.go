package hosttools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func syntheticProgram(t *testing.T, dir, name string) string {
	t.Helper()
	base := filenames(name)[0]
	if runtime.GOOS == "windows" && name == "pnpm" {
		base = "pnpm.cmd"
	}
	path := filepath.Join(dir, base)
	code := "#!/bin/sh\nexit 99\n"
	if runtime.GOOS == "windows" {
		code = "@exit /b 99\r\n"
	}
	if err := os.WriteFile(path, []byte(code), 0755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestWorkspaceDependenciesMetadataOnly(t *testing.T) {
	root, bin := t.TempDir(), t.TempDir()
	inside := filepath.Join(root, "bin")
	if err := os.Mkdir(inside, 0755); err != nil {
		t.Fatal(err)
	}
	expected := map[string]string{}
	for _, name := range []string{"python", "node", "pnpm", "soffice", "pdftotext", "7z"} {
		syntheticProgram(t, inside, name)
		path := syntheticProgram(t, bin, name)
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatal(err)
		}
		expected[name] = resolved
	}
	marker := filepath.Join(root, "unexpected")
	cmd := "#!/bin/sh\ntouch '" + marker + "'\n"
	if runtime.GOOS == "windows" {
		cmd = "@echo unexpected> \"" + marker + "\"\r\n"
	}
	if err := os.WriteFile(expected["pnpm"], []byte(cmd), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", strings.Join([]string{".", "bin", root, inside, bin}, string(os.PathListSeparator)))
	t.Setenv("ORCA_FAKE_API_KEY", "do-not-report-this")
	t.Setenv("ProgramFiles", root)
	t.Setenv("ProgramFiles(x86)", root)
	t.Setenv("SystemRoot", root)
	item := NewWorkspaceDependencies(root)
	if item.Name() != "load_workspace_dependencies" || !item.ReadOnly() || !json.Valid(item.Schema()) {
		t.Fatal("inventory tool contract")
	}
	got, err := item.Execute(t.Context(), json.RawMessage("{}"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "do-not-report-this") || strings.Contains(got, "installed") {
		t.Error("unexpected disclosure or unverified install claim")
	}
	var result struct {
		Programs map[string]programInfo `json:"programs"`
	}
	if err := json.Unmarshal([]byte(got), &result); err != nil {
		t.Fatal(err)
	}
	for name, want := range expected {
		p := result.Programs[name]
		if !p.Found || !strings.EqualFold(p.Path, want) || p.Category == "" {
			t.Errorf("%s: %+v want %q", name, p, want)
		}
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("inventory ran a candidate")
	}
	if runtime.GOOS != "darwin" {
		if p, ok := result.Programs["qpdf"]; !ok || p.Found || p.Path != "" {
			t.Fatalf("unavailable qpdf: %+v", p)
		}
	}
	if _, err := item.Execute(t.Context(), json.RawMessage(`{"path":"other"}`)); err == nil {
		t.Error("accepted arbitrary paths")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := item.Execute(ctx, json.RawMessage("{}")); !errors.Is(err, context.Canceled) {
		t.Errorf("cancel: %v", err)
	}
}

func TestWorkspaceDependenciesRejectUnsafeCandidates(t *testing.T) {
	root, bin := t.TempDir(), t.TempDir()
	bad := syntheticProgram(t, root, "python")
	empty := filepath.Join(bin, filenames("node")[0])
	if err := os.WriteFile(empty, nil, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(bin, filenames("tar")[0]), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", strings.Join([]string{".", root, bin}, string(os.PathListSeparator)))
	local, err := discoverPrograms(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range local.dirs {
		if !filepath.IsAbs(dir) || insideWorkspace(root, dir) {
			t.Fatalf("unsafe search directory: %s", dir)
		}
	}
	local.dirs = []string{bin}
	for _, name := range []string{"node", "tar", "python"} {
		if path := local.find(t.Context(), name); path != "" {
			t.Errorf("unsafe candidate: %s", path)
		}
	}
	if runtime.GOOS != "windows" {
		path := syntheticProgram(t, bin, "pnpm")
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
		if path := local.find(t.Context(), "pnpm"); path != "" {
			t.Errorf("not executable: %s", path)
		}
	}
	t.Run("symlink", func(t *testing.T) {
		if err := os.Symlink(bad, filepath.Join(bin, filepath.Base(bad))); err != nil {
			t.Skipf("cannot create test symlink: %v", err)
		}
		if path := local.find(t.Context(), "python"); path != "" {
			t.Errorf("followed workspace symlink: %s", path)
		}
	})
}
