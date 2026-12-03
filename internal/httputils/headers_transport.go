package httputils

import (
	"net/http"
	"slices"
	"strings"
)

// HeadersTransport sets the configured headers on every request it forwards.
// It exists because go-openapi's runtime (v0.33) Submit uses the configured
// *http.Client directly, bypassing TransportConfig.HTTPHeaders, so gateway
// headers must ride on the HTTP client's own transport chain. It clones the
// request before mutating headers because RoundTrip may run concurrently and
// the caller may reuse the request after this transport returns (same contract
// as the host-scoped headersTransport in internal/config, which guards the
// shared REST config transport; this one is for clients dedicated to one host).
//
// Hosts, when non-empty, restricts the headers to requests whose authority
// (host[:port], lowercased) is listed. Each redirect hop re-enters RoundTrip,
// so a cross-host redirect is gated by the host check and reaches the network
// without the header — headers set on the request object itself would instead
// follow the redirect, because Go's default redirect policy only strips
// Authorization/Cookie-style headers when the host changes. Empty Hosts keeps
// the historical unscoped behavior.
type HeadersTransport struct {
	Base    http.RoundTripper
	Headers map[string]string
	Hosts   []string
}

func (t *HeadersTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	if len(t.Headers) == 0 {
		return base.RoundTrip(req)
	}
	if len(t.Hosts) > 0 && !slices.Contains(t.Hosts, strings.ToLower(req.URL.Host)) {
		return base.RoundTrip(req)
	}
	clone := req.Clone(req.Context())
	for name, value := range t.Headers {
		clone.Header.Set(name, value)
	}
	return base.RoundTrip(clone)
}
