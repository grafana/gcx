package gcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/grafana/gcx/internal/datasources/onboard/gcp"
)

type stubTokens struct {
	failFirst int32
	calls     atomic.Int32
}

func (s *stubTokens) Token(context.Context, []byte) (string, error) {
	if s.calls.Add(1) <= s.failFirst {
		return "", errors.New("key not valid yet")
	}
	return "sa-token", nil
}

func TestServiceAccountTokenRetriesWhileKeyPropagates(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, func(http.ResponseWriter, *http.Request) {})
	tokens := &stubTokens{failFirst: 2}
	token, err := api.ServiceAccountToken(context.Background(), tokens, gcp.Key{Credentials: []byte("{}")})
	if err != nil || token != "sa-token" {
		t.Fatalf("token %q, err %v", token, err)
	}
	if tokens.calls.Load() != 3 {
		t.Errorf("calls = %d, want 3", tokens.calls.Load())
	}
}

func TestServiceAccountTokenGivesUp(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t, func(http.ResponseWriter, *http.Request) {})
	if _, err := api.ServiceAccountToken(context.Background(), &stubTokens{failFirst: 100}, gcp.Key{}); err == nil {
		t.Fatal("expected an error")
	}
}

func TestVerifyReach(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		service     string
		granted     []string
		wantMissing []string
	}{
		{name: "monitoring usable", service: gcp.ServiceMonitoring, granted: []string{"monitoring.timeSeries.list"}},
		{name: "monitoring missing", service: gcp.ServiceMonitoring, wantMissing: []string{"monitoring.timeSeries.list"}},
		{name: "bigquery usable", service: gcp.ServiceBigQuery, granted: []string{"bigquery.jobs.create", "bigquery.tables.getData"}},
		{name: "bigquery partly usable", service: gcp.ServiceBigQuery, granted: []string{"bigquery.tables.getData"}, wantMissing: []string{"bigquery.jobs.create"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var gotAuth string
			api := newTestAPI(t, func(w http.ResponseWriter, r *http.Request) {
				gotAuth = r.Header.Get("Authorization")
				var in struct {
					Permissions []string `json:"permissions"`
				}
				_ = json.NewDecoder(r.Body).Decode(&in)
				var out []string
				for _, p := range in.Permissions {
					if slices.Contains(tt.granted, p) {
						out = append(out, p)
					}
				}
				writeJSON(w, map[string]any{"permissions": out})
			})
			reach, err := api.WithToken("sa-token").VerifyReach(context.Background(), "example-proj-a", tt.service)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(reach.Missing, tt.wantMissing) || reach.Usable() != (len(tt.wantMissing) == 0) {
				t.Errorf("missing = %v, want %v", reach.Missing, tt.wantMissing)
			}
			if gotAuth != "Bearer sa-token" {
				t.Errorf("verification must act as the service account, got auth %q", gotAuth)
			}
		})
	}
}

func TestVerifyReachRetriesUntilGrantsPropagate(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	api := newTestAPI(t, func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) < 3 {
			writeJSON(w, map[string]any{})
			return
		}
		writeJSON(w, map[string]any{"permissions": []string{"monitoring.timeSeries.list"}})
	})
	reach, err := api.VerifyReach(context.Background(), "example-proj-a", gcp.ServiceMonitoring)
	if err != nil || !reach.Usable() {
		t.Fatalf("reach %+v, err %v", reach, err)
	}
}
