package gcp_test

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/grafana/gcx/internal/datasources/onboard/gcp"
)

func newTestAPI(t *testing.T, h http.HandlerFunc) *gcp.API {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	api := gcp.NewAPI(srv.Client(), "test-token")
	api.URLs = gcp.URLs{ResourceManager: srv.URL, ServiceUsage: srv.URL, IAM: srv.URL}
	api.PollInterval = 0
	return api
}

func TestCreateKeyReturnsNameAndCredentials(t *testing.T) {
	t.Parallel()
	const keyName = "projects/example-proj-a/serviceAccounts/gcx-grafana@example-proj-a.iam.gserviceaccount.com/keys/abc123"
	api := newTestAPI(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]string{
			"name":           keyName,
			"privateKeyData": base64.StdEncoding.EncodeToString([]byte(`{"client_email":"x"}`)),
		})
	})
	key, err := api.CreateKey(context.Background(), "example-proj-a", "gcx-grafana@example-proj-a.iam.gserviceaccount.com")
	if err != nil {
		t.Fatal(err)
	}
	if key.Name != keyName || string(key.Credentials) != `{"client_email":"x"}` {
		t.Errorf("unexpected key %+v", key)
	}
}

func TestDeleteKey(t *testing.T) {
	t.Parallel()
	const valid = "projects/example-proj-a/serviceAccounts/gcx-grafana@example-proj-a.iam.gserviceaccount.com/keys/abc123"
	tests := []struct {
		name       string
		keyName    string
		status     int
		wantErr    bool
		wantCalled bool
	}{
		{name: "deleted", keyName: valid, status: http.StatusOK, wantCalled: true},
		{name: "already gone is not an error", keyName: valid, status: http.StatusNotFound, wantCalled: true},
		{name: "server error is reported", keyName: valid, status: http.StatusForbidden, wantErr: true, wantCalled: true},
		{name: "empty name is refused", keyName: "", wantErr: true},
		{name: "path traversal is refused", keyName: "projects/p/serviceAccounts/../keys/k", wantErr: true},
		{name: "query injection is refused", keyName: "projects/p/serviceAccounts/a@p.iam.gserviceaccount.com/keys/k?x=1", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			called := false
			api := newTestAPI(t, func(w http.ResponseWriter, r *http.Request) {
				called = true
				if r.Method != http.MethodDelete || !strings.HasSuffix(r.URL.Path, "/keys/abc123") {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(`{}`))
			})
			err := api.DeleteKey(context.Background(), tt.keyName)
			if (err != nil) != tt.wantErr {
				t.Errorf("error = %v, wantErr %v", err, tt.wantErr)
			}
			if called != tt.wantCalled {
				t.Errorf("called = %v, want %v", called, tt.wantCalled)
			}
		})
	}
}

func TestRequestsRetryWhenRateLimited(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	api := newTestAPI(t, func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) < 3 {
			http.Error(w, "quota exceeded", http.StatusTooManyRequests)
			return
		}
		writeJSON(w, map[string]any{"projects": []map[string]string{{"projectId": "example-proj-a", "state": "ACTIVE"}}})
	})
	ids, err := api.ListProjects(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || calls.Load() != 3 {
		t.Errorf("ids=%v calls=%d, want one project after 3 calls", ids, calls.Load())
	}
}

func TestRateLimitGivesUpWithTheAPIError(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	api := newTestAPI(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, "quota exceeded", http.StatusTooManyRequests)
	})
	_, err := api.ListProjects(context.Background())
	var apiErr *gcp.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusTooManyRequests {
		t.Fatalf("want a 429 APIError, got %v", err)
	}
	if calls.Load() != 4 {
		t.Errorf("calls = %d, want 4 attempts", calls.Load())
	}
}

func TestKeyCreationIsNotRetriedAfterAServerError(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	api := newTestAPI(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	})
	_, err := api.CreateKey(context.Background(), "example-proj-a", "gcx-grafana@example-proj-a.iam.gserviceaccount.com")
	if err == nil {
		t.Fatal("want an error")
	}
	if calls.Load() != 1 {
		t.Errorf("calls = %d, want 1: a key creation that may have succeeded must not be repeated", calls.Load())
	}
}
