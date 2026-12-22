package prometheus_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"

	dsprometheus "github.com/grafana/gcx/internal/datasources/prometheus"
	"github.com/grafana/gcx/internal/providers"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeSearchTestConfig(t *testing.T, serverURL string) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "gcx-prom-search-config-*.yaml")
	require.NoError(t, err)
	_, err = f.WriteString(`
contexts:
  default:
    grafana:
      server: "` + serverURL + `"
      token: "test-token"
      org-id: 1
      tls:
        insecure-skip-verify: true
current-context: default
`)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	return f.Name()
}

// newSearchTestRoot builds a root command with all three search-* leaf
// commands mounted, against a capture server that answers every request
// with the given NDJSON body.
func newSearchTestRoot(t *testing.T, ndjson string) (*cobra.Command, *bytes.Buffer, func() (string, url.Values)) {
	t.Helper()

	var (
		capturedPath  string
		capturedQuery url.Values
	)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bootdata" || r.URL.Path == "/apis/iam.grafana.app/v0alpha1/whoami" {
			http.Error(w, `{"message":"not a cloud stack"}`, http.StatusNotFound)
			return
		}
		capturedPath = r.URL.Path
		capturedQuery = r.URL.Query()
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		_, _ = w.Write([]byte(ndjson))
	}))
	t.Cleanup(srv.Close)

	loader := &providers.ConfigLoader{}
	loader.SetConfigFile(writeSearchTestConfig(t, srv.URL))

	root := &cobra.Command{Use: "test"}
	root.AddCommand(
		dsprometheus.SearchMetricNamesCmd(loader),
		dsprometheus.SearchLabelNamesCmd(loader),
		dsprometheus.SearchLabelValuesCmd(loader),
	)

	var stdout bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&bytes.Buffer{})

	return root, &stdout, func() (string, url.Values) { return capturedPath, capturedQuery }
}

func TestSearchMetricNamesCmd(t *testing.T) {
	ndjson := strings.Join([]string{
		`{"results":[{"name":"up","score":0.95}]}`,
		`{"status":"success","has_more":false}`,
	}, "\n") + "\n"

	root, stdout, captured := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{"search-metric-names", "up", "-d", "prom-uid", "-o", "json", "--include-score"})
	require.NoError(t, root.Execute())

	path, query := captured()
	assert.Equal(t, "/api/datasources/uid/prom-uid/resources/api/v1/search/metric_names", path)
	assert.Equal(t, []string{"up"}, query["search[]"])
	assert.Equal(t, "true", query.Get("include_score"))
	assert.Contains(t, stdout.String(), `"name": "up"`)
	assert.Contains(t, stdout.String(), `"score": 0.95`)
}

func TestSearchLabelNamesCmd(t *testing.T) {
	ndjson := strings.Join([]string{
		`{"results":[{"name":"job"}]}`,
		`{"status":"success","has_more":false}`,
	}, "\n") + "\n"

	root, stdout, captured := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{"search-label-names", "jo", "-d", "prom-uid", "-o", "json"})
	require.NoError(t, root.Execute())

	path, query := captured()
	assert.Equal(t, "/api/datasources/uid/prom-uid/resources/api/v1/search/label_names", path)
	assert.Equal(t, []string{"jo"}, query["search[]"])
	assert.Contains(t, stdout.String(), `"name": "job"`)
}

// TestSearchLabelNamesCmd_TableOutput_IncludeScore proves the SCORE column
// header and each row's score line up: searchValueTableCodec builds the
// header and row slices separately (one appends "SCORE", the other appends
// the formatted score), so a header/row mismatch would go undetected
// without a test that actually renders a row with --include-score.
func TestSearchLabelNamesCmd_TableOutput_IncludeScore(t *testing.T) {
	ndjson := strings.Join([]string{
		`{"results":[{"name":"job","score":0.8}]}`,
		`{"status":"success","has_more":false}`,
	}, "\n") + "\n"

	root, stdout, _ := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{"search-label-names", "jo", "-d", "prom-uid", "-o", "table", "--include-score"})
	require.NoError(t, root.Execute())

	out := stdout.String()
	assert.Contains(t, out, "NAME")
	assert.Contains(t, out, "SCORE")
	assert.Contains(t, out, "job")
	assert.Contains(t, out, "0.8000")
}

// TestSearchLabelValuesCmd_TableOutput_IncludeScore is the label-values
// mirror of TestSearchLabelNamesCmd_TableOutput_IncludeScore.
func TestSearchLabelValuesCmd_TableOutput_IncludeScore(t *testing.T) {
	ndjson := strings.Join([]string{
		`{"results":[{"value":"prometheus","score":0.8}]}`,
		`{"status":"success","has_more":false}`,
	}, "\n") + "\n"

	root, stdout, _ := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{"search-label-values", "job", "pro", "-d", "prom-uid", "-o", "table", "--include-score"})
	require.NoError(t, root.Execute())

	out := stdout.String()
	assert.Contains(t, out, "VALUE")
	assert.Contains(t, out, "SCORE")
	assert.Contains(t, out, "prometheus")
	assert.Contains(t, out, "0.8000")
}

// TestSearchCmds_CaseSensitiveDefaultsFalse proves case_sensitive=false is
// sent by default on every search command, and that --case-sensitive still
// overrides it.
func TestSearchCmds_CaseSensitiveDefaultsFalse(t *testing.T) {
	ndjson := strings.Join([]string{`{"results":[]}`, `{"status":"success"}`}, "\n") + "\n"

	tests := []struct {
		name string
		args []string
	}{
		{name: "search-metric-names", args: []string{"search-metric-names", "up", "-d", "prom-uid"}},
		{name: "search-label-names", args: []string{"search-label-names", "jo", "-d", "prom-uid"}},
		{name: "search-label-values", args: []string{"search-label-values", "job", "pro", "-d", "prom-uid"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root, _, captured := newSearchTestRoot(t, ndjson)
			root.SetArgs(tc.args)
			require.NoError(t, root.Execute())

			_, query := captured()
			assert.Equal(t, "false", query.Get("case_sensitive"))
		})
	}
}

