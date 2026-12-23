package agent

import (
	"archive/tar"
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/jobs"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/sandbox"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
)

func TestExtractionSessionLifecycle(t *testing.T) {
	const start = `{"command":"Expand-Archive books.zip -DestinationPath work"}`
	const force = `{"command":"Expand-Archive -LiteralPath 'books.zip' -DestinationPath work -Force"}`
	reg := tool.NewRegistry()
	a := New(nil, reg, NewSession(""), Options{}, event.Discard)
	call := func(name, args, result string, err error) toolOutcome {
		reg.Add(lifecycleTool{runtimeFixtureTool{name, result, err}})
		return a.executeOne(t.Context(), provider.ToolCall{Name: name, Arguments: args})
	}
	run := func(args, result string) toolOutcome { return call("exec_command", args, result, nil) }
	if out := run(start, lifecycleLive); out.errMsg != "" {
		t.Fatal(out.errMsg)
	}
	if out := run(force, lifecycleDone); !out.blocked || !strings.Contains(out.output, "pending") {
		t.Fatal("duplicate accepted while the first extraction was running")
	}
	call("job_output", lifecyclePoll, `{"session_id":"cs_test","status":"failed","exit_code":1}`, errors.New("exit 1"))
	if out := run(start, lifecycleMore); out.errMsg != "" {
		t.Fatal("corrected retry after failure was blocked:", out.errMsg)
	}
	call("write_stdin", lifecyclePoll, lifecycleDone, nil)
	if out := run(force, lifecycleDone); !out.blocked || !strings.Contains(out.output, "archive") {
		t.Fatalf("successful extraction not protected: %+v", out)
	}
	for _, args := range []string{`{"command":"Expand-Archive books.zip other"}`, `{"command":"Expand-Archive new.zip work"}`, `{"command":"tar -tf books.zip"}`} {
		if out := run(args, lifecycleDone); out.errMsg != "" {
			t.Fatal("distinct command refused:", out.errMsg)
		}
	}
}

func TestExtractionLostOutput(t *testing.T) {
	const args = `{"command":"tar -xf pkg.tar -C output"}`
	const lost = `{"session_id":"cs_lost","status":"completed","exit_code":0,"total_dropped_bytes":29}`
	reg := tool.NewRegistry()
	reg.Add(lifecycleTool{runtimeFixtureTool{"exec_command", lost, nil}})
	a := New(nil, reg, NewSession(""), Options{}, event.Discard)
	call := provider.ToolCall{Name: "exec_command", Arguments: args}
	a.executeOne(t.Context(), call)
	if len(a.repeatSuccessCounts) != 0 || a.evidence.HasSuccessfulCommand("tar -xf pkg.tar -C output") {
		t.Fatal("lost output counted as verified")
	}
	if out := a.executeOne(t.Context(), call); !out.blocked || !strings.Contains(out.output, "lost") {
		t.Fatalf("uncertain extraction replayed: %+v", out)
	}
}

func TestExtractionBashNewTurn(t *testing.T) {
	var count int32
	reg := tool.NewRegistry()
	reg.Add(fakeTool{name: "bash", calls: &count})
	args := `{"command":"tar -xf parcel.tar -C docs"}`
	prov := &scriptedProvider{name: "p", turns: [][]provider.Chunk{
		{toolCallChunk("a", "bash", args), {Type: provider.ChunkDone}},
		{toolCallChunk("b", "bash", args), {Type: provider.ChunkDone}},
		{{Type: provider.ChunkText, Text: "Checked."}, {Type: provider.ChunkDone}},
		{toolCallChunk("c", "bash", args), {Type: provider.ChunkDone}},
		{{Type: provider.ChunkText, Text: "Checked."}, {Type: provider.ChunkDone}},
	}}
	a := New(prov, reg, NewSession(""), Options{}, event.Discard)
	for i, task := range []string{"extract", "extract again"} {
		if err := a.Run(t.Context(), task); err != nil {
			t.Fatal(err)
		}
		if atomic.LoadInt32(&count) != int32(i+1) {
			t.Fatalf("turn %d: unexpected number of executions %d", i+1, count)
		}
	}
}

