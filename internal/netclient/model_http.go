package netclient

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

var portableQAModelHTTP atomic.Bool

// EnablePortableQAModelHTTP is a one-way restriction for the portable QA
// executable. It does not change http.DefaultTransport or non-model clients.
func EnablePortableQAModelHTTP() {
	portableQAModelHTTP.Store(true)
}

func localModelIP(host string) bool {
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Zone() == "" && (ip.Unmap().IsLoopback() || ip.Unmap().IsPrivate())
}

// PortableQAModelURLAllowed is shared by the settings form and the final request.
func PortableQAModelURLAllowed(u *url.URL) bool {
	return u != nil && (u.Scheme == "http" || u.Scheme == "https") &&
		u.Opaque == "" && u.User == nil && u.Fragment == "" &&
		(strings.EqualFold(u.Hostname(), "localhost") || localModelIP(u.Hostname()))
}

// NewModelHTTPClient preserves the caller's supplied client outside portable QA.
// QA never inherits a proxy, custom dialer, redirect handler or cookie jar.
func NewModelHTTPClient(spec ProxySpec, opts TransportOptions, supplied *http.Client) (*http.Client, error) {
	if !portableQAModelHTTP.Load() {
		if supplied != nil {
			return supplied, nil
		}
		return NewHTTPClient(spec, opts)
	}
	dialer := &net.Dialer{Timeout: opts.DialTimeout, KeepAlive: opts.KeepAlive}
	tr := &http.Transport{
		ForceAttemptHTTP2:     true,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   opts.TLSHandshakeTimeout,
		ResponseHeaderTimeout: opts.ResponseHeaderTimeout,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			// Pin localhost without DNS or hosts-file resolution, preserving
			// the request's Host header and TLS server name.
			if strings.EqualFold(host, "localhost") {
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
				if err == nil || ctx.Err() != nil {
					return conn, err
				}
				return dialer.DialContext(ctx, network, net.JoinHostPort("::1", port))
			}
			if !localModelIP(host) {
				return nil, errNonLocalModel
			}
			return dialer.DialContext(ctx, network, addr)
		},
	}
	client := &http.Client{
		Transport:     qaModelTransport{tr},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if supplied != nil {
		client.Timeout = supplied.Timeout
	}
	return client, nil
}

var errNonLocalModel = errors.New("portable QA: non-local model request rejected")

type qaModelTransport struct{ *http.Transport }

func (tr qaModelTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !PortableQAModelURLAllowed(req.URL) {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, errNonLocalModel
	}
	return tr.Transport.RoundTrip(req)
}
