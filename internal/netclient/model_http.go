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

// NewModelEndpointClient applies a single-hop policy to an explicit endpoint.
// Keep NewModelHTTPClient's proxy, connection pool and portable QA restrictions.
func NewModelEndpointClient(spec ProxySpec, opts TransportOptions, supplied *http.Client) (*http.Client, error) {
	client, err := NewModelHTTPClient(spec, opts, supplied)
	if err != nil {
		return nil, err
	}
	next := client.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	return &http.Client{
		Transport:     modelEndpointTransport{next},
		Timeout:       client.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, nil
}

type modelEndpointTransport struct{ http.RoundTripper }

func (tr modelEndpointTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// Keep the original available to request observers, but do not let the
	// transport rewind a consumed POST outside the explicit retry loop.
	if req.GetBody != nil && req.Method == http.MethodPost {
		req = req.WithContext(req.Context())
		req.GetBody = nil
	}
	resp, err := tr.RoundTripper.RoundTrip(req)
	if err != nil || resp == nil || resp.StatusCode < 300 || resp.StatusCode >= 400 {
		return resp, err
	}
	// net/http parses Location before CheckRedirect. Even malformed redirects
	// must be terminal statuses, never retryable errors or echoed response data.
	if resp.Body != nil {
		resp.Body.Close()
	}
	blocked := *resp
	blocked.Header = make(http.Header)
	blocked.Body = http.NoBody
	blocked.ContentLength = 0
	return &blocked, nil
}

func (tr modelEndpointTransport) CloseIdleConnections() {
	if closer, ok := tr.RoundTripper.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

// ModelBalanceClient applies the same single-hop policy to a configured balance endpoint.
func ModelBalanceClient(c *http.Client, balance string) *http.Client {
	if balance == "" {
		return c
	}
	if c == nil {
		c = http.DefaultClient
	}
	// A supplied client needs no proxy parsing; QA builds its own transport.
	client, _ := NewModelEndpointClient(ProxySpec{}, TransportOptions{}, c)
	return client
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
