//nolint:testpackage // Tests verify unexported command constructor wiring.
package metrics

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/query/prometheus"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFilterMetricNames(t *testing.T) {
	names := []string{
		"http_requests_total",
		"http_request_duration_seconds_bucket",
		"app_cartservice_new_carts_created_total",
		"up",
	}

	tests := []struct {
		name     string
		prefix   string
		suffix   string
		contains string
		want     []string
	}{
		{
			name: "no filters returns all",
			want: names,
		},
		{
			name:   "prefix",
			prefix: "http_",
			want:   []string{"http_requests_total", "http_request_duration_seconds_bucket"},
		},
		{
			name:   "suffix",
			suffix: "_total",
			want:   []string{"http_requests_total", "app_cartservice_new_carts_created_total"},
		},
		{
			name:     "contains",
			contains: "cart",
			want:     []string{"app_cartservice_new_carts_created_total"},
		},
		{
			name:     "filters combine with AND",
			prefix:   "http_",
			suffix:   "_total",
			contains: "requests",
			want:     []string{"http_requests_total"},
		},
		{
			name:   "no match yields empty",
			prefix: "nomatch_",
			want:   []string{},
		},
		{
			name:     "case sensitive",
			contains: "CART",
			want:     []string{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := filterMetricNames(names, tc.prefix, tc.suffix, tc.contains)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestListCmd_Flags(t *testing.T) {
	cmd := listCmd(nil)
	require.Equal(t, "list-names", cmd.Name())

	for _, name := range []string{"datasource", "match", "prefix", "suffix", "contains", "limit", "output"} {
		assert.NotNil(t, cmd.Flags().Lookup(name), "missing flag --%s", name)
	}

	// Name filters are provider-specific options and must not have shorthands
	// (docs/design/command-naming.md#name-arguments-and-flags).
	for _, name := range []string{"match", "prefix", "suffix", "contains", "limit"} {
		assert.Empty(t, cmd.Flags().Lookup(name).Shorthand, "--%s must not have a shorthand", name)
	}
}

const listNamesPath = "/api/datasources/uid/prom-uid/resources/api/v1/label/__name__/values"

// listPayload mirrors the gcx.list envelope for decoding stdout.
type listPayload struct {
	Type  string `json:"type"`
	Items []struct {
		Name string `json:"name"`
	} `json:"items"`
	Metadata struct {
		Truncated bool `json:"truncated"`
		Limits    struct {
			Requested *int `json:"requested"`
		} `json:"limits"`
		Counts struct {
			Returned int  `json:"returned"`
			Total    *int `json:"total"`
		} `json:"counts"`
		Filters struct {
			Applied   map[string]any `json:"applied"`
			Available []string       `json:"available"`
		} `json:"filters"`
		Next *string `json:"next"`
	} `json:"metadata"`
}

// names returns the item names.
func (p *listPayload) names() []string {
	out := make([]string, 0, len(p.Items))
	for _, it := range p.Items {
		out = append(out, it.Name)
	}
	return out
}

// runListCmd executes the list command against a capture server returning the
// given metric names. It reports the captured query values per path along
// with the decoded stdout payload and stderr text.
func runListCmd(t *testing.T, names []string, args ...string) (map[string]url.Values, *listPayload, string, error) {
	t.Helper()

	captured, out, stderr, execErr := execList(t, names, args...)

	var resp *listPayload
	if execErr == nil && len(out) > 0 {
		resp = &listPayload{}
		require.NoError(t, json.Unmarshal(out, resp))
	}
	return captured, resp, stderr, execErr
}

// runListRaw runs the command successfully and returns its raw stdout.
func runListRaw(t *testing.T, names []string, args ...string) string {
	t.Helper()
	_, out, _, err := execList(t, names, args...)
	require.NoError(t, err)
	return string(out)
}

// execList runs list-names against a capture server and returns the captured
// queries, raw stdout and stderr.
func execList(t *testing.T, names []string, args ...string) (map[string]url.Values, []byte, string, error) {
	t.Helper()

	captured := map[string]url.Values{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bootdata" || r.URL.Path == "/apis/iam.grafana.app/v0alpha1/whoami" {
			http.Error(w, `{"message":"not a cloud stack"}`, http.StatusNotFound)
			return
		}
		captured[r.URL.Path] = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		assert.NoError(t, json.NewEncoder(w).Encode(prometheus.LabelsResponse{Status: "success", Data: names}))
	}))
	defer srv.Close()

	f, err := os.CreateTemp(t.TempDir(), "gcx-metrics-config-*.yaml")
	require.NoError(t, err)
	_, err = f.WriteString(`
contexts:
  default:
    grafana:
      server: "` + srv.URL + `"
      token: "test-token"
      org-id: 1
      tls:
        insecure-skip-verify: true
current-context: default
`)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	loader := &providers.ConfigLoader{}
	loader.SetConfigFile(f.Name())

	cmd := listCmd(loader)
	root := &cobra.Command{Use: "test"}
	root.AddCommand(cmd)

	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(append([]string{"list-names", "-d", "prom-uid", "-o", "json"}, args...))

	execErr := root.Execute()
	return captured, stdout.Bytes(), stderr.String(), execErr
}

