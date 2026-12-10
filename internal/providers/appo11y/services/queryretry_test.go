package services //nolint:testpackage // Tests cover the unexported retry helper.

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/grafana/gcx/internal/query/prometheus"
	"github.com/grafana/gcx/internal/queryerror"
)

func TestQueryWithRetry(t *testing.T) {
	notFound := queryerror.New("prometheus", "query", http.StatusNotFound, "data source not found", "")
	badQuery := queryerror.New("prometheus", "query", http.StatusBadRequest, "parse error", "")

	tests := []struct {
		name      string
		errs      []error
		wantCalls int
		wantErr   bool
	}{
		{name: "transient data source not found is retried", errs: []error{notFound, nil}, wantCalls: 2},
		{name: "persistent not found gives up", errs: []error{notFound, notFound, notFound, notFound}, wantCalls: queryRetryAttempts, wantErr: true},
		{name: "other errors are not retried", errs: []error{badQuery}, wantCalls: 1, wantErr: true},
		{name: "plain error is not retried", errs: []error{errors.New("boom")}, wantCalls: 1, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			fn := func(context.Context) (*prometheus.QueryResponse, error) {
				err := tc.errs[calls]
				calls++
				return &prometheus.QueryResponse{}, err
			}
			_, err := queryWithRetry(t.Context(), time.Millisecond, fn)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if calls != tc.wantCalls {
				t.Fatalf("calls = %d, want %d", calls, tc.wantCalls)
			}
		})
	}
}
