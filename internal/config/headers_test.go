package config_test

import (
	"testing"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/secrets"
)

// Custom headers carry authentication (e.g. a gateway header for Grafana
// hosted behind a reverse proxy), so malformed ones must fail closed and
// their values must be redacted in `config view` unless --raw.

// Host lists are scheme-qualified so the transport can refuse an https-to-http
// downgrade on a redirect: same host and port over a different scheme must not
// receive the gateway credential.
func TestHeaderHostsAreSchemeQualified(t *testing.T) {
	if got := config.HeaderHosts(config.GrafanaConfig{Server: "https://g.example"}); len(got) != 1 || got[0] != "https://g.example" {
		t.Fatalf("expected [https://g.example], got %v", got)
	}
	// An http server gets its own scheme-qualified authority, distinct from an
	// https one on the same host.
	if got := config.HeaderHosts(config.GrafanaConfig{Server: "http://g.example:3000"}); len(got) != 1 || got[0] != "http://g.example:3000" {
		t.Fatalf("expected [http://g.example:3000], got %v", got)
	}
}

func TestGrafanaConfig_Validate_RejectsInvalidHeaders(t *testing.T) {
	cases := []struct {
		name    string
		headers map[string]string
	}{
		{"empty header name", map[string]string{"": "value"}},
		{"CRLF in header name", map[string]string{"X-A\r\nB": "value"}},
		{"CRLF in header value", map[string]string{"X-A": "value\r\nInjected"}},
		// Names differing only by case would be applied in random map order.
		{"case-differing header names", map[string]string{"x-a": "v1", "X-A": "v2"}},
		// A name that is not a valid HTTP field token (RFC 7230) — e.g. from a
		// `--header 'X-Auth-Token: a=b'` flag misspelled with ':' — would fail
		// every request at the transport with "net/http: invalid header field".
		{"space and colon in header name", map[string]string{"X-Auth-Token: a": "b"}},
		{"space in header name", map[string]string{"X Auth": "value"}},
		{"tab in header name", map[string]string{"X-A\tB": "value"}},
		{"NUL in header value", map[string]string{"X-A": "value\x00Injected"}},
		{"DEL in header value", map[string]string{"X-A": "value\x7f"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := config.GrafanaConfig{
				Server:   "https://grafana.example.com",
				OrgID:    1,
				APIToken: "glsa_test",
				Headers:  tc.headers,
			}
			if err := g.Validate(t.Context(), "test"); err == nil {
				t.Fatalf("expected validation error for headers %v", tc.headers)
			}
		})
	}
}

// Valid headers — including a horizontal tab in a value, which RFC 7230
// allows — must still pass validation.
func TestGrafanaConfig_Validate_AcceptsValidHeaders(t *testing.T) {
	g := config.GrafanaConfig{
		Server:   "https://grafana.example.com",
		OrgID:    1,
		APIToken: "glsa_test",
		Headers:  map[string]string{"X-Auth-Token": "abc123", "X-Notes": "a\tb"},
	}
	if err := g.Validate(t.Context(), "test"); err != nil {
		t.Fatalf("unexpected validation error for valid headers: %v", err)
	}
}

// A custom Authorization header would silently conflict with the configured
// auth: it overrides the token/basic credential in token and basic modes, and
// is itself overridden by the OAuth refresh transport. Reject it so auth is
// unambiguous — dedicated auth fields win.
func TestGrafanaConfig_Validate_RejectsAuthorizationHeader(t *testing.T) {
	for _, name := range []string{"Authorization", "authorization", "AUTHORIZATION"} {
		t.Run(name, func(t *testing.T) {
			g := config.GrafanaConfig{
				Server:   "https://grafana.example.com",
				OrgID:    1,
				APIToken: "glsa_test",
				Headers:  map[string]string{name: "Bearer custom"},
			}
			if err := g.Validate(t.Context(), "test"); err == nil {
				t.Fatalf("expected validation error for %q header", name)
			}
		})
	}
}

func TestConfigView_RedactsHeaderValues(t *testing.T) {
	g := config.GrafanaConfig{
		Server:   "https://grafana.example.com",
		APIToken: "glsa_test",
		Headers:  map[string]string{"X-Auth-Token": "secret-value", "X-Empty": ""},
	}
	if err := secrets.Redact(&g); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got, want := g.Headers["X-Auth-Token"], "**REDACTED**"; got != want {
		t.Errorf("expected %q, got %q", want, got)
	}
	if got := g.Headers["X-Empty"]; got != "" {
		t.Errorf("empty value should stay empty, got %q", got)
	}
}
