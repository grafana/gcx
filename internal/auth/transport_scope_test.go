package auth_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/auth"
	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/providers"
	"github.com/stretchr/testify/require"
)

func TestRefreshTransportScopesRedirects(t *testing.T) {
	tests := []struct {
		name, destination string
		allowed           bool
	}{
		{"same origin", "https://proxy.invalid/next", true},
		{"different host", "https://other.invalid/next", false},
		{"subdomain", "https://sub.proxy.invalid/next", false},
		{"scheme downgrade", "http://proxy.invalid/next", false},
		{"different port", "https://proxy.invalid:8443/next", false},
		{"explicit default port", "https://proxy.invalid:443/next", true},
	}
	for _, tt := range tests {
		for _, callerSetsBearer := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/caller sets bearer=%t", tt.name, callerSetsBearer), func(t *testing.T) {
				calls := 0
				base := testRoundTripFunc(func(req *http.Request) (*http.Response, error) {
					calls++
					require.Equal(t, "Bearer dummy-token", req.Header.Get("Authorization"))
					response := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: req}
					if calls == 1 {
						response.StatusCode = http.StatusFound
						response.Header.Set("Location", tt.destination)
					}
					return response, nil
				})
				transport := &auth.RefreshTransport{ProxyEndpoint: "https://proxy.invalid", Token: "dummy-token", Base: base}
				client := &http.Client{Transport: transport}
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://proxy.invalid/start", nil)
				require.NoError(t, err)
				if callerSetsBearer {
					req.Header.Set("Authorization", "Bearer dummy-token")
				}
				resp, err := client.Do(req)
				if tt.allowed {
					require.NoError(t, err)
					resp.Body.Close()
					require.Equal(t, 2, calls)
				} else {
					require.Error(t, err)
					require.Equal(t, 1, calls)
				}
			})
		}
	}
}

func TestRefreshTransportPreservesCloudProviderAuth(t *testing.T) {
	seen := make(chan string, 1)
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(sink.Close)
	cfg, err := config.NewNamespacedRESTConfig(t.Context(), config.Context{Name: "oauth", Grafana: &config.GrafanaConfig{Server: "https://stack.grafana.net", StackID: 12345, AuthMethod: "oauth", ProxyEndpoint: "https://proxy.grafana.net", OAuthToken: "dummy-oauth-token", OAuthTokenExpiresAt: "2099-01-01T00:00:00Z"}})
	require.NoError(t, err)
	cloudCfg := providers.CloudRESTConfig{RESTConfig: &cfg.Config}
	client, err := cloudCfg.HTTPClient(t.Context())
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, sink.URL, nil)
	require.NoError(t, err)
	req.SetBasicAuth("12345", "dummy-cloud-token")
	want := req.Header.Get("Authorization")
	resp, err := client.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, want, <-seen)
}

// A caller can hold a bearer the transport has since refreshed. Redirects that
// start at the proxy must still be origin-checked, while foreign bearers sent
// elsewhere (k6, synth) pass through untouched.
func TestRefreshTransportScopesStaleBearerRedirects(t *testing.T) {
	tests := []struct {
		name, start, destination string
		allowed                  bool
	}{
		{"stale bearer redirected off the proxy", "https://proxy.invalid/start", "https://other.invalid/next", false},
		{"stale bearer redirected to a proxy subdomain", "https://proxy.invalid/start", "https://sub.proxy.invalid/next", false},
		{"stale bearer redirected to another port on the proxy host", "https://proxy.invalid/start", "https://proxy.invalid:8443/next", false},
		{"stale bearer redirected to http on the proxy host", "https://proxy.invalid/start", "http://proxy.invalid/next", false},
		{"stale bearer kept on the proxy", "https://proxy.invalid/start", "https://proxy.invalid/next", true},
		{"foreign bearer outside the proxy", "https://api.k6.invalid/start", "https://api.k6.invalid/next", true},
		{"foreign bearer redirected to a subdomain outside the proxy", "https://api.k6.invalid/start", "https://eu.api.k6.invalid/next", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			base := testRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				response := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: req}
				if calls == 1 {
					response.StatusCode = http.StatusFound
					response.Header.Set("Location", tt.destination)
				}
				return response, nil
			})
			transport := &auth.RefreshTransport{ProxyEndpoint: "https://proxy.invalid", Token: "current-token", Base: base}
			client := &http.Client{Transport: transport}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, tt.start, nil)
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer stale-token")
			resp, err := client.Do(req)
			if tt.allowed {
				require.NoError(t, err)
				resp.Body.Close()
				require.Equal(t, 2, calls)
			} else {
				require.Error(t, err)
				require.Equal(t, 1, calls)
			}
		})
	}
}
