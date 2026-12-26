package netclient

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestModelEndpointPreservesNetworkPolicy(t *testing.T) {
	const proxy = "http://proxy.invalid:1234"
	spec := ProxySpec{Mode: ModeCustom, URL: proxy, NoProxy: "bypass.example"}
	c, err := NewModelEndpointClient(spec, TransportOptions{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	tr := c.Transport.(modelEndpointTransport).RoundTripper.(*http.Transport)
	for _, endpoint := range []string{
		"http://10.20.30.40:8080/v1", "https://[fd00::1]:8443/v1",
		"http://inference.corp/v1", "https://relay.example/v1",
	} {
		req := httptest.NewRequest("GET", endpoint, nil)
		p, err := tr.Proxy(req)
		if err != nil || p == nil || p.String() != proxy {
			t.Errorf("proxy for %s: %v, %v", endpoint, p, err)
		}
	}
	if p, err := tr.Proxy(httptest.NewRequest("GET", "https://bypass.example/v1", nil)); err != nil || p != nil {
		t.Fatalf("configured bypass ignored: %v, %v", p, err)
	}
}

func TestModelEndpointClientIsolation(t *testing.T) {
	jar, _ := cookiejar.New(nil)
	tr := &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: "proxy.invalid:1234"})}
	shared := &http.Client{Transport: tr, Timeout: time.Second, Jar: jar}
	c, err := NewModelEndpointClient(ProxySpec{}, TransportOptions{}, shared)
	if err != nil {
		t.Fatal(err)
	}
	for _, scoped := range []*http.Client{
		c,
		ModelBalanceClient(shared, "https://relay.example/balance"),
		ModelBalanceClient(shared, "http://billing.corp/balance"),
	} {
		if scoped == shared || scoped.Jar != nil || scoped.Timeout != shared.Timeout ||
			scoped.CheckRedirect == nil || scoped.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
			t.Fatal("expected isolated single-hop client")
		}
		if scoped.Transport.(modelEndpointTransport).RoundTripper != tr {
			t.Fatal("replaced the supplied transport")
		}
	}
	if shared.Transport != tr || tr.Proxy == nil || shared.CheckRedirect != nil || shared.Jar != jar {
		t.Fatal("mutated the supplied client")
	}
}

func TestModelEndpointSingleHop(t *testing.T) {
	var first, second, redirected atomic.Int32
	trap := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		second.Add(1)
	}))
	defer trap.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		first.Add(1)
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("unexpected credentials")
		}
		w.Header().Set("Set-Cookie", "fixture=changed; Path=/")
		w.Header().Set("Location", trap.URL+"/private")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	defer origin.Close()
	shared := origin.Client()
	shared.Jar, _ = cookiejar.New(nil)
	shared.CheckRedirect = func(*http.Request, []*http.Request) error {
		redirected.Add(1)
		return nil
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, origin.URL+"/v1/chat/completions", strings.NewReader("fixture"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer fixture")
	shared.Jar.SetCookies(req.URL, []*http.Cookie{{Name: "fixture", Value: "original", Path: "/"}})
	c, err := NewModelEndpointClient(ProxySpec{}, TransportOptions{}, shared)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseIdleConnections()
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusTemporaryRedirect || res.Header.Get("Location") != "" ||
		first.Load() != 1 || second.Load() != 0 || redirected.Load() != 0 {
		t.Fatalf("status=%d, first=%d second=%d redirects=%d", res.StatusCode, first.Load(), second.Load(), redirected.Load())
	}
	if cookies := shared.Jar.Cookies(req.URL); len(cookies) != 1 || cookies[0].Value != "original" ||
		req.GetBody == nil || shared.CheckRedirect == nil || shared.CheckRedirect(nil, nil) != nil || redirected.Load() != 1 {
		t.Fatal("request or original client changed")
	}
}

func TestModelEndpointPortableQA(t *testing.T) {
	EnablePortableQAModelHTTP()
	t.Cleanup(func() { portableQAModelHTTP.Store(false) })
	shared := &http.Client{Timeout: time.Second, Transport: &http.Transport{Proxy: http.ProxyFromEnvironment}}
	opts := TransportOptions{ResponseHeaderTimeout: 5 * time.Second}
	c, err := NewModelEndpointClient(ProxySpec{Mode: ModeCustom, URL: "http://proxy.invalid"}, opts, shared)
	if err != nil {
		t.Fatal(err)
	}
	for _, scoped := range []*http.Client{c, ModelBalanceClient(shared, "https://relay.invalid/balance")} {
		tr, ok := scoped.Transport.(modelEndpointTransport).RoundTripper.(qaModelTransport)
		if !ok || tr.Proxy != nil || scoped.Timeout != shared.Timeout {
			t.Fatal("portable QA transport bypassed")
		}
		if scoped == c && tr.ResponseHeaderTimeout != opts.ResponseHeaderTimeout {
			t.Fatal("QA dispatch lost the isolated connection pool or timeout")
		}
		tr.DialContext = func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("unexpected dial")
		}
		for _, host := range []string{"relay.invalid", "localhost.", "0.0.0.0", "[::]", "192.0.2.1"} {
			if _, err := scoped.Get("http://" + host + "/v1"); !errors.Is(err, errNonLocalModel) {
				t.Errorf("QA did not reject %s: %v", host, err)
			}
		}
	}
}
