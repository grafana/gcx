package prometheus_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/agent"
	dsprometheus "github.com/grafana/gcx/internal/datasources/prometheus"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/query/prometheus"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// searchPage is the JSON output of a search page.
type searchPage struct {
	ListMeta   cmdio.ListMeta `json:"list_meta"`
	NextCursor string         `json:"next_cursor"`
	Retry      string         `json:"retry"`
}

func parseSearchPage(t *testing.T, stdout string) searchPage {
	t.Helper()
	var page searchPage
	require.NoError(t, json.Unmarshal([]byte(stdout), &page), stdout)
	return page
}

func TestSearchCmds_CursorGetsTheNextPage(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up","score":0.9}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
		[]string{`{"results":[{"name":"up2","score":0.8}]}`, `{"status":"success","has_more":true,"next_cursor":"c2"}`},
		[]string{`{"results":[{"name":"up3","score":0.7}]}`, `{"status":"success","has_more":false}`},
	)

	stdout, stderr, err := p.run("search-metric-names", "up", "-d", "prom-uid", "-o", "json", "--include-score", "--limit", "1", "--since", "7d")
	require.NoError(t, err)
	assert.Equal(t, "1", p.lastQuery().Get("limit"))
	page := parseSearchPage(t, stdout)
	assert.Equal(t, "c1", page.NextCursor)
	assert.Equal(t, "test search-metric-names -d prom-uid --context=default --output=json --cursor c1", page.ListMeta.Continue,
		"the continuation drops EXPR, --limit, --since and --include-score, because the cursor holds them")
	assert.Contains(t, stderr, page.ListMeta.Continue)

	stdout, _, err = p.run(strings.Fields(page.ListMeta.Continue)[1:]...)
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"c1"}}, p.lastQuery())
	assert.Equal(t, "c2", parseSearchPage(t, stdout).NextCursor)

	// The table shows SCORE because the results have scores.
	stdout, _, err = p.run("search-metric-names", "-d", "prom-uid", "--cursor", "c2")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"c2"}}, p.lastQuery())
	assert.Contains(t, stdout, "SCORE")
	assert.Contains(t, stdout, "0.7000")
	assert.Contains(t, stdout, "up3")

	stdout, stderr, err = p.run("search-metric-names", "-d", "prom-uid", "-o", "json", "--cursor", "c2")
	require.NoError(t, err)
	assert.NotContains(t, stdout, "list_meta")
	assert.NotContains(t, stdout, "next_cursor")
	assert.Empty(t, stderr)
}

// TestSearchCmds_CursorSendsOnlyTheCursor proves a label name or label value
// cursor request sends only the cursor: it holds the label and filters.
// Without the cursor, the command would start a new search with no terms.
func TestSearchCmds_CursorSendsOnlyTheCursor(t *testing.T) {
	for _, tc := range []struct {
		cmd    string
		path   string
		result string
	}{
		{"search-label-names", "/api/datasources/uid/prom-uid/resources/api/v1/search/label_names", `{"name":"a"}`},
		{"search-label-values", "/api/datasources/uid/prom-uid/resources/api/v1/search/label_values", `{"value":"a"}`},
	} {
		t.Run(tc.cmd, func(t *testing.T) {
			p := newPagedSearch(t,
				[]string{`{"results":[` + tc.result + `]}`, `{"status":"success","has_more":true,"next_cursor":"c2"}`},
			)

			stdout, _, err := p.run(tc.cmd, "-d", "prom-uid", "-o", "json", "--cursor", "c1")
			require.NoError(t, err)
			assert.Equal(t, tc.path, p.paths[0])
			assert.Equal(t, url.Values{"cursor": []string{"c1"}}, p.lastQuery())
			page := parseSearchPage(t, stdout)
			assert.Equal(t, "c2", page.NextCursor)
			assert.Equal(t, "test "+tc.cmd+" -d prom-uid --context=default --output=json --cursor c2", page.ListMeta.Continue)
		})
	}
}

