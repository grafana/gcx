package httputils

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// FollowSameOriginRedirects is an http.Client CheckRedirect that follows a
// redirect only within the origin of the first request: same scheme, host and
// port, with default ports normalised. A redirect to another origin is not
// followed, and the client returns the 3xx response instead. Go drops
// Authorization on such a redirect, but client-go's bearer and basic auth
// round trippers add it back on every request, so following it would send
// the stack's credentials to the other host.
func FollowSameOriginRedirects(req *http.Request, via []*http.Request) error {
	if !sameOrigin(req.URL, via[0].URL) {
		return http.ErrUseLastResponse
	}
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	return nil
}

func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) &&
		strings.EqualFold(a.Hostname(), b.Hostname()) &&
		effectivePort(a) == effectivePort(b)
}

func effectivePort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return "443"
	case "http":
		return "80"
	}
	return ""
}
