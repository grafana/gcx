package prometheus_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"testing"

	dsprometheus "github.com/grafana/gcx/internal/datasources/prometheus"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers"
	promlabels "github.com/prometheus/prometheus/model/labels"
	promparser "github.com/prometheus/prometheus/promql/parser"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeLabelsTestConfig(t *testing.T, content string) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "gcx-prom-config-*.yaml")
	require.NoError(t, err)
	_, err = f.WriteString(content)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	return f.Name()
}

// runLabelsCmd executes the labels command against a capture server with JSON
// output and returns the request query values recorded per path.
func runLabelsCmd(t *testing.T, args ...string) (map[string]url.Values, error) {
	t.Helper()
	captured, _, err := execLabelsCmd(t, append([]string{"-o", "json"}, args...)...)
	return captured, err
}

// runLabelsCmdRawOutput executes the labels command and returns raw stdout,
// leaving the output format to the caller's args.
func runLabelsCmdRawOutput(t *testing.T, args ...string) (string, error) {
	t.Helper()
	_, stdout, err := execLabelsCmd(t, args...)
	return stdout, err
}

// execLabelsCmd executes the labels command against a capture server and
// returns the recorded query values per path, raw stdout, and the run error.
func execLabelsCmd(t *testing.T, args ...string) (map[string]url.Values, string, error) {
	t.Helper()

	captured := map[string]url.Values{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bootdata" || r.URL.Path == "/apis/iam.grafana.app/v0alpha1/whoami" {
			http.Error(w, `{"message":"not a cloud stack"}`, http.StatusNotFound)
			return
		}
		captured[r.URL.Path] = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_, err := w.Write([]byte(`{"status":"success","data":["job"]}`))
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

	cmd := dsprometheus.LabelsCmd(loader)
	root := &cobra.Command{Use: "test"}
	root.AddCommand(cmd)

	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(append([]string{"labels", "-d", "prom-uid"}, args...))

	err := root.Execute()
	return captured, stdout.String(), err
}

const (
	labelsPath      = "/api/datasources/uid/prom-uid/resources/api/v1/labels"
	labelValuesPath = "/api/datasources/uid/prom-uid/resources/api/v1/label/job/values"
)

// requireLabelsErrorClass asserts how the error maps to an exit code. With
// --metric-regex, a validation error is a usage error, exit 2, with the
// labels command's help suggestion. Without it, the error stays plain, exit
// 1, as in the releases before --metric-regex.
func requireLabelsErrorClass(t *testing.T, err error, args []string) {
	t.Helper()
	var usage *gcxerrors.UsageError
	if !slices.Contains(args, "--metric-regex") {
		assert.NotErrorAs(t, err, &usage, args)
		return
	}
	require.ErrorAs(t, err, &usage, args)
	require.NotEmpty(t, usage.Suggestions)
	assert.Contains(t, usage.Suggestions[0], "labels --help")
}

