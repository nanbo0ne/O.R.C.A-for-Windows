package openai

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/netclient"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

type gatewayFixtureRT func(*http.Request) (*http.Response, error)

func (rt gatewayFixtureRT) RoundTrip(r *http.Request) (*http.Response, error) { return rt(r) }

func TestGatewayRedirectIsolation(t *testing.T) {
	for _, base := range []string{
		"http://10.1.2.3:8000/v1", "https://[fd00::1]/v1",
		"http://gateway.corp:8080/org/v1", "https://relay.example/proxy%2Ftenant/v1",
		"http://127.0.0.1:1234/v1",
	} {
		t.Run(base, func(t *testing.T) { checkGatewayRedirects(t, base) })
	}
}

func checkGatewayRedirects(t *testing.T, base string) {
	for _, status := range []int{301, 302, 303, 307, 308} {
		for _, target := range []string{"https://public.invalid/private", "http://10.1.2.3:9000/private", "/private", "/private%zz"} {
			t.Run(fmt.Sprintf("%d/%s", status, target), func(t *testing.T) {
				var calls int
				httpClient := &http.Client{
					CheckRedirect: func(*http.Request, []*http.Request) error {
						t.Fatal("used caller's permissive redirect policy")
						return nil
					},
					Transport: gatewayFixtureRT(func(r *http.Request) (*http.Response, error) {
						calls++
						if calls > 3 {
							t.Fatal("redirect was retried")
						}
						path := "/models"
						if r.Method == http.MethodPost {
							path = "/chat/completions"
						}
						if r.Header.Get("Authorization") != "Bearer synthetic" || r.URL.String() != base+path {
							t.Fatal("wrong first-hop credentials or destination")
						}
						if r.Method == http.MethodPost {
							body, _ := io.ReadAll(r.Body)
							r.Body.Close()
							if r.GetBody != nil || !strings.Contains(string(body), "fixture question") {
								t.Fatal("missing or replayable chat body")
							}
						}
						return &http.Response{StatusCode: status,
							Header: http.Header{"Location": {target}},
							Body:   io.NopCloser(strings.NewReader("private response"))}, nil
					}),
				}
				model, err := New(provider.Config{BaseURL: base, Model: "fixture", APIKey: "synthetic", HTTPClient: httpClient})
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
				defer cancel()
				_, err = model.Stream(ctx, provider.Request{
					Messages: []provider.Message{{Role: provider.RoleUser, Content: "fixture question"}},
				})
				var api *provider.APIError
				if calls != 1 || !provider.ReplayForbidden(err) || !errors.As(err, &api) ||
					api.Status != status || strings.Contains(err.Error(), "private") {
					t.Fatalf("chat: calls=%d err=%v", calls, err)
				}
				for i, list := range []func(context.Context, *http.Client, string, string) ([]ModelMetadata, error){
					FetchModelMetadataWithClient, InspectModelCatalog,
				} {
					_, err := list(t.Context(), httpClient, base+"/models", "synthetic")
					var e modelFetchStatusError
					if calls != i+2 || !errors.As(err, &e) || e.status != status ||
						IsModelFetchEndpointMiss(err) || strings.Contains(err.Error(), "private") {
						t.Fatalf("catalog: calls=%d err=%v", calls, err)
					}
				}
			})
		}
	}
}

func TestGatewayInjectedProxy(t *testing.T) {
	const base = "http://192.168.7.8:1234/v1"
	var dialed, proxied atomic.Int32
	tr := &http.Transport{
		Proxy: func(*http.Request) (*url.URL, error) {
			proxied.Add(1)
			return nil, context.Canceled
		},
		DialContext: func(_ context.Context, _, addr string) (net.Conn, error) {
			dialed.Add(1)
			if addr != "192.168.7.8:1234" {
				t.Errorf("unexpected dial: %s", addr)
			}
			return nil, context.Canceled
		},
	}
	shared := &http.Client{Transport: tr, Timeout: time.Second}
	p, err := New(provider.Config{BaseURL: base, Model: "fixture", HTTPClient: shared})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Stream(t.Context(), provider.Request{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("chat: %v", err)
	}
	if _, err = FetchModelMetadataWithClient(t.Context(), shared, base+"/models", ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("catalog: %v", err)
	}
	if dialed.Load() != 0 || proxied.Load() != 2 || tr.Proxy == nil || shared.CheckRedirect != nil {
		t.Fatalf("dials=%d proxy lookups=%d", dialed.Load(), proxied.Load())
	}
}

func TestGatewayClientSelection(t *testing.T) {
	for _, mode := range []string{netclient.ModeAuto, netclient.ModeCustom, netclient.ModeEnv, netclient.ModeOff} {
		spec := netclient.ProxySpec{Mode: mode, URL: "http://proxy.invalid:81"}
		c, err := newHTTPClient(provider.Config{BaseURL: "https://[fd00::8]/v1", Extra: map[string]any{"proxy_spec": spec}})
		if err != nil || c.CheckRedirect == nil || c.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
			t.Fatalf("%s: missing redirect policy: %v", mode, err)
		}
	}
	shared := &http.Client{}
	cloud, err := newHTTPClient(provider.Config{Name: "local-1234", BaseURL: "https://example.invalid/v1", HTTPClient: shared})
	if err != nil || cloud == shared || cloud.CheckRedirect == nil || shared.CheckRedirect != nil || shared.Transport != nil {
		t.Fatalf("redirect policy not isolated: %v", err)
	}
}

func TestGatewaySameEndpointRecovery(t *testing.T) {
	const base = "http://gateway.corp:8080/tenant/v1"
	calls := 0
	shared := &http.Client{Transport: gatewayFixtureRT(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		calls++
		if r.URL.String() != base+"/chat/completions" || r.Header.Get("Authorization") != "" {
			t.Fatal("keyless retry changed endpoint or added credentials")
		}
		if calls == 1 {
			return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
		}
		return &http.Response{
			StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
			Body: io.NopCloser(strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"ready\"}}]}\n\ndata: [DONE]\n\n")),
		}, nil
	})}
	model, err := New(provider.Config{BaseURL: base, Model: "fixture", HTTPClient: shared})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ch, err := model.Stream(ctx, provider.Request{})
	if err != nil {
		t.Fatal(err)
	}
	var text string
	var done bool
	for c := range ch {
		switch c.Type {
		case provider.ChunkText:
			text += c.Text
		case provider.ChunkDone:
			done = true
		case provider.ChunkError:
			t.Fatal(c.Err)
		}
	}
	if text != "ready" || !done || calls != 2 {
		t.Fatalf("calls=%d text=%q done=%t", calls, text, done)
	}
}

func TestGatewayCatalogExplicitURL(t *testing.T) {
	const endpoint = "http://relay.example/proxy%2Fteam/v1/models?scope=a%2Fb"
	calls := 0
	shared := &http.Client{Transport: gatewayFixtureRT(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodGet || r.URL.String() != endpoint || r.Header.Get("Authorization") != "" {
			t.Fatal("changed catalog URL or added credentials")
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"fixture"}]}`)),
		}, nil
	})}
	meta, err := InspectModelCatalog(t.Context(), shared, endpoint, " ")
	if err != nil || len(meta) != 1 || meta[0].ID != "fixture" || calls != 1 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}
