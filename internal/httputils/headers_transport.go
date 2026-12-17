package httputils

import (
	"net/http"
	"slices"
	"strings"
)

// HeadersTransport attaches the configured headers to the requests it
// forwards, authority-scoped and fail-closed. The headers are a credential for
// one Grafana server authority, so they are only set on requests whose
// scheme-qualified authority (scheme://host[:port], lowercased) is listed in
// Hosts. The scheme is part of the identity: a host that downgrades from https
// to http must not receive the credential over plaintext. Each redirect hop
// re-enters RoundTrip, so a cross-host redirect is gated by the authority
// check and reaches the network without the header — headers set on the
// request object itself would instead follow the redirect, because Go's
// default redirect policy only strips Authorization/Cookie-style headers when
// the host changes. An empty or nil Hosts sends nothing to any host: every
// caller must name the authority it trusts. Callers that carry headers through
// several layers (for example the `gcx api -H` transport wrapping a REST
// client whose own chain applies the configured gateway headers) rely on the
// transport not clobbering a header an outer explicit transport already set,
// so a header present on the request is left untouched.
type HeadersTransport struct {
	Base    http.RoundTripper
	Headers map[string]string
	// Hosts lists the scheme-qualified authorities allowed to receive the
	// headers, e.g. "https://g.example".
	Hosts []string
}

// requestAuthority returns the lowercased scheme-qualified authority a request
// is headed for (e.g. "https://g.example"). Comparing the scheme stops an
// https-to-http redirect on the same host from receiving the credential over
// plaintext; port-then-scheme equality is the complete identity.
func requestAuthority(req *http.Request) string {
	return strings.ToLower(req.URL.Scheme) + "://" + strings.ToLower(req.URL.Host)
}

func (t *HeadersTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	// Fail closed: no headers, or no known authority, means nothing is sent.
	if len(t.Headers) == 0 || !slices.Contains(t.Hosts, requestAuthority(req)) {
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
