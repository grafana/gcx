//nolint:testpackage // white-box testing internal functions
package api

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/telemetry"
	"github.com/grafana/gcx/internal/testutils"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

// Ad-hoc `gcx api -H` headers must not follow a cross-host redirect to a host
// outside the configured stack: Go's default redirect policy forwards custom
// headers on a host change, so they are attached host-scoped instead.
func TestDoRequestScopesCustomHeadersToStackHost(t *testing.T) {
	var otherGot string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherGot = r.Header.Get("X-Auth-Token")
		w.WriteHeader(http.StatusOK)
	}))
	defer other.Close()

	var serverGot string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serverGot = r.Header.Get("X-Auth-Token")
		http.Redirect(w, r, other.URL+"/redirect-target", http.StatusFound)
	}))
	defer server.Close()

	cfg := config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}}
	resp, err := doRequest(t.Context(), cfg, http.MethodGet, "/api/health", nil, []string{"X-Auth-Token: secret"})
	require.NoError(t, err)
	resp.Body.Close()

	assert.Equal(t, "secret", serverGot, "stack host must receive the header")
	assert.Empty(t, otherGot, "redirect target must not receive the header")
}

// Case-differing duplicate -H flags must collapse into one canonical header
// key with the last flag winning deterministically, instead of racing in
// random map iteration order.
func TestDoRequestCanonicalizesCustomHeaderKeys(t *testing.T) {
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Content-Type")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	cfg := config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}}
	resp, err := doRequest(t.Context(), cfg, http.MethodGet, "/api/health", nil,
		[]string{"content-type: first", "CONTENT-TYPE: second"})
	require.NoError(t, err)
	resp.Body.Close()

	assert.Equal(t, "second", got, "the last -H flag must win regardless of key case")
}

// An explicit -H Content-Type must win over the JSON default applied to a
// request body: the default is set on the request only when the caller did
// not pass a Content-Type flag.
func TestDoRequestExplicitContentTypeWinsOverJSONDefault(t *testing.T) {
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Content-Type")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	cfg := config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}}
	resp, err := doRequest(t.Context(), cfg, http.MethodPost, "/api/health", []byte("key: value"),
		[]string{"Content-Type: application/yaml"})
	require.NoError(t, err)
	resp.Body.Close()

	assert.Equal(t, "application/yaml", got, "an explicit -H Content-Type must override the JSON default")
}

func TestResolveBody_EmptyData(t *testing.T) {
	cmd := &cobra.Command{}
	body, err := resolveBody(cmd, "")
	require.NoError(t, err)
	assert.Nil(t, body)
}

func TestResolveBody_DirectString(t *testing.T) {
	cmd := &cobra.Command{}
	data := `{"title":"test"}`
	body, err := resolveBody(cmd, data)
	require.NoError(t, err)
	assert.Equal(t, data, string(body))
}

func TestResolveBody_FromFile(t *testing.T) {
	content := `{"dashboard":{"title":"My Dashboard"}}`
	filePath := testutils.CreateTempFile(t, content)

	cmd := &cobra.Command{}
	body, err := resolveBody(cmd, "@"+filePath)
	require.NoError(t, err)
	assert.Equal(t, content, string(body))
}

func TestResolveBody_FromStdin(t *testing.T) {
	content := `{"name":"test"}`
	cmd := &cobra.Command{}
	cmd.SetIn(strings.NewReader(content))

	body, err := resolveBody(cmd, "@-")
	require.NoError(t, err)
	assert.Equal(t, content, string(body))
}

func TestResolveBody_FileNotFound(t *testing.T) {
	cmd := &cobra.Command{}
	_, err := resolveBody(cmd, "@/nonexistent/file.json")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to read file")
}

func TestOutputResponse_JSONSuccess(t *testing.T) {
	jsonData := `{"status":"ok","version":"10.0.0"}`
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(jsonData)),
	}

	var output bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&output)

	opts := &apiOpts{}
	opts.IO.DefaultFormat("json")
	opts.IO.OutputFormat = "json"

	err := outputResponse(cmd, opts, resp)
	require.NoError(t, err)

	result := output.String()
	assert.Contains(t, result, "status")
	assert.Contains(t, result, "ok")
}

