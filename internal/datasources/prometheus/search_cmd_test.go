package prometheus_test

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/grafana/gcx/cmd/gcx/fail"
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
// line is an HTTP status code is sent with that status and its second line
// as the body. Each run uses a new command tree, as separate gcx invocations
// do.
type pagedSearch struct {
	t           *testing.T
	configFile  string
	serverURL   string
	contextName string
	queries     []url.Values
	paths       []string
	// caFile holds the certificate of the server, for GRAFANA_TLS_CA_FILE.
	caFile string
	// reply, when set, answers request i in place of its page when it
	// returns true.
	reply func(w http.ResponseWriter, i int) bool
}

func newPagedSearch(t *testing.T, pages ...[]string) *pagedSearch {
	t.Helper()
	p := &pagedSearch{t: t}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The suffix also matches these paths behind the OAuth proxy prefix.
		if strings.HasSuffix(r.URL.Path, "/bootdata") || strings.HasSuffix(r.URL.Path, "/apis/iam.grafana.app/v0alpha1/whoami") {
			http.Error(w, `{"message":"not a cloud stack"}`, http.StatusNotFound)
			return
		}
		page := pages[min(len(p.queries), len(pages)-1)]
		i := len(p.queries)
		p.queries = append(p.queries, r.URL.Query())
		p.paths = append(p.paths, r.URL.Path)
		if p.reply != nil && p.reply(w, i) {
			return
		}
		if status, err := strconv.Atoi(page[0]); err == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(page[1]))
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		_, _ = w.Write([]byte(strings.Join(page, "\n") + "\n"))
	}))
	t.Cleanup(srv.Close)
	p.serverURL = srv.URL
	p.configFile = writeSearchTestConfig(t, srv.URL)
	p.caFile = filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(p.caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600))
	prev := agent.IsAgentMode()
	agent.SetFlag(false)
	t.Cleanup(func() { agent.SetFlag(prev) })
	// The continue commands start with os.Args[0], which is the test binary.
	origArgs := os.Args
	os.Args = []string{"test"}
	t.Cleanup(func() { os.Args = origArgs })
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
	// The gcx root owns --context, and the continuation commands give it.
	var contextName string
	root.PersistentFlags().StringVar(&contextName, "context", "", "")
	root.PersistentPreRun = func(*cobra.Command, []string) {
		if contextName != "" {
			loader.SetContextName(contextName)
		}
	}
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

// TestSearchCmds_DeprecatedAliasWarnsOnStderr proves the deprecation notice
// goes to stderr, so stdout holds only the JSON document, and that the
// aliases stay out of the help.
func TestSearchCmds_DeprecatedAliasWarnsOnStderr(t *testing.T) {
	p := newPagedSearch(t, []string{`{"results":[{"name":"up"}]}`, `{"status":"success"}`})
	stdout, stderr, err := p.run("search-metric-names", "up", "-d", "prom-uid", "-o", "json", "--fuzz-alg", "subsequence", "--fuzz-threshold", "85")
	require.NoError(t, err)
	assert.True(t, json.Valid([]byte(stdout)), stdout)
	assert.Contains(t, stderr, "--fuzz-alg is deprecated: use --algorithm instead")
	assert.Contains(t, stderr, "--fuzz-threshold is deprecated: use --threshold instead")

	for _, cmd := range []*cobra.Command{
		dsprometheus.SearchMetricNamesCmd(nil),
		dsprometheus.SearchLabelNamesCmd(nil),
		dsprometheus.SearchLabelValuesCmd(nil),
	} {
		for _, name := range []string{"fuzz-alg", "fuzz-threshold"} {
			assert.True(t, cmd.Flags().Lookup(name).Hidden, cmd.Name()+" --"+name)
		}
	}
}

func TestSearchCmds_DeprecatedAliasWithNewNameIsRejected(t *testing.T) {
	for _, args := range [][]string{
		{"search-metric-names", "up", "--algorithm", "substring", "--fuzz-alg", "subsequence"},
		{"search-metric-names", "up", "--algorithm", "jarowinkler", "--fuzz-alg", "bogus"},
		{"search-label-values", "job", "api", "--threshold", "80", "--fuzz-threshold", "60"},
		{"search-label-values", "job", "api", "--threshold", "80", "--fuzz-threshold", "101"},
	} {
		p := newPagedSearch(t, []string{`{"results":[]}`, `{"status":"success"}`})
		_, _, err := p.run(append(args, "-d", "prom-uid")...)
		require.Error(t, err, args)
		var usage *gcxerrors.UsageError
		require.ErrorAs(t, err, &usage, args)
		assert.Contains(t, err.Error(), "its deprecated alias", args)
		requireExitCode(t, gcxerrors.ExitUsageError, err)
		assert.Empty(t, p.queries, args)
	}
}

