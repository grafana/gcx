package elasticsearch

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/grafana/gcx/internal/config"
	dsquery "github.com/grafana/gcx/internal/datasources/query"
	"github.com/grafana/gcx/internal/query/elasticsearch"
	querysql "github.com/grafana/gcx/internal/query/sql"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

func newTruncationResolved(t *testing.T, body string) *resolvedQuery {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)

	client, err := elasticsearch.NewClient(config.NamespacedRESTConfig{
		Config:    rest.Config{Host: srv.URL},
		Namespace: "default",
	})
	require.NoError(t, err)

	return &resolvedQuery{
		Expr:          "level:error",
		Cfg:           config.NamespacedRESTConfig{GrafanaURL: "https://example.grafana.net"},
		DatasourceUID: "test-uid",
		Start:         time.Date(2026, 7, 14, 0, 0, 0, 0, time.UTC),
		End:           time.Date(2026, 7, 14, 1, 0, 0, 0, time.UTC),
		Client:        client,
	}
}

func newTruncationCmd() (*cobra.Command, *bytes.Buffer, *bytes.Buffer) {
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())

	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)

	return cmd, &stdout, &stderr
}

// Three one-point series, i.e. group-size+1 groups for a group size of 2.
const metricsGroupsBody = `{"results":{"A":{"frames":[` +
	`{"schema":{"name":"h1","fields":[]},"data":{"values":[[1784000000000],[1]]}},` +
	`{"schema":{"name":"h2","fields":[]},"data":{"values":[[1784000000000],[2]]}},` +
	`{"schema":{"name":"h3","fields":[]},"data":{"values":[[1784000000000],[3]]}}]}}}`

// The server answers with limit+1 documents, as it does when more match than
// the limit allows; query must trim to the limit and say so on stderr.
func TestExecuteQuery_WarnsWhenMoreDocumentsMatch(t *testing.T) {
	resolved := newTruncationResolved(t, `{"results":{"A":{"frames":[{"schema":{"fields":[{"name":"message","type":"string"}]},"data":{"values":[["a","b","c"]]}}]}}}`)

	cmd, stdout, stderr := newTruncationCmd()
	opts := &queryOpts{}
	opts.setup(cmd.Flags())
	opts.Limit = 2
	opts.Mode = modeDocuments
	opts.IO.OutputFormat = "json"

	require.NoError(t, executeQuery(cmd, opts, resolved, dsquery.ExploreLinkOpts{}))

	assert.Contains(t, stderr.String(), "showing the first 2 rows; more rows match")

	var got querysql.QueryResponse
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
	assert.Equal(t, [][]any{{"a"}, {"b"}}, got.Rows, "the sentinel row must be trimmed")
}

func TestExecuteQuery_NoWarningWhenEverythingFits(t *testing.T) {
	resolved := newTruncationResolved(t, `{"results":{"A":{"frames":[{"schema":{"fields":[{"name":"message","type":"string"}]},"data":{"values":[["a","b"]]}}]}}}`)

	cmd, _, stderr := newTruncationCmd()
	opts := &queryOpts{}
	opts.setup(cmd.Flags())
	opts.Limit = 2
	opts.Mode = modeDocuments

	require.NoError(t, executeQuery(cmd, opts, resolved, dsquery.ExploreLinkOpts{}))

	assert.NotContains(t, stderr.String(), "more rows match")
}

// The aggregation answers with group-size+1 series; with --group-by set,
// metrics must trim to the group size and warn on stderr.
func TestExecuteMetrics_WarnsWhenMoreGroupsMatch(t *testing.T) {
	resolved := newTruncationResolved(t, metricsGroupsBody)

	cmd, stdout, stderr := newTruncationCmd()
	opts := &metricsOpts{}
	opts.setup(cmd.Flags())
	opts.GroupBy = "host"
	opts.GroupSize = 2
	opts.IO.OutputFormat = "json"

	require.NoError(t, executeMetrics(cmd, opts, resolved, dsquery.ExploreLinkOpts{}))

	assert.Contains(t, stderr.String(), "showing the top 2 groups by count; more groups match")

	var got elasticsearch.MetricsResponse
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
	require.Len(t, got.Series, 2, "the sentinel group must be trimmed")
}

// Without --group-by there is no groups cap, so nothing is trimmed or warned.
func TestExecuteMetrics_NoSentinelWithoutGroupBy(t *testing.T) {
	resolved := newTruncationResolved(t, metricsGroupsBody)

	cmd, stdout, stderr := newTruncationCmd()
	opts := &metricsOpts{}
	opts.setup(cmd.Flags())
	opts.GroupSize = 2
	opts.IO.OutputFormat = "json"

	require.NoError(t, executeMetrics(cmd, opts, resolved, dsquery.ExploreLinkOpts{}))

	assert.NotContains(t, stderr.String(), "more groups match")

	var got elasticsearch.MetricsResponse
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
	assert.Len(t, got.Series, 3, "ungrouped responses are left untouched")
}
