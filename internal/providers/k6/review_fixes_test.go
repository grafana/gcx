//nolint:testpackage // Drives private command constructors through an HTTP fixture.
package k6

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/grafana/gcx/internal/cloud"
	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/testutils"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

func reviewLoader(t *testing.T, handler http.HandlerFunc) *mockLoader {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v3/account/grafana-app/start" {
			_, _ = w.Write([]byte(`{"organization_id":"42","v3_grafana_token":"cached-v3"}`))
			return
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	return &mockLoader{cloudCfg: providers.CloudRESTConfig{Stack: cloud.StackInfo{ID: 999}, Namespace: "stack-999"}, grafanaCfg: config.NamespacedRESTConfig{Config: rest.Config{BearerToken: "glsa_test"}}, providerCfg: map[string]string{"api-domain": server.URL}}
}

func TestV6DestructiveConfirmation(t *testing.T) {
	testutils.SandboxConfigEnv(t)
	t.Setenv("GCX_AUTO_APPROVE", "false")
	labels := filepath.Join(t.TempDir(), "labels.json")
	require.NoError(t, os.WriteFile(labels, []byte(`{"value":[]}`), 0o600))
	commands := []struct {
		name, prompt, method, path string
		build                      func(CloudConfigLoader) *cobra.Command
		args                       []string
	}{
		{"label key", "Delete label key 1?", http.MethodDelete, "/cloud/v6/labels/1", newLabelKeysDeleteCommand, []string{"1"}},
		{"project labels", "Replace all labels for project 1?", http.MethodPut, "/cloud/v6/projects/1/labels", newProjectsUpdateLabelsCommand, []string{"1", "-f", labels}},
		{"schedule", "Delete schedule 1?", http.MethodDelete, "/cloud/v6/schedules/1", newSchedulesDeleteCommand, []string{"1"}},
		{"delete run", "Delete test run 1?", http.MethodDelete, "/cloud/v6/test_runs/1", newRunsDeleteCommand, []string{"1"}},
		{"abort run", "Abort test run 1?", http.MethodPost, "/cloud/v6/test_runs/1/abort", newRunsAbortCommand, []string{"1"}},
	}
	for _, c := range commands {
		t.Run(c.name, func(t *testing.T) {
			for _, mode := range []string{"decline", "agent", "force"} {
				t.Run(mode, func(t *testing.T) {
					var requests atomic.Int64
					loader := reviewLoader(t, func(w http.ResponseWriter, r *http.Request) {
						requests.Add(1)
						assert.Equal(t, c.method, r.Method)
						assert.Equal(t, c.path, r.URL.Path)
						if c.method == http.MethodPut {
							_, _ = w.Write([]byte(`{"value":[]}`))
						} else {
							w.WriteHeader(http.StatusNoContent)
						}
					})
					args := append(append([]string{}, c.args...), "-o", "json")
					if mode == "force" {
						args = append(args, "--force")
					}
					build := func(loader CloudConfigLoader) *cobra.Command {
						cmd := c.build(loader)
						cmd.SilenceUsage = true
						cmd.SilenceErrors = true
						return cmd
					}
					stdout, stderr, err := runK6Command(t, mode == "agent", loader, build, args, "n\n")
					switch mode {
					case "force":
						require.NoError(t, err)
						assert.NotEmpty(t, stdout)
						assert.EqualValues(t, 1, requests.Load())
						assert.NotContains(t, stderr, "[y/N]")
					case "agent":
						require.ErrorIs(t, err, providers.ErrAgentModeRequiresForce)
						assert.Empty(t, stdout)
						assert.Zero(t, requests.Load())
					default:
						var detail *gcxerrors.DetailedError
						require.ErrorAs(t, err, &detail)
						require.NotNil(t, detail.ExitCode)
						assert.Equal(t, gcxerrors.ExitCancelled, *detail.ExitCode)
						assert.Equal(t, gcxerrors.SummaryOperationCancelled, detail.Summary)
						assert.Empty(t, stdout)
						assert.Zero(t, requests.Load())
						assert.Contains(t, stderr, c.prompt)
					}
				})
			}
		})
	}
}

