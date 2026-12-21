package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/boot"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/control"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/modelmeta"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/orcaaccount"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/visioncap"
)

func TestLiveVisionAccount(t *testing.T) {
	for _, id := range []string{"lens-main", "Orca/lens-main"} {
		t.Run(id, func(t *testing.T) {
			f := newAccountStreamFixture(t, "openai")
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			var buf bytes.Buffer
			if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
				t.Fatal(err)
			}
			data := "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
			root, err := config.ProfileHomeDir()
			if err != nil {
				t.Fatal(err)
			}
			path, err := control.SaveImageDataURLAt(root, data)
			if err != nil {
				t.Fatal(err)
			}
			img, err := control.LoadImageContent(ctx, root, provider.ImageContent{Path: path})
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var wire struct {
					Model    string
					Messages []struct {
						Role    string
						Content []struct {
							Type  string
							Image struct{ URL string } `json:"image_url"`
						}
					}
				}
				if err := json.NewDecoder(r.Body).Decode(&wire); err != nil || wire.Model != id ||
					len(wire.Messages) != 1 || wire.Messages[0].Role != "user" || len(wire.Messages[0].Content) != 2 ||
					wire.Messages[0].Content[1].Type != "image_url" || wire.Messages[0].Content[1].Image.URL != data {
					t.Errorf("wrong account image payload: model=%q err=%v", wire.Model, err)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("X-Request-Id", integrationServerID)
				io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			}))
			defer server.Close()
			f.mu.Lock()
			f.inferenceHook = func(r *http.Request) (*http.Response, error) {
				local, err := http.NewRequestWithContext(r.Context(), r.Method, server.URL+r.URL.Path, r.Body)
				if err != nil {
					return nil, err
				}
				return server.Client().Transport.RoundTrip(local)
			}
			f.mu.Unlock()
			refresh := func(vision bool) config.ProviderEntry {
				t.Helper()
				m := orcaaccount.Model{ID: id, GroupID: 7, Protocol: "openai", Endpoint: "/chat/completions",
					Capabilities: &orcaaccount.ModelCapabilities{Vision: &vision}}
				rows := []orcaaccount.Model{m}
				f.mu.Lock()
				f.catalogHook = func(r *http.Request) (*http.Response, error) {
					return integrationJSON(r, orcaaccount.Models{Currency: "CNY", Models: rows})
				}
				f.mu.Unlock()
				if err := f.app.OrcaAccountRefreshModels(); err != nil {
					t.Fatal(err)
				}
				for name := range accountCatalog(integrationSubject, rows) {
					return accountProviderEntry(name, m)
				}
				t.Fatal("missing account model")
				return config.ProviderEntry{}
			}
			e := refresh(true)
			ref := modelmeta.ModelRef(&e)
			cfg := config.LoadForEdit(config.UserConfigPath())
			resolved, ok := cfg.ResolveModel(ref)
			if !ok || resolved.Kind != accountProviderKind || resolved.Name != e.Name || resolved.Model != id {
				t.Fatalf("persisted account changed identity: %s", ref)
			}
			if info, ok := f.app.account.modelInfo(e.Name, ref); !ok || !info.Current || info.Vision != "supported" {
				t.Fatal("account picker lost live vision")
			}
			store := &modelmeta.Store{Items: map[string]modelmeta.Metadata{modelmeta.Key(&e): {Vision: "unsupported"}}}
			route, err := boot.ResolveImageRoute(cfg, store, ref)
			if err != nil || route.Model != ref || route.Capability != "supported" || (&visioncap.Store{}).Get(&e).Status != "supported" {
				t.Fatalf("account route %+v: %v", route, err)
			}
			p, err := provider.New(resolved.Kind, provider.Config{Name: resolved.Name, Model: resolved.Model})
			if _, ok := p.(*accountProvider); !ok || err != nil {
				t.Fatalf("registration: %T %v", p, err)
			}
			req := integrationRequest()
			req.Purpose = "chat"
			req.Messages[0].Images = []provider.ImageContent{img}
			f.settled.Store(true)
			stream, err := p.Stream(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			drainIntegrationStream(t, stream, false)
			readDone := make(chan struct{})
			go func() {
				defer close(readDone)
				for i := 0; i < 100; i++ {
					_, _ = boot.ResolveImageRoute(cfg, store, ref)
				}
			}()
			refresh(false)
			select {
			case <-readDone:
			case <-ctx.Done():
				t.Fatal("account vision lookup stalled during catalog refresh")
			}
			if got := modelmeta.Resolve(resolved, store).Vision; got != "unsupported" {
				t.Fatalf("old provider entry retained grant: %s", got)
			}
			if _, err := boot.ResolveImageRoute(cfg, store, ref); err == nil {
				t.Fatal("view_image reused positive grant")
			}
			if _, err := p.Stream(ctx, req); err == nil || !strings.Contains(err.Error(), "does not support images") || f.inferences.Load() != 1 {
				t.Fatalf("cached account provider failed to reject: %v", err)
			}
		})
	}
}

func TestLiveVisionWhaleCatalog(t *testing.T) {
	e := &config.ProviderEntry{Name: whaleStackProvider, Kind: "openai", BaseURL: "https://vision.invalid", Model: "lens-main", Keyless: true}
	t.Cleanup(func() { publishWhaleCatalog("", "", nil) })
	store := &modelmeta.Store{Items: map[string]modelmeta.Metadata{modelmeta.Key(e): {Vision: "supported"}}}
	for _, tc := range []struct{ raw, want string }{
		{`[{"id":"lens-main","generation":1,"capabilities":{"vision":true}}]`, "supported"},
		{`[{"id":"lens-main","generation":2,"vision":false,"capabilities":{"vision":true}}]`, "unsupported"},
		{`[{"id":"lens-main","generation":3}]`, "unknown"},
	} {
		var rows whaleCatalog
		if err := json.Unmarshal([]byte(tc.raw), &rows); err != nil {
			t.Fatal(err)
		}
		publishWhaleCatalog(e.BaseURL, "", rows)
		if got := modelmeta.Resolve(e, store).Vision; got != tc.want {
			t.Fatalf("metadata = %s, want %s", got, tc.want)
		}
		if got := (&visioncap.Store{}).Get(e).Status; got != tc.want {
			t.Fatalf("visioncap = %s, want %s", got, tc.want)
		}
	}
}
