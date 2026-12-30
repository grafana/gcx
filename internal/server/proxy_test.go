// White-box test: exercises the unexported Server.newReverseProxy method
// directly, so it stays in package server rather than server_test.
//
//nolint:testpackage // see comment above
package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

func TestReverseProxy_ReplacesBrowserAuthorization(t *testing.T) {
	cases := []struct {
		name    string
		restCfg rest.Config
		want    string
	}{
		{"bearer token", rest.Config{BearerToken: "glsa_configured"}, "Bearer glsa_configured"},
		{"basic auth", rest.Config{Username: "admin", Password: "secret"}, "Basic YWRtaW46c2VjcmV0"},
		{"no configured credential", rest.Config{}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.Header.Get("Authorization")
				w.WriteHeader(http.StatusOK)
			}))
			defer upstream.Close()

			transport, err := rest.TransportFor(&tc.restCfg)
			require.NoError(t, err)
			target, err := url.Parse(upstream.URL)
			require.NoError(t, err)
			s := &Server{transport: transport, proxyTarget: target}

			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/search", nil)
			req.Header.Set("Authorization", "Bearer browser-supplied")
			rec := httptest.NewRecorder()
			s.newReverseProxy().ServeHTTP(rec, req)

			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, tc.want, got)
		})
	}
}