func TestSearchLabelNamesCmd_CaseSensitiveFlagOverridesDefault(t *testing.T) {
	ndjson := strings.Join([]string{`{"results":[]}`, `{"status":"success"}`}, "\n") + "\n"

	root, _, captured := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{"search-label-names", "jo", "-d", "prom-uid", "--case-sensitive"})
	require.NoError(t, root.Execute())

	_, query := captured()
	assert.Equal(t, "true", query.Get("case_sensitive"))
}

func TestSearchLabelValuesCmd(t *testing.T) {
	ndjson := strings.Join([]string{
		`{"results":[{"value":"prometheus"}]}`,
		`{"status":"success","has_more":false}`,
	}, "\n") + "\n"

	root, stdout, captured := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{"search-label-values", "job", "prom", "-d", "prom-uid", "-o", "json"})
	require.NoError(t, root.Execute())

	path, query := captured()
	assert.Equal(t, "/api/datasources/uid/prom-uid/resources/api/v1/search/label_values", path)
	assert.Equal(t, "job", query.Get("label"))
	assert.Equal(t, []string{"prom"}, query["search[]"])
	assert.Contains(t, stdout.String(), `"value": "prometheus"`)
}

func TestSearchMetricNamesCmd_RequiresTerm(t *testing.T) {
	root, _, captured := newSearchTestRoot(t, "")
	root.SetArgs([]string{"search-metric-names", "-d", "prom-uid", "-o", "json"})

	err := root.Execute()
	require.Error(t, err)

	path, _ := captured()
	assert.Empty(t, path, "no request should be made when no search term is given")
}

func TestSearchLabelNamesCmd_RequiresTerm(t *testing.T) {
	root, _, captured := newSearchTestRoot(t, "")
	root.SetArgs([]string{"search-label-names", "-d", "prom-uid", "-o", "json"})

	err := root.Execute()
	require.Error(t, err)

	path, _ := captured()
	assert.Empty(t, path, "no request should be made when no search term is given")
}

func TestSearchLabelValuesCmd_RequiresLabelArg(t *testing.T) {
	root, _, captured := newSearchTestRoot(t, "")
	root.SetArgs([]string{"search-label-values", "-d", "prom-uid", "-o", "json"})

	err := root.Execute()
	require.Error(t, err)

	path, _ := captured()
	assert.Empty(t, path, "no request should be made when the required LABEL arg is missing")
}

// TestSearchLabelValuesCmd_RejectsExplicitlyEmptyLabel proves an explicitly
// empty LABEL positional (typically an unset shell variable, as in
// `search-label-values "$LABEL"`) is rejected before any request, the same
// way rejectExplicitlyEmptyFlags guards --metric/--metric-regex.
func TestSearchLabelValuesCmd_RejectsExplicitlyEmptyLabel(t *testing.T) {
	root, _, captured := newSearchTestRoot(t, "")
	root.SetArgs([]string{"search-label-values", "", "pro", "-d", "prom-uid", "-o", "json"})

	err := root.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid LABEL")

	path, _ := captured()
	assert.Empty(t, path, "no request should be made for an empty LABEL")
}

func TestSearchMetricNamesCmd_TableOutput(t *testing.T) {
	ndjson := strings.Join([]string{
		`{"results":[{"name":"up","score":0.95,"type":"gauge","help":"1 if up"}]}`,
		`{"status":"success","has_more":false}`,
	}, "\n") + "\n"

	root, stdout, _ := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{"search-metric-names", "up", "-d", "prom-uid", "-o", "table", "--include-score", "--include-metadata"})
	require.NoError(t, root.Execute())

	out := stdout.String()
	assert.Contains(t, out, "NAME")
	assert.Contains(t, out, "SCORE")
	assert.Contains(t, out, "TYPE")
	assert.Contains(t, out, "up")
	assert.Contains(t, out, "gauge")
}

// TestSearchMetricNamesCmd_TableOutput_FractionalScore proves a fractional
// score renders at fixed precision (via strconv.FormatFloat), not truncated
// to an integer and not over-precise.
func TestSearchMetricNamesCmd_TableOutput_FractionalScore(t *testing.T) {
	ndjson := strings.Join([]string{
		`{"results":[{"name":"up","score":0.925}]}`,
		`{"status":"success","has_more":false}`,
	}, "\n") + "\n"

	root, stdout, _ := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{"search-metric-names", "up", "-d", "prom-uid", "-o", "table", "--include-score"})
	require.NoError(t, root.Execute())

	out := stdout.String()
	assert.Contains(t, out, "0.9250")
}

// TestSearchMetricNamesCmd_TableOutput_NonTerminatingScore proves a real
// Jaro-Winkler score with a non-terminating binary decimal expansion (11/12,
// here) renders at fixed precision rather than strconv.FormatFloat's -1
// ("shortest exact") precision, which would print 0.9166666666666666.
func TestSearchMetricNamesCmd_TableOutput_NonTerminatingScore(t *testing.T) {
	score := strconv.FormatFloat(11.0/12.0, 'f', -1, 64)
	ndjson := strings.Join([]string{
		`{"results":[{"name":"up","score":` + score + `}]}`,
		`{"status":"success","has_more":false}`,
	}, "\n") + "\n"

	root, stdout, _ := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{"search-metric-names", "up", "-d", "prom-uid", "-o", "table", "--include-score"})
	require.NoError(t, root.Execute())

	out := stdout.String()
	assert.Contains(t, out, "0.9167")
	assert.NotContains(t, out, "0.91666666")
}