func TestLabelsCmd_MatchSelectors(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		path      string
		wantMatch []string
	}{
		{
			name:      "no scoping sends no match params",
			args:      nil,
			path:      labelsPath,
			wantMatch: nil,
		},
		{
			name:      "metric alone becomes a __name__ selector",
			args:      []string{"--metric", "http_requests_total"},
			path:      labelsPath,
			wantMatch: []string{`{__name__="http_requests_total"}`},
		},
		{
			name:      "dotted metric name is quoted, not sent bare",
			args:      []string{"--metric", "http.server.duration"},
			path:      labelsPath,
			wantMatch: []string{`{__name__="http.server.duration"}`},
		},
		{
			name:      "match selectors pass through verbatim without metric",
			args:      []string{"--match", `{cluster="prod"}`, "--match", `up{job="api"}`},
			path:      labelsPath,
			wantMatch: []string{`{cluster="prod"}`, `up{job="api"}`},
		},
		{
			name:      "metric folds into every match selector",
			args:      []string{"--metric", "http_requests_total", "--match", `{cluster="prod"}`, "--match", `{region=~"eu-.*"}`},
			path:      labelsPath,
			wantMatch: []string{`{cluster="prod",__name__="http_requests_total"}`, `{region=~"eu-.*",__name__="http_requests_total"}`},
		},
		{
			name:      "selector already naming the same metric is not double-folded",
			args:      []string{"--metric", "up", "--match", `up{job="api"}`},
			path:      labelsPath,
			wantMatch: []string{`{job="api",__name__="up"}`},
		},
		{
			name:      "consistent __name__ regex folds with the metric",
			args:      []string{"--metric", "http_requests_total", "--match", `{__name__=~"http_.*"}`},
			path:      labelsPath,
			wantMatch: []string{`{__name__=~"http_.*",__name__="http_requests_total"}`},
		},
		{
			name:      "quoted UTF-8 label names survive folding",
			args:      []string{"--metric", "up", "--match", `{"service.name"="cart"}`},
			path:      labelsPath,
			wantMatch: []string{`{"service.name"="cart",__name__="up"}`},
		},
		{
			name:      "label values path gets the same folded selectors",
			args:      []string{"--label", "job", "--metric", "http_requests_total", "--match", `{cluster="prod"}`},
			path:      labelValuesPath,
			wantMatch: []string{`{cluster="prod",__name__="http_requests_total"}`},
		},
		{
			name:      "metric-regex alone becomes a __name__ regex selector, used exactly as given",
			args:      []string{"--metric-regex", "kube"},
			path:      labelsPath,
			wantMatch: []string{`{__name__=~"kube"}`},
		},
		{
			name:      "metric-regex folds into every match selector",
			args:      []string{"--metric-regex", "http_.*", "--match", `{cluster="prod"}`, "--match", `{region=~"eu-.*"}`},
			path:      labelsPath,
			wantMatch: []string{`{cluster="prod",__name__=~"http_.*"}`, `{region=~"eu-.*",__name__=~"http_.*"}`},
		},
		{
			name:      "metric-regex keeps a consistent __name__ equality in the selector",
			args:      []string{"--metric-regex", "http_.*", "--match", `http_requests_total{job="api"}`},
			path:      labelsPath,
			wantMatch: []string{`{job="api",__name__="http_requests_total",__name__=~"http_.*"}`},
		},
		{
			name:      "label values path gets the folded metric-regex selector",
			args:      []string{"--label", "job", "--metric-regex", "http_.*"},
			path:      labelValuesPath,
			wantMatch: []string{`{__name__=~"http_.*"}`},
		},
		{
			name:      "metric-regex that matches the empty string gets a non-empty name matcher",
			args:      []string{"--metric-regex", ".*"},
			path:      labelsPath,
			wantMatch: []string{`{__name__=~".*",__name__!=""}`},
		},
		{
			name:      "label values path gets the non-empty name matcher too",
			args:      []string{"--label", "job", "--metric-regex", "kube.*|"},
			path:      labelValuesPath,
			wantMatch: []string{`{__name__=~"kube.*|",__name__!=""}`},
		},
		{
			name:      "a non-empty matcher in the selector needs no added matcher",
			args:      []string{"--metric-regex", ".*", "--match", `{job="api"}`, "--match", `{job=~".*"}`},
			path:      labelsPath,
			wantMatch: []string{`{job="api",__name__=~".*"}`, `{job=~".*",__name__=~".*",__name__!=""}`},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			captured, err := runLabelsCmd(t, tc.args...)
			require.NoError(t, err)

			query, ok := captured[tc.path]
			require.True(t, ok, "expected a request to %s, got %v", tc.path, captured)
			assert.Equal(t, tc.wantMatch, query["match[]"])
			assert.Len(t, captured, 1, "expected no other API requests")
			// The Prometheus API rejects a match[] selector whose matchers
			// all match the empty string.
			parser := promparser.NewParser(promparser.Options{})
			for _, sel := range query["match[]"] {
				matchers, err := parser.ParseMetricSelector(sel)
				require.NoError(t, err)
				assert.True(t, slices.ContainsFunc(matchers, func(m *promlabels.Matcher) bool { return !m.Matches("") }), sel)
			}
		})
	}
}

func TestLabelsCmd_MetricRegexEscapingRoundTrip(t *testing.T) {
	pattern := `http\.requests"total`
	captured, err := runLabelsCmd(t, "--metric-regex", pattern)
	require.NoError(t, err)

	match := captured[labelsPath]["match[]"]
	require.Equal(t, []string{`{__name__=~"http\\.requests\"total"}`}, match)

	matchers, err := promparser.NewParser(promparser.Options{}).ParseMetricSelector(match[0])
	require.NoError(t, err)
	require.Len(t, matchers, 1)
	assert.Equal(t, promlabels.MatchRegexp, matchers[0].Type)
	assert.Equal(t, pattern, matchers[0].Value)
}

// TestLabelsCmd_TableOutputThroughCodec proves the registered shared codec
// renders the table path, guarding against a formatter bypass regressing
// (round 3 review on #1050: RunE previously short-circuited around it).
func TestLabelsCmd_TableOutputThroughCodec(t *testing.T) {
	stdout, err := runLabelsCmdRawOutput(t, "-o", "table")
	require.NoError(t, err)
	assert.Contains(t, stdout, "LABEL")
	assert.Contains(t, stdout, "job")
}

func TestLabelsCmd_RejectsExplicitlyEmptyFlagValues(t *testing.T) {
	for _, flag := range []string{"metric", "metric-regex", "label"} {
		t.Run(flag, func(t *testing.T) {
			args := []string{"--" + flag, ""}
			captured, err := runLabelsCmd(t, args...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "invalid --"+flag)
			requireLabelsErrorClass(t, err, args)
			assert.Empty(t, captured, "no request should be made for an empty --%s", flag)
		})
	}
}

func TestLabelsCmd_RejectsPositionalArgs(t *testing.T) {
	captured, err := runLabelsCmd(t, "http_requests_total")
	require.Error(t, err)
	assert.Empty(t, captured, "no request should be made when args are rejected")
}

