package alert_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers/alert"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRuleImportNotificationFlagErrors(t *testing.T) {
	setAgentMode(t, false)
	for _, tt := range []struct {
		flags   []string
		message string
	}{
		{[]string{"--contact-point=cp", "--routing-tree=rt"}, "mutually exclusive"},
		{[]string{"--routing-tree=default"}, "non-default"},
		{[]string{"--routing-tree=user-defined"}, "non-default"},
		{[]string{"--contact-point=cp", "--group-wait= "}, "invalid --group-wait"},
		{[]string{"--contact-point=cp", "--group-wait=-1s"}, "invalid --group-wait"},
		{[]string{"--contact-point=cp", "--group-interval=bad"}, "invalid --group-interval"},
		{[]string{"--contact-point=cp", "--group-interval=0s"}, "greater than zero"},
		{[]string{"--contact-point=cp", "--repeat-interval=0"}, "greater than zero"},
		{[]string{"--contact-point=cp", "--repeat-interval=-1m"}, "invalid --repeat-interval"},
		{[]string{"--contact-point=cp", "--group-by=region", "--group-by=region"}, "duplicate"},
	} {
		t.Run(strings.Join(tt.flags, " "), func(t *testing.T) {
			args := append([]string{"rule-imports", "upsert", "ns", "-f", "-", "--dry-run"}, tt.flags...)
			_, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(rejectAPICalls(t)), args, validRuleGroup)
			require.ErrorContains(t, err, tt.message)
			assert.Equal(t, gcxerrors.ExitUsageError, exitCodeOf(err))
		})
	}
	for _, flag := range []string{"group-by", "group-wait", "group-interval", "repeat-interval", "mute-time-interval", "active-time-interval"} {
		t.Run(flag+" requires contact point", func(t *testing.T) {
			args := []string{"rule-imports", "upsert", "ns", "-f", "-", "--routing-tree=rt", "--" + flag + "=1m"}
			_, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(rejectAPICalls(t)), args, validRuleGroup)
			require.ErrorContains(t, err, "--"+flag+" requires --contact-point")
			assert.Equal(t, gcxerrors.ExitUsageError, exitCodeOf(err))
		})
	}
	for _, flag := range []string{"contact-point", "routing-tree", "group-by", "mute-time-interval", "active-time-interval"} {
		for _, value := range []string{"", " name", "name "} {
			t.Run(flag+"="+value, func(t *testing.T) {
				args := []string{"rule-imports", "upsert", "ns", "-f", "-", "--" + flag + "=" + value}
				if flag != "contact-point" && flag != "routing-tree" {
					args = append(args, "--contact-point=cp")
				}
				_, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(rejectAPICalls(t)), args, validRuleGroup)
				require.ErrorContains(t, err, "--"+flag+" must not")
				assert.Equal(t, gcxerrors.ExitUsageError, exitCodeOf(err))
			})
		}
	}
}

func TestRuleImportNotificationReferences(t *testing.T) {
	setAgentMode(t, false)
	const ns = "default"
	const routeVersion = rtGroup + "/v1beta1"
	for _, tt := range []struct {
		name, missing, expectedHeader string
		flags                         []string
	}{
		{"contact point settings", "", `{"receiver":"On call","group_by":["region","..."],"group_wait":"0","group_interval":"60s","repeat_interval":"30s","mute_time_intervals":["Night","Weekend"],"active_time_intervals":["Day","Weekdays"]}`, []string{"--contact-point=On call", "--group-by=region", "--group-by=...", "--group-wait= 0 ", "--group-interval= 60s ", "--repeat-interval=30s", "--mute-time-interval=Night", "--mute-time-interval=Weekend", "--active-time-interval=Day", "--active-time-interval=Weekdays"}},
		{"missing contact point", `contact point "missing" not found`, "", []string{"--contact-point=missing"}},
		{"missing mute interval", `time interval "missing" not found`, "", []string{"--contact-point=On call", "--mute-time-interval=missing"}},
		{"missing active interval", `time interval "missing" not found`, "", []string{"--contact-point=On call", "--active-time-interval=missing"}},
		{"routing tree", "", `{"policy":"team-a"}`, []string{"--routing-tree=team-a"}},
		{"missing routing tree", `routing tree "missing" not found`, "", []string{"--routing-tree=missing"}},
	} {
		for _, dryRun := range []bool{false, true} {
			name := tt.name
			if dryRun {
				name += " dry run"
			}
			t.Run(name, func(t *testing.T) {
				lookedUp, posted := false, false
				api := newFakeNativeAPI()
				loader := newAlertFixture(t, func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/api/v1/provisioning/contact-points":
						assert.Equal(t, http.MethodGet, r.Method)
						lookedUp = true
						_, _ = io.WriteString(w, `[{"name":"On call"}]`)
					case "/api/v1/provisioning/mute-timings":
						assert.Equal(t, http.MethodGet, r.Method)
						_, _ = io.WriteString(w, `[{"name":"Night"},{"name":"Weekend"},{"name":"Day"},{"name":"Weekdays"}]`)
					case "/api":
						writeJSON(w, map[string]any{"kind": "APIVersions", "versions": []string{}})
					case "/apis":
						version := map[string]string{"groupVersion": routeVersion, "version": "v1beta1"}
						writeJSON(w, map[string]any{"kind": "APIGroupList", "groups": []any{map[string]any{"name": rtGroup, "versions": []any{version}, "preferredVersion": version}}})
					case "/apis/" + routeVersion:
						writeJSON(w, map[string]any{"kind": "APIResourceList", "groupVersion": routeVersion, "resources": []any{map[string]any{"name": "routingtrees", "singularName": "routingtree", "kind": "RoutingTree", "namespaced": true, "verbs": []string{"get"}}}})
					case rtCollectionPath + "/team-a", rtCollectionPath + "/missing":
						lookedUp = true
						api.ServeHTTP(w, r)
					case "/api/convert/prometheus/config/v1/rules":
						posted = true
						assert.True(t, lookedUp)
						assert.Equal(t, tt.expectedHeader, r.Header.Get("X-Grafana-Alerting-Notification-Settings"))
						w.WriteHeader(http.StatusAccepted)
					default:
						t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
						http.NotFound(w, r)
					}
				})
				loader.cfg.Namespace = ns
				args := append([]string{"rule-imports", "upsert", "ns", "-f", "-"}, tt.flags...)
				if dryRun {
					args = append(args, "--dry-run")
				}
				_, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(loader), args, validRuleGroup)
				if tt.missing != "" {
					require.ErrorContains(t, err, tt.missing)
					assert.Equal(t, gcxerrors.ExitGeneralError, exitCodeOf(err))
				} else {
					require.NoError(t, err)
				}
				assert.True(t, lookedUp)
				assert.Equal(t, tt.missing == "" && !dryRun, posted)
			})
		}
	}
}