func TestSearchLabelNamesCmd_MetricFoldsIntoMatch(t *testing.T) {
	ndjson := strings.Join([]string{
		`{"results":[{"name":"job"}]}`,
		`{"status":"success","has_more":false}`,
	}, "\n") + "\n"

	root, _, captured := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{"search-label-names", "jo", "-d", "prom-uid", "--metric", "http_requests_total"})
	require.NoError(t, root.Execute())

	_, query := captured()
	assert.Equal(t, []string{`{__name__="http_requests_total"}`}, query["match[]"])
}

func TestSearchLabelValuesCmd_MetricFoldsIntoMatch(t *testing.T) {
	ndjson := strings.Join([]string{
		`{"results":[{"value":"prometheus"}]}`,
		`{"status":"success","has_more":false}`,
	}, "\n") + "\n"

	root, _, captured := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{"search-label-values", "job", "prom", "-d", "prom-uid", "--metric", "http_requests_total"})
	require.NoError(t, root.Execute())

	_, query := captured()
	assert.Equal(t, []string{`{__name__="http_requests_total"}`}, query["match[]"])
}

func TestSearchLabelNamesCmd_MetricCombinesWithMatch(t *testing.T) {
	ndjson := strings.Join([]string{
		`{"results":[]}`,
		`{"status":"success","has_more":false}`,
	}, "\n") + "\n"

	root, _, captured := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{
		"search-label-names", "jo", "-d", "prom-uid",
		"--metric", "http_requests_total",
		"--match", `{cluster="prod"}`,
	})
	require.NoError(t, root.Execute())

	_, query := captured()
	assert.Equal(t, []string{`{cluster="prod",__name__="http_requests_total"}`}, query["match[]"])
}

func TestSearchLabelNamesCmd_ContradictoryMetricFailsBeforeAnyRequest(t *testing.T) {
	root, _, captured := newSearchTestRoot(t, "")
	root.SetArgs([]string{
		"search-label-names", "jo", "-d", "prom-uid",
		"--metric", "up",
		"--match", `{__name__="down"}`,
	})

	err := root.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the intersection matches nothing")

	path, _ := captured()
	assert.Empty(t, path, "no request should be made when --metric contradicts --match")
}

func TestSearchLabelNamesCmd_RejectsExplicitlyEmptyMetric(t *testing.T) {
	root, _, captured := newSearchTestRoot(t, "")
	root.SetArgs([]string{"search-label-names", "jo", "-d", "prom-uid", "--metric", ""})

	err := root.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid --metric")

	path, _ := captured()
	assert.Empty(t, path, "no request should be made for an empty --metric")
}

// TestSearchMetricNamesCmd_RejectsInvalidEnumAndRangeFlags proves --sort-by,
// --sort-dir, --fuzz-alg, --fuzz-threshold, and --limit are validated
// client-side against their documented allowed values/ranges before any
// request is made — an unvalidated bad value would otherwise reach the
// server as an opaque error.
func TestSearchMetricNamesCmd_RejectsInvalidEnumAndRangeFlags(t *testing.T) {
	tests := []struct {
		name      string
		extraArgs []string
		wantErr   string
	}{
		{name: "bad sort-by", extraArgs: []string{"--sort-by", "bogus"}, wantErr: "invalid --sort-by"},
		{name: "explicitly empty sort-by", extraArgs: []string{"--sort-by", ""}, wantErr: "invalid --sort-by"},
		{name: "bad sort-dir", extraArgs: []string{"--sort-dir", "bogus"}, wantErr: "invalid --sort-dir"},
		{name: "sort-dir incompatible with sort-by=score", extraArgs: []string{"--sort-dir", "asc"}, wantErr: "incompatible with --sort-by=score"},
		{name: "bad fuzz-alg", extraArgs: []string{"--fuzz-alg", "bogus"}, wantErr: "invalid --fuzz-alg"},
		{name: "fuzz-threshold too low", extraArgs: []string{"--fuzz-threshold", "-1"}, wantErr: "invalid --fuzz-threshold"},
		{name: "fuzz-threshold too high", extraArgs: []string{"--fuzz-threshold", "101"}, wantErr: "invalid --fuzz-threshold"},
		{name: "negative limit", extraArgs: []string{"--limit", "-1"}, wantErr: "invalid --limit"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root, _, captured := newSearchTestRoot(t, "")
			args := append([]string{"search-metric-names", "up", "-d", "prom-uid"}, tc.extraArgs...)
			root.SetArgs(args)

			err := root.Execute()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)

			path, _ := captured()
			assert.Empty(t, path, "no request should be made for an invalid flag value")
		})
	}
}

// TestSearchMetricNamesCmd_AcceptsValidEnumAndRangeFlags proves the
// documented valid values for the same flags are not rejected.
func TestSearchMetricNamesCmd_AcceptsValidEnumAndRangeFlags(t *testing.T) {
	ndjson := strings.Join([]string{`{"results":[]}`, `{"status":"success"}`}, "\n") + "\n"

	tests := [][]string{
		{"--sort-by", "alpha"},
		{"--sort-by", "alpha", "--sort-dir", "dsc"},
		{"--fuzz-alg", "subsequence"},
		{"--fuzz-threshold", "0"},
		{"--fuzz-threshold", "100"},
		{"--limit", "0"},
	}

	for _, extraArgs := range tests {
		t.Run(strings.Join(extraArgs, " "), func(t *testing.T) {
			root, _, _ := newSearchTestRoot(t, ndjson)
			args := append([]string{"search-metric-names", "up", "-d", "prom-uid"}, extraArgs...)
			root.SetArgs(args)
			require.NoError(t, root.Execute())
		})
	}
}

func TestSearchMetricNamesCmd_HasNoMetricFlag(t *testing.T) {
	root, _, _ := newSearchTestRoot(t, "")
	cmd, _, err := root.Find([]string{"search-metric-names"})
	require.NoError(t, err)
	assert.Nil(t, cmd.Flags().Lookup("metric"), "search-metric-names should not have --metric: restricting to one exact metric name defeats a fuzzy metric search")
	assert.Nil(t, cmd.Flags().Lookup("metric-regex"), "search-metric-names should not have --metric-regex either")
}

