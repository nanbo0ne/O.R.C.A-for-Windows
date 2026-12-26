package gatewayconnect

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/netclient"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider/openai"
)

type Model struct {
	ID      string `json:"id"`
	Context int    `json:"context"`
	Tools   *bool  `json:"tools,omitempty"`
	Vision  *bool  `json:"vision,omitempty"`
}
type Service struct {
	BaseURL string  `json:"baseUrl"`
	Models  []Model `json:"models"`
	Code    string  `json:"code"`
	// Metadata never crosses the bridge; the host consumes only the fields needed for the selected model.
	Metadata []openai.ModelMetadata `json:"-"`
}

// lastStatus belongs to one synchronous connection attempt. The endpoint
// can echo secrets, so only a classification, not its response, reaches the UI.
type probeTransport struct {
	*http.Transport
	lastStatus atomic.Int32
}

func (t *probeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := t.Transport.RoundTrip(req)
	if res != nil {
		t.lastStatus.Store(int32(res.StatusCode))
	}
	return res, err
}

// Client uses the same proxy preferences as the eventual conversation. No
// redirects, ambient cookies or credentials from other sources are inherited.
type Client struct{ Network netclient.ProxySpec }

func (c Client) transport(endpoint string, timeout time.Duration) (*http.Client, *probeTransport, error) {
	u, _ := url.Parse(endpoint)
	spec := c.Network
	if DirectRoute(u) {
		spec = netclient.ProxySpec{Mode: netclient.ModeOff}
	}
	tr, err := netclient.NewTransport(spec, netclient.TransportOptions{
		DialTimeout: 8 * time.Second, TLSHandshakeTimeout: 8 * time.Second,
	})
	if err != nil {
		return nil, nil, err
	}
	tr.DisableKeepAlives = true
	tr.MaxResponseHeaderBytes = 64 << 10
	rt := &probeTransport{Transport: tr}
	return &http.Client{Timeout: timeout, Transport: rt, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, rt, nil
}

func failure(ctx context.Context, status int, err error) string {
	var netErr net.Error
	var badCert *tls.CertificateVerificationError
	switch {
	case errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled):
		return "cancelled"
	case errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	case errors.As(err, &badCert):
		return "tls"
	case status == 401 || status == 403:
		return "auth"
	case status >= 300 && status < 400:
		return "redirect"
	case status == 404 || status == 405:
		return "path"
	case status == 429 || status == 503:
		return "busy"
	case status >= 500:
		return "server"
	case status >= 400:
		return "request"
	case status == 0:
		return "offline"
	default:
		return "format"
	}
}

func CleanKey(v string) (string, bool) {
	v = strings.TrimSpace(v)
	if strings.ContainsAny(v, "\r\n") {
		return "", false
	}
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[0] == v[len(v)-1] {
		v = strings.TrimSpace(v[1 : len(v)-1])
		if v == "" {
			return "", false
		}
	}
	const header = "Authorization:"
	if len(v) >= len(header) && strings.EqualFold(v[:len(header)], header) {
		v = strings.TrimSpace(v[len(header):])
		if len(v) < 7 || !strings.EqualFold(v[:7], "Bearer ") {
			return "", false
		}
	}
	if strings.EqualFold(v, "Bearer") {
		return "", false
	}
	if len(v) >= 7 && strings.EqualFold(v[:7], "Bearer ") {
		v = strings.TrimSpace(v[7:])
	}
	return v, len(v) <= 4096 && strings.IndexFunc(v, func(r rune) bool { return r < 33 || r > 126 || r == '"' || r == '\'' || r == '#' }) < 0
}
func ValidModel(id string) bool {
	return len(id) > 0 && len(id) <= 512 && strings.TrimSpace(id) == id &&
		strings.IndexFunc(id, func(r rune) bool { return unicode.IsControl(r) || unicode.In(r, unicode.Bidi_Control) }) < 0 && config.IsLikelyChatModel(id)
}

func gatewayEndpoint(address, token string) (Service, string) {
	s := Service{Models: []Model{}}
	base, err := Normalize(address)
	if err != nil {
		s.Code = "address"
		return s, ""
	}
	key, ok := CleanKey(token)
	if !ok || key != "" && (strings.Contains(uPath(base), key) || strings.Contains(strings.ToLower(base), strings.ToLower(key)) && len(key) >= 8) {
		s.Code = "key"
		return s, ""
	}
	s.BaseURL = base
	return s, key
}

func (c Client) Inspect(ctx context.Context, address, token string) Service {
	s, key := gatewayEndpoint(address, token)
	if s.Code != "" {
		return s
	}
	base := s.BaseURL
	candidates := []string{base}
	u, _ := url.Parse(base)
	switch {
	case u.Path == "/api/v1":
		candidates = append(candidates, strings.TrimSuffix(base, "/api/v1")+"/v1")
	case !strings.HasSuffix(u.Path, "/v1"):
		candidates = append(candidates, base+"/v1")
	case u.Path == "/v1":
		candidates = append(candidates, strings.TrimSuffix(base, "/v1"))
	}
	ctx, cancel := context.WithTimeout(ctx, 16*time.Second)
	defer cancel()
	for _, endpoint := range candidates {
		client, rt, err := c.transport(endpoint, 12*time.Second)
		if err != nil {
			s.Code = "proxy"
			return s
		}
		meta, err := openai.InspectModelCatalog(ctx, client, endpoint+"/models", key)
		if err != nil {
			s.Code = failure(ctx, int(rt.lastStatus.Load()), err)
			if s.Code == "path" || s.Code == "format" {
				continue
			}
			return s
		}
		seen := map[string]bool{}
		for _, item := range meta {
			if !ValidModel(item.ID) || seen[item.ID] || key != "" && strings.Contains(item.ID, key) {
				continue
			}
			if item.ContextWindow < 512 || item.ContextWindow > 64<<20 {
				item.ContextWindow = 0
				item.ContextWindowConfirmed = false
				item.ContextReason = ""
			}
			s.Models = append(s.Models, Model{ID: item.ID, Context: item.ContextWindow, Tools: item.ToolUse, Vision: item.Vision})
			s.Metadata = append(s.Metadata, item)
			seen[item.ID] = true
			if len(s.Models) == 256 {
				break
			}
		}
		s.BaseURL = endpoint
		s.Code = ""
		if len(s.Models) == 0 {
			s.Code = "empty"
		}
		return s
	}
	return s
}

func uPath(base string) string {
	u, _ := url.Parse(base)
	return u.Path
}
