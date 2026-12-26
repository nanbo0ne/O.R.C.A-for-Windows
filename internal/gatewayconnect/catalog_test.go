package gatewayconnect

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/netclient"
	"time"
)

const (
	testKey     = "synthetic-studio-key"
	testModel   = "fictional/chat:local"
	testCatalog = `{"data":[{"id":"fictional/chat:local"}]}`
)

type exchange struct {
	route string
	reply http.HandlerFunc
}

// A closed script makes extra requests (including redirects, model loading
// and unexpected retries) test failures, even if the final result looks right.
func scriptedServer(t *testing.T, key string, steps ...exchange) string {
	t.Helper()
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(calls.Add(1)) - 1
		if i >= len(steps) || r.Method+" "+r.RequestURI != steps[i].route {
			t.Errorf("unexpected request #%d: %s %s", i+1, r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var auth []string
		if key != "" {
			auth = []string{"Bearer " + key}
		}
		if !slices.Equal(r.Header.Values("Authorization"), auth) ||
			r.Header.Get("Cookie") != "" || r.Header.Get("Proxy-Authorization") != "" ||
			r.Header.Get("X-Api-Key") != "" {
			t.Errorf("unexpected credentials on request #%d", i+1)
		}
		if r.Method == http.MethodGet && (r.ContentLength != 0 || r.Header.Get("Accept") != "application/json") {
			t.Errorf("expected a bodyless catalog GET on request #%d", i+1)
		}
		w.Header().Set("Set-Cookie", "synthetic=untrusted; Path=/")
		steps[i].reply(w, r)
	}))
	t.Cleanup(func() {
		s.Close()
		if got := int(calls.Load()); got != len(steps) {
			t.Errorf("got %d requests, want %d", got, len(steps))
		}
	})
	return s.URL
}

func respond(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}
}

func redirectToTrap(t *testing.T) http.HandlerFunc {
	target := scriptedServer(t, "")
	return func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target+"/unexpected", http.StatusTemporaryRedirect)
	}
}

func assertPrivate(t *testing.T, result any, forbidden ...string) {
	t.Helper()
	b, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range append(forbidden, testKey) {
		if strings.Contains(string(b), s) {
			t.Errorf("%T exposed private data in JSON", result)
		}
	}
}

func TestInspectFiltersCatalogAndKeepsMetadataPrivate(t *testing.T) {
	body := `{"data":[
		{"id":"a-chat","context_length":8192,"capabilities":{"tools":true,"vision":false},"pricing":{"currency":"private-currency","input":1}},
		{"id":"b-chat","context_length":511},
		{"id":"c-chat","context_length":67108865},
		{"id":"d-chat","context_length":512},
		{"id":"d-chat","context_length":512},
		{"id":"e-chat","context_length":67108864},
		{"id":"text-embedding-test"},{"id":"bad\u202eid"},{"id":" chat"},{"id":""},
		{"id":"echo-` + testKey + `"}
	]}`
	base := scriptedServer(t, testKey, exchange{"GET /team/v1/models", respond(200, body)})
	got := fixture.Inspect(t.Context(), base+"/team/v1/chat/completions", "  Bearer "+testKey+" ")
	if got.Code != "" || got.BaseURL != base+"/team/v1" ||
		len(got.Models) != 5 || len(got.Metadata) != 5 {
		t.Fatalf("catalog: code=%q base=%q models=%d metadata=%d", got.Code, got.BaseURL, len(got.Models), len(got.Metadata))
	}
	for i, size := range []int{8192, 0, 0, 512, 64 << 20} {
		m, meta := got.Models[i], got.Metadata[i]
		if m.ID != fmt.Sprintf("%c-chat", 'a'+i) || m.ID != meta.ID || m.Context != size ||
			meta.ContextWindow != size || meta.ContextWindowConfirmed != (size != 0) ||
			(size == 0 && meta.ContextReason != "") {
			t.Errorf("model and metadata at index %d are misaligned or have invalid context", i)
		}
	}
	m := got.Models[0]
	if m.Tools == nil || !*m.Tools || m.Vision == nil || *m.Vision || got.Models[1].Tools != nil || got.Models[1].Vision != nil {
		t.Error("catalog must distinguish true, false and unknown capabilities")
	}
	assertPrivate(t, got, "private-currency", "Metadata", "metadata", "ContextWindowConfirmed")
}

