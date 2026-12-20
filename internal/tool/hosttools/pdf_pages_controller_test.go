package hosttools_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/hosttools"
)

// Exercise Controller.withTaskImages through the normal headless turn. Only
// providers are scripted; host file checks, snapshots and accounting are real.
func TestPDFPagesHostResolver(t *testing.T) {
	home := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "APPDATA", "LOCALAPPDATA"} {
		t.Setenv(key, home)
	}
	for _, tc := range []struct {
		name    string
		policy  permission.Policy
		vision  string
		success bool
	}{
		{"image", permission.New("allow", nil, nil, nil), "on", true},
		{"pdf", permission.New("allow", nil, nil, nil), "on", true},
		{"export denied", permission.New("allow", nil, nil, []string{"image_send(synthetic/vision)"}), "on", false},
		{"headless ask", permission.New("allow", nil, []string{"image_send"}, nil), "on", false},
		{"workspace read denied", permission.New("allow", nil, nil, []string{"read_file(frame.png)"}), "on", false},
		{"disabled host", permission.New("allow", nil, nil, nil), "off", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			img := image.NewRGBA(image.Rect(0, 0, 1, 1))
			img.SetRGBA(0, 0, color.RGBA{G: 222, A: 255})
			var buf bytes.Buffer
			if err := png.Encode(&buf, img); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "frame.png"), buf.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}
			call := provider.ToolCall{ID: "call-media", Name: "view_image", Arguments: `{"path":"frame.png"}`}
			if tc.name == "pdf" {
				if err := os.WriteFile(filepath.Join(root, "scan.pdf"), hosttools.SyntheticPagesPDF(), 0600); err != nil {
					t.Fatal(err)
				}
				call.Name = "read_pdf"
				call.Arguments = `{"path":"scan.pdf","page":3,"mode":"vision"}`
			}
			reg := tool.NewRegistry()
			// An unrecovered tool failure triggers the parent's readiness check.
			main := testutil.NewMock("text", testutil.Turn{ToolCalls: []provider.ToolCall{call}}, testutil.Turn{Text: "result reported"}, testutil.Turn{Text: "inspection was blocked"})
			child := testutil.NewMock("vision", testutil.Turn{Text: "synthetic analysis", Usage: &provider.Usage{PromptTokens: 5, CompletionTokens: 3, TotalTokens: 8}})
			gate := permission.NewGate(tc.policy, nil)
			task := agent.NewTaskTool(child, nil, reg, 1, 4096, 0, 0, 0, 0, "", "", gate, "", "", nil).
				WithTranscripts(nil, root, "synthetic/vision", "").
				WithVision("on", func(string) string { return "supported" }, nil)
			view := agent.NewViewImageTool(task)
			reg.Add(view)
			reg.Add(hosttools.NewReadPDFTool(root, gate, view))
			sess := agent.NewSession("synthetic-only")
			runner := agent.New(main, reg, sess, agent.Options{MaxSteps: 3, Gate: gate}, nil)
			controller := control.New(control.Options{Runner: runner, WorkspaceRoot: root, Policy: tc.policy, VisionMode: tc.vision})
			defer controller.Close()
			if err := controller.Run(context.Background(), "fixture request"); err != nil {
				t.Fatal(err)
			}
			var result string
			for _, m := range sess.Snapshot() {
				if m.Role == provider.RoleTool {
					result = m.Content
				}
				if len(m.Images) > 0 || strings.Contains(m.Content, "iVBOR") {
					t.Fatal("image leaked to parent conversation")
				}
			}
			if tc.name == "pdf" && strings.Contains(result, "requires Poppler") {
				t.Skip(result)
			}
			if result == "" || strings.Contains(result, "synthetic analysis") != tc.success || (len(child.Requests()) == 1) != tc.success {
				t.Fatalf("result=%q, child requests=%d", result, len(child.Requests()))
			}
			files, err := os.ReadDir(filepath.Join(root, ".orca", "attachments"))
			if !tc.success {
				if len(files) > 0 || len(child.Requests()) != 0 {
					t.Fatal("blocked transfer produced a snapshot or request")
				}
				return
			}
			if err != nil || len(files) != 1 {
				t.Fatalf("snapshots=%d err=%v", len(files), err)
			}
			raw, err := os.ReadFile(filepath.Join(root, ".orca", "attachments", files[0].Name()))
			if err != nil {
				t.Fatal(err)
			}
			msg := child.Requests()[0].Messages[1]
			if len(msg.Images) != 1 || msg.Images[0].Data != base64.StdEncoding.EncodeToString(raw) || strings.Contains(msg.Content, "fixture request") {
				t.Fatal("vision request does not match approved snapshot or contains parent context")
			}
			if tc.name == "image" && !bytes.Equal(raw, buf.Bytes()) {
				t.Fatal("workspace pixels changed")
			}
			if stats := sess.UsageStats(); stats.TotalTokens != 8 || stats.RequestCount != 3 || stats.ToolCount != 1 {
				t.Fatalf("lost or double-counted usage: %+v", stats)
			}
		})
	}
}

// Both tools must spend the same resolver budget, including in-memory pages.
type pageBudgetRun func(context.Context, string) error

func (f pageBudgetRun) Run(ctx context.Context, input string) error { return f(ctx, input) }

func TestPDFPagesShareTaskTurnBudget(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "XDG_CONFIG_HOME"} {
		t.Setenv(key, home)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "frame.png"), buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	child := testutil.NewMock("vision", testutil.Turn{Text: "image"}, testutil.Turn{Text: "pages"})
	policy := permission.New("allow", nil, nil, nil)
	gate := permission.NewGate(policy, nil)
	task := agent.NewTaskTool(child, nil, tool.NewRegistry(), 1, 4096, 0, 0, 0, 0, "", "", gate, "", "", nil).
		WithTranscripts(nil, root, "synthetic/vision", "").
		WithVision("on", func(string) string { return "supported" }, nil)
	view := agent.NewViewImageTool(task)
	args := []byte(`{"path":"frame.png"}`)
	var expired context.Context
	runner := pageBudgetRun(func(ctx context.Context, _ string) error {
		expired = context.WithoutCancel(ctx)
		if _, err := view.Execute(ctx, args); err != nil {
			return err
		}
		pngs := make([][]byte, 7)
		for i := range pngs {
			pngs[i] = buf.Bytes()
		}
		if _, err := view.InspectPDFPages(ctx, "synthetic.pdf", []int{1, 2, 3, 4, 5, 6, 7}, pngs, ""); err != nil {
			return err
		}
		if _, err := view.Execute(ctx, args); err == nil || !strings.Contains(err.Error(), "budget") {
			t.Fatalf("ninth image not refused: %v", err)
		}
		return nil
	})
	controller := control.New(control.Options{Runner: runner, WorkspaceRoot: root, Policy: policy, VisionMode: "on"})
	defer controller.Close()
	if err := controller.Run(context.Background(), "synthetic budget test"); err != nil {
		t.Fatal(err)
	}
	if _, err := view.Execute(expired, args); err == nil {
		t.Fatal("expired turn reused")
	}
	reqs := child.Requests()
	if len(reqs) != 2 || len(reqs[1].Messages[1].Images) != 7 || reqs[0].ParentTaskID != reqs[1].ParentTaskID {
		t.Fatal("shared turn budget is not enforced")
	}
}
