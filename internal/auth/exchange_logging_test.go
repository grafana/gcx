package auth_test

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/auth"
	"github.com/grafana/gcx/internal/httputils"
	"github.com/grafana/gcx/internal/logs"
	"github.com/grafana/grafana-app-sdk/logging"
)

// TestTokenExchanges_PayloadLoggingOmitsSecrets checks that with
// --insecure-log-http-payload set, the OAuth code exchanges still log method,
// status and duration, but none of the credentials they send or receive.
func TestTokenExchanges_PayloadLoggingOmitsSecrets(t *testing.T) {
	const (
		code         = "synthetic-code-1111"
		codeVerifier = "synthetic-verifier-2222"
		accessToken  = "synthetic-access-token-3333"
		refreshToken = "synthetic-refresh-token-4444"
	)
	// One body that both exchanges accept.
	respBody := `{"access_token":"` + accessToken + `","data":{"token":"` + accessToken +
		`","refresh_token":"` + refreshToken + `","api_endpoint":"https://example.grafana.net"}}`

	tests := []struct {
		name     string
		exchange func(ctx context.Context, url string) error
	}{
		{
			name: "stack exchange",
			exchange: func(ctx context.Context, url string) error {
				_, err := auth.ExchangeCodeForToken(ctx, url, code, codeVerifier)
				return err
			},
		},
		{
			name: "grafana.com exchange",
			exchange: func(ctx context.Context, url string) error {
				_, err := auth.ExchangeGCOMToken(ctx, url, code, codeVerifier)
				return err
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(respBody))
			}))
			defer server.Close()

			var buf bytes.Buffer
			level := new(slog.LevelVar)
			level.Set(slog.LevelDebug)
			logger := logging.NewSLogLogger(logs.NewHandler(&buf, &logs.Options{Level: level}))
			ctx := httputils.WithPayloadLogging(logging.Context(t.Context(), logger), true)

			if err := tt.exchange(ctx, server.URL); err != nil {
				t.Fatalf("exchange: %v", err)
			}

			out := buf.String()
			for _, want := range []string{"http response", "POST", "200", "duration"} {
				if !strings.Contains(out, want) {
					t.Errorf("log missing %q:\n%s", want, out)
				}
			}
			for _, secret := range []string{code, codeVerifier, accessToken, refreshToken, "http request dump", "http response dump"} {
				if strings.Contains(out, secret) {
					t.Errorf("log contains %q:\n%s", secret, out)
				}
			}
		})
	}
}
