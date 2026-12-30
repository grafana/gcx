package flow_test

import (
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/datasources/onboard/flow"
)

func TestRedact(t *testing.T) {
	t.Parallel()
	// Every value below is an obviously fake placeholder.
	tests := []struct {
		name string
		in   string
		gone []string
		keep []string
	}{
		{name: "plain text is unchanged", in: "HTTP 403: permission denied on project example-proj-a", keep: []string{"permission denied", "example-proj-a"}},
		{name: "pem block", in: "bad key -----BEGIN PRIVATE KEY-----\nFAKEFAKEFAKE\n-----END PRIVATE KEY----- end", gone: []string{"FAKEFAKEFAKE"}, keep: []string{"bad key", "end"}},
		{name: "escaped one-line pem", in: `{"private_key":"-----BEGIN PRIVATE KEY-----\nFAKEFAKEFAKE\n-----END PRIVATE KEY-----\n"}`, gone: []string{"FAKEFAKEFAKE"}},
		{name: "bearer header", in: "Authorization: Bearer fake-token-value-123", gone: []string{"fake-token-value-123"}, keep: []string{"Authorization"}},
		{name: "google token", in: "token ya29.fake-token-value rejected", gone: []string{"ya29.fake-token-value"}, keep: []string{"rejected"}},
		{name: "jwt", in: "assertion eyJhbGciOiJSUzI1NiJ9.eyJpc3MiOiJmYWtlIn0.ZmFrZXNpZw bad", gone: []string{"eyJhbGciOiJSUzI1NiJ9"}, keep: []string{"bad"}},
		{name: "json secret field", in: `{"client_secret": "fake-secret-value", "error": "invalid_client"}`, gone: []string{"fake-secret-value"}, keep: []string{"invalid_client"}},
		{name: "query secret", in: "client_secret=fake-secret-value&grant_type=client_credentials", gone: []string{"fake-secret-value"}, keep: []string{"grant_type=client_credentials"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := flow.Redact(tt.in)
			for _, g := range tt.gone {
				if strings.Contains(got, g) {
					t.Errorf("secret %q survived: %q", g, got)
				}
			}
			for _, k := range tt.keep {
				if !strings.Contains(got, k) {
					t.Errorf("%q was removed: %q", k, got)
				}
			}
		})
	}
}
