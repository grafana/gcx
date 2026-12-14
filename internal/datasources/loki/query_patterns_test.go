package loki_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	dsloki "github.com/grafana/gcx/internal/datasources/loki"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/testutils"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"
)

func writePatternsTestConfig(t *testing.T, content string) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "gcx-loki-patterns-config-*.yaml")
	require.NoError(t, err)
	_, err = f.WriteString(content)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	return f.Name()
}

func execQueryPatternsCmd(t *testing.T, args []string) (map[string]url.Values, string, error) {
	t.Helper()
	captured, stdout, _, err := execQueryPatternsCmdWithStderr(t, args)
	return captured, stdout, err
}

func execQueryPatternsCmdWithStderr(t *testing.T, args []string) (map[string]url.Values, string, string, error) {
	t.Helper()
	testutils.SetAgentMode(t, false)

	captured := map[string]url.Values{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bootdata" || r.URL.Path == "/apis/iam.grafana.app/v0alpha1/whoami" {
			http.Error(w, `{"message":"not a cloud stack"}`, http.StatusNotFound)
			return
		}
		captured[r.URL.Path] = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_, err := w.Write([]byte(`{"status":"success","data":[
{"pattern":"<_> level=error <_>","level":"error","samples":[[1711839260,1],[1711839270,2]]},
{"pattern":"zebra <_>","level":"info","samples":[[1711839260,5]]},
{"pattern":"empty <_>","samples":[[],[1711839260]]},
{"pattern":"alpha <_>","samples":[[1711839260,2],[1711839270,3]]}
]}`))
		assert.NoError(t, err)
	}))
	defer srv.Close()

	cfgFile := writePatternsTestConfig(t, `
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

	cmd := dsloki.QueryPatternsCmd(loader)
	root := &cobra.Command{Use: "test"}
	root.AddCommand(cmd)

	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(append([]string{"query-patterns", "-d", "loki-uid"}, args...))

	err := root.Execute()
	return captured, stdout.String(), stderr.String(), err
}

const patternsPath = "/api/datasources/uid/loki-uid/resources/patterns"

func TestQueryPatternsCmd_TableOutput(t *testing.T) {
	captured, stdout, err := execQueryPatternsCmd(t, []string{`{job="varlogs"}`, "--since", "1h"})
	require.NoError(t, err)

	query, ok := captured[patternsPath]
	require.True(t, ok, "expected a request to %s, got %v", patternsPath, captured)
	assert.Equal(t, `{job="varlogs"}`, query.Get("query"))
	assert.NotEmpty(t, query.Get("start"))
	assert.NotEmpty(t, query.Get("end"))

	assert.Contains(t, stdout, "PATTERN")
	assert.Contains(t, stdout, "SAMPLES")
	assert.Contains(t, stdout, "level=error")
	assert.Contains(t, stdout, "3") // 1 + 2
}

func TestQueryPatternsCmd_StructuredOutput(t *testing.T) {
	want := `{"status":"success","data":[
{"pattern":"alpha <_>","samples":[[1711839260,2],[1711839270,3]],"totalCount":5},
{"pattern":"zebra <_>","level":"info","samples":[[1711839260,5]],"totalCount":5},
{"pattern":"<_> level=error <_>","level":"error","samples":[[1711839260,1],[1711839270,2]],"totalCount":3},
{"pattern":"empty <_>","samples":[[],[1711839260]],"totalCount":0}
]}`
	for _, output := range []string{"json", "yaml"} {
		t.Run(output, func(t *testing.T) {
			_, stdout, err := execQueryPatternsCmd(t, []string{`{job="app"}`, "--since", "30m", "-o", output})
			require.NoError(t, err)
			if output == "yaml" {
				converted, err := yaml.YAMLToJSON([]byte(stdout))
				require.NoError(t, err)
				stdout = string(converted)
			}
			assert.JSONEq(t, want, stdout)
		})
	}
}

func TestQueryPatternsCmd_DefaultsToOneHourWindowWhenNoTimeFlagsGiven(t *testing.T) {
	before := time.Now()
	captured, _, err := execQueryPatternsCmd(t, []string{`{job="varlogs"}`})
	after := time.Now()
	require.NoError(t, err)

	query, ok := captured[patternsPath]
	require.True(t, ok, "expected a request to %s, got %v", patternsPath, captured)

	startNanos, err := strconv.ParseInt(query.Get("start"), 10, 64)
	require.NoError(t, err)
	endNanos, err := strconv.ParseInt(query.Get("end"), 10, 64)
	require.NoError(t, err)

	start := time.Unix(0, startNanos)
	end := time.Unix(0, endNanos)

	assert.WithinDuration(t, before, end, 5*time.Second, "end should default to now")
	assert.WithinDuration(t, before.Add(-time.Hour), start, 5*time.Second, "start should default to a 1h lookback")
	assert.False(t, end.After(after.Add(time.Second)), "end should not be in the future relative to test execution")
}

func TestQueryPatternsCmd_PassesStepThrough(t *testing.T) {
	captured, _, err := execQueryPatternsCmd(t, []string{`{job="varlogs"}`, "--since", "1h", "--step", "30s"})
	require.NoError(t, err)

	query, ok := captured[patternsPath]
	require.True(t, ok, "expected a request to %s, got %v", patternsPath, captured)
	assert.Equal(t, "30s", query.Get("step"))
}

func TestQueryPatternsCmd_RequiresExpr(t *testing.T) {
	_, _, err := execQueryPatternsCmd(t, nil)
	require.Error(t, err)
}

// Loki's patterns endpoint accepts step as either a duration string ("30s")
// or a bare float number of seconds ("30", "1.5") — using shared.ParseTimes
// (which validates --step through Go-duration-only syntax) instead of
// shared.ParseTimeRange would reject the latter before any request is sent.
func TestQueryPatternsCmd_AcceptsBareSecondsStep(t *testing.T) {
	captured, _, err := execQueryPatternsCmd(t, []string{`{job="varlogs"}`, "--since", "1h", "--step", "30"})
	require.NoError(t, err)

	query, ok := captured[patternsPath]
	require.True(t, ok, "expected a request to %s, got %v", patternsPath, captured)
	assert.Equal(t, "30", query.Get("step"))
}

func TestQueryPatternsCmd_WideOutputAddsLevelColumn(t *testing.T) {
	_, table, err := execQueryPatternsCmd(t, []string{`{job="varlogs"}`, "--since", "1h", "-o", "table"})
	require.NoError(t, err)
	_, wide, err := execQueryPatternsCmd(t, []string{`{job="varlogs"}`, "--since", "1h", "-o", "wide"})
	require.NoError(t, err)

	assert.NotContains(t, table, "LEVEL")
	assert.Contains(t, wide, "LEVEL")
	assert.Contains(t, wide, "error")
	assert.Contains(t, wide, "info")
}

func TestQueryPatternsCmd_LevelFilterEmptyResultSaysFilterDidIt(t *testing.T) {
	_, stdout, stderr, err := execQueryPatternsCmdWithStderr(t, []string{`{job="varlogs"}`, "--since", "1h", "--level", "eror"})
	require.NoError(t, err)
	assert.Empty(t, stderr, "table output carries the message itself; it must not be repeated on stderr")
	assert.Contains(t, stdout, "No patterns match --level eror")
	assert.Contains(t, stdout, "levels error, info")
	assert.NotContains(t, stdout, "may prune")
}

func TestQueryPatternsCmd_LevelFilterEmptyStructuredOutputWarnsOnStderr(t *testing.T) {
	_, stdout, stderr, err := execQueryPatternsCmdWithStderr(t, []string{`{job="varlogs"}`, "--since", "1h", "--level", "eror", "-o", "json"})
	require.NoError(t, err)
	assert.JSONEq(t, `{"status":"success","data":[]}`, stdout)
	assert.Contains(t, stderr, "No patterns match --level eror")

	_, _, stderr, err = execQueryPatternsCmdWithStderr(t, []string{`{job="varlogs"}`, "--since", "1h", "--level", "error", "-o", "json"})
	require.NoError(t, err)
	assert.Empty(t, stderr, "no warning when the filter kept patterns")
}

func TestQueryPatternsCmd_LevelFilterKeepsLevelColumnInWide(t *testing.T) {
	_, stdout, err := execQueryPatternsCmd(t, []string{`{job="varlogs"}`, "--since", "1h", "--level", "error", "-o", "wide"})
	require.NoError(t, err)
	assert.Contains(t, stdout, "level=error")
	assert.NotContains(t, stdout, "zebra")
}

// requestsMadeBy runs query-patterns against a server that counts every request
// (including the cloud-stack probe), to prove invalid input fails before any I/O.
func requestsMadeBy(t *testing.T, args []string) (int, error) {
	t.Helper()

	var requests atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, `{"message":"unexpected request"}`, http.StatusNotFound)
	}))
	defer srv.Close()

	loader := &providers.ConfigLoader{}
	loader.SetConfigFile(writePatternsTestConfig(t, `
contexts:
  default:
    grafana:
      server: "`+srv.URL+`"
      token: "test-token"
      org-id: 1
      tls:
        insecure-skip-verify: true
current-context: default
`))

	root := &cobra.Command{Use: "test"}
	root.AddCommand(dsloki.QueryPatternsCmd(loader))
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(append([]string{"query-patterns", "-d", "loki-uid"}, args...))

	err := root.Execute()
	return int(requests.Load()), err
}

func TestQueryPatternsCmd_RejectsStaticallyInvalidInputBeforeAnyIO(t *testing.T) {
	tests := map[string]struct {
		args    []string
		wantErr string
	}{
		"empty selector":            {[]string{""}, "stream selector is required"},
		"whitespace selector":       {[]string{"   "}, "stream selector is required"},
		"selector with line filter": {[]string{`{job="x"} |= "err"`}, "bare stream selector"},
		"metric expression":         {[]string{`rate({job="x"}[5m])`}, "bare stream selector"},
		"step zero":                 {[]string{`{job="x"}`, "--step", "0"}, "invalid --step"},
		"step negative":             {[]string{`{job="x"}`, "--step", "-1"}, "invalid --step"},
		"step negative duration":    {[]string{`{job="x"}`, "--step", "-5s"}, "invalid --step"},
		"step zero duration":        {[]string{`{job="x"}`, "--step", "0s"}, "invalid --step"},
		"unquoted matcher value":    {[]string{`{job=x}`}, "invalid stream selector"},
		"invalid regex":             {[]string{`{job=~"["}`}, "invalid stream selector"},
		"two selectors":             {[]string{`{job="x"} {env="prod"}`}, "invalid stream selector"},
		"step garbage":              {[]string{`{job="x"}`, "--step", "bogus"}, "invalid --step"},
		"step fractional duration":  {[]string{`{job="x"}`, "--step", "1.5h"}, "invalid --step"},
		"step infinite":             {[]string{`{job="x"}`, "--step", "Inf"}, "invalid --step"},
		"reversed range":            {[]string{`{job="x"}`, "--from", "now", "--to", "now-1h"}, "must be before"},
		"malformed time":            {[]string{`{job="x"}`, "--from", "not-a-time", "--to", "now"}, "invalid --from"},
		"from without to":           {[]string{`{job="x"}`, "--from", "now-1h"}, "--to is required"},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			requests, err := requestsMadeBy(t, tt.args)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
			assert.Zero(t, requests, "no request, including config/datasource discovery, may precede validation")
		})
	}
}

func TestQueryPatternsCmd_AcceptsDocumentedStepForms(t *testing.T) {
	for _, step := range []string{"30s", "1m", "1d", "1w", "30", "1.5"} {
		captured, _, err := execQueryPatternsCmd(t, []string{`{job="varlogs"}`, "--since", "1h", "--step", step})
		require.NoError(t, err, step)
		assert.Equal(t, step, captured[patternsPath].Get("step"), step)
	}
}

func TestQueryPatternsCmd_AcceptsSelectorWithWhitespaceAndMultipleMatchers(t *testing.T) {
	_, _, err := execQueryPatternsCmd(t, []string{`  { job="varlogs", namespace=~"a|b" }  `, "--since", "1h"})
	require.NoError(t, err)
}

func TestQueryPatternsCmd_LevelFilter(t *testing.T) {
	tests := map[string]struct {
		args []string
		want []string
	}{
		"single level":           {[]string{"--level", "error"}, []string{"<_> level=error <_>"}},
		"case insensitive":       {[]string{"--level", "ERROR"}, []string{"<_> level=error <_>"}},
		"comma separated":        {[]string{"--level", "error,info"}, []string{"zebra <_>", "<_> level=error <_>"}},
		"repeated flag":          {[]string{"--level", "error", "--level", "info"}, []string{"zebra <_>", "<_> level=error <_>"}},
		"level without patterns": {[]string{"--level", "debug"}, nil},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			args := append([]string{`{job="varlogs"}`, "--since", "1h", "-o", "json"}, tt.args...)
			_, stdout, err := execQueryPatternsCmd(t, args)
			require.NoError(t, err)

			var resp struct {
				Data []struct {
					Pattern string `json:"pattern"`
				} `json:"data"`
			}
			require.NoError(t, json.Unmarshal([]byte(stdout), &resp))
			require.NotNil(t, resp.Data, "data must be an empty array, not null")
			got := make([]string, 0, len(resp.Data))
			for _, p := range resp.Data {
				got = append(got, p.Pattern)
			}
			assert.ElementsMatch(t, tt.want, got)
		})
	}
}

func TestQueryPatternsCmd_LevelWarningAliasesWarn(t *testing.T) {
	levels, err := dsloki.NormalizePatternsLevels([]string{" Warning ", "warn", "ERROR"})
	require.NoError(t, err)
	assert.Equal(t, []string{"warn", "error"}, levels)
}

// pflag's StringSlice reads an explicit empty value as a zero-length slice, so
// each of these must be rejected from the raw occurrences, not the parsed list.
func TestQueryPatternsCmd_RejectsEmptyLevelBeforeAnyIO(t *testing.T) {
	tests := map[string][]string{
		"trailing comma":           {"--level", "error,"},
		"leading comma":            {"--level", ",error"},
		"double comma":             {"--level=error,,warn"},
		"explicit empty":           {"--level="},
		"empty separate arg":       {"--level", ""},
		"whitespace only":          {"--level", "  "},
		"value then empty":         {"--level=error", "--level="},
		"empty then value":         {"--level=", "--level=error"},
		"comma list then empty":    {"--level=error,warn", "--level="},
		"empty among valid values": {"--level=error", "--level=", "--level=warn"},
	}

	for name, flags := range tests {
		t.Run(name, func(t *testing.T) {
			requests, err := requestsMadeBy(t, append([]string{`{job="x"}`}, flags...))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "invalid --level")
			assert.Zero(t, requests, "no request, including config/datasource discovery, may precede validation")
		})
	}
}