// TestSearchCmds_ContinuationOfADashLabelRuns proves the continuation runs
// for a label that starts with "-": the continuation gives no LABEL, because
// the cursor holds it.
func TestSearchCmds_ContinuationOfADashLabelRuns(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"value":"a"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
	)
	stdout, _, err := p.run("search-label-values", "-d", "prom-uid", "-o", "json", "--", "-synthetic")
	require.NoError(t, err)
	assert.Equal(t, "-synthetic", p.lastQuery().Get("label"))
	page := parseSearchPage(t, stdout)

	_, _, err = p.run(strings.Fields(page.ListMeta.Continue)[1:]...)
	require.NoError(t, err, page.ListMeta.Continue)
	assert.Equal(t, url.Values{"cursor": []string{"c1"}}, p.lastQuery())
	assert.Len(t, p.queries, 2)
}

func TestSearchCmds_CursorModeRejectsSearchInputs(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
		// usage is true for the errors of the command's own validation. The
		// root command converts the argument errors.
		usage bool
	}{
		{"EXPR with --cursor", []string{"search-label-names", "job", "--cursor", "c1"}, "EXPR cannot be used with --cursor", false},
		{"LABEL with --cursor", []string{"search-label-values", "job", "--cursor", "c1"}, "LABEL cannot be used with --cursor", false},
		{"LABEL and EXPR", []string{"search-label-values", "job", "pro", "--cursor", "c1"}, "LABEL cannot be used with --cursor", false},
		{"--search-deprecated", []string{"search-metric-names", "--cursor", "c1", "--search-deprecated", "up"}, "--search-deprecated cannot be used with --cursor", true},
		{"--limit", []string{"search-metric-names", "--cursor", "c1", "--limit", "5"}, "--limit cannot be used with --cursor", true},
		{"--match", []string{"search-label-names", "--cursor", "c1", "--match", `{job="api"}`}, "--match cannot be used", true},
		{"--since", []string{"search-label-values", "--cursor", "c1", "--since", "7d"}, "--since cannot be used", true},
		{"--include-score", []string{"search-label-values", "--cursor", "c1", "--include-score"}, "--include-score cannot be used with --cursor", true},
		{"--include-metadata", []string{"search-metric-names", "--cursor", "c1", "--include-metadata"}, "--include-metadata cannot be used with --cursor", true},
		{"--metric", []string{"search-label-names", "--cursor", "c1", "--metric", "up"}, "--metric cannot be used", true},
		{"deprecated alias", []string{"search-metric-names", "--cursor", "c1", "--fuzz-alg", "subsequence"}, "--fuzz-alg cannot be used", true},
		{"explicit default", []string{"search-metric-names", "--cursor", "c1", "--sort-by", "score"}, "--sort-by cannot be used", true},
		{"empty cursor", []string{"search-metric-names", "--cursor", ""}, "invalid --cursor: value is empty", true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := newPagedSearch(t, []string{`{"results":[]}`, `{"status":"success"}`})
			_, _, err := p.run(append(tc.args, "-d", "prom-uid")...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
			if tc.usage {
				var usage *gcxerrors.UsageError
				require.ErrorAs(t, err, &usage)
			}
			assert.Empty(t, p.queries, "no request is sent")
		})
	}
}

// TestSearchCmds_AgentModeHintNamesTheCursor proves agents get the --cursor
// form in the hint, as operators do.
func TestSearchCmds_AgentModeHintNamesTheCursor(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
	)
	agent.SetFlag(true)

	_, stderr, err := p.run("search-metric-names", "up", "-d", "prom-uid", "-o", "json")
	require.NoError(t, err)
	assert.Contains(t, stderr, `"command":"test search-metric-names -d prom-uid --context=default --output=json --cursor c1"`)
}

