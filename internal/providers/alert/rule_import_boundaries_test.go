package alert_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers/alert"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRuleImportSelectorsRejectEmptyAndPaddedValues(t *testing.T) {
	setAgentMode(t, true)
	for _, value := range []string{"", " padded", "padded "} {
		for _, tt := range []struct {
			field string
			args  []string
		}{
			{"NAMESPACE", []string{"get", value}},
			{"GROUP", []string{"get", "ns", value}},
			{"NAMESPACE", []string{"delete", value}},
			{"GROUP", []string{"delete", "ns", value, "--force"}},
			{"GROUP", []string{"delete", "ns", value}},
			{"NAMESPACE", []string{"upsert", value, "--from-datasource=source"}},
			{"--group", []string{"upsert", "ns", "--from-datasource=source", "--group=" + value}},
			{"--from-datasource", []string{"upsert", "--from-datasource=" + value}},
			{"--datasource", []string{"upsert", "ns", "-f", "-", "--datasource=" + value}},
			{"--target-datasource", []string{"upsert", "ns", "-f", "-", "--target-datasource=" + value}},
			{"--folder-uid", []string{"upsert", "ns", "-f", "-", "--folder-uid=" + value}},
			{"--folder-uid", []string{"get", "--folder-uid=" + value}},
			{"--folder-uid", []string{"delete", "ns", "--folder-uid=" + value}},
		} {
			t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
				stdout, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(rejectAPICalls(t)), append([]string{"rule-imports"}, tt.args...), validRuleGroup)
				require.ErrorContains(t, err, tt.field+" must not")
				assert.Equal(t, gcxerrors.ExitUsageError, exitCodeOf(err))
				assert.Empty(t, stdout)
			})
		}
	}
}

func TestRuleImportFileNamesPreservePadding(t *testing.T) {
	setAgentMode(t, false)
	input := `" ns ": [{name: " api ", rules: [{alert: Down, expr: up}]}]`
	var got recordedRequest
	loader := newAlertFixture(t, recordRequests(t, &got, http.StatusAccepted, ""))
	args := []string{"rule-imports", "upsert", "-f", "-"}
	_, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(loader), args, input)
	require.NoError(t, err)
	var body map[string][]alert.RulerRuleGroup
	require.NoError(t, json.Unmarshal(got.body, &body))
	require.Len(t, body[" ns "], 1)
	assert.Equal(t, " api ", body[" ns "][0].Name)
	input = strings.Replace(input, `" api "`, `""`, 1)
	_, _, err = runCmdSplit(t, alert.NewRuleImportsCommandsForTest(rejectAPICalls(t)), args, input)
	require.ErrorContains(t, err, "name")
}

func TestRuleImportsUpsert_EffectiveDatasource(t *testing.T) {
	setAgentMode(t, false)
	for _, tt := range []struct {
		name, sourceType, selection, override, wantErr string
		dryRun, contactPoint                           bool
		wantRequests                                   []string
	}{
		{"empty selection", "loki", "{}", "", "selection is empty", false, false, []string{"GET /api/datasources/uid/source", "GET /api/ruler/source/api/v1/rules"}},
		{"empty namespace in mixed selection", "loki", `{"empty":[],"ns":[{"name":"g","rules":[{"alert":"Down","expr":"up"}]}]}`, "", `namespace "empty" has no rule groups`, false, true, []string{"GET /api/datasources/uid/source", "GET /api/ruler/source/api/v1/rules"}},
		{"wrong type", "mysql", "", "", "has no ruler API", false, false, []string{"GET /api/datasources/uid/source"}},
		{"override dry run", "loki", `{"ns":[{"name":"g","rules":[{"alert":"Down","expr":"{app=\"x\"} |= \"error\""}]}]}`, "prom", "invalid PromQL", true, false, []string{"GET /api/datasources/uid/source", "GET /api/ruler/source/api/v1/rules", "GET /api/datasources/uid/prom"}},
		{"override real import", "loki", `{"ns":[{"name":"g","rules":[{"alert":"Down","expr":"{app=\"x\"} |= \"error\""}]}]}`, "prom", "invalid PromQL", false, false, []string{"GET /api/datasources/uid/source", "GET /api/ruler/source/api/v1/rules", "GET /api/datasources/uid/prom"}},
		{"same UID", "prometheus", `{" ns ":[{"name":" g ","rules":[{"alert":"Down","expr":"up"}]}]}`, "source", "", false, false, []string{"GET /api/datasources/uid/source", "GET /api/ruler/source/api/v1/rules", "POST /api/convert/prometheus/config/v1/rules"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var requests []string
			loader := newAlertFixture(t, func(w http.ResponseWriter, r *http.Request) {
				requests = append(requests, r.Method+" "+r.URL.EscapedPath())
				switch r.URL.Path {
				case "/api/datasources/uid/source":
					writeJSON(w, map[string]string{"uid": "source", "type": tt.sourceType})
				case "/api/datasources/uid/prom":
					writeJSON(w, map[string]string{"uid": "prom", "type": "prometheus"})
				case "/api/ruler/source/api/v1/rules":
					_, _ = io.WriteString(w, tt.selection)
				case "/api/convert/prometheus/config/v1/rules":
					var body map[string][]alert.RulerRuleGroup
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
					if assert.Len(t, body[" ns "], 1) {
						assert.Equal(t, " g ", body[" ns "][0].Name)
					}
					w.WriteHeader(http.StatusAccepted)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
			})
			args := []string{"rule-imports", "upsert", "--from-datasource=source"}
			if tt.override != "" {
				args = append(args, "--datasource="+tt.override)
			}
			if tt.contactPoint {
				args = append(args, "--contact-point=cp")
			}
			if tt.dryRun {
				args = append(args, "--dry-run")
			}
			_, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(loader), args, "")
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.wantRequests, requests)
		})
	}
}
