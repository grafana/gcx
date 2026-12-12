package services

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/grafana/gcx/internal/query/prometheus"
	"github.com/grafana/gcx/internal/queryerror"
)

const (
	// queryRetryAttempts is the total number of tries for one query.
	queryRetryAttempts = 3
	queryRetryBackoff  = 200 * time.Millisecond
)

// isTransientDatasourceError reports whether err is the query API failing to
// resolve a datasource UID that exists. Under a burst of concurrent queries the
// API intermittently answers "data source not found" for a valid UID, and the
// same query succeeds on the next attempt.
func isTransientDatasourceError(err error) bool {
	var apiErr *queryerror.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return strings.Contains(strings.ToLower(apiErr.Message), "data source not found")
}

// queryWithRetry runs fn, retrying a transient "data source not found" so one
// flaky lookup does not abort a command that fans out several queries.
func queryWithRetry(ctx context.Context, backoff time.Duration, fn func(context.Context) (*prometheus.QueryResponse, error)) (*prometheus.QueryResponse, error) {
	var (
		resp *prometheus.QueryResponse
		err  error
	)
	for attempt := range queryRetryAttempts {
		resp, err = fn(ctx)
		if err == nil || !isTransientDatasourceError(err) || attempt == queryRetryAttempts-1 {
			return resp, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(backoff * time.Duration(attempt+1)):
		}
	}
	return resp, err
}

// queryRetrying is client.Query with queryWithRetry applied.
func queryRetrying(ctx context.Context, client *prometheus.Client, datasourceUID string, req prometheus.QueryRequest) (*prometheus.QueryResponse, error) {
	return queryWithRetry(ctx, queryRetryBackoff, func(ctx context.Context) (*prometheus.QueryResponse, error) {
		return client.Query(ctx, datasourceUID, req)
	})
}
