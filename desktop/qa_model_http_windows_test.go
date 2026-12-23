package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/boot"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/netclient"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// Run with the build's -X channel flag as well as the ordinary test build.
// Do not toggle channel at runtime: the transport restriction is process-wide.
func TestModelHTTPBuildChannel(t *testing.T) {
	t.Logf("linked channel: %s", channel)
	var redirected, proxied, chats, catalogs atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer proxy.Close()
	var status atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			catalogs.Add(1)
		case "/v1/chat/completions":
			chats.Add(1)
		case "/second":
			redirected.Add(1)
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fmt.Fprint(w, `{"data":[{"id":"synthetic"}]}`)
			return
		default:
			t.Errorf("unexpected endpoint: %s", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if code := status.Load(); code != 0 {
			w.Header().Set("Location", "/second")
			w.WriteHeader(int(code))
			return
		}
		if r.Method == http.MethodGet {
			fmt.Fprint(w, `{"data":[{"id":"synthetic"}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"fixture\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	entry := &config.ProviderEntry{Name: "qa-local", Kind: "openai", BaseURL: server.URL + "/v1", Keyless: true, Model: "synthetic"}
	spec := netclient.ProxySpec{Mode: netclient.ModeCustom, URL: proxy.URL}
	prov, err := boot.NewProviderWithProxy(entry, spec)
	if err != nil {
		t.Fatal(err)
	}
	stream := func() error {
		ch, err := prov.Stream(t.Context(), provider.Request{Messages: []provider.Message{{Role: provider.RoleUser, Content: "fixture"}}})
		if err != nil {
			return err
		}
		_, err = collectAuxiliaryText(t.Context(), ch)
		return err
	}
	status.Store(http.StatusTemporaryRedirect)
	if !qaEnabled() {
		// httpproxy bypasses loopback even for custom proxies. Resolve a
		// synthetic private IP without dialing it, then check loopback redirects.
		c, err := netclient.NewModelHTTPClient(spec, netclient.TransportOptions{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		tr, ok := c.Transport.(*http.Transport)
		if !ok || tr.Proxy == nil {
			t.Fatal("ordinary proxy resolver missing")
		}
		if u, err := tr.Proxy(httptest.NewRequest("GET", "http://10.1.2.3/v1", nil)); err != nil || u == nil || u.String() != proxy.URL {
			t.Fatalf("ordinary proxy changed: %v, %v", u, err)
		}
		if err := stream(); err == nil || proxied.Load() != 0 || chats.Load() != 1 || redirected.Load() != 1 {
			t.Fatalf("ordinary chat redirect changed: %v, proxy=%d chat=%d redirects=%d", err, proxied.Load(), chats.Load(), redirected.Load())
		}
		if _, err := entry.FetchModelMetadata(t.Context()); err != nil || redirected.Load() != 2 || catalogs.Load() != 1 {
			t.Fatalf("ordinary discovery redirects changed: %v, redirects=%d", err, redirected.Load())
		}
		return
	}

	a, tab := qaEmptyDesktop(t)
	p := ProviderView{Name: entry.Name, Kind: entry.Kind, BaseURL: entry.BaseURL, Keyless: true, Models: []string{entry.Model}}
	if err := a.SaveProvider(p); err != nil {
		t.Fatal(err)
	}
	title := func() (string, error) {
		return a.generateTopicTitleWithProvider(tab.WorkspaceRoot, "fixture", "reply", entry.Name+"/"+entry.Model)
	}
	for i, code := range []int32{302, 307, 308} {
		status.Store(code)
		if err := stream(); err == nil {
			t.Fatalf("%d: primary accepted redirect", code)
		}
		if _, err := title(); err == nil {
			t.Fatalf("%d: auxiliary title accepted redirect", code)
		}
		if _, err := a.FetchProviderModels(p); err == nil {
			t.Fatalf("%d: discovery accepted redirect", code)
		}
		n := int32(i + 1)
		if chats.Load() != 2*n || catalogs.Load() != n || redirected.Load() != 0 || proxied.Load() != 0 {
			t.Fatalf("%d: chat=%d catalog=%d redirects=%d proxy=%d", code, chats.Load(), catalogs.Load(), redirected.Load(), proxied.Load())
		}
	}
	status.Store(0)
	if err := stream(); err != nil {
		t.Fatal(err)
	}
	if got, err := title(); err != nil || got != "fixture" {
		t.Fatalf("title=%q, err=%v", got, err)
	}
	if models, err := a.FetchProviderModels(p); err != nil || len(models) != 1 || models[0] != "synthetic" {
		t.Fatalf("models=%v, err=%v", models, err)
	}
}
