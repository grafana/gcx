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
	"time"

	dsprometheus "github.com/grafana/gcx/internal/datasources/prometheus"
	"github.com/grafana/gcx/internal/providers"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeSearchTestConfig(t *testing.T, serverURL string) string {
	t.Helper()
	// Every search test loads a config through here, so this keeps the
	// --next cursor file out of the real state directory.
	t.Setenv("XDG_STATE_HOME", t.TempDir())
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
	assert.Equal(t, "up", query.Get("search"))
	assert.False(t, query.Has("search[]"), "EXPR goes under the new name only")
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
	assert.Equal(t, "jo", query.Get("search"))
	assert.False(t, query.Has("search[]"))
	assert.Contains(t, stdout.String(), `"name": "job"`)
}

// TestSearchCmds_SendOldAndNewParamNames proves that each search command
// sends --search-deprecated, --algorithm and --threshold under both the names
// from before the rename and the names after it, so that old and new servers
// apply them. The flag defaults are sent too.
func TestSearchCmds_SendOldAndNewParamNames(t *testing.T) {
	commands := []struct {
		name string
		args []string
	}{
		{name: "metric-names", args: []string{"search-metric-names"}},
		{name: "label-names", args: []string{"search-label-names"}},
		{name: "label-values", args: []string{"search-label-values", "job"}},
	}
	flags := []struct {
		name          string
		args          []string
		wantAlgorithm string
		wantThreshold string
	}{
		{name: "flag defaults", wantAlgorithm: "jarowinkler", wantThreshold: "70"},
		{name: "explicit flags", args: []string{"--algorithm=subsequence", "--threshold=85"}, wantAlgorithm: "subsequence", wantThreshold: "85"},
	}

	for _, c := range commands {
		for _, f := range flags {
			t.Run(c.name+": "+f.name, func(t *testing.T) {
				root, _, captured := newSearchTestRoot(t, `{"status":"success","has_more":false}`+"\n")
				args := append(append([]string{}, c.args...), "-d", "prom-uid", "--search-deprecated", "http", "--search-deprecated", "grpc")
				root.SetArgs(append(args, f.args...))
				require.NoError(t, root.Execute())

				_, query := captured()
				assert.Equal(t, []string{"http", "grpc"}, query["search[]"])
				assert.Equal(t, []string{`"http" OR "grpc"`}, query["search"])
				assert.Equal(t, []string{f.wantAlgorithm}, query["fuzz_alg"])
				assert.Equal(t, []string{f.wantAlgorithm}, query["algorithm"])
				assert.Equal(t, []string{f.wantThreshold}, query["fuzz_threshold"])
				assert.Equal(t, []string{f.wantThreshold}, query["threshold"])
			})
		}
	}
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
	assert.Equal(t, "prom", query.Get("search"))
	assert.False(t, query.Has("search[]"))
	assert.Contains(t, stdout.String(), `"value": "prometheus"`)
}

func TestSearchMetricNamesCmd_RequiresExpression(t *testing.T) {
	root, _, captured := newSearchTestRoot(t, "")
	root.SetArgs([]string{"search-metric-names", "-d", "prom-uid", "-o", "json"})

	err := root.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "requires EXPR or --search-deprecated; to list metric names without a search, use 'gcx metrics list-names'")

	path, _ := captured()
	assert.Empty(t, path, "no request should be made when no search term is given")
}

