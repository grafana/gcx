package alert_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/providers/alert"
	"github.com/grafana/gcx/internal/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/yaml"
)

const validRuleGroup = `name: api
interval: 1m
query_offset: 30s
limit: 4
labels:
  team: platform
rules:
  - alert: Down
    expr: up == 0
  - record: job:up:sum
    expr: sum(up)
`

func TestRuleImportInput_DecodesAcceptedShapes(t *testing.T) {
	tests := []struct {
		name           string
		input          string
		wantGroups     int
		wantNamespaces int
		wantErr        string
	}{
		{name: "groups file", input: "groups:\n  - " + strings.ReplaceAll(validRuleGroup, "\n", "\n    "), wantGroups: 1},
		{name: "bare group", input: validRuleGroup, wantGroups: 1},
		{name: "namespace map", input: "production:\n  - " + strings.ReplaceAll(validRuleGroup, "\n", "\n    "), wantNamespaces: 1},
		{name: "mixed groups and namespace", input: "groups: []\nproduction: []\n", wantErr: "mixes"},
		{name: "mixed group and namespace", input: "name: api\nrules: []\nproduction: []\n", wantErr: "mixes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var input alert.RulerUpsertInput
			err := yaml.Unmarshal([]byte(tt.input), &input)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			if tt.wantNamespaces > 0 {
				assert.Len(t, input.Namespaces, tt.wantNamespaces)
				return
			}
			groups, err := input.RuleGroups()
			require.NoError(t, err)
			assert.Len(t, groups, tt.wantGroups)
		})
	}
}

func TestRuleImportsUpsert_FileSelectionErrorsAreUsageErrors(t *testing.T) {
	setAgentMode(t, false)
	tests := []struct {
		name    string
		args    []string
		input   string
		wantErr string
	}{
		{name: "groups file needs namespace", args: []string{"rule-imports", "upsert", "-f", "-"}, input: validRuleGroup, wantErr: "NAMESPACE is required"},
		{name: "namespace missing from map", args: []string{"rule-imports", "upsert", "missing", "-f", "-"}, input: "production: []\n", wantErr: `namespace "missing" is not present`},
		{name: "missing source", args: []string{"rule-imports", "upsert"}, wantErr: "is required"},
		{name: "two sources", args: []string{"rule-imports", "upsert", "-f", "-", "--from-datasource", "ds"}, wantErr: "mutually exclusive"},
		{name: "group without datasource", args: []string{"rule-imports", "upsert", "ns", "-f", "-", "--group", "g"}, wantErr: "--group requires --from-datasource"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stdout, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(rejectAPICalls(t)), tt.args, tt.input)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
			assert.Empty(t, stdout)
			if strings.Contains(tt.wantErr, "NAMESPACE") || strings.Contains(tt.wantErr, "required") || strings.Contains(tt.wantErr, "mutually") {
				assert.Equal(t, gcxerrors.ExitUsageError, exitCodeOf(err))
			}
		})
	}
}

func TestRuleImportClient_UpsertHeadersAndGroupFields(t *testing.T) {
	var got recordedRequest
	server := httptest.NewServer(recordRequests(t, &got, http.StatusAccepted, `{}`))
	t.Cleanup(server.Close)
	client, err := alert.NewRuleImportClient(config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}})
	require.NoError(t, err)

	group := alert.RulerRuleGroup{
		Name: "api", Interval: "1m", QueryOffset: "30s", Limit: 4,
		Labels: map[string]string{"team": "platform"},
		Rules:  []alert.RulerRule{{Alert: "Down", Expr: "up == 0"}},
	}
	opts := alert.RuleImportOptions{
		Datasource: "prom", TargetDatasource: "mimir", FolderUID: "parent",
		PauseAlertRules: true, PauseRecordingRules: true,
		ExtraLabels: "env=prod,team=alerting", NotificationSettings: `{"receiver":"default"}`,
		ExecErrState: "KeepLast", VersionMessage: "import v1",
	}
	require.NoError(t, client.UpsertNamespace(t.Context(), "production", []alert.RulerRuleGroup{group}, opts))

	assert.Equal(t, http.MethodPost, got.method)
	assert.Equal(t, "/api/convert/prometheus/config/v1/rules", got.path)
	wantHeaders := map[string]string{
		"X-Grafana-Alerting-Datasource-Uid":         "prom",
		"X-Grafana-Alerting-Target-Datasource-Uid":  "mimir",
		"X-Grafana-Alerting-Folder-Uid":             "parent",
		"X-Grafana-Alerting-Alert-Rules-Paused":     "true",
		"X-Grafana-Alerting-Recording-Rules-Paused": "true",
		"X-Grafana-Alerting-Extra-Labels":           "env=prod,team=alerting",
		"X-Grafana-Alerting-Notification-Settings":  `{"receiver":"default"}`,
		"X-Grafana-Alerting-Exec-Err-State":         "KeepLast",
		"X-Grafana-Alerting-Version-Message":        "import v1",
	}
	for name, want := range wantHeaders {
		assert.Equal(t, want, got.header.Get(name), name)
	}
	var body map[string][]alert.RulerRuleGroup
	require.NoError(t, json.Unmarshal(got.body, &body))
	assert.Equal(t, group, body["production"][0])
}

