package irm_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/providers/irm"
)

func TestSyncPluginRequest(t *testing.T) {
	t.Parallel()

	var gotMethod, gotPath, gotQuery string
	client := newTestOnCallClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, "opaque response") //nolint:errcheck
	}))

	if err := client.SyncPlugin(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotMethod != http.MethodPost {
		t.Errorf("got method %q, want POST", gotMethod)
	}
	wantPath := irm.BasePath + "/plugin/sync"
	if gotPath != wantPath {
		t.Errorf("got path %q, want %q", gotPath, wantPath)
	}
	if gotQuery != "" {
		t.Errorf("got query %q, want no query parameters", gotQuery)
	}
}

// TestSyncPluginResponses checks that the status code controls the result.
// On error, the client reports the backend message.
func TestSyncPluginResponses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		status  int
		body    string
		wantErr string
	}{
		{
			name:   "200 with an opaque body",
			status: http.StatusOK,
			body:   "opaque response",
		},
		{
			name:   "202 with an empty body",
			status: http.StatusAccepted,
		},
		{
			name:   "204 with no content",
			status: http.StatusNoContent,
		},
		{
			name:    "403 with a backend message",
			status:  http.StatusForbidden,
			body:    `{"error":"permission denied"}`,
			wantErr: "permission denied",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			client := newTestOnCallClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tt.body != "" {
					w.Header().Set("Content-Type", "application/json")
				}
				w.WriteHeader(tt.status)
				io.WriteString(w, tt.body) //nolint:errcheck
			}))

			err := client.SyncPlugin(context.Background())
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("expected an error that contains %q, got none", tt.wantErr)
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("expected an error that contains %q, got %v", tt.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}
