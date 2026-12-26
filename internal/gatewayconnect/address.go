// Package gatewayconnect checks an explicitly supplied third-party API endpoint.
// It never discovers services or borrows credentials from the signed-in account.
package gatewayconnect

import (
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var errAddress = errors.New("invalid API endpoint")

// DirectRoute applies to explicitly entered private IP gateways. Keep setup
// requests and the saved provider on the same network route; never infer a
// route for a public hostname from temporary DNS results.
func DirectRoute(u *url.URL) bool {
	if u == nil {
		return false
	}
	ip, err := netip.ParseAddr(u.Hostname())
	return err == nil && (ip.Unmap().IsPrivate() || ip.Unmap().IsLoopback())
}

// Normalize fixes copy-and-paste errors without guessing a provider or changing
// an explicit path prefix. A bare domain always means HTTPS.
func Normalize(raw string) (string, error) {
	raw = strings.Trim(strings.TrimSpace(raw), "\"'\x60")
	// Reaccept encoded UTF-8 produced by url.String, but never encoded
	// separators, ASCII, nested escapes or malformed byte sequences.
	if strings.Contains(raw, "%") {
		for i := 0; i < len(raw); i++ {
			if raw[i] != '%' {
				continue
			}
			if i+2 >= len(raw) || raw[i+1] < '8' {
				return "", errAddress
			}
			i += 2
		}
		decoded, err := url.PathUnescape(raw)
		if err != nil {
			return "", errAddress
		}
		raw = decoded
	}
	if len(raw) > 1024 || raw == "" || !utf8.ValidString(raw) || strings.ContainsAny(raw, "?#@\\%") ||
		strings.IndexFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return "", errAddress
	}
	raw = strings.NewReplacer("：", ":", "／", "/", "。", ".").Replace(raw)
	if !strings.Contains(raw, "://") {
		switch {
		case strings.HasPrefix(raw, "https:/"):
			raw = "https://" + strings.TrimPrefix(raw, "https:/")
		case strings.HasPrefix(raw, "http:/"):
			raw = "http://" + strings.TrimPrefix(raw, "http:/")
		default:
			raw = "https://" + raw
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Opaque != "" || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || strings.HasSuffix(u.Host, ":") {
		return "", errAddress
	}
	host := strings.ToLower(u.Hostname())
	// Plaintext is only valid for an explicitly entered private-network URL.
	if ip, e := netip.ParseAddr(host); e == nil {
		if ip.Zone() != "" || ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() ||
			u.Scheme == "http" && !(ip.Unmap().IsPrivate() || ip.Unmap().IsLoopback()) {
			return "", errAddress
		}
		host = ip.String()
	} else if host != "localhost" && (u.Scheme != "https" || !validHostname(host)) {
		return "", errAddress
	}
	if port := u.Port(); port != "" {
		n, e := strconv.ParseUint(port, 10, 16)
		if e != nil || n == 0 {
			return "", errAddress
		}
		u.Host = net.JoinHostPort(host, strconv.Itoa(int(n)))
	} else if strings.Contains(host, ":") {
		u.Host = "[" + host + "]"
	} else {
		u.Host = host
	}
	path := strings.TrimRight(u.Path, "/")
	for _, part := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		if part == "." || part == ".." || strings.ContainsAny(part, ":;") {
			return "", errAddress
		}
	}
	if strings.Contains(path, "//") {
		return "", errAddress
	}
	for _, suffix := range []string{"/chat/completions", "/completions", "/responses", "/messages", "/models"} {
		if strings.HasSuffix(path, suffix) {
			path = strings.TrimSuffix(path, suffix)
			break
		}
	}
	for strings.HasSuffix(path, "/v1/v1") {
		path = strings.TrimSuffix(path, "/v1")
	}
	if path == "" {
		path = "/v1"
	}
	u.Path = path
	u.RawPath = ""
	return u.String(), nil
}

func validHostname(host string) bool {
	if len(host) > 253 || !strings.Contains(host, ".") {
		return false
	}
	for _, part := range strings.Split(host, ".") {
		if len(part) == 0 || len(part) > 63 || part[0] == '-' || part[len(part)-1] == '-' {
			return false
		}
		for _, c := range part {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	last := host[strings.LastIndexByte(host, '.')+1:]
	return strings.IndexFunc(last, unicode.IsLetter) >= 0
}
