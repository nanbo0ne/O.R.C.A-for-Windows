package netclient

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPortableQAModelHTTP(t *testing.T) {
	if portableQAModelHTTP.Load() {
		t.Fatal("the shared network package enabled QA by default")
	}
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "")
	custom := ProxySpec{Mode: ModeCustom, URL: "http://127.0.0.1:2"}
	injected := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: http.ProxyFromEnvironment}}
	if c, err := NewModelHTTPClient(custom, TransportOptions{}, injected); err != nil || c != injected {
		t.Fatalf("non-QA supplied client changed: %v", err)
	}
	checkCustomProxy := func(c *http.Client, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		proxy, err := c.Transport.(*http.Transport).Proxy(httptest.NewRequest("GET", "http://10.1.2.3/v1", nil))
		if err != nil || proxy == nil || proxy.String() != custom.URL || c.CheckRedirect != nil {
			t.Fatalf("ordinary client lost its proxy or redirect policy: %v, %v", proxy, err)
		}
	}
	checkCustomProxy(NewModelHTTPClient(custom, TransportOptions{}, nil))
	EnablePortableQAModelHTTP()
	t.Cleanup(func() { portableQAModelHTTP.Store(false) })
	EnablePortableQAModelHTTP()
	checkCustomProxy(NewHTTPClient(custom, TransportOptions{}))

	for _, spec := range []ProxySpec{{Mode: ModeAuto}, {Mode: ModeEnv}, custom, {Mode: ModeOff}} {
		c, err := NewModelHTTPClient(spec, TransportOptions{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		tr := c.Transport.(qaModelTransport)
		if tr.Proxy != nil || c.CheckRedirect == nil {
			t.Fatalf("%s: proxy lookup enabled or redirect policy missing", spec.Mode)
		}
	}
	client, err := NewModelHTTPClient(custom, TransportOptions{}, injected)
	if err != nil || client == injected || client.Timeout != injected.Timeout {
		t.Fatalf("expected a separate client preserving timeout: %v", err)
	}
	tr := client.Transport.(qaModelTransport)
	if tr.Proxy != nil {
		t.Fatal("inherited supplied proxy")
	}
	// Replace the dialer before exercising any synthetic destination.
	var dialed string
	stop := errors.New("synthetic dial")
	tr.DialContext = func(_ context.Context, _, addr string) (net.Conn, error) {
		dialed = addr
		return nil, stop
	}
	for _, host := range []string{"127.0.0.1", "[::1]", "10.1.2.3", "192.168.2.3", "[fd00::1]"} {
		_, err := client.Get("http://" + host + ":8080/v1")
		if !errors.Is(err, stop) || dialed != host+":8080" {
			t.Fatalf("%s: dialed %q: %v", host, dialed, err)
		}
	}
	for _, raw := range []string{"https://example.invalid", "http://192.0.2.1", "http://[::ffff:192.0.2.1]",
		"http://user@localhost", "http://localhost.attacker.invalid", "http://[::1%25zone]", "http://localhost/#fragment"} {
		dialed = ""
		if _, err := client.Get(raw); !errors.Is(err, errNonLocalModel) || dialed != "" {
			t.Fatalf("%s: expected rejection before dial, got %q: %v", raw, dialed, err)
		}
	}
}

func TestPortableQAModelLocalhost(t *testing.T) {
	EnablePortableQAModelHTTP()
	t.Cleanup(func() { portableQAModelHTTP.Store(false) })
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if !strings.HasPrefix(r.Host, "localhost:") {
			t.Errorf("request host changed: %s", r.Host)
		}
		w.Header().Set("Location", "/second")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	client, err := NewModelHTTPClient(ProxySpec{Mode: ModeCustom, URL: srv.URL}, TransportOptions{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	resp, err := client.Post(strings.Replace(srv.URL, "127.0.0.1", "localhost", 1), "text/plain", strings.NewReader("fixture"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTemporaryRedirect || calls.Load() != 1 {
		t.Fatalf("status=%d, calls=%d", resp.StatusCode, calls.Load())
	}
}
