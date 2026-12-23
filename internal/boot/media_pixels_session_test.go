package boot

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/modelmeta"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool/builtin"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

// Exercise boot registration, controller snapshot permissions and the actual
// agent loop. Only the provider is scripted; no server or transport is needed.
func TestBootViewImagePixelSession(t *testing.T) {
	isolateConfigHome(t)
	const model, prompt, label = "fixture/vision", "TEXT-ONLY-37", "PIXEL-84"
	entry := config.ProviderEntry{Name: "fixture", Kind: "openai", BaseURL: "https://fixture.invalid/v1", Model: "vision", Keyless: true}
	cfg := &config.Config{DefaultModel: model, Providers: []config.ProviderEntry{entry}}
	cfg.Tools.Enabled = []string{"read_file", "view_image"}
	if err := modelmeta.Load("").Put(modelmeta.Metadata{Key: modelmeta.Key(&entry), ModelRef: model, Vision: modelmeta.CapabilitySupported}); err != nil {
		t.Fatal(err)
	}

	im := image.NewRGBA(image.Rect(0, 0, 72, 20))
	draw.Draw(im, im.Bounds(), image.NewUniform(color.RGBA{R: 218, G: 48, A: 255}), image.Point{}, draw.Src)
	draw.Draw(im, image.Rect(36, 0, 72, 20), image.NewUniform(color.RGBA{G: 99, B: 231, A: 255}), image.Point{}, draw.Src)
	d := font.Drawer{Dst: im, Src: image.White, Face: basicfont.Face7x13, Dot: fixed.P(5, 14)}
	d.DrawString(label)
	var buf bytes.Buffer
	if err := png.Encode(&buf, im); err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(buf.Bytes())
	inspect := func(path string) testutil.Turn {
		args, _ := json.Marshal(map[string]string{"path": path})
		return testutil.Turn{ToolCalls: []provider.ToolCall{{ID: "inspect", Name: "view_image", Arguments: string(args)}}}
	}
	done := testutil.Turn{Text: "fixture answer"}
	for _, mode := range []string{"approved", "denied"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			t.Chdir(root)
			if err := os.WriteFile(filepath.Join(root, "card.png"), buf.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}
			var deny []string
			if mode == "denied" {
				deny = []string{"image_send"}
			}
			policy := permission.New("allow", nil, nil, deny)
			gate := permission.NewGate(policy, nil)
			mock := testutil.NewMock(entry.Name, inspect("card.png"), done, done)
			ws := builtin.Workspace{Dir: root}
			reg := tool.NewRegistry()
			for _, reader := range ws.Tools("read_file") {
				reg.Add(reader)
			}
			task := agent.NewTaskTool(mock, nil, reg, 1, 0, 0, 0, 0, 0, "", "", gate, "", "", nil).
				WithTranscripts(nil, root, model, "").WithProviderEndpoint(entry.BaseURL).WithVision("auto", nil, nil)
			rt := installSessionTools(reg, cfg, ws, "", true, nil, task, gate)
			defer rt.Close()
			a := agent.New(mock, reg, agent.NewSession(""), agent.Options{RuntimeTools: rt, Gate: gate, ProviderEndpoint: entry.BaseURL, MaxSteps: 4}, nil)
			ctrl := control.New(control.Options{Runner: a, Executor: a, WorkspaceRoot: root, Policy: policy, VisionMode: "auto"})
			defer ctrl.Close()
			if err := ctrl.Run(t.Context(), prompt); err != nil {
				t.Fatal(err)
			}
			reqs := mock.Requests()
			if len(reqs) < 2 || len(reqs[1].Messages) < 2 {
				t.Fatal("missing follow-up request")
			}
			msgs := reqs[1].Messages
			last := msgs[len(msgs)-1]
			if mode == "approved" {
				result := msgs[len(msgs)-2]
				if len(reqs) != 2 || result.Role != provider.RoleTool || result.ToolCallID != "inspect" ||
					last.Role != provider.RoleUser || len(last.Images) != 1 || last.Images[0].MediaType != "image/png" {
					t.Fatal("expected one direct image after the matching text tool result")
				}
				raw, err := base64.StdEncoding.DecodeString(last.Images[0].Data)
				if err != nil || !bytes.Equal(raw, buf.Bytes()) {
					t.Fatal("provider did not receive the exact authorized PNG")
				}
				got, err := png.Decode(bytes.NewReader(raw))
				if err != nil || got.Bounds() != im.Bounds() {
					t.Fatal("invalid image or dimensions")
				}
				for y := range im.Bounds().Dy() {
					for x := range im.Bounds().Dx() {
						if color.RGBAModel.Convert(got.At(x, y)) != im.RGBAAt(x, y) {
							t.Fatalf("pixel mismatch at %d,%d", x, y)
						}
					}
				}
			} else if last.Role != provider.RoleTool || !strings.Contains(last.Content, "image_send denied") {
				t.Fatal("expected a real image_send refusal")
			}
			firstID := ctrl.SessionIdentity()
			mock.SetScript(done)
			if err := ctrl.Run(t.Context(), "same session, next turn"); err != nil {
				t.Fatal(err)
			}
			for _, m := range a.Session().Snapshot() {
				if len(m.Images) != 0 || strings.Contains(m.Content, encoded) {
					t.Fatal("one-shot image persisted in the synthetic session")
				}
			}
			if err := ctrl.NewSession(); err != nil {
				t.Fatal(err)
			}
			if firstID == "" || ctrl.SessionIdentity() == firstID {
				t.Fatal("session did not rotate")
			}
			boundary := len(mock.Requests())
			if mode == "approved" {
				// The old snapshot still exists on disk but is not an attachment
				// of this session. Even an explicit tool call must not reopen it.
				mock.SetScript(inspect(last.Images[0].Path), done, done)
			} else {
				mock.SetScript(done)
			}
			if err := ctrl.Run(t.Context(), "fresh session"); err != nil {
				t.Fatal(err)
			}
			seenPrompt, rejectedSnapshot := false, false
			reqs = mock.Requests()
			if len(reqs) <= boundary || reqs[boundary].ConversationID == reqs[0].ConversationID {
				t.Fatal("provider did not receive a fresh conversation")
			}
			for i, req := range reqs {
				for j, m := range req.Messages {
					expect := mode == "approved" && i == 1 && j == len(req.Messages)-1
					if (len(m.Images) != 0) != expect || strings.Contains(m.Content, encoded) ||
						strings.Contains(m.Content, "data:image/") || strings.Contains(m.Content, label) {
						t.Fatalf("unexpected image delivery or text leakage at request %d message %d", i, j)
					}
					if strings.Contains(m.Content, prompt) {
						seenPrompt = seenPrompt || i == 1 && m.Role == provider.RoleUser
						if i >= boundary {
							t.Fatal("previous user text leaked across sessions")
						}
					}
					if i >= boundary && m.Role == provider.RoleTool && strings.Contains(m.Content, "not a current-session attachment") {
						rejectedSnapshot = true
					}
				}
			}
			if !seenPrompt || (mode == "approved" && !rejectedSnapshot) {
				t.Fatal("lost original text or did not reject the prior session snapshot")
			}
		})
	}
}
