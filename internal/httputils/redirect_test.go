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

func TestFollowSameOriginRedirects(t *testing.T) {
	tests := []struct {
		name   string
		from   string
		to     string
		follow bool
	}{
		{name: "same origin", from: "https://stack.example/api/a", to: "https://stack.example/api/b", follow: true},
		{name: "default port written out", from: "https://stack.example/a", to: "https://stack.example:443/b", follow: true},
		{name: "host case differs", from: "https://stack.example/a", to: "https://STACK.example/b", follow: true},
		{name: "other host", from: "https://stack.example/a", to: "https://other.example/b"},
		{name: "subdomain", from: "https://stack.example/a", to: "https://evil.stack.example/b"},
		{name: "other port", from: "https://stack.example/a", to: "https://stack.example:8443/b"},
		{name: "https to http", from: "https://stack.example/a", to: "http://stack.example/b"},
		{name: "http to https", from: "http://stack.example/a", to: "https://stack.example/b"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := httputils.FollowSameOriginRedirects(request(t, tt.to), []*http.Request{request(t, tt.from)})
			if tt.follow {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, http.ErrUseLastResponse)
			}
		})
	}
}

// The origin is that of the first request, so a chain that has already left
// it on an allowed hop cannot be used to reach another host.
func TestFollowSameOriginRedirects_ComparesWithFirstRequest(t *testing.T) {
	via := []*http.Request{request(t, "https://stack.example/a"), request(t, "https://stack.example/b")}
	require.NoError(t, httputils.FollowSameOriginRedirects(request(t, "https://stack.example/c"), via))
	require.ErrorIs(t, httputils.FollowSameOriginRedirects(request(t, "https://other.example/c"), via), http.ErrUseLastResponse)
}

func TestFollowSameOriginRedirects_StopsAfterTenRedirects(t *testing.T) {
	via := make([]*http.Request, 10)
	for i := range via {
		via[i] = request(t, "https://stack.example/a")
	}
	err := httputils.FollowSameOriginRedirects(request(t, "https://stack.example/b"), via)
	require.EqualError(t, err, "stopped after 10 redirects")
}

func TestFollowSameOriginRedirects_KeepsAuthorizationOnTheFirstHost(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a redirect reached another host with Authorization %q", r.Header.Get("Authorization"))
	}))
	defer other.Close()
	stack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/elsewhere":
			http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
		case "/moved":
			http.Redirect(w, r, "/target", http.StatusFound)
		default:
			_, _ = w.Write([]byte(r.Header.Get("Authorization")))
		}
	}))
	defer stack.Close()

	// The transport sets the header on every request, as client-go's does.
	client := &http.Client{
		Transport:     setHeader{base: http.DefaultTransport, value: "Bearer stack-token"},
		CheckRedirect: httputils.FollowSameOriginRedirects,
	}

	resp, err := client.Do(get(t, stack.URL+"/elsewhere"))
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusFound, resp.StatusCode)
	assert.Equal(t, other.URL+"/steal", resp.Header.Get("Location"))

	resp, err = client.Do(get(t, stack.URL+"/moved"))
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

type setHeader struct {
	base  http.RoundTripper
	value string
}

func (s setHeader) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", s.value)
	return s.base.RoundTrip(req)
}

func get(t *testing.T, target string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	require.NoError(t, err)
	return req
}

func request(t *testing.T, raw string) *http.Request {
	t.Helper()
	u, err := url.Parse(raw)
	require.NoError(t, err)
	return &http.Request{URL: u}
}
