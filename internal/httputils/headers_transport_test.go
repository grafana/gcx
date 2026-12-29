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
// client wire path and on the login target-detection client, which the
// localhost end-to-end login tests bypass — so it gets its own check.
func TestHeadersTransportAddsHeaders(t *testing.T) {
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("X-Auth-Token")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	serverURL, err := url.Parse(server.URL)
	require.NoError(t, err)
	client := &http.Client{Transport: &httputils.HeadersTransport{
		Base:    http.DefaultTransport,
		Headers: map[string]string{"X-Auth-Token": "secret"},
		Hosts:   []string{serverURL.Scheme + "://" + serverURL.Host},
	}}
	req := &http.Request{
		Method: http.MethodGet,
		URL:    serverURL,
	}
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, "secret", got)
}

// HeadersTransport must fail closed on an empty or nil Hosts list: the headers
// are a credential for one authority, and a caller that cannot name that
// authority must not have them sent anywhere, including a cross-host redirect
// target.
func TestHeadersTransportFailsClosedWithoutHosts(t *testing.T) {
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("X-Auth-Token")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	serverURL, err := url.Parse(server.URL)
	require.NoError(t, err)
	for _, hosts := range [][]string{nil, {}} {
		client := &http.Client{Transport: &httputils.HeadersTransport{
			Base:    http.DefaultTransport,
			Headers: map[string]string{"X-Auth-Token": "secret"},
			Hosts:   hosts,
		}}
		req := &http.Request{Method: http.MethodGet, URL: serverURL}
		resp, err := client.Do(req)
		require.NoError(t, err)
		resp.Body.Close()
		assert.Empty(t, got, "headers must not be sent when Hosts is empty or nil")
	}
}

// An outer explicit transport (such as `gcx api -H`) may already have set the
// header before this transport runs; the configured value must not clobber it.
func TestHeadersTransportPreservesExistingHeader(t *testing.T) {
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("X-Auth-Token")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	serverURL, err := url.Parse(server.URL)
	require.NoError(t, err)
	client := &http.Client{Transport: &httputils.HeadersTransport{
		Base:    http.DefaultTransport,
		Headers: map[string]string{"X-Auth-Token": "configured"},
		Hosts:   []string{serverURL.Scheme + "://" + serverURL.Host},
	}}
	req := &http.Request{Method: http.MethodGet, URL: serverURL}
	req.Header = http.Header{}
	req.Header.Set("X-Auth-Token", "explicit")
	resp, err := client.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, "explicit", got, "an already-set header must win over the configured value")
}

// Host scoping keeps a gateway credential on the hosts the caller trusts: a
// request bound for any other authority goes through RoundTrip without the
// headers. This is what stops a cross-host redirect from leaking X-Auth-Token
// to the redirect target.
func TestHeadersTransportScopesHeadersToAllowedHosts(t *testing.T) {
	var allowedGot, otherGot string
	allowed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		allowedGot = r.Header.Get("X-Auth-Token")
		w.WriteHeader(http.StatusOK)
	}))
	defer allowed.Close()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherGot = r.Header.Get("X-Auth-Token")
		w.WriteHeader(http.StatusOK)
	}))
	defer other.Close()

	allowedURL, err := url.Parse(allowed.URL)
	require.NoError(t, err)
	client := &http.Client{Transport: &httputils.HeadersTransport{
		Base:    http.DefaultTransport,
		Headers: map[string]string{"X-Auth-Token": "secret"},
		Hosts:   []string{allowedURL.Scheme + "://" + allowedURL.Host},
	}}
	for _, target := range []string{allowed.URL, other.URL} {
		u, err := url.Parse(target)
		require.NoError(t, err)
		req := &http.Request{Method: http.MethodGet, URL: u}
		resp, err := client.Do(req)
		require.NoError(t, err)
		resp.Body.Close()
	}
	assert.Equal(t, "secret", allowedGot)
	assert.Empty(t, otherGot, "host outside Hosts must not receive the header")
}

// The authority identity includes the scheme: an https-configured gateway must
// not leak its credential to the same host over plain HTTP after an https-to-
// http redirect, because a downgrade changes the request's URL.Scheme even
// when host and port are unchanged.
func TestHeadersTransportScopesSchemeToAvoidHttpsDowngrade(t *testing.T) {
	base := &recordingTransport{}
	client := &http.Client{Transport: &httputils.HeadersTransport{
		Base:    base,
		Headers: map[string]string{"X-Auth-Token": "secret"},
		Hosts:   []string{"https://g.example"},
	}}

	for _, tc := range []struct {
		name   string
		scheme string
		want   bool
	}{
		{"same https authority keeps the header", "https", true},
		{"https-to-http downgrade drops the header", "http", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := client.Do(&http.Request{Method: http.MethodGet, URL: &url.URL{Scheme: tc.scheme, Host: "g.example"}})
			require.NoError(t, err)
			resp.Body.Close()
			got := base.req.Header.Get("X-Auth-Token")
			if tc.want {
				assert.Equal(t, "secret", got)
			} else {
				assert.Empty(t, got, "an https-to-http downgrade must not receive the credential")
			}
		})
	}
}
