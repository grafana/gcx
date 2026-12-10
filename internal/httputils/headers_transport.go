package httputils

import (
	"net/http"
	"slices"
	"strings"
)

// HeadersTransport attaches the configured headers to the requests it
// forwards, host-scoped and fail-closed. The headers are a credential for one
// Grafana server authority, so they are only set on requests whose authority
// (host[:port], lowercased) is listed in Hosts. Each redirect hop re-enters
// RoundTrip, so a cross-host redirect is gated by the host check and reaches
// the network without the header — headers set on the request object itself
// would instead follow the redirect, because Go's default redirect policy only
// strips Authorization/Cookie-style headers when the host changes. An empty or
// nil Hosts sends nothing to any host: every caller must name the authority it
// trusts. Callers that carry headers through several layers (for example the
// `gcx api -H` transport wrapping a REST client whose own chain applies the
// configured gateway headers) rely on the transport not clobbering a header an
// outer explicit transport already set, so a header present on the request is
// left untouched.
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
	// Fail closed: no headers, or no known authority, means nothing is sent.
	if len(t.Headers) == 0 || !slices.Contains(t.Hosts, strings.ToLower(req.URL.Host)) {
		return base.RoundTrip(req)
	}
	clone := req.Clone(req.Context())
	for name, value := range t.Headers {
		// Preserve a value an outer explicit transport already set (such as
		// `gcx api -H`): this transport applies the *configured* headers, it
		// must not clobber a caller-supplied override.
		if clone.Header.Get(name) == "" {
			clone.Header.Set(name, value)
		}
	}
	return base.RoundTrip(clone)
}