func TestSearchLabelNamesCmd_MetricRegexFoldsIntoMatchRawNoEscaping(t *testing.T) {
	ndjson := strings.Join([]string{
		`{"results":[]}`,
		`{"status":"success","has_more":false}`,
	}, "\n") + "\n"

	root, _, captured := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{"search-label-names", "jo", "-d", "prom-uid", "--metric-regex", `^http_.*\.total$`})
	require.NoError(t, root.Execute())

	_, query := captured()
	// The pattern is used exactly as given: not escaped, not wrapped in a
	// "contains" template. A literal "." stays a regex "any character",
	// proving no regexp.QuoteMeta was applied.
	assert.Equal(t, []string{`{__name__=~"^http_.*\\.total$"}`}, query["match[]"])
}

func TestSearchLabelNamesCmd_MetricRegexMatchingEmptyGetsNonEmptyNameMatcher(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		wantMatch []string
	}{
		{
			name:      "metric-regex alone",
			args:      []string{"--metric-regex", ".*"},
			wantMatch: []string{`{__name__=~".*",__name__!=""}`},
		},
		{
			name:      "metric-regex with match selectors",
			args:      []string{"--metric-regex", ".*", "--match", `{job="api"}`, "--match", `{job=~".*"}`},
			wantMatch: []string{`{job="api",__name__=~".*"}`, `{job=~".*",__name__=~".*",__name__!=""}`},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ndjson := strings.Join([]string{`{"results":[]}`, `{"status":"success","has_more":false}`}, "\n") + "\n"
			root, _, captured := newSearchTestRoot(t, ndjson)
			root.SetArgs(append([]string{"search-label-names", "jo", "-d", "prom-uid"}, tc.args...))
			require.NoError(t, root.Execute())

			_, query := captured()
			assert.Equal(t, tc.wantMatch, query["match[]"])
		})
	}
}

func TestSearchLabelNamesCmd_MetricRegexRejectsInvalidPattern(t *testing.T) {
	root, _, captured := newSearchTestRoot(t, "")
	root.SetArgs([]string{"search-label-names", "jo", "-d", "prom-uid", "--metric-regex", "("})

	err := root.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid --metric-regex")

	path, _ := captured()
	assert.Empty(t, path, "no request should be made for an invalid --metric-regex pattern")
}

func TestSearchLabelNamesCmd_ContradictoryMetricRegexFailsBeforeAnyRequest(t *testing.T) {
	root, _, captured := newSearchTestRoot(t, "")
	root.SetArgs([]string{
		"search-label-names", "jo", "-d", "prom-uid",
		"--metric-regex", ".*kube.*",
		"--match", `{__name__="http_requests_total"}`,
	})

	err := root.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the intersection matches nothing")

	path, _ := captured()
	assert.Empty(t, path, "no request should be made when --metric-regex contradicts an equality --match")
}

func TestSearchLabelNamesCmd_MetricRegexCombinesWithEqualityMatch(t *testing.T) {
	ndjson := strings.Join([]string{`{"results":[]}`, `{"status":"success","has_more":false}`}, "\n") + "\n"

	root, _, captured := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{
		"search-label-names", "jo", "-d", "prom-uid",
		"--metric-regex", ".*kube.*",
		"--match", `{__name__="kube_pod_info"}`,
	})
	require.NoError(t, root.Execute())

	_, query := captured()
	// A match matching the regex is not redundant with it — an equality
	// matcher is strictly narrower, so both stay in the folded selector.
	assert.Equal(t, []string{`{__name__="kube_pod_info",__name__=~".*kube.*"}`}, query["match[]"])
}

func TestSearchLabelNamesCmd_MetricRegexCombinesWithRegexMatch(t *testing.T) {
	ndjson := strings.Join([]string{`{"results":[]}`, `{"status":"success","has_more":false}`}, "\n") + "\n"

	root, _, captured := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{
		"search-label-names", "jo", "-d", "prom-uid",
		"--metric-regex", ".*kube.*",
		"--match", `{__name__=~".*pod.*"}`,
	})
	require.NoError(t, root.Execute())

	_, query := captured()
	// Two distinct regexes: whether their languages intersect is
	// undecidable in general, so both are folded in (ANDed) rather than
	// rejected or treated as redundant.
	assert.Equal(t, []string{`{__name__=~".*pod.*",__name__=~".*kube.*"}`}, query["match[]"])
}

func TestSearchLabelNamesCmd_MetricAndRegexMutuallyExclusive(t *testing.T) {
	root, _, captured := newSearchTestRoot(t, "")
	root.SetArgs([]string{"search-label-names", "jo", "-d", "prom-uid", "--metric", "up", "--metric-regex", "up.*"})

	err := root.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "mutually exclusive")

	path, _ := captured()
	assert.Empty(t, path, "no request should be made when --metric and --metric-regex are both set")
}