func TestListCmd_MatchReachesRequest(t *testing.T) {
	captured, resp, _, err := runListCmd(t,
		[]string{"up", "http_requests_total"},
		"--match", `{job="api"}`, "--match", `{job="worker"}`,
	)
	require.NoError(t, err)

	query, ok := captured[listNamesPath]
	require.True(t, ok, "expected a request to %s, got %v", listNamesPath, captured)
	assert.Equal(t, []string{`{job="api"}`, `{job="worker"}`}, query["match[]"])
	require.NotNil(t, resp)
	assert.Equal(t, []string{"up", "http_requests_total"}, resp.names())
	// --match narrows the list, so it is a filter; --datasource is scope.
	assert.Equal(t, map[string]any{"--match": []any{`{job="api"}`, `{job="worker"}`}}, resp.Metadata.Filters.Applied)
	assert.Equal(t, []string{"--contains", "--match", "--prefix", "--suffix"}, resp.Metadata.Filters.Available)
}

func TestListCmd_LimitTruncatesWithMetadataAndHint(t *testing.T) {
	names := []string{"a_total", "b_total", "c_total", "d_total", "e_total"}

	captured, resp, stderr, err := runListCmd(t, names, "--limit", "2")
	require.NoError(t, err)
	require.Contains(t, captured, listNamesPath)
	require.NotNil(t, resp)
	assert.Equal(t, []string{"a_total", "b_total"}, resp.names())

	// Truncation must be machine-legible in the payload itself.
	assert.Equal(t, "gcx.list", resp.Type)
	assert.True(t, resp.Metadata.Truncated)
	assert.Equal(t, 2, resp.Metadata.Counts.Returned)
	require.NotNil(t, resp.Metadata.Counts.Total)
	assert.Equal(t, 5, *resp.Metadata.Counts.Total)
	require.NotNil(t, resp.Metadata.Limits.Requested)
	assert.Equal(t, 2, *resp.Metadata.Limits.Requested)
	require.NotNil(t, resp.Metadata.Next)
	// On Windows `go test` renders the command PowerShell-quoted.
	wantLimit := "--limit 0"
	if runtime.GOOS == "windows" {
		wantLimit = "'--limit' '0'"
	}
	assert.Contains(t, *resp.Metadata.Next, wantLimit)
	assert.Contains(t, stderr, "showing first 2 of 5")

	_, resp, stderr, err = runListCmd(t, names, "--limit", "0")
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Len(t, resp.Items, 5)
	assert.False(t, resp.Metadata.Truncated)
	assert.Nil(t, resp.Metadata.Next)
	assert.Nil(t, resp.Metadata.Limits.Requested)
	assert.NotContains(t, stderr, "showing first")
}

// TestListCmd_MetadataSurvivesFieldSelection guards the truncation signal on
// the --json path agent mode steers consumers toward: the payload must carry
// metadata even under field selection (round 3 review on #1050).
func TestListCmd_MetadataSurvivesFieldSelection(t *testing.T) {
	names := []string{"a_total", "b_total", "c_total", "d_total", "e_total"}

	_, resp, _, err := runListCmd(t, names, "--limit", "2", "--json", "name")
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, []string{"a_total", "b_total"}, resp.names())
	assert.True(t, resp.Metadata.Truncated, "metadata must survive --json field selection")
	assert.Equal(t, 2, resp.Metadata.Counts.Returned)
}

