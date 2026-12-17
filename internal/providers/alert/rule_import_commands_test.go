package alert_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/grafana/gcx/cmd/gcx/fail"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/providers/alert"
	"github.com/grafana/gcx/internal/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
		{name: "namespace key collisions", input: `{"name":[{"name":"g","rules":[]}],"rules":[{"name":"g","rules":[]}],"interval":[{"name":"g","rules":[]}]}`, wantNamespaces: 3},
		{name: "empty wrapper", input: "groups: []", wantErr: "groups wrapper has no rule groups"},
		{name: "empty rules", input: "name: api\nrules: []", wantGroups: 1},
		{name: "known extra fields", input: "name: api\nrules: []\nsource_tenants: []\nevaluation_delay: 1m\nalign_evaluation_time_on_interval: true", wantGroups: 1},
		{name: "groups used as namespace", input: `{"groups":[{"name":"g","rules":[]}],"production":[{"name":"g","rules":[]}]}`, wantNamespaces: 2},
		{name: "empty namespaces", input: "groups: []\nproduction: []\n", wantErr: `namespace "groups" has no rule groups`},
		{name: "empty namespace name", input: `{"": [{"name":"g","rules":[]}]}`, wantErr: "namespace must not be empty"},
		{name: "unknown scalar on group", input: "name: api\nrules: []\nextra: 1", wantErr: `unexpected field "extra"`},
		{name: "wrapper with limit", input: "groups: []\nlimit: 4", wantErr: `namespace "limit" at $["limit"] must contain a list`},
		{name: "mixed group and namespace", input: "name: api\nrules: []\nproduction: []\n", wantErr: `unexpected field "production"`},
		{name: "invalid rule shape", input: "groups: [{name: api, rules: [{alert: Down}]}]", wantErr: "groups wrapper"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var input alert.RuleImportInput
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
			assert.Len(t, input.Groups, tt.wantGroups)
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
		{name: "namespace missing from map", args: []string{"rule-imports", "upsert", "missing", "-f", "-"}, input: "production:\n  - " + strings.ReplaceAll(validRuleGroup, "\n", "\n    "), wantErr: `namespace "missing" is not present`},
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

func TestRuleImportsUpsert_HeadersAndGroupFields(t *testing.T) {
	setAgentMode(t, false)
	tests := []struct {
		header, value string
		flags         []string
	}{
		{header: "Datasource-Uid", value: "prom", flags: []string{"--datasource=prom"}},
		{header: "Target-Datasource-Uid", value: "mimir", flags: []string{"--target-datasource=mimir"}},
		{header: "Folder-Uid", value: "parent", flags: []string{"--folder-uid=parent"}},
		{header: "Alert-Rules-Paused", value: "true", flags: []string{"--pause-alert-rules"}},
		{header: "Recording-Rules-Paused", value: "true", flags: []string{"--pause-recording-rules"}},
		{header: "Extra-Labels", value: "env=prod=1,team=alerting", flags: []string{"--extra-label= env = prod=1 ", "--extra-label=team=alerting"}},
		{header: "Exec-Err-State", value: "KeepLast", flags: []string{"--exec-err-state= KeepLast "}},
		{header: "Version-Message", value: strings.Repeat("é", 250), flags: []string{"--version-message= " + strings.Repeat("é", 250) + " "}},
		{header: "Notification-Settings", value: `{"receiver":"On call"}`, flags: []string{"--contact-point=On call"}},
		{flags: []string{"--exec-err-state= ", "--version-message=", "--pause-alert-rules=false", "--pause-recording-rules=false"}},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.flags, " "), func(t *testing.T) {
			var got recordedRequest
			loader := newAlertFixture(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/datasources/uid/prom":
					_, _ = io.WriteString(w, `{"uid":"prom","type":"prometheus"}`)
				case "/api", "/apis", "/apis/" + ruleImportNativeVersion:
					serveRuleImportDiscovery(w, r)
				case ruleImportNativePath + "receivers":
					writeNativeJSON(w, http.StatusOK, notificationReferenceList(ruleImportNativeVersion, "Receiver", "title", map[string]bool{"On call": true}))
				default:
					recordRequests(t, &got, http.StatusAccepted, `{}`)(w, r)
				}
			})
			loader.cfg.Namespace = "default"
			args := append([]string{"rule-imports", "upsert", "production", "-f", "-"}, tt.flags...)
			_, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(loader), args, validRuleGroup)
			require.NoError(t, err)
			assert.Equal(t, http.MethodPost, got.method)
			assert.Equal(t, "/api/convert/prometheus/config/v1/rules", got.path)
			for name, values := range got.header {
				if strings.HasPrefix(name, "X-Grafana-Alerting-") {
					assert.Equal(t, "X-Grafana-Alerting-"+tt.header, name)
					assert.Equal(t, []string{tt.value}, values)
				}
			}
			assert.Equal(t, tt.value, got.header.Get("X-Grafana-Alerting-"+tt.header))
			var body map[string][]alert.RulerRuleGroup
			require.NoError(t, json.Unmarshal(got.body, &body))
			require.Len(t, body["production"], 1)
			group := body["production"][0]
			assert.Equal(t, "30s", group.QueryOffset)
			assert.Equal(t, 4, group.Limit)
			assert.Equal(t, map[string]string{"team": "platform"}, group.Labels)
		})
	}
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
		{name: "duplicate extra label key after trimming", flag: []string{"--extra-label", "team=one", "--extra-label", " team =two"}, err: `duplicate --extra-label key "team"`},
		{name: "empty extra label value", flag: []string{"--extra-label", "k= "}, err: "empty key or value"},
		{name: "padded empty extra label key", flag: []string{"--extra-label", " = v"}, err: "empty key or value"},
		{name: "invalid exec state", flag: []string{"--exec-err-state", "ok"}, err: "must be one of"},
		{name: "long version message", flag: []string{"--version-message", strings.Repeat("é", 251)}, err: "at most 500"},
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
	failures, ok := doc["failures"].([]any)
	require.True(t, ok)
	require.Len(t, failures, 1)
	failure, ok := failures[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, map[string]any{"kind": "rule-import-namespace", "name": "beta"}, failure["target"])
	assert.Contains(t, failure["error"], "bad beta")
	assert.Contains(t, stderr, `Imported 1 group(s) (2 rule(s)) into namespace "zeta"`)
}