func TestSearchLabelNamesCmd_RequiresTermUnlessScopeGiven(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr bool
	}{
		{name: "no term, no scope: error", args: []string{"search-label-names", "-d", "prom-uid"}, wantErr: true},
		{name: "no term, --metric: ok", args: []string{"search-label-names", "-d", "prom-uid", "--metric", "up"}, wantErr: false},
		{name: "no term, --metric-regex: ok", args: []string{"search-label-names", "-d", "prom-uid", "--metric-regex", "up.*"}, wantErr: false},
		{name: "no term, --match: ok", args: []string{"search-label-names", "-d", "prom-uid", "--match", `{job="api"}`}, wantErr: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ndjson := strings.Join([]string{`{"results":[]}`, `{"status":"success","has_more":false}`}, "\n") + "\n"
			root, _, _ := newSearchTestRoot(t, ndjson)
			root.SetArgs(tc.args)
			err := root.Execute()
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestSearchLabelNamesCmd_NoTermFallsBackToAlphaSort(t *testing.T) {
	ndjson := strings.Join([]string{`{"results":[]}`, `{"status":"success","has_more":false}`}, "\n") + "\n"

	root, _, captured := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{"search-label-names", "-d", "prom-uid", "--metric", "up"})
	require.NoError(t, root.Execute())

	_, query := captured()
	assert.Equal(t, "alpha", query.Get("sort_by"), "sort_by=score requires a term; omitting TERM should fall back to alpha")
}

// TestSearchCmds_RejectBeforeAnyRequest proves inputs that would widen the
// search, or that both servers always reject, fail in gcx before any request
// is sent. An empty TERM matters most: Prometheus treats it as no filter and
// returns every name.
func TestSearchCmds_RejectBeforeAnyRequest(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{name: "metric-names: empty TERM", args: []string{"search-metric-names", ""}, wantErr: `invalid TERM ""`},
		{name: "metric-names: blank TERM", args: []string{"search-metric-names", "  "}, wantErr: `invalid TERM "  ": value is empty or blank`},
		{name: "metric-names: empty TERM among others", args: []string{"search-metric-names", "up", ""}, wantErr: `invalid TERM ""`},
		{name: "label-names: empty TERM", args: []string{"search-label-names", ""}, wantErr: `invalid TERM ""`},
		{name: "label-values: empty TERM", args: []string{"search-label-values", "job", ""}, wantErr: `invalid TERM ""`},
		{name: "label-values: blank LABEL", args: []string{"search-label-values", " "}, wantErr: "invalid LABEL: value is empty or blank"},
		{name: "explicit --sort-by=score without TERM", args: []string{"search-label-names", "--metric", "up", "--sort-by", "score"}, wantErr: "--sort-by=score requires a search TERM"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root, _, captured := newSearchTestRoot(t, `{"status":"success","has_more":false}`+"\n")
			root.SetArgs(append(tc.args, "-d", "prom-uid"))

			err := root.Execute()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)

			path, _ := captured()
			assert.Empty(t, path, "no request may be sent")
		})
	}
}

// TestSearchLabelNamesCmd_MatchAloneScopes proves --match on its own is an
// accepted scope, like --metric, and reaches the request unchanged.
func TestSearchLabelNamesCmd_MatchAloneScopes(t *testing.T) {
	ndjson := strings.Join([]string{`{"results":[]}`, `{"status":"success","has_more":false}`}, "\n") + "\n"

	root, _, captured := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{"search-label-names", "-d", "prom-uid", "--match", `{job="api"}`})
	require.NoError(t, root.Execute())

	_, query := captured()
	assert.Equal(t, []string{`{job="api"}`}, query["match[]"])
	assert.Equal(t, "alpha", query.Get("sort_by"))
	assert.False(t, query.Has("search[]"))
}

// TestSearchCmds_TimeRangeReachesRequest proves the time flags reach the
// request as Unix seconds, and that omitting them sends no range, which
// leaves the server searching only the last hour.
func TestSearchCmds_TimeRangeReachesRequest(t *testing.T) {
	ndjson := strings.Join([]string{`{"results":[]}`, `{"status":"success","has_more":false}`}, "\n") + "\n"

	t.Run("--from and --to", func(t *testing.T) {
		root, _, captured := newSearchTestRoot(t, ndjson)
		root.SetArgs([]string{"search-metric-names", "up", "-d", "prom-uid", "--from", "2026-01-01T00:00:00Z", "--to", "2026-01-01T01:00:00Z"})
		require.NoError(t, root.Execute())

		_, query := captured()
		assert.Equal(t, "1767225600", query.Get("start"))
		assert.Equal(t, "1767229200", query.Get("end"))
	})

	t.Run("--since", func(t *testing.T) {
		root, _, captured := newSearchTestRoot(t, ndjson)
		root.SetArgs([]string{"search-label-values", "job", "-d", "prom-uid", "--since", "1h"})
		require.NoError(t, root.Execute())

		_, query := captured()
		start, err := strconv.ParseInt(query.Get("start"), 10, 64)
		require.NoError(t, err)
		end, err := strconv.ParseInt(query.Get("end"), 10, 64)
		require.NoError(t, err)
		assert.Equal(t, int64(3600), end-start)
	})

	t.Run("no time flags", func(t *testing.T) {
		root, _, captured := newSearchTestRoot(t, ndjson)
		root.SetArgs([]string{"search-label-names", "job", "-d", "prom-uid"})
		require.NoError(t, root.Execute())

		_, query := captured()
		assert.False(t, query.Has("start"))
		assert.False(t, query.Has("end"))
	})
}

// TestSearchCmds_EmptyResultIsEmptyArray proves a stream with no results
// encodes "results" as [] rather than null.
func TestSearchCmds_EmptyResultIsEmptyArray(t *testing.T) {
	root, stdout, _ := newSearchTestRoot(t, `{"status":"success","has_more":false}`+"\n")
	root.SetArgs([]string{"search-label-names", "job", "-d", "prom-uid", "-o", "json"})
	require.NoError(t, root.Execute())

	assert.Contains(t, stdout.String(), `"items": []`)
	assert.NotContains(t, stdout.String(), `"items": null`)
}

func TestSearchLabelValuesCmd_NoTermAllowedWithMetric(t *testing.T) {
	ndjson := strings.Join([]string{`{"results":[]}`, `{"status":"success","has_more":false}`}, "\n") + "\n"

	root, _, captured := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{"search-label-values", "job", "-d", "prom-uid", "--metric", "up"})
	require.NoError(t, root.Execute())

	_, query := captured()
	assert.Equal(t, []string{`{__name__="up"}`}, query["match[]"])
	assert.Equal(t, "alpha", query.Get("sort_by"))
}