func TestRuleImportsUpsert_ValidatesHeaderFlagsBeforeRequest(t *testing.T) {
	setAgentMode(t, false)
	tests := []struct {
		name string
		flag []string
		err  string
	}{
		{name: "empty extra label key", flag: []string{"--extra-label", "=v"}, err: "empty key"},
		{name: "extra label comma", flag: []string{"--extra-label", "k=v,x"}, err: "cannot contain ','"},
		{name: "extra label equals", flag: []string{"--extra-label", "k=v=x"}, err: "cannot contain another '='"},
		{name: "invalid notification JSON", flag: []string{"--notification-settings", "{"}, err: "valid JSON"},
		{name: "invalid exec state", flag: []string{"--exec-err-state", "ok"}, err: "must be one of"},
		{name: "long version message", flag: []string{"--version-message", strings.Repeat("x", 501)}, err: "at most 500"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := append([]string{"rule-imports", "upsert", "ns", "-f", "-"}, tt.flag...)
			_, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(rejectAPICalls(t)), args, validRuleGroup)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.err)
			assert.Equal(t, gcxerrors.ExitUsageError, exitCodeOf(err))
		})
	}
}

func TestRuleImportsUpsert_PostsNamespacesInSortedOrderAndReportsPartialFailure(t *testing.T) {
	setAgentMode(t, true)
	var order []string
	loader := newAlertFixture(t, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		var namespaces map[string][]alert.RulerRuleGroup
		if !assert.NoError(t, json.Unmarshal(body, &namespaces)) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		for namespace := range namespaces {
			order = append(order, namespace)
			if namespace == "beta" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"message":"bad beta"}`)
				return
			}
		}
		w.WriteHeader(http.StatusAccepted)
	})
	input := `zeta:
  - name: api
    rules:
      - alert: Down
        expr: up == 0
      - record: job:up:sum
        expr: sum(up)
beta:
  - name: api
    rules:
      - alert: Down
        expr: up == 0
      - record: job:up:sum
        expr: sum(up)
`
	stdout, stderr, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(loader),
		[]string{"rule-imports", "upsert", "-f", "-"}, input)

	require.Error(t, err)
	assert.Equal(t, []string{"beta", "zeta"}, order)
	var emitted *gcxerrors.EmittedError
	require.ErrorAs(t, err, &emitted)
	assert.Equal(t, gcxerrors.ExitPartialFailure, emitted.Code)
	doc, ok := decodeSingleJSONDocument(t, stdout).(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "gcx.mutation_batch", doc["type"])
	assert.Contains(t, stderr, `Imported 1 group(s) (2 rule(s)) into namespace "zeta"`)
}

func TestRuleImportsUpsert_AllFailuresReturnRawError(t *testing.T) {
	setAgentMode(t, true)
	loader := newAlertFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"message":"rejected"}`)
	})
	stdout, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(loader),
		[]string{"rule-imports", "upsert", "ns", "-f", "-"}, validRuleGroup)

	require.EqualError(t, err, "1 of 1 namespace(s) failed to import")
	assert.Empty(t, stdout)
	var emitted *gcxerrors.EmittedError
	assert.NotErrorAs(t, err, &emitted)
}

func TestRuleImportsUpsert_DryRunIsClientOnlyAndValidatesPromQL(t *testing.T) {
	setAgentMode(t, false)
	calls := 0
	loader := newAlertFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if strings.HasPrefix(r.URL.Path, "/api/datasources/uid/") {
			_, _ = io.WriteString(w, `{"uid":"prom","type":"prometheus"}`)
			return
		}
		t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
	})
	stdout, stderr, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(loader),
		[]string{"rule-imports", "upsert", "ns", "-f", "-", "--datasource", "prom", "--dry-run"}, validRuleGroup)
	require.NoError(t, err)
	assert.Equal(t, 1, calls, "only datasource type lookup is allowed")
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "dry run is client-side")

	invalid := strings.Replace(validRuleGroup, "up == 0", "rate(up[5m", 1)
	_, _, err = runCmdSplit(t, alert.NewRuleImportsCommandsForTest(loader),
		[]string{"rule-imports", "upsert", "ns", "-f", "-", "--datasource", "prom", "--dry-run"}, invalid)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid PromQL")
}

