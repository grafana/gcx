package loki_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	dsloki "github.com/grafana/gcx/internal/datasources/loki"
	"github.com/grafana/gcx/internal/providers"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const seriesPath = "/api/datasources/uid/loki-uid/resources/series"

// runSeriesCmd executes the series command against a capture server and
// returns the request query values recorded per resource path.
func runSeriesCmd(t *testing.T, args ...string) (map[string]url.Values, error) {
	t.Helper()

	captured := map[string]url.Values{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bootdata" || r.URL.Path == "/apis/iam.grafana.app/v0alpha1/whoami" {
			http.Error(w, `{"message":"not a cloud stack"}`, http.StatusNotFound)
			return
		}
		captured[r.URL.Path] = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_, err := w.Write([]byte(`{"status":"success","data":[{"job":"varlogs"}]}`))
		assert.NoError(t, err)
	}))
	defer srv.Close()

	cfgFile := writeLabelsTestConfig(t, `
contexts:
  default:
    grafana:
      server: "`+srv.URL+`"
      token: "test-token"
      org-id: 1
      tls:
        insecure-skip-verify: true
current-context: default
`)

	loader := &providers.ConfigLoader{}
	loader.SetConfigFile(cfgFile)

	root := &cobra.Command{Use: "test"}
	root.AddCommand(dsloki.SeriesCmd(loader))

	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(append([]string{"series", "-d", "loki-uid", "-o", "json", "--match", `{job="varlogs"}`}, args...))

	err := root.Execute()
	return captured, err
}

func TestSeriesCmd_TimeRange(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		wantStart string
		wantEnd   string
	}{
		{
			name: "no range sends no start or end",
		},
		{
			name:      "range is sent in Unix nanoseconds",
			args:      []string{"--from", "2026-01-01T00:00:00Z", "--to", "2026-01-02T00:00:00Z"},
			wantStart: "1767225600000000000",
			wantEnd:   "1767312000000000000",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			captured, err := runSeriesCmd(t, tc.args...)
			require.NoError(t, err)

			query, ok := captured[seriesPath]
			require.True(t, ok, "expected a request to %s, got %v", seriesPath, captured)
			assert.Equal(t, []string{`{job="varlogs"}`}, query["match[]"])
			assert.Equal(t, tc.wantStart, query.Get("start"))
			assert.Equal(t, tc.wantEnd, query.Get("end"))
			assert.Equal(t, tc.wantStart != "", query.Has("start"))
			assert.Equal(t, tc.wantEnd != "", query.Has("end"))
		})
	}
}

func TestSeriesCmd_InvalidTimeRangeFails(t *testing.T) {
	captured, err := runSeriesCmd(t, "--since", "1h", "--from", "now-2h")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "mutually exclusive")
	assert.Empty(t, captured)
}
