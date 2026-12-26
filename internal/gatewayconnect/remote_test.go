package gatewayconnect

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func relayCertificate(t *testing.T) tls.Certificate {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		DNSNames:     []string{"relay.example"},
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     now.Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, leaf, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// Keep these tests and their ancestors serial: netclient clones the process
// default transport, replacing DialContext but preserving DialTLSContext.
func remoteRelay(t *testing.T, authority string, steps ...exchange) {
	t.Helper()
	host, port, explicit := strings.Cut(authority, ":")
	if !explicit {
		port = "443"
	}
	var calls atomic.Int32
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(calls.Add(1)) - 1
		if r.TLS == nil || r.TLS.ServerName != host || r.Host != authority ||
			i >= len(steps) || r.Method+" "+r.RequestURI != steps[i].route {
			t.Errorf("unexpected HTTPS request #%d: %s %s%s", i+1, r.Method, r.Host, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if !slices.Equal(r.Header.Values("Authorization"), []string{"Bearer " + testKey}) ||
			r.Header.Get("Cookie") != "" || r.Header.Get("Proxy-Authorization") != "" || r.Header.Get("X-Api-Key") != "" {
			t.Errorf("unexpected credentials on HTTPS request #%d", i+1)
		}
		w.Header().Set("Set-Cookie", "synthetic=untrusted; Secure; Path=/")
		steps[i].reply(w, r)
	}))
	s.TLS = &tls.Config{Certificates: []tls.Certificate{relayCertificate(t)}}
	s.StartTLS()
	t.Cleanup(func() {
		s.Close()
		if got := int(calls.Load()); got != len(steps) {
			t.Errorf("got %d HTTPS requests, want %d", got, len(steps))
		}
	})

	// Trust just this self-signed leaf; dial only the numeric loopback listener.
	local, ok := s.Listener.Addr().(*net.TCPAddr)
	if !ok || !local.IP.IsLoopback() {
		t.Fatal("relay listener must be loopback")
	}
	roots := x509.NewCertPool()
	roots.AddCert(s.Certificate())
	dialer := tls.Dialer{Config: &tls.Config{RootCAs: roots, ServerName: host}}
	http.DefaultTransport = &http.Transport{
		DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if network != "tcp" || addr != net.JoinHostPort(host, port) {
				t.Errorf("blocked unexpected dial to %s %s", network, addr)
				return nil, fmt.Errorf("unexpected relay destination")
			}
			return dialer.DialContext(ctx, network, local.String())
		},
	}
	// Refuse to start a probe if the production transport loses the local hook.
	_, rt, err := fixture.transport("https://"+authority, time.Second)
	if err != nil || rt == nil || rt.DialTLSContext == nil || rt.Proxy != nil {
		t.Fatal("HTTPS fixture is not isolated")
	}
}

func TestRemoteHTTPSCatalog(t *testing.T) {
	remoteRelay(t, "relay.example", exchange{"GET /v1/models", respond(200,
		`{"data":[{"id":"relay/chat","context_length":8192,"capabilities":{"tools":true}},{"id":"relay/other"}]}`)})
	got := fixture.Inspect(t.Context(), " RELAY.example ", " Bearer "+testKey+" ")
	if got.Code != "" || got.BaseURL != "https://relay.example/v1" || len(got.Models) != 2 ||
		got.Models[0].ID != "relay/chat" || got.Models[0].Context != 8192 || got.Models[0].Tools == nil ||
		!*got.Models[0].Tools || got.Models[1].ID != "relay/other" {
		t.Fatalf("HTTPS catalog: code=%q base=%q models=%d", got.Code, got.BaseURL, len(got.Models))
	}
	assertPrivate(t, got)
}

func TestRemoteHTTPSProbe(t *testing.T) {
	const authority = "relay.example:8443"
	const prefix = "/org/alpha/openai/v1"
	const chat = "POST " + prefix + "/chat/completions"
	for _, tc := range []struct {
		name, code string
		stream     bool
	}{
		{"SSE", "", true},
		{"JSON", "", false},
		{"JSON wrong receipt", "receipt", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := func(w http.ResponseWriter, r *http.Request) {
				checkRound(t, r, 1)
				if tc.stream {
					validCall()(w, r)
					return
				}
				// Some relays ignore stream=true and return one complete message.
				respond(200, fmt.Sprintf(`{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant",
					"tool_calls":[{"id":%q,"type":"function","function":{"name":"studio_check","arguments":%q}}]}}]}`, callID, readyArgs))(w, r)
			}
			second := func(w http.ResponseWriter, r *http.Request) {
				receipt := checkRound(t, r, 2)
				if tc.stream {
					stream(fmt.Sprintf(`{"content":%q}`, receipt))(w, r)
					return
				}
				if tc.code == "receipt" {
					receipt = "wrong-receipt"
				}
				respond(200, fmt.Sprintf(`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":%q}}]}`, receipt))(w, r)
			}
			remoteRelay(t, authority,
				exchange{"GET " + prefix + "/models", respond(200, testCatalog)},
				exchange{chat, first}, exchange{chat, second})
			got := fixture.Probe(t.Context(), authority+prefix+"/chat/completions", testKey, testModel)
			if got.Code != tc.code || got.BaseURL != "https://"+authority+prefix || got.Model != testModel ||
				len(got.Catalog) != 1 || got.Catalog[0].ID != testModel {
				t.Fatalf("HTTPS probe: code=%q base=%q model=%q", got.Code, got.BaseURL, got.Model)
			}
			assertPrivate(t, got, callID, "studio_check", "wrong-receipt")
		})
	}
}

func TestRemoteHTTPSRejectsRedirects(t *testing.T) {
	for round, tc := range []struct {
		name, target string
		status       int
	}{
		{"catalog", "/other/models", http.StatusFound},
		{"tool", "https://other.example/chat", http.StatusTemporaryRedirect},
		{"receipt", "/other/receipt", http.StatusPermanentRedirect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := []exchange{
				{"GET /v1/models", respond(200, testCatalog)},
				{chatRoute, validCall()},
				{chatRoute, nil},
			}
			steps[round].reply = func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, tc.target, tc.status)
			}
			remoteRelay(t, "relay.example", steps[:round+1]...)
			got := fixture.Probe(t.Context(), "https://relay.example", testKey, testModel)
			if got.Code != "redirect" || got.BaseURL != "https://relay.example/v1" {
				t.Errorf("redirect: code=%q base=%q", got.Code, got.BaseURL)
			}
			assertPrivate(t, got, tc.target)
		})
	}
}

func TestRemoteHTTPSRejectsWrongHostname(t *testing.T) {
	remoteRelay(t, "wrong.example")
	got := fixture.Inspect(t.Context(), "https://wrong.example", testKey)
	if got.Code != "tls" || len(got.Models) != 0 {
		t.Errorf("certificate mismatch: code=%q models=%d", got.Code, len(got.Models))
	}
}