func requireExitCode(t *testing.T, want int, err error) {
	t.Helper()
	de := fail.ErrorToDetailedError(err)
	require.NotNil(t, de)
	got := gcxerrors.ExitGeneralError
	if de.ExitCode != nil {
		got = *de.ExitCode
	}
	require.Equal(t, want, got, de.Summary)
}

// TestSearchCmds_UnavailableSearchAPIIsNotAnAuthFailure proves that a path
// that the Grafana Prometheus datasource refuses, and a disabled search API,
// report an unavailable endpoint with exit 1. The 403 must not read as an
// authorization failure, and the 404 must not read as a missing resource.
func TestSearchCmds_UnavailableSearchAPIIsNotAnAuthFailure(t *testing.T) {
	tests := []struct {
		name    string
		page    []string
		wantErr error
	}{
		{"path refused", []string{"403", `{"message":"the requested resource path is not supported by this datasource"}`}, prometheus.ErrSearchPathRefused},
		{"not enabled", []string{"404", `{"status":"error","errorType":"feature_not_enabled","error":"search API is not enabled"}`}, prometheus.ErrSearchNotEnabled},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := newPagedSearch(t, tc.page)
			_, _, err := p.run("search-metric-names", "up", "-d", "prom-uid")
			require.ErrorIs(t, err, tc.wantErr)
			requireExitCode(t, gcxerrors.ExitGeneralError, err)
			de := fail.ErrorToDetailedError(err)
			assert.Equal(t, gcxerrors.SummaryEndpointNotAvailable, de.Summary)
			assert.Contains(t, de.Error(), "failed to search metric names")
		})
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
// instead of printing results that the expression did not filter. The
// server reports it in a warning, or in a 400. On the commands that have
// --search-deprecated, the error suggests the command with it.
func TestSearchCmds_ExpressionFailsWhenTheServerIgnoresIt(t *testing.T) {
	pages := map[string][]string{
		"warning": {`{"results":[{"name":"up"}]}`, `{"status":"success","warnings":["ignored unknown parameters: \"algorithm\", \"search\", \"threshold\""]}`},
		"400":     {"400", `{"status":"error","errorType":"bad_data","error":"sort_by=score requires search[] to be set"}`},
	}
	tests := []struct {
		args       []string
		suggestion string
	}{
		{[]string{"search-metric-names", "up AND NOT go"}, "test search-metric-names --search-deprecated TERM [flags]"},
		{[]string{"search-label-names", "job AND NOT instance"}, "test search-label-names --search-deprecated TERM [flags]"},
		{[]string{"search-label-values", "job", "api AND NOT test"}, "test search-label-values LABEL --search-deprecated TERM [flags]"},
		{[]string{"search-metadata", "up AND NOT go"}, ""},
	}
	for _, tc := range tests {
		for name, page := range pages {
			t.Run(tc.args[0]+" "+name, func(t *testing.T) {
				p := newPagedSearch(t, page)
				stdout, _, err := p.run(append(tc.args, "-d", "prom-uid", "-o", "json")...)
				require.ErrorIs(t, err, prometheus.ErrSearchIgnored)
				assert.Empty(t, stdout)
				if tc.suggestion == "" {
					assert.NotContains(t, err.Error(), "--search-deprecated")
					return
				}
				requireExitCode(t, gcxerrors.ExitGeneralError, err)
				de := fail.ErrorToDetailedError(err)
				assert.Equal(t, gcxerrors.SummaryInvalidQuery, de.Summary)
				assert.Empty(t, de.DocsLink, "the PromQL docs do not apply to a search expression")
				require.Len(t, de.Suggestions, 1)
				assert.Contains(t, de.Suggestions[0], tc.suggestion)
			})
		}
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
		{"search-metadata", "-d", "prom-uid", "--cursor", "m1", "--limit", "5"},
	} {
		p := newPagedSearch(t, []string{`{"results":[]}`, `{"status":"success"}`})
		_, _, err := p.run(args...)
		require.Error(t, err, args)
		var usage *gcxerrors.UsageError
		require.ErrorAs(t, err, &usage, args)
		require.NotEmpty(t, usage.Suggestions, args)
		assert.Contains(t, usage.Suggestions[0], args[0]+" --help", args)
		requireExitCode(t, gcxerrors.ExitUsageError, err)
		assert.Empty(t, p.paths, args)
	}
}
