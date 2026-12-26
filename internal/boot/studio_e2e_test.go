//go:build windows

package boot

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
)

// Boot merges the process environment into command sessions. Start the same
// test binary with an allowlist, before config migration or shell discovery.
func TestStudioOfflineAgentLoop(t *testing.T) {
	if os.Getenv("ORCA_STUDIO_E2E_CHILD") == "1" {
		runStudioOffline(t)
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	win := os.Getenv("SystemRoot")
	if !filepath.IsAbs(win) || len(filepath.VolumeName(win)) != 2 {
		t.Fatal("expected a local Windows installation")
	}
	ps := filepath.Join(win, "System32", "WindowsPowerShell", "v1.0")
	if _, err := os.Stat(filepath.Join(ps, "powershell.exe")); os.IsNotExist(err) {
		t.Skip("requires Windows PowerShell")
	}
	home := t.TempDir()
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^"+t.Name()+"$", "-test.v", "-test.timeout=100s")
	cmd.Dir = home
	cmd.Env = []string{
		"ORCA_STUDIO_E2E_CHILD=1", "SystemRoot=" + win, "WINDIR=" + win, "PATH=" + ps,
		"PSModulePath=" + filepath.Join(ps, "Modules"), "PSModuleAnalysisCachePath=" + filepath.Join(home, "ps-cache"),
		"TEMP=" + home, "TMP=" + home, "HOME=" + home, "USERPROFILE=" + home,
		"APPDATA=" + home, "LOCALAPPDATA=" + home,
	}
	out, err := cmd.CombinedOutput()
	if err != nil || !bytes.Contains(out, []byte("studio verified:")) {
		t.Fatalf("isolated test: %v\n%s", err, out)
	}
	t.Logf("%s", out)
}

func studioZip(t *testing.T, name, body string) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	f, err := z.Create("note.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(f, body); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

const studioExtract = "Expand-Archive -LiteralPath 'one input.zip' -DestinationPath 'out1' -ErrorAction Stop\n" +
	"Expand-Archive -LiteralPath 'two input.zip' -DestinationPath 'out2' -ErrorAction Stop"
const studioManifest = "out1/note.txt: ALPHA-OK\nout2/note.txt: BRAVO\n"
const studioTask = "Extract both ZIPs separately, update ALPHA, check the report and deliver manifest.txt."

type studioCall struct {
	id, name string
	args     map[string]any
	want     string
}

type studioWire struct {
	t     *testing.T
	calls []studioCall
	mu    sync.Mutex
	n     int
}

type studioRequest struct {
	Model    string
	Stream   bool
	Messages []struct {
		Role, Content string
		CallID        string `json:"tool_call_id"`
		Calls         []struct {
			ID       string
			Function struct{ Name, Arguments string }
		} `json:"tool_calls"`
	}
	Tools []struct {
		Type     string
		Function struct {
			Name       string
			Parameters struct {
				Type       string
				Required   []string
				Properties map[string]struct{ Type string }
			}
		}
	}
}

func (req *studioRequest) advertises(call studioCall) bool {
	found := false
	for _, def := range req.Tools {
		if def.Function.Name != call.name {
			continue
		}
		p := def.Function.Parameters
		if found || def.Type != "function" || p.Type != "object" || len(p.Required) == 0 {
			return false
		}
		for _, key := range p.Required {
			if _, ok := call.args[key]; !ok {
				return false
			}
		}
		for key, v := range call.args {
			want := "string"
			switch v.(type) {
			case int:
				want = "integer"
			case bool:
				want = "boolean"
			}
			if p.Properties[key].Type != want {
				return false
			}
		}
		found = true
	}
	return found
}

func (s *studioWire) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fail := func(reason string) {
		s.t.Errorf("request %d: %s", s.n+1, reason)
		http.Error(w, reason, http.StatusBadRequest)
	}
	var req studioRequest
	if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" ||
		json.NewDecoder(r.Body).Decode(&req) != nil || !req.Stream || req.Model != "studio-test" || s.n > len(s.calls) {
		fail("unexpected OpenAI request")
		return
	}
	if s.n == 0 {
		last := len(req.Messages) - 1
		if last < 0 || req.Messages[last].Role != "user" || !strings.Contains(req.Messages[last].Content, studioTask) {
			fail("missing synthetic task")
			return
		}
	} else {
		prev := s.calls[s.n-1]
		raw, _ := json.Marshal(prev.args)
		msg := req.Messages
		j := len(msg) - 1
		for j >= 0 && msg[j].Role != "tool" {
			j--
		}
		if j < 1 || msg[j].CallID != prev.id || msg[j-1].Role != "assistant" || len(msg[j-1].Calls) != 1 ||
			msg[j-1].Calls[0].ID != prev.id || msg[j-1].Calls[0].Function.Name != prev.name {
			fail(prev.id + ": broken assistant/tool pairing")
			return
		}
		if msg[j-1].Calls[0].Function.Arguments != string(raw) {
			fail(prev.id + ": streamed arguments changed")
			return
		}
		if !strings.Contains(msg[j].Content, prev.want) {
			fail(prev.id + ": unexpected tool output")
			return
		}
		// Real opaque handle and byte cursor, never a fixture-side lookup.
		switch prev.id {
		case "report", "drain":
			var result struct {
				Session string `json:"session_id"`
				Status  string
				Archive struct{ Ref string }
			}
			if json.Unmarshal([]byte(msg[j].Content), &result) != nil || result.Session == "" || strings.Contains(msg[j].Content, "first-A") {
				fail("invalid command preview")
				return
			}
			if prev.id == "report" && result.Status == "running" {
				args := map[string]any{"session_id": result.Session, "wait": true}
				s.calls = slices.Insert(s.calls, s.n, studioCall{"drain", "job_output", args, `"exit_code":0`})
				break
			}
			if result.Status != "completed" || result.Archive.Ref == "" || (prev.id == "drain" && result.Session != prev.args["session_id"]) {
				fail("expected an archived preview")
				return
			}
			s.calls[s.n].args["ref"] = result.Archive.Ref
		case "search", "page":
			var page struct {
				Ref, Text string
				Offset    int
				Next      int `json:"next_offset"`
			}
			if json.Unmarshal([]byte(msg[j].Content), &page) != nil || page.Ref != prev.args["ref"] || page.Text != prev.want ||
				page.Offset <= 1024 || page.Next != page.Offset+len(page.Text) || (prev.id == "page" && page.Offset != prev.args["offset"]) {
				fail("invalid search cursor")
				return
			}
			if prev.id == "search" {
				s.calls[s.n].args["ref"], s.calls[s.n].args["offset"] = page.Ref, page.Next
			}
		}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	if s.n == len(s.calls) {
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":"manifest verified"},"finish_reason":"stop"}]}`+"\n\n")
	} else {
		c := s.calls[s.n]
		if !req.advertises(c) {
			fail("missing or incompatible schema: " + c.name)
			return
		}
		raw, _ := json.Marshal(c.args)
		first, _ := json.Marshal(string(raw[:len(raw)/2]))
		last, _ := json.Marshal(string(raw[len(raw)/2:]))
		fmt.Fprintf(w, `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":%q,"type":"function","function":{"name":%q,"arguments":%s}}]}}]}`+"\n\n", c.id, c.name, first)
		w.(http.Flusher).Flush()
		fmt.Fprintf(w, `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":%s}}]},"finish_reason":"tool_calls"}]}`+"\n\n", last)
	}
	s.n++
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func runStudioOffline(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	want := map[string][]byte{
		"one input.zip": studioZip(t, "one input.zip", "keep\r\nALPHA\r\nend\r\n"),
		"two input.zip": studioZip(t, "two input.zip", "BRAVO\n"),
		"out1/note.txt": []byte("keep\r\nALPHA-OK\r\nend\r\n"),
		"out2/note.txt": []byte("BRAVO\n"),
		"manifest.txt":  []byte(studioManifest),
	}
	type args = map[string]any
	command := func(script string) args {
		return args{"command": script, "shell": "powershell", "workdir": ".", "yield_time_ms": 60000, "timeout_ms": 45000}
	}
	// The hidden marker cannot be recovered from the command's head/tail preview.
	const report = "[Console]::Write(('x' * 40000) + 'first-A|next-B!!' + ('z' * 2048))"
	calls := []studioCall{
		{"extract", "exec_command", command(studioExtract), `"exit_code":0`},
		{"first", "read_file", args{"path": "out1/note.txt"}, "ALPHA"},
		{"second", "read_file", args{"path": "out2/note.txt"}, "BRAVO"},
		{"change", "edit_file", args{"path": "out1/note.txt", "old_string": "ALPHA", "new_string": "ALPHA-OK"}, "edited "},
		{"replay", "exec_command", command(studioExtract), "blocked: [loop guard]"},
		{"find", "grep", args{"path": "out1", "pattern": "ALPHA-OK"}, "note.txt:2:ALPHA-OK"},
		{"report", "exec_command", command(report), `"session_id":`},
		{"search", "read_tool_result", args{"search": "first-A", "limit": 8}, "first-A|"},
		{"page", "read_tool_result", args{"limit": 8}, "next-B!!"},
		{"denied", "write_file", args{"path": "denied.txt", "content": "never"}, "blocked:"},
		{"deliver", "write_file", args{"path": "manifest.txt", "content": studioManifest}, "wrote "},
		{"verify", "read_file", args{"path": "manifest.txt"}, "out2/note.txt: BRAVO"},
	}
	wire := &studioWire{t: t, calls: calls}
	srv := httptest.NewServer(wire)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 85*time.Second)
	defer cancel()
	var ctrl *control.Controller
	results := make(map[string]int)
	var answer string
	approved, denied := 0, 0
	sink := event.FuncSink(func(e event.Event) {
		switch e.Kind {
		case event.AnswerCommitted:
			answer = e.Text
		case event.ApprovalRequest:
			a := e.Approval
			var allow bool
			switch a.Tool {
			case "exec_command":
				var cmd struct{ Shell, Workdir, Command string }
				allow = json.Unmarshal([]byte(a.Subject), &cmd) == nil && cmd.Shell == "powershell" && cmd.Workdir == root &&
					(cmd.Command == studioExtract || cmd.Command == report)
			case "edit_file", "write_file":
				path, err := filepath.Abs(a.Subject)
				allow = err == nil && (a.Tool == "edit_file" && path == filepath.Join(root, "out1", "note.txt") ||
					a.Tool == "write_file" && path == filepath.Join(root, "manifest.txt"))
			}
			if allow {
				approved++
			} else {
				denied++
			}
			ctrl.Approve(a.ID, allow, false, false)
		case event.ToolResult:
			results[e.Tool.ID]++
			wantErr := map[string]string{"replay": "blocked by loop guard", "denied": "blocked by permission policy"}
			if e.Tool.Err != wantErr[e.Tool.ID] {
				t.Errorf("unexpected tool status for %s: %s", e.Tool.ID, e.Tool.Err)
			}
		}
	})
	var err error
	ctrl, err = Build(ctx, Options{
		WorkspaceRoot: root, SessionDir: t.TempDir(), RuntimeProfile: RuntimeProfileCoding,
		Model: "studio-offline", MaxSteps: len(calls) + 2, Sink: sink, Stderr: io.Discard,
		PrepareRuntimeProviders: func(_ context.Context, cfg *config.Config, _ string) ([]config.ProviderEntry, error) {
			cfg.Providers = nil // No fallback to a built-in endpoint.
			cfg.Network.ProxyMode = "off"
			cfg.Codegraph.Enabled = false
			cfg.Tools.Search.Engine = "native"
			cfg.Permissions.Ask = []string{"exec_command", "write_file", "edit_file"}
			return []config.ProviderEntry{{Name: "studio-offline", Kind: "openai", Model: "studio-test", BaseURL: srv.URL + "/v1", ContextWindow: 131072}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ctrl.Close()
	ctrl.EnableInteractiveApproval()
	if err := ctrl.Run(ctx, studioTask); err != nil {
		t.Fatal(err)
	}
	srv.Close()
	if answer != "manifest verified" {
		t.Error("final assistant answer was not committed")
	}
	calls = wire.calls
	if wire.n != len(calls)+1 || approved != 4 || denied != 1 || len(results) != len(calls) {
		t.Errorf("requests=%d approved=%d denied=%d results=%v", wire.n, approved, denied, results)
	}
	for _, c := range calls {
		if results[c.id] != 1 {
			t.Errorf("%s: got %d results, want exactly one", c.id, results[c.id])
		}
	}
	for path, expected := range want {
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, expected) {
			t.Errorf("incorrect file %s: %v", path, err)
		}
	}
	if _, err := os.Stat("denied.txt"); !os.IsNotExist(err) {
		t.Error("denied write was not prevented")
	}
	if !t.Failed() {
		t.Logf("studio verified: requests=%d tools=%d approved=%d denied=%d", wire.n, len(results), approved, denied)
	}
}
