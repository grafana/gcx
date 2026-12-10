package extsdk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/grafana/gcx/extsdk/internal/extensionpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ErrExperimentalHTTPUnsupported is returned by [GCX.ExperimentalDo] when the
// gcx running the extension predates stack requests. Run `gcx api` through
// [GCX.Execute] instead.
//
// Experimental: it may change or be removed in any release.
var ErrExperimentalHTTPUnsupported = errors.New("this gcx cannot send stack requests for extensions; update gcx")

// ExperimentalHTTPRequest is one request to the Grafana stack of the context
// the extension runs in.
//
// Experimental: it may change or be removed in any release.
type ExperimentalHTTPRequest struct {
	// Method defaults to GET.
	Method string
	// Path and query relative to the stack's URL, such as /api/health.
	Path   string
	Header http.Header
	// Body is sent as application/json unless Header sets a Content-Type.
	Body []byte
}

// ExperimentalDo sends req to the stack with gcx's credentials, from the gcx
// process that runs the extension, so unlike running `gcx api` through
// [GCX.Execute] it starts no new process. An error status is a response, not
// an error. The response body is read as gcx receives it, which suits streams
// such as server-sent events. Close it when done; closing it early cancels the
// request.
//
// Experimental: it may change or be removed in any release.
func (g *GCX) ExperimentalDo(ctx context.Context, req ExperimentalHTTPRequest) (*http.Response, error) {
	// reqCtx ends the request when the body is closed. Errors are reported
	// against ctx, so closing the body doesn't read as a cancellation.
	reqCtx, cancel := context.WithCancel(ctx)
	pbReq := &extensionpb.HTTPRequest{Method: req.Method, Path: req.Path, Body: req.Body}
	for name, values := range req.Header {
		for _, value := range values {
			pbReq.Headers = append(pbReq.Headers, &extensionpb.Header{Name: name, Value: value})
		}
	}
	stream, err := g.host.ExperimentalHTTP(reqCtx, pbReq)
	if err != nil {
		cancel()
		return nil, httpError(ctx, err)
	}
	event, err := stream.Recv()
	if err != nil {
		cancel()
		return nil, httpError(ctx, err)
	}
	head := event.GetHead()
	if head == nil {
		cancel()
		return nil, errors.New("gcx sent a response body before its status")
	}
	header := http.Header{}
	for _, h := range head.GetHeaders() {
		header.Add(h.GetName(), h.GetValue())
	}
	code := int(head.GetStatus())
	return &http.Response{
		Status:     fmt.Sprintf("%d %s", code, http.StatusText(code)),
		StatusCode: code,
		Header:     header,
		Body:       &httpBody{ctx: ctx, cancel: cancel, stream: stream},
	}, nil
}

// httpError reports a gcx without the call as
// [ErrExperimentalHTTPUnsupported], so an extension can fall back to
// `gcx api`, and a refused request by its message alone.
func httpError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if s, ok := status.FromError(err); ok {
		if s.Code() == codes.Unimplemented {
			return ErrExperimentalHTTPUnsupported
		}
		return errors.New(s.Message())
	}
	return err
}

type httpBody struct {
	ctx    context.Context //nolint:containedctx // the body outlives ExperimentalDo
	cancel context.CancelFunc
	stream interface {
		Recv() (*extensionpb.HTTPEvent, error)
	}
	buf []byte
	err error
}

func (b *httpBody) Read(p []byte) (int, error) {
	for len(b.buf) == 0 {
		if b.err != nil {
			return 0, b.err
		}
		event, err := b.stream.Recv()
		switch {
		case errors.Is(err, io.EOF):
			b.err = io.EOF
		case err != nil:
			b.err = httpError(b.ctx, err)
		default:
			b.buf = event.GetBody()
		}
	}
	n := copy(p, b.buf)
	b.buf = b.buf[n:]
	return n, nil
}

func (b *httpBody) Close() error {
	b.cancel()
	return nil
}
