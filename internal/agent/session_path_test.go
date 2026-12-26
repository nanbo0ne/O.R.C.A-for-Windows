package agent

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// Compare only the model hint so a changing timestamp cannot hide collisions.
func sessionHintForTest(t *testing.T, model string) string {
	t.Helper()
	const layout = "20060102-150405.000000000"
	path := NewSessionPath("sessions", model)
	name := filepath.Base(path)
	if filepath.Dir(path) != "sessions" || filepath.Ext(name) != ".jsonl" ||
		len(name) <= len(layout)+len("-.jsonl") || name[len(layout)] != '-' {
		t.Fatalf("invalid session path %q", path)
	}
	if _, err := time.Parse(layout, name[:len(layout)]); err != nil {
		t.Fatal(err)
	}
	hint := strings.TrimSuffix(name[len(layout)+1:], ".jsonl")
	if !utf8.ValidString(hint) || len(name) > 128 ||
		strings.ContainsAny(hint, "<>:\"/\\|?*") || strings.IndexFunc(hint, unicode.IsControl) >= 0 ||
		strings.Trim(hint, " .") != hint || !filepath.IsLocal(hint) {
		t.Fatalf("invalid session hint for %d-byte model: %.128q", len(model), hint)
	}
	return hint
}

func TestSessionPathPortableHints(t *testing.T) {
	for _, model := range []string{"deepseek-chat", "gpt-4.1", "Qwen3-32B@2026", "Model 2", "\u6a21\u578b-v1", "COM10", "auxiliary"} {
		if got := sessionHintForTest(t, model); got != model {
			t.Errorf("safe label %q changed to %q", model, got)
		}
	}
	if got := sessionHintForTest(t, ""); got != "session" {
		t.Errorf("empty label became %q", got)
	}
	for _, model := range []string{
		"vendor/model:7b", "provider\\chat", "C:\\dir\\..\\file", "//host/share", ".", "..", " ... ",
		"model. ", "a<>:\"/\\|?*b", "a\x00\t\r\n\x1f\x7f\u0085b", "bad\xffutf8",
	} {
		sessionHintForTest(t, model)
	}
	for _, device := range []string{"CON", "prn", "Aux", "nul", "CONIN$", "CONOUT$", "CoM1", "lpt9", "COM\u00b9", "LPT\u00b2", "com\u00b3"} {
		for _, suffix := range []string{"", ".txt", " .v2.bin"} {
			hint := sessionHintForTest(t, device+suffix)
			stem, _, _ := strings.Cut(hint, ".")
			if strings.EqualFold(strings.TrimRight(stem, " "), device) {
				t.Errorf("reserved device stem survived: %q", hint)
			}
		}
	}
}

func TestSessionPathDistinctHints(t *testing.T) {
	long := strings.Repeat("\u6a21\u578b\U00020000", 200)
	seen := map[string]string{}
	for _, model := range []string{
		"model:7b", "model/7b", "model\\7b", "model?7b", "model-7b", "model|7b",
		"model", "model.", "model ", "model\x00", "model\x01", long + "a", long + "b",
	} {
		hint := sessionHintForTest(t, model)
		if hint != sessionHintForTest(t, model) {
			t.Fatal("the same model must retain a deterministic hint")
		}
		if previous, exists := seen[strings.ToLower(hint)]; exists {
			t.Fatalf("distinct IDs %.32q and %.32q produced the same hint", model, previous)
		}
		seen[strings.ToLower(hint)] = model
	}
}

func TestSessionPathUTF8Boundary(t *testing.T) {
	exact := strings.Repeat("\u6a21", 32)
	if got := sessionHintForTest(t, exact); got != exact {
		t.Fatal("a 96-byte label was shortened unnecessarily")
	}
	// A shortened label leaves 79 bytes before its digest. Exercise every
	// possible split inside a four-byte character at that boundary.
	for n := 76; n <= 79; n++ {
		prefix := strings.Repeat("a", n)
		hint := sessionHintForTest(t, prefix+strings.Repeat("\U00020000", 6))
		if !strings.HasPrefix(hint, prefix+"-") {
			t.Fatalf("unexpected UTF-8 cut after %d ASCII bytes: %q", n, hint)
		}
	}
}

func TestSessionPathSameClockTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		paths := make(chan string, 64)
		for i := range cap(paths) {
			model := []string{"same-model", "SAME-MODEL"}[i%2]
			go func() { paths <- NewSessionPath("sessions", model) }()
		}
		seen := map[string]bool{}
		for range cap(paths) {
			path := strings.ToLower(<-paths)
			if seen[path] {
				t.Fatal("two simultaneous conversations were assigned the same path")
			}
			seen[path] = true
		}
	})
}

func TestSessionPathSidecarsAndReload(t *testing.T) {
	dir := t.TempDir()
	models := []string{"fixture/chat:local", "NUL.txt", "x\x00<>:\"/\\|?*", strings.Repeat("\u6a21\u578b\U00020000", 100)}
	for _, model := range models {
		path := ContinueSessionPath("", dir, model)
		if filepath.Dir(path) != dir {
			t.Fatal("model changed the session directory")
		}
		s := NewSession("")
		s.Add(provider.Message{Role: provider.RoleUser, Content: "synthetic turn"})
		if err := s.SaveSnapshot(path); err != nil {
			t.Fatal(err)
		}
		if err := SaveBranchMeta(path, BranchMeta{TopicID: "fixture"}); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(strings.TrimSuffix(path, ".jsonl")+".ckpt", 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path+".telemetry.json", []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		loaded, err := LoadSession(path)
		if err != nil || !s.SameDiskVersion(loaded) || len(loaded.Messages) != 1 || loaded.Messages[0].Content != "synthetic turn" {
			t.Fatalf("reload changed the saved session: %v", err)
		}
		meta, ok, err := LoadBranchMeta(path)
		if err != nil || !ok || meta.ID != BranchID(path) || meta.TopicID != "fixture" {
			t.Fatalf("branch metadata did not follow the session: %v", err)
		}
	}
	entries, err := ListSessions(dir)
	if err != nil || len(entries) != len(models) {
		t.Fatalf("session discovery: got %d entries, err=%v", len(entries), err)
	}
}

func TestSessionPathLegacyContinuationAndConflict(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, "20250102-030405.123456789-provider-model.jsonl")
	if err := os.WriteFile(legacy, []byte("{\"role\":\"user\",\"content\":\"legacy\"}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	path := ContinueSessionPath(legacy, filepath.Join(dir, "other"), "vendor/new:7b")
	if path != legacy {
		t.Fatal("a model switch relocated a pinned session")
	}
	current, err := LoadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := LoadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	current.Add(provider.Message{Role: provider.RoleAssistant, Content: "current"})
	if err := current.SaveSnapshot(path); err != nil {
		t.Fatal(err)
	}
	stale.Add(provider.Message{Role: provider.RoleAssistant, Content: "stale"})
	err = stale.SaveSnapshot(path)
	recovery := SessionConflictRecoveryPath(err)
	if !errors.Is(err, ErrSessionConflict) || filepath.Dir(recovery) != dir || recovery == legacy {
		t.Fatalf("stale writer did not preserve a recovery copy: %v", err)
	}
	for filename, want := range map[string]string{legacy: "current", recovery: "stale"} {
		s, err := LoadSession(filename)
		if err != nil || len(s.Messages) != 2 || s.Messages[0].Content != "legacy" || s.Messages[1].Content != want {
			t.Fatalf("expected intact %s snapshot: %v", want, err)
		}
	}
}