func TestRuleImportsUpsert_FromDatasourceSelectionsAndDefaultsDatasource(t *testing.T) {
	setAgentMode(t, false)
	tests := []struct {
		name     string
		args     []string
		wantPath string
	}{
		{name: "all namespaces", args: nil, wantPath: "/api/ruler/source/api/v1/rules"},
		{name: "one namespace", args: []string{"production"}, wantPath: "/api/ruler/source/api/v1/rules/production"},
		{name: "one group", args: []string{"production", "--group", "api"}, wantPath: "/api/ruler/source/api/v1/rules/production/api"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var rulerPath string
			var importDatasource string
			loader := newAlertFixture(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasPrefix(r.URL.Path, "/api/datasources/uid/"):
					_, _ = io.WriteString(w, `{"uid":"source","type":"prometheus"}`)
				case strings.HasPrefix(r.URL.Path, "/api/ruler/"):
					rulerPath = r.URL.Path
					if strings.HasSuffix(r.URL.Path, "/api") {
						_, _ = io.WriteString(w, validRuleGroup)
					} else {
						_, _ = io.WriteString(w, "production:\n  - "+strings.ReplaceAll(validRuleGroup, "\n", "\n    "))
					}
				case r.URL.Path == "/api/convert/prometheus/config/v1/rules":
					importDatasource = r.Header.Get("X-Grafana-Alerting-Datasource-Uid")
					w.WriteHeader(http.StatusAccepted)
				default:
					http.NotFound(w, r)
				}
			})
			args := []string{"rule-imports", "upsert"}
			args = append(args, tt.args...)
			args = append(args, "--from-datasource", "source")
			_, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(loader), args, "")
			require.NoError(t, err)
			assert.Equal(t, tt.wantPath, rulerPath)
			assert.Equal(t, "source", importDatasource)
		})
	}
}

func TestRuleImportsGetAndDelete(t *testing.T) {
	setAgentMode(t, false)
	groups := map[string][]alert.RulerRuleGroup{
		"production": {{Name: "api", Interval: "1m", Rules: []alert.RulerRule{{Alert: "Down", Expr: "up == 0"}, {Record: "job:up", Expr: "sum(up)"}}}},
	}
	var requests []recordedRequest
	loader := newAlertFixture(t, func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, recordedRequest{method: r.Method, path: r.URL.EscapedPath(), header: r.Header.Clone()})
		if r.Method == http.MethodGet {
			assert.Equal(t, "application/json", r.Header.Get("Accept"))
			writeJSON(w, groups)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})

	stdout, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(loader),
		[]string{"rule-imports", "get", "--folder-uid", "parent"}, "")
	require.NoError(t, err)
	testutils.Golden(t, "rule_import_get_table", stdout)
	assert.Equal(t, "parent", requests[0].header.Get("X-Grafana-Alerting-Folder-Uid"))

	stdout, _, err = runCmdSplit(t, alert.NewRuleImportsCommandsForTest(loader),
		[]string{"rule-imports", "get", "-o", "yaml"}, "")
	require.NoError(t, err)
	var roundTrip alert.RulerUpsertInput
	require.NoError(t, yaml.Unmarshal([]byte(stdout), &roundTrip))
	assert.Equal(t, groups, roundTrip.Namespaces)

	_, _, err = runCmdSplit(t, alert.NewRuleImportsCommandsForTest(loader),
		[]string{"rule-imports", "delete", "name/space", "group / one", "--force"}, "")
	require.NoError(t, err)
	last := requests[len(requests)-1]
	assert.Equal(t, http.MethodDelete, last.method)
	assert.Equal(t, "/api/convert/prometheus/config/v1/rules/name%2Fspace/group%20%2F%20one", last.path)
}

func TestRuleImportsDelete_AgentModeRequiresForce(t *testing.T) {
	setAgentMode(t, true)
	stdout, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(rejectAPICalls(t)),
		[]string{"rule-imports", "delete", "production"}, "")
	require.ErrorIs(t, err, providers.ErrAgentModeRequiresForce)
	assert.Empty(t, stdout)
}

func TestRuleImportClient_MapsNotFoundAndManagedFolderConflict(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		wantErr string
	}{
		{name: "not found", status: http.StatusNotFound, wantErr: "namespace or group not found"},
		{name: "managed folder", status: http.StatusConflict, body: `{"message":"rule changes are disabled for folder \"sync\" while external ruler sync is configured for it"}`, wantErr: "External ruler sync manages folder \"sync\""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.body)
			}))
			t.Cleanup(server.Close)
			client, err := alert.NewRuleImportClient(config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}})
			require.NoError(t, err)
			err = client.Delete(t.Context(), "ns", "", "sync")
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}
