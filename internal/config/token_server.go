package config

import (
	"os"
	"strings"
	"unicode"
)

// TokenAsServerError reports that a server value starts with a Grafana token
// prefix rather than a URL and was rejected before any network call or printing.
type TokenAsServerError struct {
	Source string
}

func (e TokenAsServerError) Error() string {
	return e.Source + " starts with a Grafana token prefix, so it is a token rather than a URL. gcx did not contact it or print it."
}

// LooksLikeToken reports whether a server value is a Grafana credential,
// usually pasted into the wrong prompt or config field. Such a value must never
// be resolved or printed: it would leak in a DNS query and in error output.
func LooksLikeToken(server string) bool {
	host := strings.ToLower(server)
	// Pasted tokens often arrive quoted or as an Authorization header copied
	// from a curl command, either bare or after a scheme, so peel those off in
	// any order.
	for {
		prev := host
		host = strings.TrimLeftFunc(host, func(r rune) bool {
			return unicode.IsSpace(r) || r == '"' || r == '\''
		})
		host = strings.TrimPrefix(host, "https://")
		host = strings.TrimPrefix(host, "http://")
		host = strings.TrimPrefix(host, "authorization:")
		for _, scheme := range []string{"bearer", "token"} {
			if rest, ok := strings.CutPrefix(host, scheme); ok && rest != "" && unicode.IsSpace(rune(rest[0])) {
				host = rest
			}
		}
		if host == prev {
			break
		}
	}
	// Lowercased prefixes of service account tokens, Grafana Cloud access
	// policy tokens and legacy API keys (base64 of `{"k":"`).
	for _, prefix := range []string{"glsa_", "glc_", "eyjrijoi"} {
		if strings.HasPrefix(host, prefix) {
			return true
		}
	}
	return false
}

// DisplayServer returns server for use in messages, hiding a token saved as a
// server.
func DisplayServer(server string) string {
	if LooksLikeToken(server) {
		return "<token hidden>"
	}
	return server
}

func tokenServerSource(server string) string {
	if envServer := os.Getenv("GRAFANA_SERVER"); envServer != "" && envServer == server {
		return "The GRAFANA_SERVER value"
	}
	return "The configured server value"
}
