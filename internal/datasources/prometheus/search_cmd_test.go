package prometheus_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/agent"
	dsprometheus "github.com/grafana/gcx/internal/datasources/prometheus"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/query/prometheus"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pagedSearch is a search server that answers request i with page i, and
// every request after the last page with the last page. A page whose first
// line is "400" is sent as an HTTP 400 with its second line as the body.
// Each run uses a new
// command tree, as separate gcx invocations do, and all runs share one
// cursor state directory.
type pagedSearch struct {
	t           *testing.T
	configFile  string
	serverURL   string
	contextName string
	queries     []url.Values
	paths       []string
}

func newPagedSearch(t *testing.T, pages ...[]string) *pagedSearch {
	t.Helper()
	p := &pagedSearch{t: t}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bootdata" || r.URL.Path == "/apis/iam.grafana.app/v0alpha1/whoami" {
			http.Error(w, `{"message":"not a cloud stack"}`, http.StatusNotFound)
			return
		}
		page := pages[min(len(p.queries), len(pages)-1)]
		p.queries = append(p.queries, r.URL.Query())
		p.paths = append(p.paths, r.URL.Path)
		if page[0] == "400" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(page[1]))
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		_, _ = w.Write([]byte(strings.Join(page, "\n") + "\n"))
	}))
	t.Cleanup(srv.Close)
	p.serverURL = srv.URL
	p.configFile = writeSearchTestConfig(t, srv.URL)

	prev := agent.IsAgentMode()
	agent.SetFlag(false)
	t.Cleanup(func() { agent.SetFlag(prev) })
	return p
}

func (p *pagedSearch) run(args ...string) (string, string, error) {
	p.t.Helper()
	var stdout bytes.Buffer
	stderr, err := p.runTo(&stdout, args...)
	return stdout.String(), stderr, err
}