// TestSearchLabelValuesCmd_LabelAloneListsEveryValue proves LABEL alone is
// sufficient for search-label-values — unlike label-names/metric-names,
// LABEL already scopes the request to a bounded set of values, so no TERM
// or metric scope is required on top of it.
func TestSearchLabelValuesCmd_LabelAloneListsEveryValue(t *testing.T) {
	ndjson := strings.Join([]string{
		`{"results":[{"value":"prometheus"},{"value":"node"}]}`,
		`{"status":"success","has_more":false}`,
	}, "\n") + "\n"

	root, _, captured := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{"search-label-values", "job", "-d", "prom-uid"})
	require.NoError(t, root.Execute())

	_, query := captured()
	assert.Empty(t, query["search[]"], "no fuzzy term should be sent")
	assert.Empty(t, query["match[]"], "no metric scope should be sent")
	assert.Equal(t, "alpha", query.Get("sort_by"), "sort_by=score requires a term; omitting it should fall back to alpha")
}

// TestSearchLabelValuesCmd_SortDirAllowedWithNoTerm proves --sort-dir is
// accepted when TERM is omitted: sort_by silently downgrades from its
// score default to alpha before the sort-dir/sort-by=score incompatibility
// is checked, so the two are never in conflict here.
func TestSearchLabelValuesCmd_SortDirAllowedWithNoTerm(t *testing.T) {
	ndjson := strings.Join([]string{`{"results":[]}`, `{"status":"success","has_more":false}`}, "\n") + "\n"

	root, _, captured := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{"search-label-values", "job", "-d", "prom-uid", "--sort-dir", "dsc"})
	require.NoError(t, root.Execute())

	_, query := captured()
	assert.Equal(t, "alpha", query.Get("sort_by"))
	assert.Equal(t, "dsc", query.Get("sort_dir"))
}

// TestSearchMetricNamesCmd_FeatureNotEnabled proves each server's real
// disabled response surfaces the enable hint.
func TestSearchMetricNamesCmd_FeatureNotEnabled(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{
			name:   "Mimir",
			status: http.StatusNotFound,
			body:   `{"status":"error","errorType":"feature_not_enabled","error":"the experimental search API is not enabled"}`,
		},
		{
			name:   "Prometheus",
			status: http.StatusInternalServerError,
			body:   `{"status":"error","errorType":"unavailable","error":"search API disabled"}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/bootdata" || r.URL.Path == "/apis/iam.grafana.app/v0alpha1/whoami" {
					http.Error(w, `{"message":"not a cloud stack"}`, http.StatusNotFound)
					return
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			loader := &providers.ConfigLoader{}
			loader.SetConfigFile(writeSearchTestConfig(t, srv.URL))

			root := &cobra.Command{Use: "test"}
			root.AddCommand(dsprometheus.SearchMetricNamesCmd(loader))

			var stdout, stderr bytes.Buffer
			root.SetOut(&stdout)
			root.SetErr(&stderr)
			root.SetArgs([]string{"search-metric-names", "up", "-d", "prom-uid"})

			err := root.Execute()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "search API is not enabled on this server")
		})
	}
}

// TestSearchMetricNamesCmd_JSONKeysAreSnakeCase proves the output envelope
// and item fields use gcx's snake_case convention (not Go's default
// PascalCase), and that an absent Warnings array serializes as an omitted
// key rather than "null" — both were review findings on an earlier version
// of this envelope.
func TestSearchMetricNamesCmd_JSONKeysAreSnakeCase(t *testing.T) {
	ndjson := strings.Join([]string{
		`{"results":[{"name":"up","score":0.95,"type":"gauge","help":"1 if up","unit":"1"}]}`,
		`{"status":"success","has_more":false}`,
	}, "\n") + "\n"

	root, stdout, _ := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{"search-metric-names", "up", "-d", "prom-uid", "-o", "json", "--include-score", "--include-metadata"})
	require.NoError(t, root.Execute())

	out := stdout.String()
	assert.Contains(t, out, `"items"`)
	assert.Contains(t, out, `"name": "up"`)
	assert.Contains(t, out, `"score": 0.95`)
	assert.Contains(t, out, `"type": "gauge"`)
	assert.Contains(t, out, `"help": "1 if up"`)
	assert.Contains(t, out, `"unit": "1"`)
	assert.NotContains(t, out, "Results")
	assert.NotContains(t, out, "Name")
	assert.NotContains(t, out, "Score")
	assert.NotContains(t, out, `"results"`)
	assert.NotContains(t, out, "list_meta")
	assert.Contains(t, out, `"warnings": []`, "metadata.warnings is always present")
	assert.NotContains(t, out, `"items": null`)

	var env map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.Equal(t, "gcx.list", env["type"])
	assert.Equal(t, "1", env["schema_version"])
	md, ok := env["metadata"].(map[string]any)
	require.True(t, ok)
	for _, k := range []string{"truncated", "limits", "counts", "filters", "next", "warnings", "context"} {
		assert.Contains(t, md, k)
	}
	filters, ok := md["filters"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, map[string]any{
		"--fuzz-alg":       "jarowinkler",
		"--fuzz-threshold": float64(70),
		"terms":            []any{"up"},
	}, filters["applied"], "default-active fuzz flags and the positional terms are effective filters")
}

// TestSearchCmds_YAMLKeepsEnvelopeOrder proves the default yaml codec path
// writes type, schema_version, metadata, items in that order.
func TestSearchCmds_YAMLKeepsEnvelopeOrder(t *testing.T) {
	ndjson := strings.Join([]string{
		`{"results":[{"value":"prometheus"}]}`,
		`{"status":"success","has_more":false,"warnings":["limit reached"]}`,
	}, "\n") + "\n"
	root, stdout, _ := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{"search-label-values", "job", "-d", "prom-uid", "-o", "yaml"})
	require.NoError(t, root.Execute())

	out := stdout.String()
	assert.IsIncreasing(t, []int{
		strings.Index(out, "type: gcx.list"),
		strings.Index(out, "\nschema_version:"),
		strings.Index(out, "\nmetadata:"),
		strings.Index(out, "\nitems:"),
	})
	assert.Contains(t, out, "- limit reached", "server warnings land in metadata.warnings")
	assert.Contains(t, out, "label: job")
}

// TestSearchMetricNamesCmd_ExposesHasMoreInMetadata proves a truncated
// server response (has_more=true) surfaces as metadata.truncated in the output.
func TestSearchMetricNamesCmd_ExposesHasMoreInMetadata(t *testing.T) {
	ndjson := strings.Join([]string{
		`{"results":[{"name":"up"}]}`,
		`{"status":"success","has_more":true}`,
	}, "\n") + "\n"

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bootdata" || r.URL.Path == "/apis/iam.grafana.app/v0alpha1/whoami" {
			http.Error(w, `{"message":"not a cloud stack"}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		_, _ = w.Write([]byte(ndjson))
	}))
	defer srv.Close()

	loader := &providers.ConfigLoader{}
	loader.SetConfigFile(writeSearchTestConfig(t, srv.URL))

	root := &cobra.Command{Use: "test"}
	root.AddCommand(dsprometheus.SearchMetricNamesCmd(loader))

	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs([]string{"search-metric-names", "up", "-d", "prom-uid", "-o", "json", "--limit", "1"})

	require.NoError(t, root.Execute())

	assert.NotContains(t, stdout.String(), `"list_meta"`)
	assert.NotContains(t, stdout.String(), `"HasMore"`)
	assert.NotEmpty(t, stderr.String(), "expected a truncation hint on stderr")

	var env struct {
		Metadata struct {
			Truncated bool `json:"truncated"`
			Limits    struct {
				Requested *int `json:"requested"`
				HardCap   *int `json:"hardcap"`
			} `json:"limits"`
			Counts struct {
				Returned int  `json:"returned"`
				Total    *int `json:"total"`
			} `json:"counts"`
			Next *string `json:"next"`
		} `json:"metadata"`
	}
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &env))
	assert.True(t, env.Metadata.Truncated)
	require.NotNil(t, env.Metadata.Limits.Requested)
	assert.Equal(t, 1, *env.Metadata.Limits.Requested)
	assert.Nil(t, env.Metadata.Limits.HardCap)
	assert.Equal(t, 1, env.Metadata.Counts.Returned)
	assert.Nil(t, env.Metadata.Counts.Total, "a has_more page never knows its total")
	require.NotNil(t, env.Metadata.Next)
	// Under `go test` on Windows os.Args[0] is not shell-safe, so the command
	// is rendered PowerShell-quoted.
	wantLimit := "--limit 2"
	if runtime.GOOS == "windows" {
		wantLimit = "'--limit' '2'"
	}
	assert.Contains(t, *env.Metadata.Next, wantLimit)
	assert.Contains(t, stderr.String(), wantLimit)
}

