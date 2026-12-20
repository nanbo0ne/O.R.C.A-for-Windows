package boot

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/netclient"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	_ "github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider/anthropic"
)

func TestMediaRouteHTTPNeverForwardsApprovedImages(t *testing.T) {
	isolateConfigHome(t)
	var pixel bytes.Buffer
	if err := png.Encode(&pixel, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	img := provider.ImageContent{Path: "pixel.png", Data: base64.StdEncoding.EncodeToString(pixel.Bytes()), MediaType: "image/png"}
	for _, kind := range []string{"openai", "anthropic"} {
		t.Run(kind, func(t *testing.T) {
			var sent, forwarded atomic.Int32
			unapproved := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				forwarded.Add(1)
				w.WriteHeader(http.StatusForbidden)
			}))
			defer unapproved.Close()
			approved := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sent.Add(1)
				body, err := io.ReadAll(io.LimitReader(r.Body, 16<<10))
				if err != nil || r.Method != http.MethodPost || !bytes.Contains(body, []byte(img.Data)) {
					t.Error("approved provider did not receive the synthetic image")
				}
				http.Redirect(w, r, unapproved.URL+"/secret", http.StatusTemporaryRedirect)
			}))
			defer approved.Close()
			cfg := mediaRouteConfig()
			entry := &cfg.Providers[0]
			entry.Kind, entry.BaseURL = kind, approved.URL+"/v1"
			entry.WithAPIKey("synthetic")
			task := agent.NewTaskTool(nil, nil, nil, 1, 0, 0, 0, 0, 0, "", "", nil, "", "",
				func(model, effort string) (provider.Provider, *provider.Pricing, int, error) {
					if model != "relay/ordinary" {
						t.Fatalf("tried to send to %q", model)
					}
					chosen, _ := cfg.ResolveModel(model)
					p, err := NewProviderWithProxy(chosen, netclient.ProxySpec{Mode: netclient.ModeOff})
					return p, nil, 0, err
				}).
				WithTranscripts(nil, "", cfg.DefaultModel, "").
				WithProviderEndpoint(entry.BaseURL).
				WithVision("on", func(string) string { return "supported" }, nil).
				WithVisionFallback(cfg.ResolveVisionModelRef())
			view := mediaImageTool(cfg, task)
			approvals := 0
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			ctx = agent.WithTaskImageResolver(ctx, func(call context.Context, _ []string, dest string) ([]provider.ImageContent, error) {
				approvals++
				model, endpointID, from := agent.MediaImageDestination(call)
				if dest != cfg.DefaultModel || model != dest || endpointID == "" || from != "" {
					t.Fatal("wrong approval destination")
				}
				return []provider.ImageContent{img}, nil
			})
			out, err := view.Execute(ctx, []byte(`{"path":"pixel.png"}`))
			if err == nil || out != "" || !provider.ReplayForbidden(err) || strings.Contains(err.Error(), "secret") ||
				sent.Load() != 1 || forwarded.Load() != 0 || approvals != 1 {
				t.Fatalf("err=%v sent=%d forwarded=%d approvals=%d", err, sent.Load(), forwarded.Load(), approvals)
			}
		})
	}
}
