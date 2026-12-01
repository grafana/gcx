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

	client := &http.Client{Transport: &httputils.HeadersTransport{
		Base:    http.DefaultTransport,
		Headers: map[string]string{"X-Auth-Token": "secret"},
	}}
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