// assertUncontinuableTruncation checks a page that is truncated with no
// continuation and no invented cap: hardcap and next are null, the count is
// the real returned count.
func assertUncontinuableTruncation(t *testing.T, stdout string, returned int, requested *int) {
	t.Helper()
	var env struct {
		Metadata struct {
			Truncated bool `json:"truncated"`
			Limits    struct {
				Requested *int `json:"requested"`
				HardCap   *int `json:"hardcap"`
			} `json:"limits"`
			Counts struct {
				Returned int `json:"returned"`
			} `json:"counts"`
			Next *string `json:"next"`
		} `json:"metadata"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &env))
	assert.True(t, env.Metadata.Truncated)
	assert.Equal(t, returned, env.Metadata.Counts.Returned)
	assert.Nil(t, env.Metadata.Limits.HardCap, "never fake a cap")
	assert.Equal(t, requested, env.Metadata.Limits.Requested, "requested is the --limit the user passed; null when unbounded")
	assert.Nil(t, env.Metadata.Next)
}

// TestSearchMetricNamesCmd_LimitZeroTruncatedIsCapBoundedNotContinuable
// proves that when --limit 0 ("give me everything") still comes back
// truncated (has_more=true) — a server-side cap Mimir applied despite the
// unlimited request, or a stream cut short — the hint is the cap variant
// ("refine filters", no continuation), never a suggestion to pass a larger
// --limit: the user already asked for unlimited, so a positive number is
// strictly narrower advice than what they requested.
func TestSearchMetricNamesCmd_LimitZeroTruncatedIsCapBoundedNotContinuable(t *testing.T) {
	ndjson := strings.Join([]string{
		`{"results":[{"name":"up"}]}`,
		`{"status":"success","has_more":true}`,
	}, "\n") + "\n"

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bootdata" || r.URL.Path == "/apis/iam.grafana.app/v0alpha1/whoami" {
			http.Error(w, `{"message":"not a cloud stack"}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		_, _ = w.Write([]byte(ndjson))
	}))
	defer srv.Close()

	loader := &providers.ConfigLoader{}
	loader.SetConfigFile(writeSearchTestConfig(t, srv.URL))

	root := &cobra.Command{Use: "test"}
	root.AddCommand(dsprometheus.SearchMetricNamesCmd(loader))

	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs([]string{"search-metric-names", "up", "-d", "prom-uid", "-o", "json", "--limit", "0"})

	require.NoError(t, root.Execute())

	assertUncontinuableTruncation(t, stdout.String(), 1, nil)
	assert.Contains(t, stderr.String(), "more results are available")
	assert.NotContains(t, stderr.String(), "--limit", "a --limit 0 request that still got capped must not suggest any specific --limit value")
}

