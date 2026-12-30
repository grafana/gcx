package loki_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	dsloki "github.com/grafana/gcx/internal/datasources/loki"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// execSeriesSelectorCmd runs the series command against a capture server and returns
// the match[] selectors of each series request.
func execSeriesSelectorCmd(t *testing.T, args ...string) ([][]string, error) {
	t.Helper()

	// The environment overrides the config file, even when empty, so a
	// developer's own GRAFANA_SERVER would receive the requests.
	for _, key := range []string{"GRAFANA_SERVER", "GRAFANA_TOKEN"} {
		t.Setenv(key, "") // restores the value after the test
		require.NoError(t, os.Unsetenv(key))
	}

	var requests [][]string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/datasources/uid/loki-uid/resources/series" {
			http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
			return
		}
		requests = append(requests, r.URL.Query()["match[]"])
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

	root := &cobra.Command{Use: "test", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(dsloki.SeriesCmd(loader))
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&bytes.Buffer{})
	root.SetArgs(append([]string{"series", "-d", "loki-uid", "-o", "json"}, args...))

	err := root.Execute()
	return requests, err
}

func TestSeriesCmd_Selectors(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		want      []string
		wantErr   string
		wantUsage bool // a UsageError exits 2
	}{
		{
			name: "positional selector",
			args: []string{`{job="varlogs"}`},
			want: []string{`{job="varlogs"}`},
		},
		{
			name: "match flag",
			args: []string{"--match", `{job="varlogs"}`},
			want: []string{`{job="varlogs"}`},
		},
		{
			name: "positional selector and match flags all apply",
			args: []string{`{job="varlogs"}`, "-M", `{namespace="default"}`, "--match", `{app="api"}`},
			want: []string{`{namespace="default"}`, `{app="api"}`, `{job="varlogs"}`},
		},
		{
			name:    "second positional is rejected",
			args:    []string{`{job="varlogs"}`, "junk"},
			wantErr: "accepts between 0 and 1 arg(s), received 2",
		},
		{
			name:      "no selector",
			wantErr:   "at least one selector is required (positional arg or --match)",
			wantUsage: true,
		},
		{
			name:      "empty positional selector is rejected",
			args:      []string{""},
			wantErr:   "selector must not be empty",
			wantUsage: true,
		},
		{
			name:      "blank match flag is rejected next to a valid selector",
			args:      []string{`{job="varlogs"}`, "--match", "  "},
			wantErr:   "selector must not be empty",
			wantUsage: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			requests, err := execSeriesSelectorCmd(t, tc.args...)

			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				if tc.wantUsage {
					var usageErr *gcxerrors.UsageError
					require.ErrorAs(t, err, &usageErr)
					assert.Contains(t, usageErr.Expected, "series [SELECTOR]")
					assert.NotEmpty(t, usageErr.Suggestions)
				}
				assert.Empty(t, requests)
				return
			}

			require.NoError(t, err)
			require.Len(t, requests, 1)
			assert.Equal(t, tc.want, requests[0])
		})
	}
}
