package httputils_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/httputils"
	"github.com/grafana/gcx/internal/logs"
	"github.com/grafana/gcx/internal/secrets"
	"github.com/grafana/grafana-app-sdk/logging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type errorReadCloser struct {
	err error
}

func (r errorReadCloser) Read([]byte) (int, error) { return 0, r.err }
func (errorReadCloser) Close() error               { return nil }

// debugLogContext returns a context carrying a logger that writes Debug records
// to buf, using the same handler as the CLI so the message stays verbatim.
func debugLogContext(t *testing.T, buf *bytes.Buffer) context.Context {
	t.Helper()
	level := new(slog.LevelVar)
	level.Set(slog.LevelDebug)
	logger := logging.NewSLogLogger(logs.NewHandler(buf, &logs.Options{Level: level}))
	return logging.Context(t.Context(), logger)
}

// jsonResponse builds a complete response, so the dump writes a valid status
// line and a body.
func jsonResponse(req *http.Request, body string) *http.Response {
	return &http.Response{
		Status:        http.StatusText(http.StatusOK),
		StatusCode:    http.StatusOK,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        http.Header{"Content-Type": []string{"application/json"}},
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}
}

func TestRequestResponseLoggingRoundTripper_Dumps(t *testing.T) {
	tests := []struct {
		name        string
		method      string
		reqBody     string
		respBody    string
		contentType string
		secretBody  bool
		wantInLog   []string
		notInLog    []string
	}{
		{
			name:     "post dumps both bodies",
			method:   http.MethodPost,
			reqBody:  `{"name":"primary-rotation","type":"calendar"}`,
			respBody: `{"id":"S123","name":"primary-rotation"}`,
			wantInLog: []string{
				"http request dump",
				`{"name":"primary-rotation","type":"calendar"}`,
				"http response dump",
				`{"id":"S123","name":"primary-rotation"}`,
				// Only DumpRequestOut writes this request header.
				"Accept-Encoding: gzip",
			},
		},
		{
			name:       "post marked secret dumps headers without the body",
			method:     http.MethodPost,
			reqBody:    `{"signingSecret":"s3cret-value"}`,
			respBody:   `{"id":"cb-1"}`,
			secretBody: true,
			wantInLog: []string{
				"http request dump",
				"POST /api/schedules/ HTTP/1.1",
				"[body omitted: it carries secrets]",
				"http response dump",
				`{"id":"cb-1"}`,
			},
			notInLog: []string{"s3cret-value"},
		},
		{
			name:     "get dumps the response body",
			method:   http.MethodGet,
			respBody: `{"results":[]}`,
			wantInLog: []string{
				"http request dump",
				"http response dump",
				`{"results":[]}`,
			},
		},
		{
			name:        "event stream dumps headers only",
			method:      http.MethodGet,
			respBody:    "data: {\"sequence\":1}\n\n",
			contentType: "text/event-stream; charset=utf-8",
			wantInLog: []string{
				"http response dump",
				"Content-Type: text/event-stream; charset=utf-8",
			},
			notInLog: []string{`"sequence":1`},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotReqBody string
			base := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Body != nil {
					b, err := io.ReadAll(r.Body)
					if err != nil {
						return nil, err
					}
					gotReqBody = string(b)
				}
				resp := jsonResponse(r, tt.respBody)
				if tt.contentType != "" {
					resp.Header.Set("Content-Type", tt.contentType)
				}
				return resp, nil
			})

			var out bytes.Buffer
			ctx := debugLogContext(t, &out)
			if tt.secretBody {
				ctx = httputils.WithSecretRequestBody(ctx)
			}

			var body io.Reader
			if tt.reqBody != "" {
				body = strings.NewReader(tt.reqBody)
			}
			req, err := http.NewRequestWithContext(ctx, tt.method, "http://example.com/api/schedules/", body)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			rt := &httputils.RequestResponseLoggingRoundTripper{DecoratedTransport: base}
			resp, err := rt.RoundTrip(req)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			defer resp.Body.Close()

			logged := out.String()
			for _, want := range tt.wantInLog {
				if !strings.Contains(logged, want) {
					t.Errorf("log is missing %q\ngot:\n%s", want, logged)
				}
			}
			for _, unwanted := range tt.notInLog {
				if strings.Contains(logged, unwanted) {
					t.Errorf("log must not hold %q\ngot:\n%s", unwanted, logged)
				}
			}

			// The dump must not consume the request body.
			if gotReqBody != tt.reqBody {
				t.Errorf("base transport got request body %q, want %q", gotReqBody, tt.reqBody)
			}

			// The dump must not consume the response body.
			gotRespBody, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if string(gotRespBody) != tt.respBody {
				t.Errorf("caller got response body %q, want %q", gotRespBody, tt.respBody)
			}
		})
	}
}

// The dump is the innermost transport layer, so it must show a header that an
// outer layer added. internal/config/rest.go relies on this property to expose
// the OAuth bearer token.
func TestRequestResponseLoggingRoundTripper_DumpsHeadersFromOuterLayers(t *testing.T) {
	base := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return jsonResponse(r, `{}`), nil
	})
	dump := &httputils.RequestResponseLoggingRoundTripper{DecoratedTransport: base}
	outer := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r.Header.Set("Authorization", "Bearer test-token")
		return dump.RoundTrip(r)
	})

	var out bytes.Buffer
	ctx := debugLogContext(t, &out)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.com/api", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	resp, err := outer.RoundTrip(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer resp.Body.Close()

	if !strings.Contains(out.String(), "Authorization: Bearer test-token") {
		t.Errorf("dump is missing the Authorization header\ngot:\n%s", out.String())
	}
}