// TestSearchCmds_CursorPageHintSaysMore proves the hint of a cursor page
// counts the results as more results, not as the first results.
func TestSearchCmds_CursorPageHintSaysMore(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up2"}]}`, `{"status":"success","has_more":true,"next_cursor":"c2"}`},
		[]string{`{"results":[{"name":"up3"}]}`, `{"status":"success","has_more":true,"warnings":["next_cursor omitted: the last result of this page is an empty string"]}`},
		[]string{`{"results":[{"name":"up4"}]}`, `{"status":"success","has_more":true,"next_cursor":"c3"}`},
	)

	_, stderr, err := p.run("search-metric-names", "-d", "prom-uid", "--cursor", "c1")
	require.NoError(t, err)
	assert.Equal(t, "hint: showing 1 more; more results are available. See more with: test search-metric-names -d prom-uid --context=default --cursor c2\n", stderr)

	_, stderr, err = p.run("search-metric-names", "-d", "prom-uid", "--cursor", "c2")
	require.NoError(t, err)
	assert.Equal(t, "warn: next_cursor omitted: the last result of this page is an empty string\nhint: showing 1 more; more results are available\n", stderr, "without a cursor the page gives no command")

	agent.SetFlag(true)
	_, stderr, err = p.run("search-metric-names", "-d", "prom-uid", "--cursor", "c2", "-o", "json")
	require.NoError(t, err)
	assert.Contains(t, stderr, `{"class":"hint","summary":"showing 1 more; more results are available","command":"test search-metric-names -d prom-uid --context=default --output=json --cursor c3"}`)
}

// TestSearchCmds_ServerWithoutCursors proves that on a server release
// without cursor pagination the continuation stays the larger --limit.
func TestSearchCmds_ServerWithoutCursors(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"go"}]}`, `{"status":"success","has_more":true}`},
	)

	stdout, _, err := p.run("search-metric-names", "go", "-d", "prom-uid", "-o", "json", "--limit", "1")
	require.NoError(t, err)
	// The --limit continuation comes from os.Args, the test binary here, so
	// its quoting depends on the OS.
	page := parseSearchPage(t, stdout)
	assert.Equal(t, cmdio.BuildListLimitCommand(os.Args, 2), page.ListMeta.Continue)
	assert.NotContains(t, stdout, "--cursor")
	assert.NotContains(t, stdout, "next_cursor")
}

// TestSearchCmds_CursorPageWithoutNextCursorHasNoContinuation proves a
// cursor page that reports more results but omits the cursor suggests no
// command: the --limit continuation is not valid with --cursor.
func TestSearchCmds_CursorPageWithoutNextCursorHasNoContinuation(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"warnings":["next_cursor omitted: the last result of this page is an empty string"]}`},
	)

	stdout, _, err := p.run("search-metric-names", "-d", "prom-uid", "-o", "json", "--cursor", "c1")
	require.NoError(t, err)
	assert.Contains(t, stdout, `"truncated": true`)
	assert.NotContains(t, stdout, `"continue"`)
}