func TestRunsProjectFilterNeedsNameBeforeConfig(t *testing.T) {
	_, _, err := runK6Command(t, false, nil, newRunsListCommand, []string{"--project-id", "5"}, "")
	var usage *gcxerrors.UsageError
	require.ErrorAs(t, err, &usage)
	assert.Contains(t, err.Error(), "requires a load test name")
}

func TestRunListsUseSameSummary(t *testing.T) {
	const body = `{"value":[{"id":1,"test_id":6,"project_id":42,"status":"completed","result":"passed","reference_id":"ref-1","options":{"thresholds":{"checks":["rate==1"]}}},{"id":2,"load_test_id":6,"status":"running","result_status":0}],"@count":2}`
	loader := reviewLoader(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Contains(t, []string{"/cloud/v6/test_runs", "/cloud/v6/load_tests/6/test_runs"}, r.URL.Path)
		_, _ = w.Write([]byte(body))
	})
	global, _, err := runK6Command(t, false, loader, newRunsListCommand, []string{"-o", "json"}, "")
	require.NoError(t, err)
	scoped, _, err := runK6Command(t, false, loader, newRunsListCommand, []string{"6", "-o", "json"}, "")
	require.NoError(t, err)
	assert.JSONEq(t, scoped, global)
	var rows []map[string]any
	require.NoError(t, json.Unmarshal([]byte(global), &rows))
	require.Len(t, rows, 2)
	assert.Equal(t, "ref-1", rows[0]["reference_id"])
	assert.NotNil(t, rows[0]["options"])
	assert.NotContains(t, rows[0], "result_status")
	assert.NotContains(t, rows[0], "ended")
	assert.EqualValues(t, 0, rows[1]["result_status"])
}

func TestLimitedReadCommandsDisclosePartialResults(t *testing.T) {
	for _, truncated := range []bool{false, true} {
		t.Run(map[bool]string{false: "complete", true: "partial"}[truncated], func(t *testing.T) {
			loader := reviewLoader(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/cloud/v6/project-limits":
					count := 1
					if truncated {
						count = 2
					}
					if err := json.NewEncoder(w).Encode(map[string]any{"value": []map[string]any{{"project_id": 1}}, "@count": count}); err != nil {
						t.Errorf("encode project limits: %v", err)
					}
				case "/api/v1/query_range":
					values := `[]`
					if truncated {
						values = `[["1788778328000000000","message"]]`
					}
					_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"streams","result":[{"stream":{"source":"k6"},"values":` + values + `}]}}`))
				default:
					t.Errorf("unexpected path: %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			for _, c := range []struct {
				name  string
				build func(CloudConfigLoader) *cobra.Command
				args  []string
				hint  string
			}{
				{"project limits", newProjectLimitsListCommand, []string{"--limit", "1", "-o", "json"}, "showing first 1 of 2"},
				{"logs", newRunsListLogsCommand, []string{"1", "--since", "1h", "--limit", "1", "-o", "json"}, "results may be incomplete"},
			} {
				t.Run(c.name, func(t *testing.T) {
					stdout, stderr, err := runK6Command(t, false, loader, c.build, c.args, "")
					require.NoError(t, err)
					assert.True(t, json.Valid([]byte(stdout)))
					assert.Equal(t, truncated, strings.Contains(stderr, c.hint), stderr)
				})
			}
		})
	}
}

func TestProjectLimitHintUsesValidContinuation(t *testing.T) {
	testutils.PinArgv(t, "gcx", "k6", "project-limits", "list", "--limit", "1")
	for _, total := range []int{2, 1001} {
		t.Run(strconv.Itoa(total), func(t *testing.T) {
			loader := reviewLoader(t, func(w http.ResponseWriter, _ *http.Request) {
				if err := json.NewEncoder(w).Encode(map[string]any{"value": []map[string]int{{"project_id": 1}}, "@count": total}); err != nil {
					t.Errorf("encode limits: %v", err)
				}
			})
			_, stderr, err := runK6Command(t, false, loader, newProjectLimitsListCommand, []string{"--limit", "1", "-o", "json"}, "")
			require.NoError(t, err)
			assert.NotContains(t, stderr, "--limit 0")
			if total == 2 {
				assert.Contains(t, stderr, "--limit 2")
			} else {
				assert.Contains(t, stderr, "showing first 1 of 1001")
				assert.NotContains(t, stderr, "See all results")
			}
		})
	}
}
