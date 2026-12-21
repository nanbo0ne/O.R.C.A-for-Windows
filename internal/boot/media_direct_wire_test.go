package boot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/modelmeta"
)

func TestBootViewImageMainWire(t *testing.T) {
	for _, ref := range []string{"fixture/vision", "fixture"} {
		t.Run(ref, func(t *testing.T) {
			testViewImageMainWire(t, ref, false)
		})
	}
	t.Run("no-retry", func(t *testing.T) {
		testViewImageMainWire(t, "fixture/vision", true)
	})
}

func testViewImageMainWire(t *testing.T, ref string, failImage bool) {
	isolateConfigHome(t)
	t.Setenv("ORCA_FIXTURE_KEY", "synthetic-only")
	dir := robustTempDir(t)
	t.Chdir(dir)
	var pixel bytes.Buffer
	if err := png.Encode(&pixel, image.NewRGBA(image.Rect(0, 0, 2, 1))); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "pixel.png", pixel.String())
	data := base64.StdEncoding.EncodeToString(pixel.Bytes())
	var requests, approvals atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		n := requests.Add(1)
		body, err := io.ReadAll(r.Body)
		var req struct {
			Model    string
			Tools    []json.RawMessage
			Messages []struct {
				Role    string
				ID      string `json:"tool_call_id"`
				Content json.RawMessage
			}
		}
		if err != nil || json.Unmarshal(body, &req) != nil || req.Model != "vision" || len(req.Tools) == 0 || !bytes.Contains(body, []byte("fixture-turn-one")) {
			t.Errorf("request %d is not the main model with tools and original history", n)
			http.Error(w, "unexpected request", 400)
			return
		}
		if n == 2 {
			m := req.Messages
			var parts []struct {
				Type  string
				Image struct{ URL string } `json:"image_url"`
			}
			if approvals.Load() != 1 || len(m) < 2 || m[len(m)-2].Role != "tool" || m[len(m)-2].ID != "inspect" ||
				m[len(m)-1].Role != "user" || json.Unmarshal(m[len(m)-1].Content, &parts) != nil ||
				len(parts) != 2 || parts[1].Type != "image_url" || parts[1].Image.URL != "data:image/png;base64,"+data ||
				bytes.Count(body, []byte(data)) != 1 {
				t.Errorf("missing or invalid approved image after tool result; approvals=%d", approvals.Load())
			}
			if failImage {
				http.Error(w, "synthetic unavailable", http.StatusServiceUnavailable)
				return
			}
		} else if bytes.Contains(body, []byte(data)) || bytes.Contains(body, []byte("data:image/")) {
			t.Errorf("unexpected image on request %d", n)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"inspect","type":"function","function":{"name":"view_image","arguments":"{\"path\":\"pixel.png\"}"}}]},"finish_reason":"tool_calls"}]}

`)
		} else {
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n")
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()
	endpoint := srv.URL + "/v1"
	writeFile(t, dir, "deepseek-orca.toml", fmt.Sprintf(`
default_model = %q
[codegraph]
enabled = false
[[providers]]
name = "fixture"
kind = "openai"
base_url = %q
model = "vision"
api_key_env = "ORCA_FIXTURE_KEY"
`, ref, endpoint))
	entry := &config.ProviderEntry{Name: "fixture", Kind: "openai", BaseURL: endpoint, Model: "vision"}
	if err := modelmeta.Load("").Put(modelmeta.Metadata{Key: modelmeta.Key(entry), ModelRef: "fixture/vision", Vision: modelmeta.CapabilitySupported}); err != nil {
		t.Fatal(err)
	}
	var ctrl *control.Controller
	done := make(chan error, 2)
	sink := event.FuncSink(func(e event.Event) {
		if e.Kind == event.TurnDone {
			done <- e.Err
		}
		if e.Kind != event.ApprovalRequest {
			return
		}
		a := e.Approval
		allow := a.Tool == "view_image" || a.Tool == "read_file"
		if a.Tool == "image_send" {
			var dest map[string]string
			allow = json.Unmarshal([]byte(a.Subject), &dest) == nil && dest["destination_model"] == "fixture/vision" &&
				dest["destination_endpoint_id"] == fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(endpoint))) &&
				dest["fallback_from"] == "" && requests.Load() == 1
			if allow {
				approvals.Add(1)
			}
		}
		if !allow {
			t.Errorf("unexpected approval for %s", a.Tool)
		}
		ctrl.Approve(a.ID, allow, false, false)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var err error
	ctrl, err = Build(ctx, Options{WorkspaceRoot: dir, SessionDir: t.TempDir(), Sink: sink})
	if err != nil {
		t.Fatal(err)
	}
	defer ctrl.Close()
	ctrl.EnableInteractiveApproval()
	ctrl.SetToolApprovalMode(control.ToolApprovalAsk)
	for _, input := range []string{"fixture-turn-one", "fixture-turn-two"} {
		ctrl.Send(input)
		select {
		case err := <-done:
			if failImage {
				if err == nil || requests.Load() != 2 || approvals.Load() != 1 {
					t.Fatalf("expected one failed image send; requests=%d approvals=%d error=%v", requests.Load(), approvals.Load(), err != nil)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			ctrl.Cancel()
			t.Fatal(ctx.Err())
		}
	}
	if requests.Load() != 3 || approvals.Load() != 1 {
		t.Fatalf("requests=%d approvals=%d", requests.Load(), approvals.Load())
	}
}
