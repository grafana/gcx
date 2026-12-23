package fail_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/grafana/gcx/cmd/gcx/fail"
	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers/faro"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

func TestErrorToDetailedError_FaroJourneyErrors(t *testing.T) {
	t.Run("ErrJourneyRouteUnavailable maps to Endpoint not available and preserves context", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		}))
		defer srv.Close()

		client, err := faro.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: srv.URL}})
		require.NoError(t, err)

		_, err = client.ListJourneys(context.Background(), "42")
		require.ErrorIs(t, err, faro.ErrJourneyRouteUnavailable)

		got := fail.ErrorToDetailedError(err)
		require.NotNil(t, got)
		assert.Equal(t, gcxerrors.SummaryEndpointNotAvailable, got.Summary)
		assert.Contains(t, got.Details, "journeys endpoint is not available for app 42")
		assert.NotEmpty(t, got.Suggestions)
	})

	t.Run("wrapped journey conflict preserves operation context in HTTP status conversion", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"duplicate name"}`))
		}))
		defer srv.Close()

		client, err := faro.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: srv.URL}})
		require.NoError(t, err)

		win := 1800
		_, err = client.CreateJourney(context.Background(), "42", faro.JourneyDefinition{
			Name:                 "Checkout",
			DefaultWindowSeconds: &win,
			Steps: []faro.JourneyStep{
				{Type: faro.JourneyStepNavigation, Value: "/cart"},
				{Type: faro.JourneyStepNavigation, Value: "/done"},
			},
		})
		require.ErrorIs(t, err, faro.ErrJourneyConflict)

		got := fail.ErrorToDetailedError(err)
		require.NotNil(t, got)
		assert.Equal(t, gcxerrors.SummaryResourceConflict, got.Summary)
		assert.Contains(t, got.Details, "create never overwrites")
		assert.Contains(t, got.Details, "duplicate name")
	})
}
