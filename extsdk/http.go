package extsdk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"

	"github.com/grafana/gcx/extsdk/internal/extensionpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ErrGCXVersionUnsupported is returned when the version of gcx predates the
// ability to handle [GCX.ExperimentalDo] commands. Update to a later version
// of gcx, or run `gcx api` through [GCX.Execute] instead.
var ErrGCXVersionUnsupported = errors.New("this version of gcx cannot send stack requests for extensions; update gcx")

// HTTPRequest is the request sent to Grafana through gcx, with
// [GCX.ExperimentalDo].
type HTTPRequest struct {
	// The default method is GET, or POST when Body is set.
	Method string
	// Path and query relative to the stack's URL. Example: /api/health.
	Path   string
	Header http.Header
	// Body is sent as application/json unless Header sets a Content-Type.
	Body []byte
}

// ExperimentalDo sends a raw HTTP request to Grafana, rather than a gcx
// command. When using ExperimentalDo, the HTTP requests are sent to the gcx
// process which started the extension, rather than starting a new gcx
// process. This means there will be less time spent on the startup overhead
// of running each independent gcx command. The tradeoff is that you cannot
// use the gcx commands to describe your request - you are dealing with the
// raw HTTP API.
//
// Only use ExperimentalDo if your extension is making lots of gcx calls
// quickly, and you want the experience to feel snappy. Otherwise, stick with
// [GCX.Execute] to make use of the gcx command interface.
//
// A non-nil error means gcx couldn't send the request. An error status from
// Grafana is a response, not an error. The response body is a stream, so
// close it when done.
func (g *GCX) ExperimentalDo(ctx context.Context, req HTTPRequest) (*http.Response, error) {
	// reqCtx ends the request when the body is closed. Errors are reported
	// against ctx, so closing the body doesn't read as a cancellation.
	reqCtx, cancel := context.WithCancel(ctx)
	pbReq := &extensionpb.HTTPRequest{Method: req.Method, Path: req.Path, Body: req.Body}
	for name, values := range req.Header {
		for _, value := range values {
			pbReq.Headers = append(pbReq.Headers, &extensionpb.Header{Name: name, Value: value})
		}
	}
	stream, err := g.host.HTTP(reqCtx, pbReq)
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
		// The body arrives as a stream, so its length is unknown.
		ContentLength: -1,
		Header:        header,
		Body:          &httpBody{ctx: ctx, cancel: cancel, stream: stream},
	}, nil
}

// httpError reports a gcx without the call as [ErrGCXVersionUnsupported], so
// an extension can fall back to `gcx api`, and a refused request by its
// message alone.
func httpError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if s, ok := status.FromError(err); ok {
		if s.Code() == codes.Unimplemented {
			return ErrGCXVersionUnsupported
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
	buf    []byte
	err    error
	closed atomic.Bool
}

func (b *httpBody) Read(p []byte) (int, error) {
	for len(b.buf) == 0 {
		if b.closed.Load() {
			return 0, http.ErrBodyReadAfterClose
		}
		if b.err != nil {
			return 0, b.err
		}
		event, err := b.stream.Recv()
		switch {
		case errors.Is(err, io.EOF):
			b.err = io.EOF
		case b.closed.Load():
			// Close cancelled the stream under this Read.
			return 0, http.ErrBodyReadAfterClose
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
	b.closed.Store(true)
	b.cancel()
	return nil
}