// TestSearchCmds_InterruptedCursorPageGivesARetry proves the JSON output of
// a cursor page that was cut short gives the command that requests the page
// again in retry, and no continue: a caller that adds the results of each
// continue page would add the partial results twice.
func TestSearchCmds_InterruptedCursorPageGivesARetry(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"go"}]}`},
	)

	stdout, stderr, err := p.run("search-metric-names", "-d", "prom-uid", "-o", "json", "--cursor", "c1")
	require.NoError(t, err)
	page := parseSearchPage(t, stdout)
	assert.Equal(t, "test search-metric-names -d prom-uid --context=default --output=json --cursor c1", page.Retry)
	assert.True(t, page.ListMeta.Truncated)
	assert.Empty(t, page.ListMeta.Continue)
	assert.Empty(t, page.NextCursor)
	assert.Zero(t, page.ListMeta.Cap, "the same cursor gets the whole page, so no safety cap bounds it")
	assert.Contains(t, stderr, "the page was cut short. Request it again with: "+page.Retry)
}

// TestSearchCmds_SizeLimitedCursorPageSaysToUseASmallerLimit proves a cursor
// page that reached the response size limit does not suggest the same
// cursor: the cursor keeps its limit, so the page reaches the size limit
// again.
func TestSearchCmds_SizeLimitedCursorPageSaysToUseASmallerLimit(t *testing.T) {
	p := newPagedSearch(t, []string{`{"results":[]}`})
	// The frames are larger than the 50 MiB response size limit together.
	// The decoder ignores the pad field, so it holds one frame at a time.
	frame := []byte(`{"results":[],"pad":"` + strings.Repeat("a", 1<<20) + `"}` + "\n")
	p.reply = func(w http.ResponseWriter, _ int) bool {
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		for range 51 {
			if _, err := w.Write(frame); err != nil {
				break
			}
		}
		return true
	}

	stdout, stderr, err := p.run("search-metric-names", "-d", "prom-uid", "-o", "json", "--cursor", "c1")
	require.NoError(t, err)
	assert.Contains(t, stderr, "search response exceeded the 50 MiB limit")
	assert.Contains(t, stderr, "the page reached the response size limit. Run the search again without --cursor, with a smaller --limit")
	assert.NotContains(t, stderr, "Request it again")
	assert.NotContains(t, stdout, `"continue"`)
	assert.NotContains(t, stdout, `"retry"`)
}

// TestSearchCmds_FieldDiscoveryHasNoHint proves --json list, which prints
// field names and not the page, gives no command for the next page.
func TestSearchCmds_FieldDiscoveryHasNoHint(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up2"}]}`, `{"status":"success","has_more":true,"next_cursor":"c2"}`},
	)

	stdout, stderr, err := p.run("search-metric-names", "-d", "prom-uid", "--cursor", "c1", "--json", "list")
	require.NoError(t, err)
	assert.Contains(t, stdout, "name")
	assert.NotContains(t, stdout, "up2")
	assert.Empty(t, stderr, "the page is not shown, so no command for the next page is")
}

// TestSearchCmds_FieldSelectionKeepsAPageWithWarnings proves --json selects
// fields from each result, and keeps list_meta and next_cursor, when the
// page has warnings.
func TestSearchCmds_FieldSelectionKeepsAPageWithWarnings(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up","score":0.9}]}`, `{"status":"success","has_more":true,"next_cursor":"c1","warnings":["slow"]}`},
	)
	stdout, _, err := p.run("search-metric-names", "up", "-d", "prom-uid", "--json", "name")
	require.NoError(t, err)
	var page struct {
		Results    []map[string]any `json:"results"`
		ListMeta   map[string]any   `json:"list_meta"`
		NextCursor string           `json:"next_cursor"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &page), stdout)
	assert.Equal(t, []map[string]any{{"name": "up"}}, page.Results)
	assert.Contains(t, page.ListMeta["continue"], "--cursor c1")
	assert.Equal(t, "c1", page.NextCursor)
}

// TestSearchCmds_CursorIgnoredSaysToUseLimit proves a server release
// without cursor pagination fails a cursor request instead of printing the
// unfiltered results it sends.
func TestSearchCmds_CursorIgnoredSaysToUseLimit(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","warnings":["ignored unknown parameters: \"cursor\""]}`},
	)

	stdout, _, err := p.run("search-metric-names", "-d", "prom-uid", "--cursor", "c1")
	require.ErrorIs(t, err, prometheus.ErrCursorIgnored)
	var detailed *gcxerrors.DetailedError
	require.ErrorAs(t, err, &detailed)
	assert.Equal(t, gcxerrors.SummaryEndpointNotAvailable, detailed.Summary)
	require.Len(t, detailed.Suggestions, 1)
	assert.Contains(t, detailed.Suggestions[0], "without --cursor, with a larger --limit: test search-metric-names [EXPR] [flags]")
	assert.Empty(t, stdout)
}

// TestSearchCmds_StreamErrorOnACursorPageIsNotBlamedOnTheCursor proves a
// bad_data error inside a 200 stream is not reported as a refused cursor.
func TestSearchCmds_StreamErrorOnACursorPageIsNotBlamedOnTheCursor(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up2"}]}`, `{"status":"error","errorType":"bad_data","error":"too many series"}`},
	)

	_, _, err := p.run("search-metric-names", "-d", "prom-uid", "--cursor", "c1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "too many series")
	assert.NotContains(t, err.Error(), "refused the cursor")
}