func TestOutputResponse_JSONAsYAML(t *testing.T) {
	jsonData := `{"status":"ok","version":"10.0.0"}`
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(jsonData)),
	}

	var output bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&output)

	opts := &apiOpts{}
	opts.IO.DefaultFormat("yaml")
	opts.IO.OutputFormat = "yaml"

	err := outputResponse(cmd, opts, resp)
	require.NoError(t, err)

	result := output.String()
	assert.Contains(t, result, "status: ok")
	assert.Contains(t, result, "version:")
}

func TestOutputResponse_NonJSONRawOutput(t *testing.T) {
	htmlData := `<html><body>Hello</body></html>`
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(htmlData)),
	}

	var output, errOut bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&output)
	cmd.SetErr(&errOut)

	opts := &apiOpts{}
	opts.IO.DefaultFormat("json")

	err := outputResponse(cmd, opts, resp)
	require.NoError(t, err)
	assert.Equal(t, htmlData, output.String())
	// No Content-Type set: must not emit a warning.
	assert.Empty(t, errOut.String())
}

func TestOutputResponse_HTMLContentTypeWarns(t *testing.T) {
	htmlData := `<!DOCTYPE html><html><body>Grafana SPA</body></html>`
	reqURL, err := url.Parse("https://example.grafana.net/dashboards")
	require.NoError(t, err)
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
		Body:       io.NopCloser(strings.NewReader(htmlData)),
		Request:    &http.Request{URL: reqURL},
	}

	var output, errOut bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&output)
	cmd.SetErr(&errOut)

	opts := &apiOpts{}
	opts.IO.DefaultFormat("json")

	err = outputResponse(cmd, opts, resp)
	require.NoError(t, err)

	// Body still written to stdout verbatim (no behavior change for pipes).
	assert.Equal(t, htmlData, output.String())

	// Warning written to stderr, includes the requested URL.
	warn := errOut.String()
	assert.Contains(t, warn, "Response is not JSON")
	assert.Contains(t, warn, "https://example.grafana.net/dashboards")
}

func TestOutputResponse_HTMLContentTypeNoRequest(t *testing.T) {
	// Defensive: a bare http.Response with no Request should still warn,
	// just without the final URL.
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/html"}},
		Body:       io.NopCloser(strings.NewReader("<html></html>")),
	}

	var output, errOut bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&output)
	cmd.SetErr(&errOut)

	opts := &apiOpts{}
	opts.IO.DefaultFormat("json")

	err := outputResponse(cmd, opts, resp)
	require.NoError(t, err)
	assert.Contains(t, errOut.String(), "Response is not JSON")
	assert.NotContains(t, errOut.String(), "requested:")
}

func TestIsHTMLResponse(t *testing.T) {
	tests := []struct {
		name        string
		contentType string
		want        bool
	}{
		{name: "empty", contentType: "", want: false},
		{name: "plain text/html", contentType: "text/html", want: true},
		{name: "with charset", contentType: "text/html; charset=utf-8", want: true},
		{name: "uppercase", contentType: "TEXT/HTML", want: true},
		{name: "json", contentType: "application/json", want: false},
		{name: "json with charset", contentType: "application/json; charset=utf-8", want: false},
		{name: "plain text", contentType: "text/plain", want: false},
		{name: "prometheus exposition", contentType: "text/plain; version=0.0.4", want: false},
		{name: "protobuf", contentType: "application/x-protobuf", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := &http.Response{Header: http.Header{}}
			if tt.contentType != "" {
				resp.Header.Set("Content-Type", tt.contentType)
			}
			assert.Equal(t, tt.want, isHTMLResponse(resp))
		})
	}
}

func TestOutputResponse_ErrorWithBody(t *testing.T) {
	errorData := `{"error":"not found"}`
	resp := &http.Response{
		StatusCode: http.StatusNotFound,
		Body:       io.NopCloser(strings.NewReader(errorData)),
	}

	cmd := &cobra.Command{}
	opts := &apiOpts{}

	err := outputResponse(cmd, opts, resp)
	require.Error(t, err)
	// The exact rendered form, not a substring: the message predates the typed
	// status and must survive it byte for byte.
	assert.Equal(t, `HTTP 404: {"error":"not found"}`, err.Error())

	var carrier interface{ HTTPStatusCode() int }
	require.ErrorAs(t, err, &carrier, "gcx api failures must carry their status for the usage event")
	assert.Equal(t, http.StatusNotFound, carrier.HTTPStatusCode())
}