// TestListCmd_EnvelopeJSON pins the whole gcx.list envelope of a complete page.
func TestListCmd_EnvelopeJSON(t *testing.T) {
	stdout := runListRaw(t, []string{"up", "down"}, "--prefix", "u")
	assert.JSONEq(t, `{"type":"gcx.list","schema_version":"1",
		"metadata":{"truncated":false,"limits":{"requested":100,"hardcap":null},
		"counts":{"returned":1,"total":1},
		"filters":{"applied":{"--prefix":"u"},"available":["--contains","--match","--prefix","--suffix"]},
		"next":null,"warnings":[],"context":{}},
		"items":[{"name":"up"}]}`, stdout)
}

// TestListCmd_TableOutputIsUnchanged keeps the table codec on the display
// value: one METRIC column, one name per row, no envelope keys.
func TestListCmd_TableOutputIsUnchanged(t *testing.T) {
	stdout := runListRaw(t, []string{"up", "down"}, "-o", "table")
	assert.Contains(t, stdout, "METRIC")
	assert.Contains(t, stdout, "up")
	assert.Contains(t, stdout, "down")
	assert.NotContains(t, stdout, "gcx.list")
	assert.NotContains(t, stdout, "metadata")
}

// TestListCmd_YAMLKeyOrder pins the gcx.list key order in YAML output.
func TestListCmd_YAMLKeyOrder(t *testing.T) {
	stdout := runListRaw(t, []string{"up"}, "-o", "yaml")
	last := -1
	for _, key := range []string{"\ntype: ", "\nschema_version: ", "\nmetadata:", "\nitems:"} {
		idx := strings.Index("\n"+stdout, key)
		require.Greater(t, idx, last, "key %q out of order in:\n%s", key, stdout)
		last = idx
	}
}

func TestListCmd_RejectsPositionalArgs(t *testing.T) {
	captured, _, _, err := runListCmd(t, []string{"up"}, `{job="api"}`)
	require.Error(t, err)
	assert.Empty(t, captured, "no request should be made when args are rejected")
}

// TestListCmd_FiltersReachOutput drives each name filter through the command
// so a swapped flag binding cannot pass the suite (round 3 review on #1050).
func TestListCmd_FiltersReachOutput(t *testing.T) {
	names := []string{"http_requests_total", "http_request_duration_seconds_bucket", "app_carts_created_total", "up"}

	tests := []struct {
		name string
		args []string
		want []string
	}{
		{
			name: "prefix",
			args: []string{"--prefix", "http_"},
			want: []string{"http_requests_total", "http_request_duration_seconds_bucket"},
		},
		{
			name: "suffix",
			args: []string{"--suffix", "_total"},
			want: []string{"http_requests_total", "app_carts_created_total"},
		},
		{
			name: "contains",
			args: []string{"--contains", "carts"},
			want: []string{"app_carts_created_total"},
		},
		{
			name: "combined filters AND",
			args: []string{"--prefix", "http_", "--suffix", "_total", "--contains", "requests"},
			want: []string{"http_requests_total"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, resp, _, err := runListCmd(t, names, tc.args...)
			require.NoError(t, err)
			require.NotNil(t, resp)
			assert.Equal(t, tc.want, resp.names())
		})
	}
}

func TestFilterMetricNames_NilInputYieldsEmptySlice(t *testing.T) {
	got := filterMetricNames(nil, "", "", "")
	require.NotNil(t, got, "data must serialize as [] rather than null")
	assert.Empty(t, got)
}

func TestListCmd_RejectsExplicitlyEmptyFilters(t *testing.T) {
	for _, flag := range []string{"prefix", "suffix", "contains"} {
		t.Run(flag, func(t *testing.T) {
			captured, _, _, err := runListCmd(t, []string{"up"}, "--"+flag, "")
			require.Error(t, err)
			assert.Contains(t, err.Error(), "invalid --"+flag)
			assert.Empty(t, captured)
		})
	}
}

func TestListCmd_InvalidMatchSelectorFailsBeforeAnyRequest(t *testing.T) {
	captured, _, _, err := runListCmd(t, []string{"up"}, "--match", `{job="api"`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid --match selector")
	assert.Empty(t, captured)
}

func TestListCmd_RejectsNegativeLimit(t *testing.T) {
	captured, _, _, err := runListCmd(t, []string{"up"}, "--limit", "-1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--limit")
	assert.Empty(t, captured)
}