// TestSearchCmds_RefusedCursorSaysHowToStartAgain proves a 400 on a cursor
// request tells the user to start a new search.
func TestSearchCmds_RefusedCursorSaysHowToStartAgain(t *testing.T) {
	p := newPagedSearch(t,
		[]string{"400", `{"status":"error","errorType":"bad_data","error":"invalid cursor"}`},
	)

	_, _, err := p.run("search-metric-names", "-d", "prom-uid", "--cursor", "c1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "run the search without --cursor to start a new one")
	assert.Contains(t, err.Error(), "invalid cursor")
}

// TestSearchCmds_CursorPageShowsTheColumnsOfItsResults proves a cursor page
// shows the score and metadata columns of the first page without the
// include flags: the server reads them from the cursor and sends the fields.
func TestSearchCmds_CursorPageShowsTheColumnsOfItsResults(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up","score":0.9,"type":"gauge"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
		[]string{`{"results":[{"name":"up2","score":0.8,"type":"counter"}]}`, `{"status":"success","has_more":true,"next_cursor":"c2"}`},
		[]string{`{"results":[{"name":"up3"}]}`, `{"status":"success","has_more":false}`},
	)

	_, stderr, err := p.run("search-metric-names", "up", "-d", "prom-uid", "--include-score", "--include-metadata")
	require.NoError(t, err)
	assert.Contains(t, stderr, "test search-metric-names -d prom-uid --context=default --cursor c1\n")

	stdout, _, err := p.run("search-metric-names", "-d", "prom-uid", "--context=default", "--cursor", "c1")
	require.NoError(t, err)
	for _, want := range []string{"SCORE", "0.8000", "TYPE", "counter"} {
		assert.Contains(t, stdout, want)
	}

	stdout, _, err = p.run("search-metric-names", "-d", "prom-uid", "--context=default", "--cursor", "c2")
	require.NoError(t, err)
	assert.NotContains(t, stdout, "SCORE")
	assert.NotContains(t, stdout, "TYPE")
}

