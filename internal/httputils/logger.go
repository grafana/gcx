package httputils

import (
	"mime"
	"net/http"
	"net/http/httputil"
	"time"

	"github.com/grafana/gcx/internal/secrets"
	"github.com/grafana/grafana-app-sdk/logging"
)

// Log messages of the payload dumps. Users search the debug log for these,
// because a wire dump holds no word that identifies it.
const (
	requestDumpMessage  = "http request dump"
	responseDumpMessage = "http response dump"
	omittedBodyNote     = "[body omitted: it carries secrets]"
)

// RequestResponseLoggingRoundTripper logs full HTTP request and response bodies at Debug level
// via httputil.DumpRequestOut / httputil.DumpResponse (includes headers — may expose tokens).
// Enabled when --insecure-log-http-payload is set.
//
// It is the innermost transport layer, so the dump shows every header that an
// outer layer adds (bearer token, caller id, user agent).
type RequestResponseLoggingRoundTripper struct {
	DecoratedTransport http.RoundTripper
}

func (rt RequestResponseLoggingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	transport := http.DefaultTransport
	if rt.DecoratedTransport != nil {
		transport = rt.DecoratedTransport
	}

	logger := logging.FromContext(req.Context())
	logRequest := secrets.Request(req)

	// DumpRequestOut serializes the outgoing request in HTTP/1.1 form. It adds
	// transport headers such as Content-Length and Accept-Encoding. The framing
	// can differ when the transport uses HTTP/2.
	// A request marked WithSecretRequestBody is dumped without its body.
	withBody := !secretRequestBody(req.Context())
	reqStr, err := httputil.DumpRequestOut(logRequest, withBody)
	if logRequest != req {
		// DumpRequestOut replaces the body it consumes. Carry that replacement
		// back to the wire request when logging required a URL-safe clone.
		req.Body = logRequest.Body
	}
	switch {
	case err != nil:
		logger.Debug("cannot dump http request", "error", secrets.Error(req.Context(), req.URL, err))
	case withBody:
		logger.Debug(requestDumpMessage + "\n" + string(reqStr))
	default:
		logger.Debug(requestDumpMessage + "\n" + string(reqStr) + omittedBodyNote)
	}

	resp, err := transport.RoundTrip(req)
	if err != nil {
		// The round trip failed, so there is no response to dump. The error
		// reaches the log through LoggingRoundTripper.
		return resp, err
	}

	// An event stream may never end, so dump only its headers.
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	respStr, err := httputil.DumpResponse(resp, mediaType != "text/event-stream")
	if err != nil {
		logger.Debug("cannot dump http response", "error", err)
	} else {
		logger.Debug(responseDumpMessage + "\n" + string(respStr))
	}

	return resp, nil
}

// LoggingRoundTripper logs HTTP method, URL, response status and duration at
// appropriate levels.
//
// Successful responses (2xx/3xx) and client errors (4xx) are logged at Debug,
// visible with -vvv. Server errors (5xx) and transport failures are logged at
// Warn, visible with -v.
type LoggingRoundTripper struct {
	Base http.RoundTripper
}

func (t *LoggingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	logger := logging.FromContext(req.Context())
	logURL := secrets.URLString(req.Context(), req.URL)
	logger.Debug("http request", "method", req.Method, "url", logURL)

	start := time.Now()
	resp, err := t.Base.RoundTrip(req)
	duration := time.Since(start)
	if err != nil {
		logger.Warn("http error", "method", req.Method, "url", logURL, "duration", duration, "error", secrets.Error(req.Context(), req.URL, err))
		return nil, err
	}

	if resp.StatusCode >= 500 {
		logger.Warn("http response", "method", req.Method, "url", logURL, "status", resp.StatusCode, "duration", duration)
	} else {
		logger.Debug("http response", "method", req.Method, "url", logURL, "status", resp.StatusCode, "duration", duration)
	}
	return resp, nil
}