// TestSearchMetricNamesCmd_IncompleteStreamWithPositiveLimitIsCapBounded
// proves the same cap-bounded, no-continuation hint applies when a positive
// --limit was used and the stream itself was cut short (no completion
// trailer) rather than the server reporting a real has_more=true page. A
// stream cut after 2 of a requested --limit 5 must never suggest "--limit
// 4": that is both narrower than what was already asked for and contradicts
// the incomplete-stream warning's own "request a smaller limit" advice.
func TestSearchMetricNamesCmd_IncompleteStreamWithPositiveLimitIsCapBounded(t *testing.T) {
	// No trailer: the server (or an interrupting proxy) ends the stream
	// after one batch, with no completion line.
	ndjson := `{"results":[{"name":"up"},{"name":"up2"}]}` + "\n"

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bootdata" || r.URL.Path == "/apis/iam.grafana.app/v0alpha1/whoami" {
			http.Error(w, `{"message":"not a cloud stack"}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		_, _ = w.Write([]byte(ndjson))
	}))
	defer srv.Close()

	loader := &providers.ConfigLoader{}
	loader.SetConfigFile(writeSearchTestConfig(t, srv.URL))

	root := &cobra.Command{Use: "test"}
	root.AddCommand(dsprometheus.SearchMetricNamesCmd(loader))

	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs([]string{"search-metric-names", "up", "-d", "prom-uid", "-o", "json", "--limit", "5"})

	require.NoError(t, root.Execute())

	assertUncontinuableTruncation(t, stdout.String(), 2, new(5))
	assert.Contains(t, stderr.String(), "more results are available")
	assert.NotContains(t, stderr.String(), "--limit", "an incomplete stream must not suggest any specific --limit value, larger or smaller than the one already used")
}

// TestSearchMetricNamesCmd_CompleteResultSetIsNotTruncated proves a complete
// result set (has_more=false) is not truncated and emits no stderr hint.
func TestSearchMetricNamesCmd_CompleteResultSetIsNotTruncated(t *testing.T) {
	ndjson := strings.Join([]string{
		`{"results":[{"name":"up"}]}`,
		`{"status":"success","has_more":false}`,
	}, "\n") + "\n"

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bootdata" || r.URL.Path == "/apis/iam.grafana.app/v0alpha1/whoami" {
			http.Error(w, `{"message":"not a cloud stack"}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		_, _ = w.Write([]byte(ndjson))
	}))
	defer srv.Close()

	loader := &providers.ConfigLoader{}
	loader.SetConfigFile(writeSearchTestConfig(t, srv.URL))

	root := &cobra.Command{Use: "test"}
	root.AddCommand(dsprometheus.SearchMetricNamesCmd(loader))

	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs([]string{"search-metric-names", "up", "-d", "prom-uid", "-o", "json"})

	require.NoError(t, root.Execute())

	assert.NotContains(t, stdout.String(), "list_meta")
	assert.Contains(t, stdout.String(), `"truncated": false`)
	assert.Empty(t, stderr.String())
}

// TestSearchMetricNamesCmd_EmitsWarningsToStderr proves each server-reported
// warning is emitted as a stderr diagnostic, not silently dropped, wherever
// the server puts it: on the trailer (Mimir, e.g. per-tenant limit
// clamping) or on the first batch (Prometheus).
func TestSearchMetricNamesCmd_EmitsWarningsToStderr(t *testing.T) {
	tests := []struct {
		name        string
		frames      []string
		wantWarning string
	}{
		{
			name: "Mimir trailer warning",
			frames: []string{
				`{"results":[{"name":"up"}]}`,
				`{"status":"success","has_more":false,"warnings":["limit reached"]}`,
			},
			wantWarning: "limit reached",
		},
		{
			name: "Prometheus first-batch warning",
			frames: []string{
				`{"results":[{"name":"up"}],"warnings":["partial result: store unavailable"]}`,
				`{"status":"success","has_more":false}`,
			},
			wantWarning: "partial result: store unavailable",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ndjson := strings.Join(tc.frames, "\n") + "\n"

			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/bootdata" || r.URL.Path == "/apis/iam.grafana.app/v0alpha1/whoami" {
					http.Error(w, `{"message":"not a cloud stack"}`, http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
				_, _ = w.Write([]byte(ndjson))
			}))
			defer srv.Close()

			loader := &providers.ConfigLoader{}
			loader.SetConfigFile(writeSearchTestConfig(t, srv.URL))

			root := &cobra.Command{Use: "test"}
			root.AddCommand(dsprometheus.SearchMetricNamesCmd(loader))

			var stdout, stderr bytes.Buffer
			root.SetOut(&stdout)
			root.SetErr(&stderr)
			root.SetArgs([]string{"search-metric-names", "up", "-d", "prom-uid", "-o", "json"})

			require.NoError(t, root.Execute())

			assert.Contains(t, stderr.String(), tc.wantWarning)
		})
	}
}

// TestSearchCmds_FuzzDefaultsAreFiltersOnlyWithATerm proves the default fuzzy
// flags are reported as effective filters only when a search term exists for
// them to act on.
func TestSearchCmds_FuzzDefaultsAreFiltersOnlyWithATerm(t *testing.T) {
	ndjson := strings.Join([]string{`{"results":[{"name":"job"}]}`, `{"status":"success","has_more":false}`}, "\n") + "\n"
	type filters struct {
		Metadata struct {
			Filters struct {
				Applied   map[string]any `json:"applied"`
				Available []string       `json:"available"`
			} `json:"filters"`
		} `json:"metadata"`
	}
	run := func(args ...string) filters {
		root, stdout, _ := newSearchTestRoot(t, ndjson)
		root.SetArgs(append([]string{"search-label-names", "-d", "prom-uid", "-o", "json"}, args...))
		require.NoError(t, root.Execute())
		var f filters
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &f))
		return f
	}

	withTerm := run("job")
	assert.Equal(t, map[string]any{
		"--fuzz-alg": "jarowinkler", "--fuzz-threshold": float64(70), "terms": []any{"job"},
	}, withTerm.Metadata.Filters.Applied)
	assert.Contains(t, withTerm.Metadata.Filters.Available, "--fuzz-alg")

	noTerm := run("--metric", "up", "--fuzz-alg", "subsequence")
	assert.Equal(t, map[string]any{"--metric": "up"}, noTerm.Metadata.Filters.Applied, "fuzz flags do nothing without a term")
	assert.NotContains(t, noTerm.Metadata.Filters.Available, "--fuzz-alg")
	assert.NotContains(t, noTerm.Metadata.Filters.Available, "--fuzz-threshold")
}
