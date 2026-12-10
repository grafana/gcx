package extsdk

import (
	"context"
	"errors"
	"testing"

	"github.com/grafana/gcx/extsdk/internal/extensionpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// oldHost is a gcx from before stack requests: its ExperimentalHTTP call is
// unknown.
type oldHost struct {
	extensionpb.HostClient
}

func (oldHost) ExperimentalHTTP(context.Context, *extensionpb.HTTPRequest, ...grpc.CallOption) (grpc.ServerStreamingClient[extensionpb.HTTPEvent], error) {
	return failedStream{}, nil
}

// failedStream fails on its first Recv, as a gRPC stream to an unknown method
// does.
type failedStream struct {
	grpc.ClientStream
}

func (failedStream) Recv() (*extensionpb.HTTPEvent, error) {
	return nil, status.Error(codes.Unimplemented, "unknown method ExperimentalHTTP for service gcx.extension.v1.Host")
}

func TestExperimentalDoOnAnOlderGCX(t *testing.T) {
	g := &GCX{host: oldHost{}}
	if err := do(t.Context(), g); !errors.Is(err, ErrExperimentalHTTPUnsupported) {
		t.Fatalf("got %v, want ErrExperimentalHTTPUnsupported", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := do(ctx, g); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled call: got %v, want context.Canceled", err)
	}
}

// do sends a request that is meant to fail and returns its error.
func do(ctx context.Context, g *GCX) error {
	resp, err := g.ExperimentalDo(ctx, ExperimentalHTTPRequest{Path: "/api/health"})
	if resp != nil {
		resp.Body.Close()
	}
	return err
}