func TestLabelsCmd_InvalidMatchSelectorFailsBeforeAnyRequest(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{
			name: "with metric",
			args: []string{"--metric", "up", "--match", `{cluster="prod"`},
		},
		{
			name: "without metric",
			args: []string{"--match", `{cluster="prod"`},
		},
		{
			name: "with metric-regex",
			args: []string{"--metric-regex", "up.*", "--match", `{cluster="prod"`},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			captured, err := runLabelsCmd(t, tc.args...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "invalid --match selector")
			requireLabelsErrorClass(t, err, tc.args)
			assert.Empty(t, captured)
		})
	}
}

func TestLabelsCmd_ContradictoryMetricFailsBeforeAnyRequest(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{
			name: "selector names a different metric",
			args: []string{"--metric", "a", "--match", `b{x="y"}`},
		},
		{
			name: "__name__ regex excludes the metric",
			args: []string{"--metric", "up", "--match", `{__name__=~"http_.*"}`},
		},
		{
			name: "negative equality excludes the metric",
			args: []string{"--metric", "up", "--match", `{__name__!="up"}`},
		},
		{
			name: "metric-regex excludes the selector's metric",
			args: []string{"--metric-regex", "http_.*", "--match", `up{job="api"}`},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			captured, err := runLabelsCmd(t, tc.args...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "the intersection matches nothing")
			requireLabelsErrorClass(t, err, tc.args)
			assert.Empty(t, captured)
		})
	}
}

func TestLabelsCmd_InvalidMetricRegexFailsBeforeAnyRequest(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			name:    "both --metric and --metric-regex",
			args:    []string{"--metric", "up", "--metric-regex", "up.*"},
			wantErr: "--metric and --metric-regex are mutually exclusive",
		},
		{
			name:    "regex does not compile",
			args:    []string{"--metric-regex", "("},
			wantErr: `invalid --metric-regex pattern "("`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			captured, err := runLabelsCmd(t, tc.args...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
			requireLabelsErrorClass(t, err, tc.args)
			assert.Empty(t, captured)
		})
	}
}

func TestLabelsCmd_TimeRange(t *testing.T) {
	const (
		from        = "2026-01-01T00:00:00Z"
		to          = "2026-01-02T00:00:00Z"
		fromSeconds = "1767225600"
		toSeconds   = "1767312000"
	)

	tests := []struct {
		name      string
		args      []string
		path      string
		wantStart string
		wantEnd   string
	}{
		{
			name: "labels without a range send no start or end",
			path: labelsPath,
		},
		{
			name:      "labels send the range in Unix seconds",
			args:      []string{"--from", from, "--to", to},
			path:      labelsPath,
			wantStart: fromSeconds,
			wantEnd:   toSeconds,
		},
		{
			name:      "labels keep millisecond precision",
			args:      []string{"--from", "2026-01-01T00:00:00.250Z", "--to", "2026-01-01T00:00:00.750Z"},
			path:      labelsPath,
			wantStart: "1767225600.25",
			wantEnd:   "1767225600.75",
		},
		{
			name:      "fractional Unix input matches the RFC3339 millisecond",
			args:      []string{"--from", "1767225600.123", "--to", "1767225601.456"},
			path:      labelsPath,
			wantStart: "1767225600.123",
			wantEnd:   "1767225601.456",
		},
		{
			name: "label values without a range send no start or end",
			args: []string{"--label", "job"},
			path: labelValuesPath,
		},
		{
			name:      "label values send the range in Unix seconds",
			args:      []string{"--label", "job", "--since", "24h", "--to", to},
			path:      labelValuesPath,
			wantStart: fromSeconds,
			wantEnd:   toSeconds,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			captured, err := runLabelsCmd(t, tc.args...)
			require.NoError(t, err)

			query, ok := captured[tc.path]
			require.True(t, ok, "expected a request to %s, got %v", tc.path, captured)
			assert.Equal(t, tc.wantStart, query.Get("start"))
			assert.Equal(t, tc.wantEnd, query.Get("end"))
			assert.Equal(t, tc.wantStart != "", query.Has("start"))
			assert.Equal(t, tc.wantEnd != "", query.Has("end"))
		})
	}
}

func TestLabelsCmd_InvalidTimeRangeFails(t *testing.T) {
	captured, err := runLabelsCmd(t, "--from", "now-1h")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--to is required")
	assert.Empty(t, captured)
}

func TestLabelsCmd_BadTimeFlagsFail(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{name: "empty since", args: []string{"--since", ""}, wantErr: "invalid --since: value is empty"},
		{name: "empty from", args: []string{"--from", "", "--to", "now"}, wantErr: "invalid --from: value is empty"},
		{name: "invalid from", args: []string{"--from", "not-a-time", "--to", "now"}, wantErr: "invalid --from time"},
		{name: "from without to", args: []string{"--from", "now-1h"}, wantErr: "--to is required"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			captured, err := runLabelsCmd(t, tc.args...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
			var usageErr *gcxerrors.UsageError
			require.ErrorAs(t, err, &usageErr, "time flag errors are usage errors (exit 2)")
			assert.Empty(t, captured)
		})
	}
}