// TestSearchCmds_MissingScoreIsAnEmptyCell proves a result without a score
// shows an empty SCORE cell, not 0, which would read as a poor match.
func TestSearchCmds_MissingScoreIsAnEmptyCell(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"value":"api","score":0.5},{"value":"db"}]}`, `{"status":"success","has_more":false}`},
	)

	stdout, _, err := p.run("search-label-values", "job", "-d", "prom-uid", "--include-score")
	require.NoError(t, err)
	assert.Contains(t, stdout, "0.5000")
	assert.NotContains(t, stdout, "0.0000")
}

// TestSearchCmds_ContinuationNamesTheContext proves the continuation commands
// keep the Grafana of their search when the current context changes: the
// Grafana of another context can have a datasource with the same UID, and it
// would accept the cursor.
func TestSearchCmds_ContinuationNamesTheContext(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
	)
	grafana := func(server string) string {
		return fmt.Sprintf("\n    grafana:\n      server: %q\n      token: \"test-token\"\n      org-id: 1\n      tls:\n        insecure-skip-verify: true", server)
	}
	writeConfig := func(current string) {
		// Nothing listens on port 1, so a request to context b fails.
		content := "contexts:\n  a:" + grafana(p.serverURL) + "\n  b:" + grafana("https://127.0.0.1:1") + "\ncurrent-context: " + current + "\n"
		require.NoError(t, os.WriteFile(p.configFile, []byte(content), 0o600))
	}
	p.configFile = filepath.Join(t.TempDir(), "config.yaml")
	writeConfig("a")

	stdout, stderr, err := p.run("search-metric-names", "up", "-d", "prom-uid", "-o", "json")
	require.NoError(t, err)
	page := parseSearchPage(t, stdout)
	assert.Equal(t, "test search-metric-names -d prom-uid --context=a --output=json --cursor c1", page.ListMeta.Continue)
	assert.Contains(t, stderr, page.ListMeta.Continue)

	writeConfig("b")
	_, _, err = p.run(strings.Fields(page.ListMeta.Continue)[1:]...)
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"c1"}}, p.lastQuery())

	_, stderr, err = p.run("search-metric-names", "up", "-d", "prom-uid", "--context", "a")
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(stderr, "--context=a"), "the continuation gives an explicit --context once: %s", stderr)
	assert.Len(t, p.queries, 3)

	// An empty --context selects the current context, so the continuation
	// names the resolved context in its place.
	writeConfig("a")
	stdout, _, err = p.run("search-metric-names", "up", "-d", "prom-uid", "--context=", "-o", "json")
	require.NoError(t, err)
	page = parseSearchPage(t, stdout)
	assert.Equal(t, "test search-metric-names -d prom-uid --context=a --output=json --cursor c1", page.ListMeta.Continue)

	writeConfig("b")
	_, _, err = p.run(strings.Fields(page.ListMeta.Continue)[1:]...)
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"c1"}}, p.lastQuery())
	assert.Len(t, p.queries, 5)
}

// TestSearchCmds_ContinuationOmitsAContextFromEnvVars proves the continuation
// commands give no --context when the config files do not hold the context.
// The env var overrides then create it, and --context cannot select it.
func TestSearchCmds_ContinuationOmitsAContextFromEnvVars(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
	)
	p.configFile = filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(p.configFile, []byte("contexts: {}\n"), 0o600))
	t.Setenv("GRAFANA_SERVER", p.serverURL)
	t.Setenv("GRAFANA_TOKEN", "test-token")
	t.Setenv("GRAFANA_ORG_ID", "1")
	t.Setenv("GRAFANA_TLS_CA_FILE", p.caFile)

	stdout, stderr, err := p.run("search-metric-names", "up", "-d", "prom-uid", "-o", "json")
	require.NoError(t, err)
	assert.Contains(t, stdout, `"continue": "test search-metric-names -d prom-uid --output=json --cursor c1"`)
	assert.NotContains(t, stderr, "--context")

	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "-o", "json", "--cursor", "c1")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"c1"}}, p.lastQuery())
}

// TestSearchCmds_ContinuationKeepsTheInvokedExecutable proves the continue
// command runs the executable that ran the search, not a gcx on PATH.
func TestSearchCmds_ContinuationKeepsTheInvokedExecutable(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
	)
	os.Args = []string{"./bin/test"}

	stdout, stderr, err := p.run("search-metric-names", "up", "-d", "prom-uid", "-o", "json")
	require.NoError(t, err)
	assert.Contains(t, stdout, `"continue": "./bin/test search-metric-names -d prom-uid --context=default --output=json --cursor c1"`)
	assert.Contains(t, stderr, "./bin/test search-metric-names -d prom-uid --context=default --output=json --cursor c1")
}

// TestSearchCmds_CursorFlagIsInTheHelp proves the help shows --cursor and
// names next_cursor, which --cursor takes.
func TestSearchCmds_CursorFlagIsInTheHelp(t *testing.T) {
	for _, newCmd := range []func(*providers.ConfigLoader) *cobra.Command{
		dsprometheus.SearchMetricNamesCmd,
		dsprometheus.SearchLabelNamesCmd,
		dsprometheus.SearchLabelValuesCmd,
	} {
		cmd := newCmd(&providers.ConfigLoader{})
		assert.Contains(t, cmd.UsageString(), "--cursor", cmd.Name())
		assert.Contains(t, cmd.Long, "next_cursor", cmd.Name())
	}
}

// TestSearchCmds_ExpressionThenCursor proves a cursor continues an
// expression search: the cursor holds the expression, so the cursor request
// and the continuation carry no EXPR.
func TestSearchCmds_ExpressionThenCursor(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"a"}]}`, `{"status":"success","has_more":true,"next_cursor":"e1"}`},
		[]string{`{"results":[{"name":"b"}]}`, `{"status":"success","has_more":false}`},
	)

	stdout, _, err := p.run("search-metric-names", "a AND NOT b", "-d", "prom-uid", "-o", "json")
	require.NoError(t, err)
	assert.Contains(t, stdout, `"continue": "test search-metric-names -d prom-uid --context=default --output=json --cursor e1"`)

	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--cursor", parseSearchPage(t, stdout).NextCursor)
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"e1"}}, p.lastQuery())
}
