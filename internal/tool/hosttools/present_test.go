package hosttools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
)

func TestPresentRespectsExactOutput(t *testing.T) {
	desc := NewPresentTool(t.TempDir(), pdfAllow()).Description()
	if !strings.Contains(desc, "Skip for exact output") || strings.Contains(desc, "Use the returned markdown in the final answer") {
		t.Fatalf("file delivery contradicts exact response contracts: %s", desc)
	}
}

func TestPresentVerifiesLocalFilesWithoutReadingContents(t *testing.T) {
	root := t.TempDir()
	name := "中文 (1) #50%.md"
	file := filepath.Join(root, name)
	if err := os.WriteFile(file, []byte("private-data"), 0600); err != nil {
		t.Fatal(err)
	}
	op := NewPresentTool(root, pdfAllow())
	run := func(paths ...string) (string, error) {
		args, _ := json.Marshal(map[string]any{"paths": paths})
		return op.Execute(t.Context(), args)
	}
	raw, err := run(name)
	var parsed struct{ Files []deliveryFile }
	if err != nil || json.Unmarshal([]byte(raw), &parsed) != nil || len(parsed.Files) != 1 || strings.Contains(raw, "private-data") || strings.Contains(raw, root) {
		t.Fatalf("unexpected delivery: %s %v", raw, err)
	}
	f := parsed.Files[0]
	if f.Size != 12 || f.Path != name || f.Markdown != "[中文 (1) #50%.md](#orca-file/%E4%B8%AD%E6%96%87%20%281%29%20%2350%25.md)" {
		t.Fatalf("metadata: %+v", f)
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("test-only"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"../escape", "missing", ".env", ".git/config", ".", "//server/share", name + ":ads", "x\u202etxt"} {
		if out, err := run(name, bad); err == nil || out != "" {
			t.Fatalf("partial or unsafe delivery %q %q %v", bad, out, err)
		}
	}
	if err := os.Link(file, filepath.Join(root, "second")); err == nil {
		if _, err := run(name); err == nil {
			t.Fatal("hard link delivered")
		}
	}
}

func TestPresentObeysLiveReadPolicy(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "report.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	deny := permission.NewGate(permission.Policy{Deny: []permission.Rule{{Tool: "read_file", Subject: "report.txt"}}}, nil)
	op := NewPresentTool(dir, pdfAllow())
	raw, _ := json.Marshal(map[string]any{"paths": []string{filepath.Join(dir, "report.txt")}})
	if out, err := op.Execute(WithWorkspaceReadGate(t.Context(), deny), raw); err == nil || !strings.Contains(err.Error(), "denied") || out != "" {
		t.Fatalf("live deny ignored: %v %q", err, out)
	}
	if _, err := op.Execute(WithWorkspaceReadGate(t.Context(), nil), raw); err == nil {
		t.Fatal("missing live gate")
	}
}