func TestExtractionBackgroundBash(t *testing.T) {
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("tar not installed")
	}
	t.Chdir(t.TempDir())
	manager := jobs.NewManager(event.Discard)
	defer manager.Close()
	reg := tool.NewRegistry()
	bash := builtin.ConfineBash(sandbox.Spec{})
	reg.Add(bash)
	a := New(nil, reg, NewSession(""), Options{Jobs: manager}, event.Discard)
	bg := provider.ToolCall{Name: "bash", Arguments: `{"command":"tar -xf demo.tar","run_in_background":true}`}
	fg := provider.ToolCall{Name: "bash", Arguments: `{"command":"tar xf ./demo.tar"}`}
	key, ok := repeatSuccessSignature(bg, bash)
	if !ok {
		t.Fatal("missing background key")
	}
	run := func(want jobs.Status) {
		t.Helper()
		if out := a.executeOne(t.Context(), bg); out.errMsg != "" {
			t.Fatal(out.errMsg)
		}
		job := a.backgroundExtractions[key]
		if job == nil {
			t.Fatal("job not registered")
		}
		manager.Wait(t.Context(), []string{job.ID}, 30)
		if job.ExecutionStatus() != want {
			t.Fatalf("expected %s, got %s", want, job.ExecutionStatus())
		}
	}
	run(jobs.Failed)
	file, err := os.Create("demo.tar")
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(file)
	if err := tw.WriteHeader(&tar.Header{Name: "draft.txt", Mode: 0600}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	run(jobs.Done)
	if _, err := os.Stat("draft.txt"); err != nil {
		t.Fatal(err)
	}
	for _, call := range []provider.ToolCall{fg, bg} {
		if out := a.executeOne(t.Context(), call); !out.blocked || !strings.Contains(out.output, "archive") {
			t.Fatal("completed background extraction replayed")
		}
	}
}

func TestExtractionWhileJobUnwinds(t *testing.T) {
	manager := jobs.NewManager(event.Discard)
	defer manager.Close()
	hold := make(chan struct{})
	defer close(hold)
	job := manager.Start("bash", "test", func(context.Context, io.Writer) (string, error) {
		<-hold
		return "", nil
	})
	a := New(nil, tool.NewRegistry(), NewSession(""), Options{Jobs: manager}, event.Discard)
	key := extractionWriteKey("bash", "", "", "tar xf demo.tar")
	a.backgroundExtractions = map[string]*jobs.Job{key: job}
	for i := 0; i < 2; i++ {
		if reason, blocked := a.repeatKeyBlock("bash", key); !blocked || !strings.Contains(reason, "pending") {
			t.Fatalf("pending extraction not protected: %s", reason)
		}
		manager.Kill(job.ID)
	}
}

func TestExtractionPreservesEditedFile(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows PowerShell")
	}
	if _, err := exec.LookPath("powershell.exe"); err != nil {
		t.Skip("PowerShell not installed")
	}
	root := t.TempDir()
	z, err := os.Create(filepath.Join(root, "demo.zip"))
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(z)
	item, err := writer.Create("note.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := item.Write([]byte("first")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	sessions := builtin.NewCommandSessions(builtin.Workspace{Dir: root}, nil)
	defer sessions.Close()
	reg := tool.NewRegistry()
	reg.Add(sessions.Tools()[0])
	a := New(nil, reg, NewSession(""), Options{}, event.Discard)
	run := func(dir, cmd string) toolOutcome {
		raw, err := json.Marshal(map[string]any{"shell": "powershell", "command": cmd, "workdir": dir, "yield_time_ms": 60000})
		if err != nil {
			t.Fatal(err)
		}
		return a.executeOne(t.Context(), provider.ToolCall{Name: "exec_command", Arguments: string(raw)})
	}
	if out := run(".", "Expand-Archive demo.zip work"); out.errMsg != "" {
		t.Fatal(out.errMsg)
	}
	path := filepath.Join(root, "work", "note.txt")
	check := func(want string) {
		t.Helper()
		if data, err := os.ReadFile(path); err != nil || string(data) != want {
			t.Fatalf("wanted %q; got %q, %v", want, data, err)
		}
	}
	check("first")
	if err := os.WriteFile(path, []byte("edited"), 0600); err != nil {
		t.Fatal(err)
	}
	if out := run(root, `Expand-Archive -LiteralPath '.\demo.zip' -DestinationPath 'work' -Force`); !out.blocked || !strings.Contains(out.output, "archive") {
		t.Fatalf("replay was not blocked: %+v", out)
	}
	check("edited")
}
