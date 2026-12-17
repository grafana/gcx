package fail_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/grafana/gcx/cmd/gcx/fail"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers/faro"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestErrorToDetailedError_FaroJourneyErrors(t *testing.T) {
	t.Run("ErrJourneyRouteUnavailable maps to Endpoint not available and preserves context", func(t *testing.T) {
		httpErr := &gcxerrors.HTTPStatusError{
			Status:        http.StatusNotFound,
			Message:       "status 404, 404 page not found",
			ServerMessage: "404 page not found",
			Cause:         faro.ErrJourneyRouteUnavailable,
		}
		err := fmt.Errorf("faro: journeys endpoint is not available for app 42: %w", httpErr)

		got := fail.ErrorToDetailedError(err)
		require.NotNil(t, got)
		assert.Equal(t, gcxerrors.SummaryEndpointNotAvailable, got.Summary)
		assert.Contains(t, got.Details, "journeys endpoint is not available for app 42")
		assert.NotEmpty(t, got.Suggestions)
	})

	t.Run("wrapped journey conflict preserves operation context in HTTP status conversion", func(t *testing.T) {
		httpErr := &gcxerrors.HTTPStatusError{
			Status:        http.StatusConflict,
			Message:       "status 409, duplicate name",
			ServerMessage: "duplicate name",
			Cause:         faro.ErrJourneyConflict,
		}
		err := fmt.Errorf(`faro: journey "Checkout" already exists for app 42 (create never overwrites): %w`, httpErr)

		got := fail.ErrorToDetailedError(err)
		require.NotNil(t, got)
		assert.Equal(t, gcxerrors.SummaryResourceConflict, got.Summary)
		assert.Contains(t, got.Details, "create never overwrites")
		assert.Contains(t, got.Details, "duplicate name")
	})
}
