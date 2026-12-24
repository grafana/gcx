package loki_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/grafana/gcx/internal/datasources/loki"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/testutils"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// executeMetrics runs the metrics command under a root with buffered streams.
func executeMetrics(loader *providers.ConfigLoader, args ...string) (string, string, error) {
	root := &cobra.Command{Use: "test"}
	root.AddCommand(loki.MetricsCmd(loader))

	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(append([]string{"metrics"}, args...))

	err := root.Execute()
	return stdout.String(), stderr.String(), err
}

func TestMetricsCmd_TimeRunsInstantQueryAtTime(t *testing.T) {
	at := time.Date(2026, 12, 21, 20, 12, 0, 0, time.UTC)
	var got struct {
		From    string           `json:"from"`
		To      string           `json:"to"`
		Queries []map[string]any `json:"queries"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && (r.URL.Path == "/bootdata" || r.URL.Path == "/apis/iam.grafana.app/v0alpha1/whoami"):
			http.NotFound(w, r)
		case r.Method == http.MethodGet && r.URL.Path == "/api/datasources/uid/loki-uid":
			_, _ = w.Write([]byte(`{"id":1,"uid":"loki-uid","name":"Loki","type":"loki"}`))
		case r.Method == http.MethodPost:
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
				t.Errorf("decode query request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"results":{"A":{"frames":[]}}}`))
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	loader := &providers.ConfigLoader{}
	loader.SetConfigFile(testutils.CreateTempFile(t, fmt.Sprintf(`current-context: test
contexts:
  test:
    grafana:
      server: %s
      token: test-token
      org-id: 1
`, server.URL)))

	stdout, _, err := executeMetrics(loader, "-d", "loki-uid", "--time", at.Format(time.RFC3339), "--step", "5m", "-o", "json", `sum(count_over_time({job="varlogs"}[1h]))`)
	require.NoError(t, err)

	require.Len(t, got.Queries, 1)
	q := got.Queries[0]
	assert.Equal(t, "instant", q["queryType"])
	assert.Equal(t, strconv.FormatInt(at.Add(-time.Minute).UnixMilli(), 10), got.From)
	assert.Equal(t, strconv.FormatInt(at.UnixMilli(), 10), got.To)
	assert.InDelta(t, float64(60000), q["intervalMs"], 0)
	var out struct {
		Data struct {
			ResultType string `json:"resultType"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &out))
	assert.Equal(t, "vector", out.Data.ResultType)
}

func TestMetricsCmd_TimeMutuallyExclusiveWithRange(t *testing.T) {
	_, _, err := executeMetrics(&providers.ConfigLoader{}, "--time", "2026-12-21T20:12:00Z", "--from", "now-1h", `rate({job="varlogs"}[5m])`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--time is mutually exclusive with --from/--to")
}
