package gatewayconnect

import (
	"net/url"
	"strings"
	"testing"
)

func TestGatewayDirectRoutes(t *testing.T) {
	for raw, direct := range map[string]bool{
		"http://192.168.16.25:18182/v1": true, "https://[fd12:345::1]/team": true,
		"https://relay.example/v1": false, "https://api.example.org": false,
		"https://198.51.100.12/v1": false,
	} {
		u, err := url.Parse(raw)
		if err != nil || DirectRoute(u) != direct {
			t.Errorf("route mismatch: %s", raw)
		}
	}
}

func TestNormalizeGatewayURL(t *testing.T) {
	for raw, want := range map[string]string{
		" relay.example ":           "https://relay.example/v1",
		"“https://relay.example”":   "",
		"HTTPS://RELAY.example/v1/": "https://relay.example/v1",
		"https：／／Relay。example／team／v1／chat／completions": "https://relay.example/team/v1",
		"relay.example/api/groups/v1/models":             "https://relay.example/api/groups/v1",
		"https:/relay.example/gateway/v1/v1/":            "https://relay.example/gateway/v1",
		"'relay.example:8443/api/v1/responses'":          "https://relay.example:8443/api/v1",
		"https://relay.example/api":                      "https://relay.example/api",
		"https://[2001:db8::1]:443/tenant/v1":            "https://[2001:db8::1]:443/tenant/v1",
		"http://192.168.1.36:8080/v1":                    "http://192.168.1.36:8080/v1",
		"relay.example/研发/v1":                            "https://relay.example/%E7%A0%94%E5%8F%91/v1",
	} {
		got, err := Normalize(raw)
		if got != want || (err != nil) != (want == "") {
			t.Errorf("Normalize(%q) = %q, %v", raw, got, err)
			continue
		}
		if err == nil {
			if next, e := Normalize(got); next != want || e != nil {
				t.Errorf("not idempotent: %s", got)
			}
		}
	}
}

func TestNormalizeRejectsUnsafeEndpoints(t *testing.T) {
	for _, raw := range []string{
		"", " ", "1234", ":8080", "0.0.0.0:80", "https://api:65536", "127.1", "0177.0.0.1", "2130706433",
		"ftp://relay.example", "https://", "http://public.example/v1", "https://-name.example", "a..example", "name.example:",
		"https://user:secret@relay.example", "relay.example?key=fake", "relay.example#fragment",
		"relay.example\\evil", "relay.example/%2e%2e", "relay.example/../v1", "relay.example/./v1",
		"relay.example/a%2fb", "relay.example/%5cfoo", "relay.example/%252e%252e/v1", "relay.example/a%00b",
		"relay.example/a%3fkey=fake", "relay.example/a%23b", "relay.example/%0d%0a", "relay.example/%ff",
		"relay.example/a//v1", "relay.example/a:1", "relay.example/a;b", "relay.example/a b",
		"relay.example/a\r\nX-Test:bad", "relay.example/" + strings.Repeat("a", 1024),
	} {
		if got, err := Normalize(raw); err != errAddress || got != "" {
			t.Errorf("accepted invalid endpoint %q", raw)
		}
	}
}

func TestGatewayKeyAndModelValidation(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"", ""}, {"  ", ""}, {"  bEaReR  fake-token+/=  ", "fake-token+/="},
		{" Authorization: Bearer fixture-key ", "fixture-key"}, {"\"fixture-key\"", "fixture-key"},
		{"BearerPrefix", "BearerPrefix"}, {strings.Repeat("x", 4096), strings.Repeat("x", 4096)},
	} {
		if got, ok := CleanKey(tc.input); !ok || got != tc.want {
			t.Errorf("CleanKey rejected or changed a valid key of length %d", len(tc.input))
		}
	}
	for _, input := range []string{
		"a b", "Bearer a\tb", "a\r\nX-Test:bad", "a\x00b", "a\x7fb", "a\u00a0b",
		"Bearer", "Authorization: Basic YWJj", "Authorization: Bearer", "''", "Bearer \r\nother",
		"a\"b", "a'b", "a#b", strings.Repeat("x", 4097),
	} {
		if _, ok := CleanKey(input); ok {
			t.Errorf("accepted unsafe key of length %d", len(input))
		}
	}
	for _, id := range []string{"test/chat:latest", strings.Repeat("x", 512)} {
		if !ValidModel(id) {
			t.Errorf("rejected valid chat model %q", id)
		}
	}
	for _, id := range []string{
		"", " chat", "chat ", "a\nb", "a\u202eb", "a\u2066b", strings.Repeat("x", 513),
		"fake/text-embedding-small", "mock-rerank", "test/tts",
	} {
		if ValidModel(id) {
			t.Errorf("accepted invalid or non-chat model %q", id)
		}
	}
}
