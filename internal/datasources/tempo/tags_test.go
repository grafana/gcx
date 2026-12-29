package tempo_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	cmdtempo "github.com/grafana/gcx/internal/datasources/tempo"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers"
	querytempo "github.com/grafana/gcx/internal/query/tempo"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLabelsCmd_TagValuesLLM(t *testing.T) {
	var valuesCalls int

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bootdata", "/apis/iam.grafana.app/v0alpha1/whoami":
			http.Error(w, `{"message":"not a cloud stack"}`, http.StatusNotFound)
		case "/api/datasources/proxy/uid/tempo-uid/api/v2/search/tag/resource.service.name/values":
			valuesCalls++
			assert.Equal(t, querytempo.AcceptLLM, r.Header.Get("Accept"))
			w.Header().Set("Content-Type", "application/vnd.grafana.llm+json")
			_, err := w.Write([]byte(`{"tagValues":{"string":["frontend","backend"]},"metrics":{"inspectedBytes":123}}`))
			assert.NoError(t, err)
		default:
			t.Fatalf("unexpected request path: %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	cfgFile := writeTempoTestConfig(t, `
contexts:
  default:
    grafana:
      server: "`+srv.URL+`"
      token: "test-token"
      org-id: 1
      tls:
        insecure-skip-verify: true
    datasources:
      tempo: tempo-uid
current-context: default
`)

	loader := &providers.ConfigLoader{}
	loader.SetConfigFile(cfgFile)

	cmd := cmdtempo.LabelsCmd(loader)
	root := &cobra.Command{Use: "test"}
	root.AddCommand(cmd)

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs([]string{"tags", "-l", "service.name", "--scope", "resource", "--llm", "-o", "json"})

	err := root.Execute()
	require.NoError(t, err)
	assert.Equal(t, 1, valuesCalls)
	assert.Contains(t, stdout.String(), `"tagValues": {`)
	assert.Contains(t, stdout.String(), `"string": [`)
	assert.Contains(t, stdout.String(), `"frontend"`)
	assert.Empty(t, stderr.String())
}

const (
	tempoTagsPath      = "/api/datasources/proxy/uid/tempo-uid/api/v2/search/tags"
	tempoTagValuesPath = "/api/datasources/proxy/uid/tempo-uid/api/v2/search/tag/service.name/values"
)

// runTempoLabelsCmd executes the labels command against a capture server and
// returns the request query values recorded per path.
func runTempoLabelsCmd(t *testing.T, args ...string) (map[string]url.Values, error) {
	t.Helper()
	_, captured, err := execTempoLabelsCmd(t, args...)
	return captured, err
}

// execTempoLabelsCmd also returns every request path seen, including
// config-loading calls such as /bootdata.
func execTempoLabelsCmd(t *testing.T, args ...string) ([]string, map[string]url.Values, error) {
	t.Helper()

	var requests []string
	captured := map[string]url.Values{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.Path)
		if r.URL.Path == "/bootdata" || r.URL.Path == "/apis/iam.grafana.app/v0alpha1/whoami" {
			http.Error(w, `{"message":"not a cloud stack"}`, http.StatusNotFound)
			return
		}
		captured[r.URL.Path] = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		body := `{"scopes":[{"name":"resource","tags":["service.name"]}]}`
		if r.URL.Path == tempoTagValuesPath {
			body = `{"tagValues":[{"type":"string","value":"frontend"}]}`
		}
		_, err := w.Write([]byte(body))
		assert.NoError(t, err)
	}))
	defer srv.Close()

	cfgFile := writeTempoTestConfig(t, `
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

	root := &cobra.Command{Use: "test"}
	root.AddCommand(cmdtempo.LabelsCmd(loader))

	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(append([]string{"labels", "-d", "tempo-uid", "-o", "json"}, args...))

	err := root.Execute()
	return requests, captured, err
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
			name: "tags without a range send no start or end",
			path: tempoTagsPath,
		},
		{
			name:      "tags send the range in Unix seconds",
			args:      []string{"--from", from, "--to", to},
			path:      tempoTagsPath,
			wantStart: fromSeconds,
			wantEnd:   toSeconds,
		},
		{
			name:      "a sub-second range does not collapse",
			args:      []string{"--since", "500ms", "--to", "2026-01-01T00:00:00.750Z"},
			path:      tempoTagsPath,
			wantStart: fromSeconds,
			wantEnd:   "1767225601",
		},
		{
			name:      "a sub-second range across a second boundary covers the tail",
			args:      []string{"--since", "500ms", "--to", "2026-01-01T00:00:01.250Z"},
			path:      tempoTagsPath,
			wantStart: fromSeconds,
			wantEnd:   "1767225602",
		},
		{
			name:      "a one second fractional range covers its tail",
			args:      []string{"--since", "1s", "--to", "2026-01-01T00:00:01.750Z"},
			path:      tempoTagsPath,
			wantStart: fromSeconds,
			wantEnd:   "1767225602",
		},
		{
			name:      "a fractional range just under seven days stays within the limit",
			args:      []string{"--from", "2026-01-01T00:00:00.750Z", "--to", "2026-01-08T00:00:00.250Z"},
			path:      tempoTagsPath,
			wantStart: fromSeconds,
			wantEnd:   "1767830400",
		},
		{
			name:      "a fractional end just after the epoch is accepted",
			args:      []string{"--from", "0", "--to", "0.75"},
			path:      tempoTagsPath,
			wantStart: "1",
			wantEnd:   "2",
		},
		{
			name:      "a seven day range with fractional bounds keeps its length",
			args:      []string{"--since", "7d", "--to", "2026-01-08T00:00:00.750Z"},
			path:      tempoTagsPath,
			wantStart: fromSeconds,
			wantEnd:   "1767830400",
		},
		{
			name:      "an epoch start is sent as 1 because Tempo reads 0 as unset",
			args:      []string{"--from", "0", "--to", to},
			path:      tempoTagsPath,
			wantStart: "1",
			wantEnd:   toSeconds,
		},
		{
			name: "tag values without a range send no start or end",
			args: []string{"-l", "service.name"},
			path: tempoTagValuesPath,
		},
		{
			name:      "tag values send the range in Unix seconds",
			args:      []string{"-l", "service.name", "--since", "24h", "--to", to},
			path:      tempoTagValuesPath,
			wantStart: fromSeconds,
			wantEnd:   toSeconds,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			captured, err := runTempoLabelsCmd(t, tc.args...)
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
	captured, err := runTempoLabelsCmd(t, "--to", "now")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--from is required")
	assert.Empty(t, captured)
}

func TestLabelsCmd_BadTimeFlagsFailBeforeAnyRequest(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{name: "empty since", args: []string{"--since", ""}, wantErr: "invalid --since: value is empty"},
		{name: "empty from", args: []string{"--from", "", "--to", "now"}, wantErr: "invalid --from: value is empty"},
		{name: "invalid from", args: []string{"--from", "not-a-time", "--to", "now"}, wantErr: "invalid --from time"},
		{name: "from without to", args: []string{"--from", "now-1h"}, wantErr: "--to is required"},
		{name: "range before the epoch", args: []string{"--from=-3600", "--to=-1"}, wantErr: "ends at or before"},
		{name: "range ending at the epoch", args: []string{"--from=-3600", "--to", "0"}, wantErr: "ends at or before"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			requests, _, err := execTempoLabelsCmd(t, tc.args...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
			var usageErr *gcxerrors.UsageError
			require.ErrorAs(t, err, &usageErr, "time flag errors are usage errors (exit 2)")
			assert.Empty(t, requests, "no request of any kind, including config loading, should be made")
		})
	}
}
