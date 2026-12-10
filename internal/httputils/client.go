package httputils

import (
	"context"
	"crypto/tls"
	"net/http"
	"time"

	"github.com/grafana/gcx/internal/retry"
)

// Middleware wraps an http.RoundTripper, e.g. for logging or tracing.
type Middleware func(http.RoundTripper) http.RoundTripper

// LoggingMiddleware wraps a transport with LoggingRoundTripper (method, URL, status).
func LoggingMiddleware(rt http.RoundTripper) http.RoundTripper {
	return &LoggingRoundTripper{Base: rt}
}

// RequestResponseLoggingMiddleware wraps a transport with RequestResponseLoggingRoundTripper
// (full request/response body dump via httputil.DumpRequestOut/DumpResponse).
func RequestResponseLoggingMiddleware(rt http.RoundTripper) http.RoundTripper {
	return &RequestResponseLoggingRoundTripper{DecoratedTransport: rt}
}

// ClientOpts configures NewClient. See NewDefaultClient for common usage.
type ClientOpts struct {
	TLSConfig   *tls.Config
	Timeout     time.Duration // default: 60s
	Middlewares []Middleware  // default: []Middleware{LoggingMiddleware}
	// CheckRedirect, if non-nil, is set on the returned client to gate redirects
	// (see http.Client.CheckRedirect).
	CheckRedirect func(req *http.Request, via []*http.Request) error
	// DisableRetry omits the retry layer, for best-effort calls that must
	// fail fast rather than spend their time budget on backoff.
	DisableRetry bool
	// OmitPayloadDump keeps the --insecure-log-http-payload dump off this
	// client, for requests whose bodies or headers carry credentials (OAuth
	// code exchanges, token uploads). The request log still records method,
	// URL, status and duration.
	OmitPayloadDump bool
}

// NewClient returns a configured *http.Client.
// Middlewares are applied in order, wrapping the base transport.
//
// Reads context for configuration:
//   - PayloadLogging(ctx): when true, adds RequestResponseLoggingMiddleware as the
//     innermost layer, ahead of opts.Middlewares, for full request/response body
//     dumps (includes raw credentials — see --insecure-log-http-payload),
//     unless opts.OmitPayloadDump is set.
func NewClient(ctx context.Context, opts ClientOpts) *http.Client {
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = 60 * time.Second
	}
	middlewares := opts.Middlewares
	if middlewares == nil {
		middlewares = []Middleware{LoggingMiddleware}
	}
	if PayloadLogging(ctx) && !opts.OmitPayloadDump {
		// The first middleware sits closest to the base transport, so the dump
		// runs last and shows every header that reaches the wire.
		middlewares = append([]Middleware{RequestResponseLoggingMiddleware}, middlewares...)
	}

	rt := WireTransport(NewTransport(opts.TLSConfig))
	for _, mw := range middlewares {
		rt = mw(rt)
	}
	// Outermost layers: User-Agent injection, then (unless DisableRetry) retry
	// for rate limiting (429) and transient errors.
	if !opts.DisableRetry {
		rt = &retry.Transport{Base: rt}
	}
	rt = &UserAgentTransport{Base: rt}
	return &http.Client{Timeout: timeout, Transport: rt, CheckRedirect: opts.CheckRedirect}
}

// NewDefaultClient returns an *http.Client with LoggingRoundTripper, 60s timeout,
// and default TLS settings. It does NOT carry Grafana bearer tokens — callers
// must set auth headers per request.
//
// Reads context for configuration:
//   - PayloadLogging(ctx): when true, adds RequestResponseLoggingMiddleware as the
//     innermost layer for full request/response body dumps (includes raw
//     credentials — see --insecure-log-http-payload).
func NewDefaultClient(ctx context.Context) *http.Client {
	return NewDefaultClientWithTLS(ctx, nil)
}

// NewDefaultClientWithTLS is like NewDefaultClient but accepts an optional
// *tls.Config for mTLS or custom CA scenarios. When tlsConfig is nil it
// behaves identically to NewDefaultClient.
func NewDefaultClientWithTLS(ctx context.Context, tlsConfig *tls.Config) *http.Client {
	return NewClient(ctx, ClientOpts{TLSConfig: tlsConfig})
}

// NewTransport returns an *http.Transport with sensible defaults.
// If tlsConfig is nil, a default TLS config (TLS 1.2+, verify enabled) is used.
func NewTransport(tlsConfig *tls.Config) *http.Transport {
	if tlsConfig == nil {
		tlsConfig = &tls.Config{InsecureSkipVerify: false, MinVersion: tls.VersionTLS12}
	}
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   10,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		TLSClientConfig:       tlsConfig,
	}
}