func (p *pagedSearch) runTo(stdout io.Writer, args ...string) (string, error) {
	p.t.Helper()
	loader := &providers.ConfigLoader{}
	loader.SetConfigFile(p.configFile)
	loader.SetContextName(p.contextName)

	root := &cobra.Command{Use: "test", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(
		dsprometheus.SearchMetricNamesCmd(loader),
		dsprometheus.SearchLabelNamesCmd(loader),
		dsprometheus.SearchLabelValuesCmd(loader),
		dsprometheus.SearchMetadataCmd(loader),
	)
	var stderr bytes.Buffer
	root.SetOut(stdout)
	root.SetErr(&stderr)
	root.SetArgs(args)
	err := root.Execute()
	return stderr.String(), err
}

func (p *pagedSearch) lastQuery() url.Values {
	p.t.Helper()
	require.NotEmpty(p.t, p.queries)
	return p.queries[len(p.queries)-1]
}

func TestSearchCmds_DeprecatedAliasWithNewNameIsRejected(t *testing.T) {
	for _, args := range [][]string{
		{"search-metric-names", "up", "--algorithm", "substring", "--fuzz-alg", "subsequence"},
		{"search-label-values", "job", "api", "--threshold", "80", "--fuzz-threshold", "60"},
	} {
		p := newPagedSearch(t, []string{`{"results":[]}`, `{"status":"success"}`})
		_, _, err := p.run(append(args, "-d", "prom-uid")...)
		require.Error(t, err, args)
		assert.Contains(t, err.Error(), "none of the others can be", args)
		assert.Empty(t, p.queries, args)
	}
}

// TestSearchCmds_ExpressionIsSentUnquoted proves EXPR goes out unquoted as
// search, with no search[], on all four commands, and that it counts as a
// search term: score sorting stays on, and label-names sends no scope.
func TestSearchCmds_ExpressionIsSentUnquoted(t *testing.T) {
	const expr = `query-scheduler AND NOT ("frontend" OR bucket)`
	tests := []struct {
		args     []string
		wantPath string
	}{
		{[]string{"search-metric-names", expr}, "metric_names"},
		{[]string{"search-label-names", expr}, "label_names"},
		{[]string{"search-label-values", "job", expr}, "label_values"},
		{[]string{"search-metadata", expr}, "metadata"},
	}
	for _, tc := range tests {
		t.Run(tc.wantPath, func(t *testing.T) {
			p := newPagedSearch(t, []string{`{"results":[]}`, `{"status":"success"}`})
			_, _, err := p.run(append(tc.args, "-d", "prom-uid")...)
			require.NoError(t, err)
			assert.Equal(t, "/api/datasources/uid/prom-uid/resources/api/v1/search/"+tc.wantPath, p.paths[0])
			q := p.lastQuery()
			assert.Equal(t, []string{expr}, q["search"])
			_, sent := q["search[]"]
			assert.False(t, sent)
			if tc.wantPath != "metadata" {
				assert.Equal(t, "score", q.Get("sort_by"), "an expression is a search term, so score sorting stays on")
			}
		})
	}
}

// TestSearchCmds_SearchDeprecatedSendsBothNames proves --search-deprecated
// sends each term as search[] for servers from before the rename, and the
// quoted terms joined with OR as search for newer servers.
func TestSearchCmds_SearchDeprecatedSendsBothNames(t *testing.T) {
	tests := []struct {
		args     []string
		wantPath string
	}{
		{[]string{"search-metric-names", "--search-deprecated", "http", "--search-deprecated", "a,b"}, "metric_names"},
		{[]string{"search-label-names", "--search-deprecated", "http", "--search-deprecated", "a,b"}, "label_names"},
		{[]string{"search-label-values", "job", "--search-deprecated", "http", "--search-deprecated", "a,b"}, "label_values"},
	}
	for _, tc := range tests {
		t.Run(tc.wantPath, func(t *testing.T) {
			p := newPagedSearch(t, []string{`{"results":[]}`, `{"status":"success"}`})
			_, _, err := p.run(append(tc.args, "-d", "prom-uid")...)
			require.NoError(t, err)
			q := p.lastQuery()
			assert.Equal(t, []string{"http", "a,b"}, q["search[]"], "a comma does not split a term")
			assert.Equal(t, []string{`"http" OR "a,b"`}, q["search"])
			assert.Equal(t, "score", q.Get("sort_by"))
		})
	}
}

// TestSearchCmds_SearchDeprecatedWorksWhenTheServerIgnoresSearch proves the
// fallback works on a server from before the rename: it reads search[], and
// gcx drops the warning about the search parameter that it ignored.
func TestSearchCmds_SearchDeprecatedWorksWhenTheServerIgnoresSearch(t *testing.T) {
	p := newPagedSearch(t, []string{`{"results":[{"name":"up"}]}`, `{"status":"success","warnings":["ignored unknown parameters: \"algorithm\", \"search\", \"threshold\""]}`})

	stdout, stderr, err := p.run("search-metric-names", "--search-deprecated", "up", "-d", "prom-uid", "-o", "json")
	require.NoError(t, err)
	assert.Contains(t, stdout, `"name": "up"`)
	assert.NotContains(t, stdout, "unknown parameters")
	assert.NotContains(t, stderr, "unknown parameters")
}

// TestSearchCmds_ExpressionFailsWhenTheServerIgnoresIt proves an expression
// search fails on a server that reports search as an unknown parameter,
// instead of printing results that the expression did not filter. The error
// names --search-deprecated only on the commands that have it.
func TestSearchCmds_ExpressionFailsWhenTheServerIgnoresIt(t *testing.T) {
	const ignored = `{"status":"success","warnings":["ignored unknown parameters: \"algorithm\", \"search\", \"threshold\""]}`
	tests := []struct {
		args         []string
		wantFallback bool
	}{
		{[]string{"search-metric-names", "up AND NOT go"}, true},
		{[]string{"search-metadata", "up AND NOT go"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.args[0], func(t *testing.T) {
			p := newPagedSearch(t, []string{`{"results":[{"name":"up"}]}`, ignored})
			stdout, _, err := p.run(append(tc.args, "-d", "prom-uid", "-o", "json")...)
			require.Error(t, err)
			require.ErrorIs(t, err, prometheus.ErrSearchIgnored)
			if tc.wantFallback {
				assert.Contains(t, err.Error(), "pass the terms with --search-deprecated instead of EXPR")
			} else {
				assert.NotContains(t, err.Error(), "--search-deprecated")
			}
			assert.Empty(t, stdout)
		})
	}
}

// TestSearchCmds_LocalValidationIsAUsageError proves that each leaf rejects
// invalid input with exit 2 and sends no request. An oversized expression
// fails before datasource resolution, which can discover and save a
// datasource when -d is not given.
func TestSearchCmds_LocalValidationIsAUsageError(t *testing.T) {
	longExpr := strings.Repeat("a", 4097)
	longTerm := strings.Repeat("a", 2100)
	for _, args := range [][]string{
		{"search-metric-names", "up", "-d", "prom-uid", "--limit", "0"},
		{"search-metric-names", " ", "-d", "prom-uid"},
		{"search-metric-names", "-d", "prom-uid", "--search-deprecated", " "},
		{"search-metric-names", longExpr, "-d", "prom-uid"},
		{"search-metric-names", longExpr},
		{"search-metric-names", "-d", "prom-uid", "--search-deprecated", longTerm, "--search-deprecated", longTerm},
		{"search-label-names", "job", "-d", "prom-uid", "--limit", "0"},
		{"search-label-names", " ", "-d", "prom-uid"},
		{"search-label-names", "job", "-d", "prom-uid", "--metric", ""},
		{"search-label-names", longExpr},
		{"search-label-values", "job", "api", "-d", "prom-uid", "--limit", "0"},
		{"search-label-values", "job", " ", "-d", "prom-uid"},
		{"search-label-values", " ", "api", "-d", "prom-uid"},
		{"search-label-values", "job", "-d", "prom-uid", "--search-deprecated", " "},
		{"search-label-values", "job", longExpr},
		{"search-metadata", "up", "-d", "prom-uid", "--limit", "0"},
		{"search-metadata", " ", "-d", "prom-uid"},
		{"search-metadata", longExpr},
		{"search-metadata", "-d", "prom-uid", "--next", "--limit", "5"},
	} {
		p := newPagedSearch(t, []string{`{"results":[]}`, `{"status":"success"}`})
		_, _, err := p.run(args...)
		require.Error(t, err, args)
		var usage *gcxerrors.UsageError
		require.ErrorAs(t, err, &usage, args)
		require.NotEmpty(t, usage.Suggestions, args)
		assert.Contains(t, usage.Suggestions[0], args[0]+" --help", args)
		assert.Empty(t, p.paths, args)
	}
}
