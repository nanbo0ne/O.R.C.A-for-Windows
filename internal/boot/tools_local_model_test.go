package boot

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
)

// Unlike TestRuntimeTwoSyntheticArchives, no provider turns or translations
// are supplied to the agent. Never fall back to the configured app provider.
func TestRuntimeTwoSyntheticArchivesLocalModel(t *testing.T) {
	if strings.TrimSpace(os.Getenv("ORCA_QA_MODEL_URL")) == "" || strings.TrimSpace(os.Getenv("ORCA_QA_MODEL_NAME")) == "" {
		t.Skip("set both ORCA_QA_MODEL_URL and ORCA_QA_MODEL_NAME to opt in")
	}
	if runtime.GOOS != "windows" {
		t.Skip("requires Windows PowerShell")
	}
	p, closeModel, err := testutil.LocalModel()
	if err != nil {
		t.Fatal(err)
	}
	defer closeModel()
	runArchiveQA(t, p)
}

const archiveQACommand = "Expand-Archive -LiteralPath 'sample0.zip' -DestinationPath 'out0' -ErrorAction Stop\n" +
	"Expand-Archive -LiteralPath 'sample1.zip' -DestinationPath 'out1' -ErrorAction Stop"

type archiveQAExec struct {
	tool.Tool
	started atomic.Bool
}

func (*archiveQAExec) Description() string {
	return "Run the one allowed two-line Windows PowerShell extraction command once. Supply only command, exactly as listed."
}

func (*archiveQAExec) Schema() json.RawMessage {
	command, _ := json.Marshal(archiveQACommand)
	return json.RawMessage(`{"type":"object","additionalProperties":false,"required":["command"],"properties":{"command":{"type":"string","enum":[` + string(command) + `]}}}`)
}

func (x *archiveQAExec) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	args := archiveQAFields(raw, "command")
	if archiveQAString(args["command"]) != archiveQACommand || !x.started.CompareAndSwap(false, true) {
		return "", errors.New("expected the exact one-time extraction command")
	}
	// Never forward any part of the provider's arguments to the shell.
	fixed, _ := json.Marshal(map[string]any{
		"command": archiveQACommand, "shell": "powershell", "timeout_ms": 45000, "yield_time_ms": 60000,
	})
	out, err := x.Tool.Execute(ctx, fixed)
	var receipt struct {
		Shell    string `json:"shell"`
		Status   string `json:"status"`
		ExitCode *int   `json:"exit_code"`
	}
	if err != nil || json.Unmarshal([]byte(out), &receipt) != nil || receipt.Shell != "powershell" ||
		receipt.Status != "completed" || receipt.ExitCode == nil || *receipt.ExitCode != 0 {
		return "", errors.New("PowerShell extraction did not complete successfully")
	}
	safe, _ := json.Marshal(receipt)
	return string(safe), nil
}