func TestRuleImportsUpsert_AllFailuresReturnRawError(t *testing.T) {
	setAgentMode(t, true)
	tests := []struct {
		name                string
		status, count, code int
		message             string
	}{
		{"recording rules disabled", 400, 1, 1, "Cannot import recording rules: Feature not enabled."},
		{"unauthorized", 401, 1, 3, "authentication failed"},
		{"forbidden", 403, 1, 3, "forbidden"},
		{"all forbidden", 403, 2, 3, "forbidden"},
		{"sync-managed folder", 409, 1, 1, `rule changes are disabled for folder "server-uid" while external ruler sync is configured for it`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			loader := newAlertFixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				assert.Equal(t, "parent-uid", r.Header.Get("X-Grafana-Alerting-Folder-Uid"))
				w.WriteHeader(tt.status)
				writeJSON(w, map[string]string{"message": tt.message})
			})
			args := []string{"rule-imports", "upsert", "-f", "-", "--folder-uid=parent-uid"}
			input := "alpha:\n  - " + strings.ReplaceAll(validRuleGroup, "\n", "\n    ")
			if tt.count == 2 {
				input += "\nbeta:\n  - " + strings.ReplaceAll(validRuleGroup, "\n", "\n    ")
			}
			stdout, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(loader), args, input)
			require.Error(t, err)
			assert.Empty(t, stdout)
			assert.Equal(t, tt.count, calls)
			assert.Equal(t, tt.code, exitCodeOf(err))
			var status *gcxerrors.HTTPStatusError
			require.ErrorAs(t, err, &status)
			assert.Equal(t, tt.status, status.Status)
			details := fail.ErrorToDetailedError(err).Details
			assert.Contains(t, details, tt.message)
			if tt.status == http.StatusConflict {
				assert.Contains(t, details, "Use another --folder-uid or disable ruler sync.")
				assert.NotContains(t, details, "parent-uid")
			}
			if tt.count == 1 && tt.status != http.StatusConflict {
				assert.Same(t, status, err)
			}
		})
	}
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
	var roundTrip alert.RuleImportInput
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

func TestRuleImportsDelete_Declined(t *testing.T) {
	setAgentMode(t, false)
	stdout, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(rejectAPICalls(t)),
		[]string{"rule-imports", "delete", "production"}, "n\n")
	require.Error(t, err)
	assert.Equal(t, gcxerrors.ExitCancelled, exitCodeOf(err))
	assert.Empty(t, stdout)
}

func TestRuleImportsGetAndDelete_AgentOutput(t *testing.T) {
	setAgentMode(t, true)
	const nsPath = "/api/convert/prometheus/config/v1/rules/name%2Fspace"
	const groupPath = nsPath + "/group%20%2F%20one"
	for _, tt := range []struct {
		name, method, path, response, output string
		args                                 []string
	}{
		{"get group", http.MethodGet, groupPath, `{"name":"group / one","rules":[]}`, `{"name":"group / one","rules":[]}`, []string{"get", "name/space", "group / one"}},
		{"get missing", http.MethodGet, groupPath, "", "", []string{"get", "name/space", "group / one"}},
		{"delete namespace", http.MethodDelete, nsPath, "", `{"kind":"rule-import-namespace","namespace":"name/space"}`, []string{"delete", "name/space", "--force"}},
		{"delete group", http.MethodDelete, groupPath, "", `{"kind":"rule-import-namespace","namespace":"name/space","name":"group / one"}`, []string{"delete", "name/space", "group / one", "--force"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			loader := newAlertFixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				assert.Equal(t, tt.method, r.Method)
				assert.Equal(t, tt.path, r.URL.EscapedPath())
				assert.Equal(t, "parent", r.Header.Get("X-Grafana-Alerting-Folder-Uid"))
				if r.Method == http.MethodGet {
					assert.Equal(t, []string{"application/json"}, r.Header.Values("Accept"))
					if tt.response == "" {
						http.NotFound(w, r)
						return
					}
					_, _ = io.WriteString(w, tt.response)
					return
				}
				w.WriteHeader(http.StatusAccepted)
			})
			args := append(append([]string{"rule-imports"}, tt.args...), "--folder-uid=parent")
			stdout, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(loader), args, "")
			assert.Equal(t, 1, calls)
			if tt.output == "" {
				require.ErrorContains(t, err, "namespace or group not found")
				assert.Empty(t, stdout)
				return
			}
			require.NoError(t, err)
			doc := decodeSingleJSONDocument(t, stdout)
			if tt.method == http.MethodDelete {
				mutation, ok := doc.(map[string]any)
				require.True(t, ok)
				assert.Equal(t, "gcx.mutation", mutation["type"])
				doc = mutation["target"]
			}
			out, err := json.Marshal(doc)
			require.NoError(t, err)
			assert.JSONEq(t, tt.output, string(out))
		})
	}
}
