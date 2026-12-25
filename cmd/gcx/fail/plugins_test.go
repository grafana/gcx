package fail_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/plugins"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

// Plugin install needs plugin-admin rights, so 401/403 must exit with the auth
// failure code and an HTML proxy page must not be dumped into the details.
func TestPluginInstallErrorClassification(t *testing.T) {
	const htmlBody = "<!DOCTYPE html><html><body>proxy login page</body></html>"

	tests := []struct {
		name        string
		status      int
		body        string
		wantSummary string
		wantExit    int
		wantDetails string
	}{
		{"403 json", http.StatusForbidden, `{"message":"permission denied"}`, gcxerrors.SummaryAuthorizationFailed, gcxerrors.ExitAuthFailure, "permission denied"},
		{"401 json", http.StatusUnauthorized, `{"message":"unauthorized"}`, gcxerrors.SummaryAuthenticationFailed, gcxerrors.ExitAuthFailure, "unauthorized"},
		{"403 html", http.StatusForbidden, htmlBody, gcxerrors.SummaryAuthorizationFailed, gcxerrors.ExitAuthFailure, "got an HTML page (HTTP 403 Forbidden)"},
		{"500 json", http.StatusInternalServerError, `{"message":"license required"}`, gcxerrors.SummaryAPIError, gcxerrors.ExitGeneralError, "license required"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(server.Close)
			c, err := plugins.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}})
			require.NoError(t, err)

			err = c.Install(context.Background(), "grafana-azurecosmosdb-datasource", "")
			require.Error(t, err)

			got := toDetailedError(t, err)
			assert.Equal(t, tc.wantSummary, got.Summary)
			assert.Contains(t, got.Details, tc.wantDetails)
			assert.NotContains(t, got.Details, "<html>")
			assert.NotContains(t, got.Details, "proxy login page")
			if tc.wantExit == gcxerrors.ExitGeneralError {
				if got.ExitCode != nil {
					assert.Equal(t, gcxerrors.ExitGeneralError, *got.ExitCode)
				}
				return
			}
			require.NotNil(t, got.ExitCode)
			assert.Equal(t, tc.wantExit, *got.ExitCode)
		})
	}
}