func TestSearchLabelNamesCmd_RequiresExpression(t *testing.T) {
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
// --sort-dir, --algorithm, --threshold, and --limit are validated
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
		{name: "bad algorithm", extraArgs: []string{"--algorithm", "bogus"}, wantErr: "invalid --algorithm"},
		{name: "bad deprecated fuzz-alg", extraArgs: []string{"--fuzz-alg", "bogus"}, wantErr: "invalid --algorithm"},
		{name: "threshold too low", extraArgs: []string{"--threshold", "-1"}, wantErr: "invalid --threshold"},
		{name: "threshold too high", extraArgs: []string{"--threshold", "101"}, wantErr: "invalid --threshold"},
		{name: "deprecated fuzz-threshold too high", extraArgs: []string{"--fuzz-threshold", "101"}, wantErr: "invalid --threshold"},
		{name: "negative limit", extraArgs: []string{"--limit", "-1"}, wantErr: "invalid --limit"},
		{name: "limit 0", extraArgs: []string{"--limit", "0"}, wantErr: "invalid --limit 0: must be 1 or more"},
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
		{"--algorithm", "subsequence"},
		{"--algorithm", "substring"},
		{"--algorithm", "substring_left"},
		{"--fuzz-alg", "subsequence"},
		{"--threshold", "0"},
		{"--threshold", "100"},
		{"--fuzz-threshold", "100"},
		{"--limit", "1"},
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

// TestSearchLabelNamesCmd_RequiresExpressionEvenWithScope proves a scope does not
// replace EXPR: Mimir rejects a label names search without a search value.
func TestSearchLabelNamesCmd_RequiresExpressionEvenWithScope(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "no scope", args: []string{"search-label-names", "-d", "prom-uid"}},
		{name: "--metric", args: []string{"search-label-names", "-d", "prom-uid", "--metric", "up"}},
		{name: "--metric-regex", args: []string{"search-label-names", "-d", "prom-uid", "--metric-regex", "up.*"}},
		{name: "--match", args: []string{"search-label-names", "-d", "prom-uid", "--match", `{job="api"}`}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root, _, captured := newSearchTestRoot(t, `{"status":"success","has_more":false}`+"\n")
			root.SetArgs(tc.args)
			err := root.Execute()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "requires EXPR or --search-deprecated; to list label names without a search, use 'gcx datasources prometheus labels'")

			path, _ := captured()
			assert.Empty(t, path, "no request may be sent")
		})
	}
}

func TestSearchLabelValuesCmd_NoExpressionFallsBackToAlphaSort(t *testing.T) {
	ndjson := strings.Join([]string{`{"results":[]}`, `{"status":"success","has_more":false}`}, "\n") + "\n"

	root, _, captured := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{"search-label-values", "job", "-d", "prom-uid"})
	require.NoError(t, root.Execute())

	_, query := captured()
	assert.Equal(t, "alpha", query.Get("sort_by"), "sort_by=score requires EXPR or --search-deprecated; omitting both should fall back to alpha")
}

// TestSearchCmds_RejectBeforeAnyRequest proves inputs that would widen the
// search, or that both servers always reject, fail in gcx before any request
// is sent. An empty EXPR or term matters most: Prometheus treats it as no
// filter and returns every name.
func TestSearchCmds_RejectBeforeAnyRequest(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{name: "metric-names: empty EXPR", args: []string{"search-metric-names", ""}, wantErr: `invalid EXPR ""`},
		{name: "metric-names: blank EXPR", args: []string{"search-metric-names", "  "}, wantErr: `invalid EXPR "  ": value is empty or blank`},
		{name: "metric-names: two EXPR", args: []string{"search-metric-names", "up", "http"}, wantErr: "accepts at most one EXPR, received 2"},
		{name: "metric-names: EXPR and --search-deprecated", args: []string{"search-metric-names", "up", "--search-deprecated", "http"}, wantErr: "EXPR cannot be used with --search-deprecated"},
		{name: "metric-names: empty --search-deprecated", args: []string{"search-metric-names", "--search-deprecated", ""}, wantErr: `invalid --search-deprecated ""`},
		{name: "metric-names: empty --search-deprecated among others", args: []string{"search-metric-names", "--search-deprecated", "up", "--search-deprecated", ""}, wantErr: `invalid --search-deprecated ""`},
		{name: "label-names: empty EXPR", args: []string{"search-label-names", ""}, wantErr: `invalid EXPR ""`},
		{name: "label-values: empty EXPR", args: []string{"search-label-values", "job", ""}, wantErr: `invalid EXPR ""`},
		{name: "label-values: two EXPR", args: []string{"search-label-values", "job", "pro", "node"}, wantErr: "accepts at most one EXPR, received 2"},
		{name: "label-values: blank LABEL", args: []string{"search-label-values", " "}, wantErr: "invalid LABEL: value is empty or blank"},
		{name: "explicit --sort-by=score without EXPR", args: []string{"search-label-values", "job", "--sort-by", "score"}, wantErr: "--sort-by=score requires EXPR or --search-deprecated"},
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

// TestSearchLabelNamesCmd_MatchScopes proves --match reaches the request
// unchanged.
func TestSearchLabelNamesCmd_MatchScopes(t *testing.T) {
	ndjson := strings.Join([]string{`{"results":[]}`, `{"status":"success","has_more":false}`}, "\n") + "\n"

	root, _, captured := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{"search-label-names", "jo", "-d", "prom-uid", "--match", `{job="api"}`})
	require.NoError(t, root.Execute())

	_, query := captured()
	assert.Equal(t, []string{`{job="api"}`}, query["match[]"])
	assert.Equal(t, "jo", query.Get("search"))
	assert.False(t, query.Has("search[]"))
}

