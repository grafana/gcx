package httputils

import (
	"maps"
	"net/http"
	"net/url"
	"strings"
)

// HeadersTransport adds gateway headers only to the configured HTTP origin.
// Attaching them to a transport-local clone keeps net/http from forwarding
// them when it constructs a redirect request for another origin.
type HeadersTransport struct {
	base    http.RoundTripper
	headers map[string]string
	origin  *url.URL
}

// WithHeaders leaves headerless transports alone. Only a valid, explicit
// HTTP(S) destination can receive headers.
func WithHeaders(base http.RoundTripper, headers map[string]string, destination string) http.RoundTripper {
	if len(headers) == 0 {
		return base
	}
	origin := credentialOrigin(destination)
	if origin == nil {
		return base
	}
	if base == nil {
		base = http.DefaultTransport
	}
	return &HeadersTransport{base: base, headers: maps.Clone(headers), origin: origin}
}

func (t *HeadersTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !matchesCredentialOrigin(t.origin, req) {
		return t.base.RoundTrip(req)
	}
	clone := req.Clone(req.Context())
	if clone.Header == nil {
		clone.Header = make(http.Header)
	}
	for name, value := range t.headers {
		clone.Header.Set(name, value)
	}
	return t.base.RoundTrip(clone)
}

func credentialOrigin(destination string) *url.URL {
	origin, err := url.Parse(destination)
	if err != nil || origin.Hostname() == "" || origin.User != nil ||
		(origin.Scheme != "http" && origin.Scheme != "https") {
		return nil
	}
	return origin
}

func matchesCredentialOrigin(origin *url.URL, req *http.Request) bool {
	if origin == nil || !strings.EqualFold(req.URL.Scheme, origin.Scheme) ||
		!sameHTTPAuthority(origin, req.URL) {
		return false
	}
	// An explicit Host override can otherwise route to a different virtual host.
	return req.Host == "" || req.Host == req.URL.Host ||
		sameHTTPAuthority(origin, &url.URL{Host: req.Host})
}

func sameHTTPAuthority(origin, other *url.URL) bool {
	return strings.EqualFold(origin.Hostname(), other.Hostname()) &&
		effectiveHTTPPort(origin, origin.Scheme) == effectiveHTTPPort(other, origin.Scheme)
}

func effectiveHTTPPort(u *url.URL, scheme string) string {
	if port := u.Port(); port != "" {
		return port
	}
	if scheme == "https" {
		return "443"
	}
	return "80"
}