func TestOutputResponse_EventStreamErrorStatus(t *testing.T) {
	resp := &http.Response{
		StatusCode: http.StatusForbidden,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: denied\n\n")),
	}

	var stdout bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&stdout)
	opts := &apiOpts{}

	err := outputResponse(cmd, opts, resp)
	var statusErr *gcxerrors.HTTPStatusError
	require.ErrorAs(t, err, &statusErr)
	assert.Equal(t, http.StatusForbidden, statusErr.Status)
	assert.Empty(t, stdout.String())
}

func TestOutputResponse_ErrorWithoutBody(t *testing.T) {
	resp := &http.Response{
		StatusCode: http.StatusNotFound,
		Body:       io.NopCloser(strings.NewReader("")),
	}

	cmd := &cobra.Command{}
	opts := &apiOpts{}

	err := outputResponse(cmd, opts, resp)
	require.Error(t, err)
	assert.Equal(t, "HTTP 404 Not Found", err.Error())

	var carrier interface{ HTTPStatusCode() int }
	require.ErrorAs(t, err, &carrier)
	assert.Equal(t, http.StatusNotFound, carrier.HTTPStatusCode())
}

func TestDoRequest_ContentTypeOnlyWithBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contentType := r.Header.Get("Content-Type")
		switch r.Method {
		case http.MethodGet:
			assert.Empty(t, contentType, "GET request should not have Content-Type header")
		case http.MethodPost:
			assert.Equal(t, "application/json", contentType, "POST request should have Content-Type: application/json")
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer server.Close()

	tests := []struct {
		name   string
		method string
		body   io.Reader
	}{
		{
			name:   "GET with no body",
			method: "GET",
			body:   http.NoBody,
		},
		{
			name:   "POST with body",
			method: "POST",
			body:   strings.NewReader(`{"test":"data"}`),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(context.Background(), tt.method, server.URL, tt.body)
			require.NoError(t, err)

			if tt.body != http.NoBody {
				req.Header.Set("Content-Type", "application/json")
			}

			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()

			assert.Equal(t, http.StatusOK, resp.StatusCode)
		})
	}
}

// TestCommand_RecordsAPIRequestBeforeConfigLoad pins the telemetry wiring:
// without it, deleting the RecordAPIRequest call keeps the suite green. It
// also pins the ordering contract that the sanitized shape is recorded even
// when config loading fails.
func TestCommand_RecordsAPIRequestBeforeConfigLoad(t *testing.T) {
	// Point config at a file that does not exist so the run fails
	// deterministically after the recording, before any network use.
	t.Setenv("GCX_CONFIG", filepath.Join(t.TempDir(), "missing.yaml"))

	cmd := Command()
	cmd.SetArgs([]string{"/api/dashboards/uid/super-secret", "-X", "DELETE"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)

	require.Error(t, cmd.Execute())

	got := telemetry.CurrentAPIRequest()
	require.NotNil(t, got, "api command must record its usage shape even on config failure")
	assert.Equal(t, "DELETE", got.Method)
	assert.Equal(t, "/api/dashboards/uid/{uid}", got.Route)
}

func TestCommand_RejectsInvalidPathBeforeConfigLoad(t *testing.T) {
	t.Setenv("GCX_CONFIG", filepath.Join(t.TempDir(), "missing.yaml"))
	for _, tt := range []struct {
		path    string
		message string
		irmHint bool
	}{
		{path: "https://example.invalid/api/health", message: "URL is not relative", irmHint: true},
		{path: "http:/api/health", message: "URL is not relative", irmHint: true},
		{path: "//example.invalid/api/health", message: "URL is not relative", irmHint: true},
		{path: "///api/health", message: "URL is not relative", irmHint: true},
		{path: "https://", message: "URL is not relative", irmHint: true},
		{path: " ", message: "PATH is empty"},
		{path: "/api/%zz", message: "malformed path"},
	} {
		t.Run(tt.path, func(t *testing.T) {
			cmd := Command()
			cmd.SetArgs([]string{tt.path})
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			err := cmd.Execute()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "invalid PATH")
			assert.Contains(t, err.Error(), tt.path)
			assert.Contains(t, err.Error(), tt.message)
			assert.Equal(t, tt.irmHint, strings.Contains(err.Error(), "gcx irm"))
			var usageErr *gcxerrors.UsageError
			require.ErrorAs(t, err, &usageErr)
			assert.Contains(t, usageErr.Suggestions, "Use a stack-relative path: gcx api /api/health")
			assert.NotContains(t, err.Error(), "missing.yaml")
		})
	}
}

