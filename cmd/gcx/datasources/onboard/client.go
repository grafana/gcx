package onboard

import (
	"context"
	"net/http"

	"github.com/grafana/gcx/internal/httputils"
)

// cloudClient returns the HTTP client for cloud provider APIs. It goes through
// the shared transport chain, but retries are off so an ambiguous failure of a
// write cannot create a second account or credential, and payload dumps are off
// because the requests carry credentials.
func cloudClient(ctx context.Context) *http.Client {
	return httputils.NewClient(ctx, httputils.ClientOpts{DisableRetry: true, OmitPayloadDump: true})
}