func TestInspectReturnsReusableCustomAddress(t *testing.T) {
	// Probe passes the address selected from the catalog through Normalize again.
	base := scriptedServer(t, "", exchange{"GET /%E6%A8%A1%E5%9E%8B/v1/models", respond(200, testCatalog)})
	got := fixture.Inspect(t.Context(), base+"/\u6a21\u578b/v1", "")
	if got.Code != "" || len(got.Models) != 1 {
		t.Fatalf("custom catalog code=%q models=%d", got.Code, len(got.Models))
	}
	if again, err := Normalize(got.BaseURL); err != nil || again != got.BaseURL {
		t.Errorf("catalog address %q is not reusable: %q, %v", got.BaseURL, again, err)
	}
}

func TestInspectCatalogLimit(t *testing.T) {
	var data []Model
	for i := 0; i < 270; i++ {
		data = append(data, Model{ID: fmt.Sprintf("mock-%03d", i)})
	}
	body, err := json.Marshal(map[string]any{"data": data})
	if err != nil {
		t.Fatal(err)
	}
	base := scriptedServer(t, "", exchange{"GET /v1/models", respond(200, string(body))})
	got := fixture.Inspect(t.Context(), base, "")
	if got.Code != "" || len(got.Models) != 256 || len(got.Metadata) != 256 {
		t.Fatalf("code=%q models=%d metadata=%d; want 256 of each", got.Code, len(got.Models), len(got.Metadata))
	}
}

func TestInspectCatalogFallback(t *testing.T) {
	for _, tc := range []struct {
		path, alt string
		status    int
	}{
		{"/api/v1", "/v1", 404},
		{"/v1", "", 405},
		{"/team", "/team/v1", 200},
	} {
		t.Run(tc.path, func(t *testing.T) {
			base := scriptedServer(t, testKey,
				exchange{"GET " + tc.path + "/models", respond(tc.status, "not a catalog")},
				exchange{"GET " + tc.alt + "/models", respond(200, testCatalog)})
			got := fixture.Inspect(t.Context(), base+tc.path, testKey)
			if got.Code != "" || got.BaseURL != base+tc.alt || len(got.Models) != 1 || got.Models[0].ID != testModel {
				t.Errorf("fallback: code=%q base=%q models=%d", got.Code, got.BaseURL, len(got.Models))
			}
		})
	}
}

func TestInspectFailures(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
	}{
		{200, "format"}, {400, "request"}, {401, "auth"}, {403, "auth"}, {404, "path"},
		{405, "path"}, {429, "busy"}, {500, "server"}, {503, "busy"},
	} {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			base := scriptedServer(t, testKey, exchange{"GET /team/v1/models", respond(tc.status, "private-detail "+testKey)})
			got := fixture.Inspect(t.Context(), base+"/team/v1", testKey)
			if got.Code != tc.code || got.Models == nil || len(got.Models) != 0 || len(got.Metadata) != 0 {
				t.Errorf("catalog code=%q, want %q and empty models", got.Code, tc.code)
			}
			assertPrivate(t, got, "private-detail")
		})
	}
	t.Run("redirect", func(t *testing.T) {
		base := scriptedServer(t, testKey, exchange{"GET /v1/models", redirectToTrap(t)})
		if got := fixture.Inspect(t.Context(), base, testKey); got.Code != "redirect" {
			t.Errorf("redirect code=%q", got.Code)
		}
	})
}

var fixture = Client{Network: netclient.ProxySpec{Mode: netclient.ModeOff}}

func TestGatewayTransportAndFailureClassification(t *testing.T) {
	client, rt, err := fixture.transport("https://relay.example/v1", time.Second)
	if err != nil || client.Transport != rt || client.Jar != nil || !rt.DisableKeepAlives {
		t.Fatal("gateway requests must be isolated")
	}
	via := Client{Network: netclient.ProxySpec{Mode: netclient.ModeCustom, URL: "http://forwarder.example:8090"}}
	_, proxyRT, err := via.transport("https://relay.example/v1", time.Second)
	if err != nil || proxyRT.Proxy == nil {
		t.Fatal("gateway did not inherit network preferences")
	}
	req, _ := http.NewRequest("GET", "https://relay.example/v1/models", nil)
	if p, err := proxyRT.Proxy(req); err != nil || p == nil || p.Host != "forwarder.example:8090" {
		t.Fatal("incorrect proxy route")
	}
	for _, tc := range []struct {
		err  error
		code string
	}{
		{fmt.Errorf("wrapped: %w", context.Canceled), "cancelled"},
		{fmt.Errorf("wrapped: %w", context.DeadlineExceeded), "timeout"},
		{fmt.Errorf("wrapped: %w", &tls.CertificateVerificationError{Err: fmt.Errorf("untrusted")}), "tls"},
		{fmt.Errorf("unreachable"), "offline"},
	} {
		if got := failure(t.Context(), 0, tc.err); got != tc.code {
			t.Errorf("failure=%q, want %q", got, tc.code)
		}
	}
}