func TestRequestResponseLoggingRoundTripper_TransportError(t *testing.T) {
	wantErr := errors.New("session expired")
	base := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		return nil, wantErr
	})

	var out bytes.Buffer
	ctx := debugLogContext(t, &out)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.com/api", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	rt := &httputils.RequestResponseLoggingRoundTripper{DecoratedTransport: base}
	resp, gotErr := rt.RoundTrip(req)
	if resp != nil {
		defer resp.Body.Close()
	}
	if !errors.Is(gotErr, wantErr) {
		t.Fatalf("expected %v, got %v", wantErr, gotErr)
	}

	logged := out.String()
	if !strings.Contains(logged, "http request dump") {
		t.Errorf("log is missing the request dump\ngot:\n%s", logged)
	}
	if strings.Contains(logged, "http response dump") {
		t.Errorf("log must hold no response dump after a transport error\ngot:\n%s", logged)
	}
}

func TestRequestResponseLoggingRoundTripper_DumpErrors(t *testing.T) {
	tests := []struct {
		name      string
		prepare   func(*http.Request) roundTripFunc
		wantInLog []string
	}{
		{
			name: "request dump error",
			prepare: func(req *http.Request) roundTripFunc {
				req.Body = errorReadCloser{err: errors.New("request body read failed")}
				return func(r *http.Request) (*http.Response, error) {
					return jsonResponse(r, `{}`), nil
				}
			},
			wantInLog: []string{"DEBUG cannot dump http request", "error=\"request body read failed\""},
		},
		{
			name: "response dump error",
			prepare: func(_ *http.Request) roundTripFunc {
				return func(r *http.Request) (*http.Response, error) {
					resp := jsonResponse(r, "")
					resp.Body = errorReadCloser{err: errors.New("response body read failed")}
					resp.ContentLength = -1
					return resp, nil
				}
			},
			wantInLog: []string{"DEBUG cannot dump http response", "error=\"response body read failed\""},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			ctx := debugLogContext(t, &out)
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://example.com/api", nil)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			rt := &httputils.RequestResponseLoggingRoundTripper{DecoratedTransport: tt.prepare(req)}
			resp, err := rt.RoundTrip(req)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			defer resp.Body.Close()

			for _, want := range tt.wantInLog {
				if !strings.Contains(out.String(), want) {
					t.Errorf("log is missing %q\ngot:\n%s", want, out.String())
				}
			}
		})
	}
}

func TestLoggingRoundTripper_ResponseLevel(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		wantInLog []string
	}{
		{
			name:      "success logs at debug",
			status:    http.StatusOK,
			wantInLog: []string{"DEBUG http request", "DEBUG http response", "status=200", "duration="},
		},
		{
			name:      "server error logs response at warn",
			status:    http.StatusBadGateway,
			wantInLog: []string{"DEBUG http request", "WARN http response", "status=502", "duration="},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tt.status, Body: http.NoBody}, nil
			})
			rt := &httputils.LoggingRoundTripper{Base: base}
			var out bytes.Buffer
			req, _ := http.NewRequestWithContext(debugLogContext(t, &out), http.MethodGet, "http://example.com/api", nil)

			resp, err := rt.RoundTrip(req)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tt.status {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tt.status)
			}
			for _, want := range tt.wantInLog {
				if !strings.Contains(out.String(), want) {
					t.Errorf("log is missing %q\ngot:\n%s", want, out.String())
				}
			}
		})
	}
}

func TestLoggingRoundTripper_TransportError(t *testing.T) {
	wantErr := errors.New("connection refused")
	base := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		return nil, wantErr
	})
	rt := &httputils.LoggingRoundTripper{Base: base}
	var out bytes.Buffer
	req, _ := http.NewRequestWithContext(debugLogContext(t, &out), http.MethodGet, "http://example.com/api", nil)

	resp, err := rt.RoundTrip(req)
	if resp != nil {
		defer resp.Body.Close()
	}
	if !errors.Is(err, wantErr) {
		t.Fatalf("expected %v, got %v", wantErr, err)
	}
	for _, want := range []string{"DEBUG http request", "WARN http error", "error=\"connection refused\"", "duration="} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("log is missing %q\ngot:\n%s", want, out.String())
		}
	}
}

func TestRequestResponseLoggingRoundTripper_RedactsQueryAndPreservesBody(t *testing.T) {
	const secret = "credential-that-must-not-leak"
	var sentBody string
	base := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		assert.Equal(t, secret, req.URL.Query().Get("X-Amz-Credential"))
		body, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		sentBody = string(body)
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})
	var logs bytes.Buffer
	logger := logging.NewSLogLogger(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ctx := logging.Context(t.Context(), logger)
	ctx = secrets.WithRedactedURLQuery(ctx)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://artifacts.example.test/a.png?X-Amz-Credential="+secret, strings.NewReader("request-body"))
	require.NoError(t, err)

	resp, err := (httputils.RequestResponseLoggingRoundTripper{DecoratedTransport: base}).RoundTrip(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, "request-body", sentBody)
	assert.Contains(t, logs.String(), "http request dump")
	assert.Contains(t, logs.String(), "Content-Length: 12")
	assert.Contains(t, logs.String(), "?REDACTED")
	assert.NotContains(t, logs.String(), secret)
}