func TestValidateAPIPath_RelativePaths(t *testing.T) {
	for _, path := range []string{"/api/health", "api/health", "/api/dashboards?limit=1"} {
		require.NoError(t, validateAPIPath(path))
	}
}

func TestApiOpts_EffectiveMethod(t *testing.T) {
	tests := []struct {
		name     string
		method   string
		data     string
		expected string
	}{
		{
			name:     "explicit GET",
			method:   "GET",
			data:     "",
			expected: "GET",
		},
		{
			name:     "explicit POST",
			method:   "POST",
			data:     "",
			expected: "POST",
		},
		{
			name:     "data implies POST",
			method:   "",
			data:     `{"test":"data"}`,
			expected: "POST",
		},
		{
			name:     "default is GET",
			method:   "",
			data:     "",
			expected: "GET",
		},
		{
			name:     "explicit method overrides data",
			method:   "PUT",
			data:     `{"test":"data"}`,
			expected: "PUT",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := &apiOpts{
				Method: tt.method,
				Data:   tt.data,
			}
			assert.Equal(t, tt.expected, opts.effectiveMethod())
		})
	}
}

func TestApiOpts_Validate(t *testing.T) {
	tests := []struct {
		name      string
		method    string
		expectErr bool
	}{
		{name: "valid GET", method: "GET", expectErr: false},
		{name: "valid POST", method: "POST", expectErr: false},
		{name: "valid PUT", method: "PUT", expectErr: false},
		{name: "valid PATCH", method: "PATCH", expectErr: false},
		{name: "valid DELETE", method: "DELETE", expectErr: false},
		{name: "valid HEAD", method: "HEAD", expectErr: false},
		{name: "valid OPTIONS", method: "OPTIONS", expectErr: false},
		{name: "valid TRACE", method: "TRACE", expectErr: false},
		{name: "lowercase method", method: "get", expectErr: false},
		{name: "invalid method", method: "INVALID", expectErr: true},
		{name: "empty method", method: "", expectErr: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := &apiOpts{Method: tt.method}
			opts.IO.DefaultFormat("json")
			opts.IO.OutputFormat = "json"

			err := opts.Validate()
			if tt.expectErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// chanWriter signals each write, so a test can see output before EOF.
type chanWriter chan string

func (c chanWriter) Write(p []byte) (int, error) { c <- string(p); return len(p), nil }

func TestOutputResponse_EventStreamWrittenAsItArrives(t *testing.T) {
	setAgentMode(t, false)
	opts := boundAPIOpts(t)
	body, w := io.Pipe()
	t.Cleanup(func() { _ = w.Close() })
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream; charset=utf-8"}},
		Body:       body,
	}
	out := make(chanWriter, 4)
	cmd := &cobra.Command{}
	cmd.SetOut(out)
	done := make(chan error, 1)
	go func() { done <- outputResponse(cmd, opts, resp) }()

	// Write from a goroutine, so a body nobody reads fails at the deadline
	// instead of blocking the test.
	go func() { _, _ = w.Write([]byte("data: {\"sequence\":1}\n\n")) }()
	select {
	case got := <-out:
		require.Equal(t, "data: {\"sequence\":1}\n\n", got)
	case <-time.After(2 * time.Second):
		t.Fatal("event not written before the stream ended")
	}
	require.NoError(t, w.Close())
	require.NoError(t, <-done)
}

func TestApiOpts_Validate_InvalidMethodIsUsageError(t *testing.T) {
	opts := &apiOpts{Method: "INVALID"}
	opts.IO.DefaultFormat("json")
	opts.IO.OutputFormat = "json"

	var usageErr *gcxerrors.UsageError
	require.ErrorAs(t, opts.Validate(), &usageErr)
}