// TestSearchCmds_TimeRangeReachesRequest proves the time flags reach the
// request as Unix seconds, and that omitting them sends the last hour.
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
		before := time.Now().Unix()
		root.SetArgs([]string{"search-label-names", "job", "-d", "prom-uid"})
		require.NoError(t, root.Execute())
		after := time.Now().Unix()

		_, query := captured()
		start, err := strconv.ParseInt(query.Get("start"), 10, 64)
		require.NoError(t, err)
		end, err := strconv.ParseInt(query.Get("end"), 10, 64)
		require.NoError(t, err)
		assert.Equal(t, int64(3600), end-start)
		assert.GreaterOrEqual(t, end, before)
		assert.LessOrEqual(t, end, after)
	})
}

// TestSearchCmds_EmptyResultIsEmptyArray proves a stream with no results
// encodes "results" as [] rather than null.
func TestSearchCmds_EmptyResultIsEmptyArray(t *testing.T) {
	root, stdout, _ := newSearchTestRoot(t, `{"status":"success","has_more":false}`+"\n")
	root.SetArgs([]string{"search-label-names", "job", "-d", "prom-uid", "-o", "json"})
	require.NoError(t, root.Execute())

	assert.Contains(t, stdout.String(), `"results": []`)
	assert.NotContains(t, stdout.String(), "null")
}

func TestSearchLabelValuesCmd_NoExpressionAllowedWithMetric(t *testing.T) {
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
// LABEL already scopes the request to a bounded set of values, so no EXPR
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
	assert.Equal(t, "alpha", query.Get("sort_by"), "sort_by=score requires EXPR or --search-deprecated; omitting both should fall back to alpha")
}

// TestSearchLabelValuesCmd_SortDirAllowedWithNoExpression proves --sort-dir is
// accepted when EXPR is omitted: sort_by silently downgrades from its
// score default to alpha before the sort-dir/sort-by=score incompatibility
// is checked, so the two are never in conflict here.
func TestSearchLabelValuesCmd_SortDirAllowedWithNoExpression(t *testing.T) {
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
	assert.Contains(t, out, `"results"`)
	assert.Contains(t, out, `"name": "up"`)
	assert.Contains(t, out, `"score": 0.95`)
	assert.Contains(t, out, `"type": "gauge"`)
	assert.Contains(t, out, `"help": "1 if up"`)
	assert.Contains(t, out, `"unit": "1"`)
	assert.NotContains(t, out, "Results")
	assert.NotContains(t, out, "Name")
	assert.NotContains(t, out, "Score")
	assert.NotContains(t, out, `"warnings"`, "an absent warnings array must be omitted, not serialized as null")
	assert.NotContains(t, out, "null")
}

// TestSearchMetricNamesCmd_ExposesHasMoreAsListMeta proves a truncated
// server response (has_more=true) surfaces as list_meta in the output.
func TestSearchMetricNamesCmd_ExposesHasMoreAsListMeta(t *testing.T) {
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

	assert.Contains(t, stdout.String(), `"list_meta"`)
	assert.Contains(t, stdout.String(), `"truncated": true`)
	assert.NotContains(t, stdout.String(), `"HasMore"`)
	assert.NotEmpty(t, stderr.String(), "expected a truncation hint on stderr")
}