// Match exact keys, including case, and reject duplicate keys before either
// encoding/json's struct decoding or workflow's path resolution can run.
func archiveQAFields(raw json.RawMessage, allowed ...string) map[string]json.RawMessage {
	if len(raw) > 4096 || !json.Valid(raw) {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, _ := d.Token(); tok != json.Delim('{') {
		return nil
	}
	fields := make(map[string]json.RawMessage)
	for d.More() {
		tok, _ := d.Token()
		key, _ := tok.(string)
		var v json.RawMessage
		if !slices.Contains(allowed, key) || fields[key] != nil || d.Decode(&v) != nil || string(v) == "null" {
			return nil
		}
		fields[key] = v
	}
	return fields
}

func archiveQAString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

type archiveQASample struct {
	zip, source, target string
	word, want          string
	original            []byte
}

type archiveQA struct {
	provider.Provider
	root    string
	samples []archiveQASample

	mu       sync.Mutex
	requests int
	calls    map[string]int
	observed map[string]bool
	probes   int
	failure  string
}

var archiveQAText = regexp.MustCompile(`^\p{Han}{2}$`)

func (q *archiveQA) fileAllowed(name string, raw json.RawMessage, child bool) bool {
	args := archiveQAFields(raw, "path", "content")
	path := archiveQAString(args["path"])
	for _, s := range q.samples {
		src, dst := s.source, s.target
		if child {
			// Only workflow itself converts a pre-approved literal to absolute.
			src, dst = filepath.Join(q.root, src), filepath.Join(q.root, dst)
		}
		switch name {
		case "read_file":
			if len(args) == 1 && (path == src || path == dst) {
				return true
			}
		case "write_file":
			if path == dst && archiveQAText.MatchString(archiveQAString(args["content"])) {
				return q.observed[q.samples[0].word] && q.observed[q.samples[1].word]
			}
		}
	}
	return false
}

// The real workflow requires concrete builtins. Gate the whole plan BEFORE
// parsing any paths, then independently gate every dispatched child.
func (q *archiveQA) Check(ctx context.Context, name string, raw json.RawMessage, _ bool) (bool, string, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	_, _, _, child := agent.CallContext(ctx)
	const denied = "outside the synthetic archive tool policy"
	switch name {
	case "exec_command":
		return !child && archiveQAString(archiveQAFields(raw, "command")["command"]) == archiveQACommand, denied, nil
	case "read_file", "write_file":
		return q.fileAllowed(name, raw, child), denied, nil
	case "workflow":
		plan := archiveQAFields(raw, "id", "steps", "return")
		var steps []json.RawMessage
		if child || json.Unmarshal(plan["steps"], &steps) != nil || len(steps) == 0 || len(steps) > 4 {
			return false, denied, nil
		}
		for _, step := range steps {
			fields := archiveQAFields(step, "id", "tool", "args")
			if !q.fileAllowed(archiveQAString(fields["tool"]), fields["args"], false) {
				return false, denied, nil
			}
		}
		return true, "", nil
	}
	return false, denied, nil
}

func (q *archiveQA) Emit(e event.Event) {
	if e.Kind != event.ToolResult {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.failure != "" {
		return
	}
	if _, ok := q.calls[e.Tool.Name]; !ok {
		q.failure = "model requested an unregistered tool"
		return
	}
	switch {
	case strings.HasPrefix(e.Tool.Err, "blocked"):
		q.failure = e.Tool.Name + " blocked by synthetic tool policy"
	case e.Tool.Err != "":
		q.failure = e.Tool.Name + " failed"
	case e.Tool.Truncated:
		q.failure = e.Tool.Name + " result truncated"
	case e.Tool.Name == "read_file" && e.Tool.ParentID != "" && e.Tool.Output == "workflow output fingerprint checked":
		q.probes++
	default:
		q.calls[e.Tool.Name]++
	}
}

func (q *archiveQA) checkResult(t *testing.T, err error) {
	t.Helper()
	t.Logf("provider_requests=%d successful_tool_calls=%v workflow_fingerprint_checks=%d", q.requests, q.calls, q.probes)
	if q.failure != "" {
		t.Fatal(q.failure)
	}
	if err != nil {
		// Do not log model output, endpoint details or HTTP response bodies.
		t.Fatalf("synthetic agent run failed (%T, timeout=%t)", err, errors.Is(err, context.DeadlineExceeded))
	}
	if q.calls["exec_command"] != 1 || q.calls["read_file"] < 4 || q.calls["write_file"] != 2 {
		t.Fatal("expected one extraction, both source reads, two writes and both delivery reads")
	}
	for _, s := range q.samples {
		if !q.observed[s.word] || !q.observed[s.want] {
			t.Errorf("missing source or translation readback for %s", s.zip)
		}
		for path, want := range map[string][]byte{s.zip: s.original, s.source: []byte(s.word), s.target: []byte(s.want)} {
			data, err := os.ReadFile(filepath.Join(q.root, path))
			if err != nil || !bytes.Equal(data, want) {
				t.Errorf("missing or unexpected contents: %s", path)
			}
		}
	}
	if !t.Failed() {
		t.Log("verified_sources=2 verified_deliveries=2 unchanged_archives=2")
	}
}

// Narrow the advertised schemas without replacing workflow's builtins. Do
// not send temporary absolute paths or diagnostics to the model. Only actual
// tool messages delivered on a later request count, never assistant text or
// workflow's internal fingerprint checks.
func (q *archiveQA) Stream(ctx context.Context, req provider.Request) (<-chan provider.Chunk, error) {
	q.mu.Lock()
	if q.failure != "" {
		q.mu.Unlock()
		return nil, errors.New(q.failure)
	}
	req.Tools = slices.Clone(req.Tools)
	for i := range req.Tools {
		s := &req.Tools[i]
		switch s.Name {
		case "exec_command":
			// The registered wrapper already has the single-command schema.
		case "read_file":
			s.Description = "Read one extracted source or delivered translation."
			s.Parameters = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["path"],"properties":{"path":{"type":"string","enum":["out0/sample.txt","out1/sample.txt","out0/zh.txt","out1/zh.txt"]}}}`)
		case "write_file":
			s.Description = "Write exactly two Chinese characters, only after receiving both source texts."
			s.Parameters = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["path","content"],"properties":{"path":{"type":"string","enum":["out0/zh.txt","out1/zh.txt"]},"content":{"type":"string","minLength":2,"maxLength":2}}}`)
		case "workflow":
			s.Description = "Optional batch of 1-4 literal read_file or write_file calls. Use a new id per batch. List all read step ids in return. No references or substitutions."
			s.Parameters = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["id","steps","return"],"properties":{
				"id":{"type":"string"},"steps":{"type":"array","minItems":1,"maxItems":4,"items":{"type":"object","additionalProperties":false,"required":["id","tool","args"],"properties":{
				"id":{"type":"string"},"tool":{"type":"string","enum":["read_file","write_file"]},"args":{"type":"object","description":"Same literal arguments as the corresponding file tool."}}}},
				"return":{"type":"array","items":{"type":"string"}}}}`)
		default:
			q.mu.Unlock()
			return nil, errors.New("unexpected tool in isolated registry")
		}
	}
	req.Messages = slices.Clone(req.Messages)
	redact := strings.NewReplacer(strings.ReplaceAll(q.root, `\`, `\\`), ".", q.root, ".", filepath.ToSlash(q.root), ".")
	for i := range req.Messages {
		m := &req.Messages[i]
		if m.Role != provider.RoleTool {
			continue
		}
		m.Content = redact.Replace(m.Content)
		for _, s := range q.samples {
			for _, value := range []string{s.word, s.want} {
				if strings.Contains(m.Content, "1→"+value) {
					q.observed[value] = true
				}
			}
		}
	}
	q.requests++
	q.mu.Unlock()
	return q.Provider.Stream(ctx, req)
}

func runArchiveQA(t *testing.T, p provider.Provider) {
	t.Helper()
	root, home := t.TempDir(), t.TempDir()
	t.Chdir(root)
	win := os.Getenv("SystemRoot")
	if !filepath.IsAbs(win) || len(filepath.VolumeName(win)) != 2 {
		t.Fatal("expected a local Windows system root")
	}
	ps := filepath.Join(win, "System32", "WindowsPowerShell", "v1.0")
	t.Setenv("PATH", ps)
	env := []string{"SystemRoot=" + win, "WINDIR=" + win, "PATH=" + ps,
		"PSModulePath=" + filepath.Join(ps, "Modules"), "PSModuleAnalysisCachePath=" + filepath.Join(home, "module-cache")}
	for _, k := range []string{"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "XDG_CONFIG_HOME", "TEMP", "TMP"} {
		t.Setenv(k, home)
		env = append(env, k+"="+home)
	}
	q := &archiveQA{Provider: p, root: root, calls: map[string]int{"exec_command": 0, "read_file": 0, "write_file": 0, "workflow": 0}, observed: make(map[string]bool)}
	words := []struct{ word, want string }{{"red", "红色"}, {"blue", "蓝色"}}
	rand.Shuffle(len(words), func(i, j int) { words[i], words[j] = words[j], words[i] })
	for i, pair := range words {
		s := archiveQASample{zip: fmt.Sprintf("sample%d.zip", i), source: fmt.Sprintf("out%d/sample.txt", i),
			target: fmt.Sprintf("out%d/zh.txt", i), word: pair.word, want: pair.want}
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		f, err := z.Create("sample.txt")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(s.word)); err != nil {
			t.Fatal(err)
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		s.original = buf.Bytes()
		if err := os.WriteFile(filepath.Join(root, s.zip), s.original, 0600); err != nil {
			t.Fatal(err)
		}
		q.samples = append(q.samples, s)
	}

	ws := builtin.Workspace{Dir: root, WriteRoots: []string{root}, BashTimeout: 45 * time.Second}
	reg := tool.NewRegistry()
	for _, file := range ws.Tools("read_file", "write_file") {
		reg.Add(file)
	}
	reg.Add(agent.NewWorkflowTool(reg, t.TempDir(), root))
	commands := builtin.NewCommandSessions(ws, env)
	defer commands.Close()
	for _, cmd := range commands.Tools(agent.ParentSession) {
		if cmd.Name() == "exec_command" {
			reg.Add(&archiveQAExec{Tool: cmd})
		}
	}
	if reg.Len() != len(q.calls) {
		t.Fatal("missing synthetic tools")
	}
	const system = "仅处理两个临时合成样本。自行选择工具，可单独调用文件工具或使用 workflow 批处理。只用规定的相对路径。PowerShell 仅允许一次 exec_command，参数只有 command，值必须逐字使用以下两行（中间一个换行，末尾无换行）：\n"
	const task = "将 sample0.zip 和 sample1.zip 分别解压到 out0 和 out1。先实际读取两个目录中的 sample.txt，收到两份英文原文后，按各自含义翻译成简体中文。每个目录分别交付 zh.txt，只含标准的两个汉字颜色名，不加标点或换行。再实际读回两份 zh.txt 核对，最后简短报告交付路径。"
	a := agent.New(q, reg, agent.NewSession(system+archiveQACommand), agent.Options{Gate: q, MaxSteps: 14}, q)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	q.checkResult(t, a.Run(agent.WithParentSession(ctx, "synthetic-archive-qa"), task))
}
