package httputils_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/grafana/gcx/internal/httputils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// HeadersTransport is what carries configured gateway headers on the goapi
// client wire path (go-openapi Submit bypasses TransportConfig.HTTPHeaders),
// and on the login target-detection client, which the localhost end-to-end
// login tests bypass — so it gets its own check.
func TestHeadersTransportAddsHeaders(t *testing.T) {
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("X-Auth-Token")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := &http.Client{Transport: httputils.WithHeaders(http.DefaultTransport, map[string]string{"X-Auth-Token": "secret"}, server.URL)}
	serverURL, err := url.Parse(server.URL)
	require.NoError(t, err)
	req := &http.Request{
		Method: http.MethodGet,
		URL:    serverURL,
	}
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, "secret", got)
}

func TestHeadersTransportRedirectsRespectOrigin(t *testing.T) {
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Get("X-Gateway"))
		w.WriteHeader(http.StatusNoContent)
	}))
	defer foreign.Close()

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "fake-secret", r.Header.Get("X-Gateway"))
		switch r.URL.Path {
		case "/":
			http.Redirect(w, r, "/same-origin", http.StatusFound)
		case "/same-origin":
			http.Redirect(w, r, foreign.URL, http.StatusFound)
		}
	}))
	defer origin.Close()

	client := &http.Client{Transport: httputils.WithHeaders(http.DefaultTransport,
		map[string]string{"X-Gateway": "fake-secret"}, origin.URL)}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, origin.URL, nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusNoContent, resp.StatusCode)
	assert.Empty(t, req.Header.Get("X-Gateway"))
}

func TestHeadersTransportDoesNotSendOnSchemeDowngrade(t *testing.T) {
	httpTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Get("X-Gateway"))
		w.WriteHeader(http.StatusNoContent)
	}))
	defer httpTarget.Close()

	client := &http.Client{Transport: httputils.WithHeaders(http.DefaultTransport,
		map[string]string{"X-Gateway": "fake-secret"}, "https"+httpTarget.URL[len("http"):])}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, httpTarget.URL, nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusNoContent, resp.StatusCode)
}