// TestSearchMetricNamesCmd_NoLimitSendsNoLimitAndStaysContinuable proves
// that without --limit gcx sends no limit, so the server default applies, and
// that a real has_more=true page from that default is continuable: the hint
// suggests a larger --limit, not the safety-cap "refine filters" variant.
func TestSearchMetricNamesCmd_NoLimitSendsNoLimitAndStaysContinuable(t *testing.T) {
	ndjson := strings.Join([]string{
		`{"results":[{"name":"up"}]}`,
		`{"status":"success","has_more":true}`,
	}, "\n") + "\n"

	root, stdout, captured := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{"search-metric-names", "up", "-d", "prom-uid", "-o", "json"})

	require.NoError(t, root.Execute())

	_, query := captured()
	_, sent := query["limit"]
	assert.False(t, sent, "limit must be omitted without --limit")
	assert.Contains(t, stdout.String(), `"truncated": true`)
	assert.NotContains(t, stdout.String(), `"cap"`)
	var out struct {
		ListMeta struct {
			Continue string `json:"continue"`
		} `json:"list_meta"`
	}
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &out))
	if runtime.GOOS == "windows" {
		assert.True(t, strings.HasSuffix(out.ListMeta.Continue, "'--limit' '2'"), out.ListMeta.Continue)
	} else {
		assert.True(t, strings.HasSuffix(out.ListMeta.Continue, " --limit 2"), out.ListMeta.Continue)
	}
}

// TestSearchCmds_DeprecatedFlagAliasesSetNewParams proves --fuzz-alg and
// --fuzz-threshold still set the values that --algorithm and --threshold set.
func TestSearchCmds_DeprecatedFlagAliasesSetNewParams(t *testing.T) {
	ndjson := strings.Join([]string{`{"results":[]}`, `{"status":"success"}`}, "\n") + "\n"

	root, _, captured := newSearchTestRoot(t, ndjson)
	root.SetArgs([]string{"search-metric-names", "up", "-d", "prom-uid", "--fuzz-alg", "subsequence", "--fuzz-threshold", "85"})

	require.NoError(t, root.Execute())

	_, query := captured()
	assert.Equal(t, "subsequence", query.Get("algorithm"))
	assert.Equal(t, "subsequence", query.Get("fuzz_alg"))
	assert.Equal(t, "85", query.Get("threshold"))
	assert.Equal(t, "85", query.Get("fuzz_threshold"))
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

	assert.Contains(t, stdout.String(), `"cap": 2`)
	assert.NotContains(t, stdout.String(), `"continue"`)
	assert.Contains(t, stderr.String(), "safety cap")
	assert.Contains(t, stderr.String(), "Refine filters")
	assert.NotContains(t, stderr.String(), "--limit", "an incomplete stream must not suggest any specific --limit value, larger or smaller than the one already used")
}

// TestSearchMetricNamesCmd_CompleteResultSetHasNoListMeta proves a complete
// result set (has_more=false) carries no list_meta and emits no stderr hint.
func TestSearchMetricNamesCmd_CompleteResultSetHasNoListMeta(t *testing.T) {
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

// TestListAndSearchCmds_PointToEachOther proves each list command names its
// search command, and each search command names its list command, on the
// datasources path.
func TestListAndSearchCmds_PointToEachOther(t *testing.T) {
	tests := []struct {
		cmd  *cobra.Command
		want []string
	}{
		{cmd: dsprometheus.LabelsCmd(nil), want: []string{"'gcx datasources prometheus search-label-names'", "'gcx datasources prometheus search-label-values'"}},
		{cmd: dsprometheus.MetadataCmd(nil), want: []string{"'gcx datasources prometheus search-metadata'"}},
		{cmd: dsprometheus.SearchMetricNamesCmd(nil), want: []string{"'gcx metrics list-names'"}},
		{cmd: dsprometheus.SearchLabelNamesCmd(nil), want: []string{"'gcx datasources prometheus labels'"}},
		{cmd: dsprometheus.SearchLabelValuesCmd(nil), want: []string{"'gcx datasources prometheus labels --label LABEL'"}},
		{cmd: dsprometheus.SearchMetadataCmd(nil), want: []string{"'gcx datasources prometheus metadata'"}},
	}

	for _, tc := range tests {
		t.Run(tc.cmd.Name(), func(t *testing.T) {
			for _, want := range tc.want {
				assert.Contains(t, tc.cmd.Long, want)
			}
		})
	}
}

// TestLabelsCmdWithDefault_HasNoSearchPointer proves a labels command with a
// fixed datasource, such as the billing one, does not point to a search
// command that searches another datasource.
func TestLabelsCmdWithDefault_HasNoSearchPointer(t *testing.T) {
	assert.NotContains(t, dsprometheus.LabelsCmdWithDefault(nil, "billing-uid").Long, "search")
}
