package traces_test

// These tests pin the pre-GA agent output contract for the adaptive traces
// command family: in agent mode a finite command emits EXACTLY ONE JSON value
// on stdout, partial failure of the multi-id policies delete returns an
// EmittedError carrying ExitPartialFailure after the batch document is on
// stdout, default human stdout stays byte-identical (empty — outcomes are
// stderr prose), and explicit -o json/yaml always wins.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/docs"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers"
	traces "github.com/grafana/gcx/internal/providers/traces/adaptive"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newContractLoader starts one fake server answering both GCOM stack
// discovery and the Adaptive Traces API (via handler), and returns a
// ConfigLoader wired to it through a temp config file so the real command
// tree runs end-to-end.
func newContractLoader(t *testing.T, handler http.HandlerFunc) *providers.ConfigLoader {
	t.Helper()

	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	mux.HandleFunc("/api/instances/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":1,"hmInstancePromId":42,"hmInstancePromUrl":%q,"hlInstanceId":42,"hlInstanceUrl":%q,"htInstanceId":42,"htInstanceUrl":%q}`,
			srv.URL, srv.URL, srv.URL)
	})
	mux.HandleFunc("/", handler)

	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	cfg := fmt.Sprintf("contexts:\n  default:\n    cloud:\n      token: test-token\n      stack: teststack\n      api-url: %s\ncurrent-context: default\n", srv.URL)
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfg), 0o600))

	loader := &providers.ConfigLoader{}
	loader.SetConfigFile(cfgPath)
	return loader
}

type cmdResult struct {
	stdout string
	stderr string
	err    error
}

// runAdaptiveCmd executes the real adaptive traces command tree with the
// given agent-mode state and empty stdin. Agent mode must be set before the
// tree is built because output defaults are resolved at flag-binding time.
func runAdaptiveCmd(t *testing.T, loader *providers.ConfigLoader, agentMode bool, args ...string) cmdResult {
	t.Helper()
	return runAdaptiveCmdWithStdin(t, loader, agentMode, "", args...)
}

// runAdaptiveCmdWithStdin is runAdaptiveCmd with the given stdin contents.
func runAdaptiveCmdWithStdin(t *testing.T, loader *providers.ConfigLoader, agentMode bool, stdin string, args ...string) cmdResult {
	t.Helper()

	prior := agent.IsAgentMode()
	agent.SetFlag(agentMode)
	t.Cleanup(func() { agent.SetFlag(prior) })

	root := traces.Commands(loader)
	// Mirror the production root (cmd/gcx/root): errors and usage are
	// reported by the caller, never printed into the output streams.
	root.SilenceUsage = true
	root.SilenceErrors = true
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(args)
	err := root.Execute()
	return cmdResult{stdout: stdout.String(), stderr: stderr.String(), err: err}
}

// decodeOneJSONValue asserts stdout carries exactly one JSON value followed
// by EOF, and returns the decoded value.
func decodeOneJSONValue(t *testing.T, stdout string) any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(stdout))
	var first any
	require.NoError(t, dec.Decode(&first), "stdout is not valid JSON: %q", stdout)
	var second any
	require.ErrorIs(t, dec.Decode(&second), io.EOF, "stdout must contain exactly one JSON value: %q", stdout)
	return first
}

// fakeTracesAPI serves the Adaptive Traces endpoints exercised by the
// recommendations apply/dismiss and policies delete commands. Policy IDs in
// failIDs return HTTP 500 on delete.
func fakeTracesAPI(failIDs ...string) http.HandlerFunc {
	fail := make(map[string]bool, len(failIDs))
	for _, id := range failIDs {
		fail[id] = true
	}
	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/adaptive-traces/api/v1/recommendations/") &&
			(strings.HasSuffix(r.URL.Path, "/apply") || strings.HasSuffix(r.URL.Path, "/dismiss")):
			w.WriteHeader(http.StatusOK)
		case strings.HasPrefix(r.URL.Path, "/adaptive-traces/api/v1/policies/") && r.Method == http.MethodDelete:
			id := strings.TrimPrefix(r.URL.Path, "/adaptive-traces/api/v1/policies/")
			if fail[id] {
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(w, `{"error":"boom"}`)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}
}

func TestTracesRecommendationsApplyDismiss_OutputContract(t *testing.T) {
	verbs := []struct {
		name         string
		verb         string
		wantAction   string
		wantStderrIn string
	}{
		{name: "apply", verb: "apply", wantAction: "applied", wantStderrIn: `Applied recommendation "r1"`},
		{name: "dismiss", verb: "dismiss", wantAction: "dismissed", wantStderrIn: `Dismissed recommendation "r1"`},
	}

	for _, tc := range verbs {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"recommendations", tc.verb, "r1", "--force"}

			t.Run("agent mode emits one mutation doc", func(t *testing.T) {
				loader := newContractLoader(t, fakeTracesAPI())
				res := runAdaptiveCmd(t, loader, true, args...)
				require.NoError(t, res.err, "stderr: %s", res.stderr)

				doc, ok := decodeOneJSONValue(t, res.stdout).(map[string]any)
				require.True(t, ok, "stdout document must be an object")
				assert.Equal(t, "gcx.mutation", doc["type"])
				assert.Equal(t, "1", doc["schema_version"])
				assert.Equal(t, tc.wantAction, doc["action"])
				assert.Equal(t, true, doc["changed"])
				target, ok := doc["target"].(map[string]any)
				require.True(t, ok, "target must be an object")
				assert.Equal(t, "recommendation", target["kind"])
				assert.Equal(t, "r1", target["id"])
			})

			t.Run("human default stdout stays empty", func(t *testing.T) {
				loader := newContractLoader(t, fakeTracesAPI())
				res := runAdaptiveCmd(t, loader, false, args...)
				require.NoError(t, res.err, "stderr: %s", res.stderr)
				assert.Empty(t, res.stdout, "default human stdout must stay byte-identical (empty)")
				assert.Contains(t, res.stderr, tc.wantStderrIn)
			})

			t.Run("agent dry-run emits one doc with dry_run", func(t *testing.T) {
				loader := newContractLoader(t, fakeTracesAPI())
				res := runAdaptiveCmd(t, loader, true, "recommendations", tc.verb, "r1", "--dry-run")
				require.NoError(t, res.err, "stderr: %s", res.stderr)
				doc, ok := decodeOneJSONValue(t, res.stdout).(map[string]any)
				require.True(t, ok, "stdout document must be an object")
				assert.Equal(t, true, doc["dry_run"])
				assert.Nil(t, doc["changed"], "dry-run must not claim a state change")
			})

			t.Run("human dry-run stdout stays empty", func(t *testing.T) {
				loader := newContractLoader(t, fakeTracesAPI())
				res := runAdaptiveCmd(t, loader, false, "recommendations", tc.verb, "r1", "--dry-run")
				require.NoError(t, res.err, "stderr: %s", res.stderr)
				assert.Empty(t, res.stdout)
				assert.Contains(t, res.stderr, "[dry-run]")
			})

			t.Run("explicit -o json wins", func(t *testing.T) {
				loader := newContractLoader(t, fakeTracesAPI())
				res := runAdaptiveCmd(t, loader, false, append(append([]string{}, args...), "-o", "json")...)
				require.NoError(t, res.err, "stderr: %s", res.stderr)
				doc, ok := decodeOneJSONValue(t, res.stdout).(map[string]any)
				require.True(t, ok, "stdout document must be an object")
				assert.Equal(t, "gcx.mutation", doc["type"])
			})

			t.Run("agent mode without --force is rejected before mutation", func(t *testing.T) {
				loader := newContractLoader(t, fakeTracesAPI())
				res := runAdaptiveCmd(t, loader, true, "recommendations", tc.verb, "r1")
				require.ErrorIs(t, res.err, providers.ErrAgentModeRequiresForce)
				assert.Empty(t, res.stdout)
			})
		})
	}
}

func TestTracesPoliciesDelete_OutputContract(t *testing.T) {
	t.Run("agent success emits one batch doc", func(t *testing.T) {
		loader := newContractLoader(t, fakeTracesAPI())
		res := runAdaptiveCmd(t, loader, true, "policies", "delete", "p1", "p2", "--force")
		require.NoError(t, res.err, "stderr: %s", res.stderr)

		doc, ok := decodeOneJSONValue(t, res.stdout).(map[string]any)
		require.True(t, ok, "stdout document must be an object")
		assert.Equal(t, "gcx.mutation_batch", doc["type"])
		assert.Equal(t, "1", doc["schema_version"])
		assert.Equal(t, "deleted", doc["action"])
		summary, ok := doc["summary"].(map[string]any)
		require.True(t, ok, "summary must be an object")
		assert.InDelta(t, 2, summary["succeeded"], 0)
		failures, ok := doc["failures"].([]any)
		require.True(t, ok, "failures must always be present ([] on success)")
		assert.Empty(t, failures)
	})

	t.Run("agent partial failure emits one doc and exit 4", func(t *testing.T) {
		loader := newContractLoader(t, fakeTracesAPI("pbad"))
		res := runAdaptiveCmd(t, loader, true, "policies", "delete", "p1", "pbad", "--force")

		var emitted *gcxerrors.EmittedError
		require.ErrorAs(t, res.err, &emitted,
			"error = %T (%v), want *gcxerrors.EmittedError", res.err, res.err)
		assert.Equal(t, gcxerrors.ExitPartialFailure, emitted.Code)

		doc, ok := decodeOneJSONValue(t, res.stdout).(map[string]any)
		require.True(t, ok, "stdout document must be an object")
		summary, ok := doc["summary"].(map[string]any)
		require.True(t, ok, "summary must be an object")
		assert.InDelta(t, 1, summary["succeeded"], 0)
		assert.InDelta(t, 1, summary["failed"], 0)
		failures, ok := doc["failures"].([]any)
		require.True(t, ok, "failures must be present")
		require.Len(t, failures, 1)
		failure, ok := failures[0].(map[string]any)
		require.True(t, ok, "failure entry must be an object")
		target, ok := failure["target"].(map[string]any)
		require.True(t, ok, "failure target must be an object")
		assert.Equal(t, "policy", target["kind"])
		assert.Equal(t, "pbad", target["id"])
	})

	t.Run("agent total failure keeps the classified error path", func(t *testing.T) {
		loader := newContractLoader(t, fakeTracesAPI("p1", "p2"))
		res := runAdaptiveCmd(t, loader, true, "policies", "delete", "p1", "p2", "--force")

		require.Error(t, res.err)
		var emitted *gcxerrors.EmittedError
		assert.NotErrorAs(t, res.err, &emitted,
			"total failure must use the standard error path, not EmittedError")
		assert.Empty(t, res.stdout,
			"no success-shaped batch document when nothing was deleted — the reporter owns the error document")
		assert.Contains(t, res.err.Error(), "p1")
		assert.Contains(t, res.err.Error(), "p2")
	})

	t.Run("human total failure keeps the classified error path", func(t *testing.T) {
		loader := newContractLoader(t, fakeTracesAPI("p1", "p2"))
		res := runAdaptiveCmd(t, loader, false, "policies", "delete", "p1", "p2", "--force")

		require.Error(t, res.err)
		var emitted *gcxerrors.EmittedError
		assert.NotErrorAs(t, res.err, &emitted)
		assert.Empty(t, res.stdout)
		assert.Contains(t, res.stderr, `Failed to delete policy "p1"`)
		assert.Contains(t, res.stderr, `Failed to delete policy "p2"`)
	})

	t.Run("human default stdout stays empty with per-id prose on stderr", func(t *testing.T) {
		loader := newContractLoader(t, fakeTracesAPI("pbad"))
		res := runAdaptiveCmd(t, loader, false, "policies", "delete", "p1", "pbad", "--force")

		var emitted *gcxerrors.EmittedError
		require.ErrorAs(t, res.err, &emitted,
			"error = %T (%v), want *gcxerrors.EmittedError", res.err, res.err)
		assert.Equal(t, gcxerrors.ExitPartialFailure, emitted.Code)

		assert.Empty(t, res.stdout, "default human stdout must stay byte-identical (empty)")
		assert.Contains(t, res.stderr, `Deleted policy "p1"`)
		assert.Contains(t, res.stderr, `Failed to delete policy "pbad"`)
	})

	t.Run("explicit -o json wins", func(t *testing.T) {
		loader := newContractLoader(t, fakeTracesAPI())
		res := runAdaptiveCmd(t, loader, false, "policies", "delete", "p1", "--force", "-o", "json")
		require.NoError(t, res.err, "stderr: %s", res.stderr)
		doc, ok := decodeOneJSONValue(t, res.stdout).(map[string]any)
		require.True(t, ok, "stdout document must be an object")
		assert.Equal(t, "gcx.mutation_batch", doc["type"])
	})

	t.Run("agent mode without --force is rejected before mutation", func(t *testing.T) {
		loader := newContractLoader(t, fakeTracesAPI())
		res := runAdaptiveCmd(t, loader, true, "policies", "delete", "p1")
		require.ErrorIs(t, res.err, providers.ErrAgentModeRequiresForce)
		assert.Empty(t, res.stdout)
	})
}

// fakeConfigAPI serves the Adaptive Traces config endpoint from an in-memory
// document. It counts every request that reaches it, on any path, and records
// PUT bodies. When failStatus is set, requests with failMethod get that status
// and failBody instead.
type fakeConfigAPI struct {
	mu         sync.Mutex
	stored     map[string]any
	requests   int
	puts       []map[string]any
	failMethod string
	failStatus int
	failBody   string
}

func newFakeConfigAPI(stored map[string]any) *fakeConfigAPI {
	return &fakeConfigAPI{stored: stored}
}

func (f *fakeConfigAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	if r.URL.Path != "/adaptive-traces/api/v1/config" {
		http.NotFound(w, r)
		return
	}
	if f.failStatus != 0 && r.Method == f.failMethod {
		w.WriteHeader(f.failStatus)
		fmt.Fprint(w, f.failBody)
		return
	}
	switch r.Method {
	case http.MethodGet:
		body, err := json.Marshal(f.stored)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	case http.MethodPut:
		var next map[string]any
		if err := json.NewDecoder(r.Body).Decode(&next); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.stored = next
		f.puts = append(f.puts, next)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *fakeConfigAPI) snapshot() (int, []map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests, append([]map[string]any(nil), f.puts...)
}

func TestTracesConfig_OutputContract(t *testing.T) {
	// The stored document carries a nested field gcx has no type for, so the
	// round trip proves the opaque Config passes it through unchanged. The
	// tiny rate is written as 1e-07 in YAML, which go-yaml would read back as
	// a string without exponent promotion.
	current := func() map[string]any {
		return map[string]any{
			"default_sampling_percentage": 10.0,
			"feature_flags":               map[string]any{"recommendations_enabled": true},
			"conditions": []any{
				map[string]any{"name": "errors", "sampling_percentage": 100.0},
				map[string]any{"name": "noise", "sampling_percentage": 1e-07},
			},
		}
	}
	const replacement = `default_sampling_percentage: 25
feature_flags:
  recommendations_enabled: false
`
	wantSent := map[string]any{
		"default_sampling_percentage": 25.0,
		"feature_flags":               map[string]any{"recommendations_enabled": false},
	}

	t.Run("agent get emits the config as one JSON value", func(t *testing.T) {
		api := newFakeConfigAPI(current())
		res := runAdaptiveCmd(t, newContractLoader(t, api.ServeHTTP), true, "config", "get")
		require.NoError(t, res.err, "stderr: %s", res.stderr)
		assert.Equal(t, current(), decodeOneJSONValue(t, res.stdout))
	})

	t.Run("human get defaults to YAML", func(t *testing.T) {
		api := newFakeConfigAPI(current())
		res := runAdaptiveCmd(t, newContractLoader(t, api.ServeHTTP), false, "config", "get")
		require.NoError(t, res.err, "stderr: %s", res.stderr)
		assert.Contains(t, res.stdout, "default_sampling_percentage: 10\n")
	})

	t.Run("human update from stdin needs no --force and prints a summary", func(t *testing.T) {
		// Regression: an earlier draft confirmed on the stdin it had just
		// read the document from, so a piped update failed without --force.
		api := newFakeConfigAPI(current())
		res := runAdaptiveCmdWithStdin(t, newContractLoader(t, api.ServeHTTP), false, replacement,
			"config", "update", "-f", "-")
		require.NoError(t, res.err, "stderr: %s", res.stderr)
		assert.Contains(t, res.stdout, "Updated Adaptive Traces tenant configuration")
		assert.Empty(t, res.stderr, "update must not prompt or write diagnostics on success")

		_, puts := api.snapshot()
		require.Len(t, puts, 1)
		assert.Equal(t, wantSent, puts[0])
	})

	t.Run("agent update emits one mutation doc", func(t *testing.T) {
		api := newFakeConfigAPI(current())
		res := runAdaptiveCmdWithStdin(t, newContractLoader(t, api.ServeHTTP), true, replacement,
			"config", "update", "-f", "-")
		require.NoError(t, res.err, "stderr: %s", res.stderr)

		doc, ok := decodeOneJSONValue(t, res.stdout).(map[string]any)
		require.True(t, ok, "stdout document must be an object")
		assert.Equal(t, "gcx.mutation", doc["type"])
		assert.Equal(t, "1", doc["schema_version"])
		assert.Equal(t, "updated", doc["action"])
		assert.Equal(t, map[string]any{"kind": "config"}, doc["target"])

		_, puts := api.snapshot()
		require.Len(t, puts, 1)
		assert.Equal(t, wantSent, puts[0])
	})

	t.Run("update reads a file path", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(path, []byte(replacement), 0o600))

		api := newFakeConfigAPI(current())
		res := runAdaptiveCmd(t, newContractLoader(t, api.ServeHTTP), false, "config", "update", "-f", path)
		require.NoError(t, res.err, "stderr: %s", res.stderr)

		_, puts := api.snapshot()
		require.Len(t, puts, 1)
		assert.Equal(t, wantSent, puts[0])
	})

	t.Run("get then update round-trips every field", func(t *testing.T) {
		api := newFakeConfigAPI(current())
		loader := newContractLoader(t, api.ServeHTTP)

		got := runAdaptiveCmd(t, loader, false, "config", "get", "-o", "yaml")
		require.NoError(t, got.err, "stderr: %s", got.stderr)

		res := runAdaptiveCmdWithStdin(t, loader, false, got.stdout, "config", "update", "-f", "-")
		require.NoError(t, res.err, "stderr: %s", res.stderr)

		_, puts := api.snapshot()
		require.Len(t, puts, 1)
		assert.Equal(t, current(), puts[0])
	})

	t.Run("failed PUT returns the API error and prints no summary", func(t *testing.T) {
		for _, agentMode := range []bool{false, true} {
			api := newFakeConfigAPI(current())
			api.failMethod, api.failStatus, api.failBody = http.MethodPut, http.StatusBadRequest, `{"error":"invalid config"}`
			res := runAdaptiveCmdWithStdin(t, newContractLoader(t, api.ServeHTTP), agentMode, replacement,
				"config", "update", "-f", "-")
			require.ErrorContains(t, res.err, "request failed with status 400: invalid config", "agent mode %v", agentMode)
			assert.Empty(t, res.stdout, "agent mode %v: the reporter owns the error document", agentMode)
		}
	})

	t.Run("missing tenant gets recovery steps", func(t *testing.T) {
		// The body the API sends for a stack with no Adaptive Traces tenant.
		const tenantNotFound = `{"code":"tenant_not_found","error":"Tenant not found"}`
		for _, tc := range []struct {
			method    string
			operation string
			args      []string
		}{
			{http.MethodGet, "get config", []string{"config", "get"}},
			{http.MethodPut, "update config", []string{"config", "update", "-f", "-"}},
		} {
			for _, agentMode := range []bool{false, true} {
				api := newFakeConfigAPI(current())
				api.failMethod, api.failStatus, api.failBody = tc.method, http.StatusNotFound, tenantNotFound
				res := runAdaptiveCmdWithStdin(t, newContractLoader(t, api.ServeHTTP), agentMode, replacement, tc.args...)

				var detailed *gcxerrors.DetailedError
				require.ErrorAs(t, res.err, &detailed, "%s, agent mode %v", tc.method, agentMode)
				assert.Equal(t, gcxerrors.SummaryResourceNotFound, detailed.Summary)
				assert.Contains(t, detailed.Details, tc.operation+": the Adaptive Traces API has no tenant for this stack")
				assert.Contains(t, detailed.Suggestions, "Check that the current context targets the intended stack: gcx config view")
				assert.Equal(t, docs.AdaptiveTraces, detailed.DocsLink)
				assert.Empty(t, res.stdout)

				// The usage-event reporter reads the status through Parent.
				var statusErr *gcxerrors.HTTPStatusError
				require.ErrorAs(t, res.err, &statusErr)
				assert.Equal(t, http.StatusNotFound, statusErr.Status)
			}
		}
	})

	t.Run("other 404s keep the generic HTTP error", func(t *testing.T) {
		for _, body := range []string{
			"404 page not found",           // a route the server does not serve
			`{"error":"Tenant not found"}`, // the same text without the error code
		} {
			api := newFakeConfigAPI(current())
			api.failMethod, api.failStatus, api.failBody = http.MethodGet, http.StatusNotFound, body
			res := runAdaptiveCmd(t, newContractLoader(t, api.ServeHTTP), false, "config", "get")

			var detailed *gcxerrors.DetailedError
			require.NotErrorAs(t, res.err, &detailed, "body %q", body)
			var statusErr *gcxerrors.HTTPStatusError
			require.ErrorAs(t, res.err, &statusErr, "body %q", body)
			assert.Equal(t, http.StatusNotFound, statusErr.Status)
		}
	})

	t.Run("missing file fails before any request", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "missing.yaml")

		api := newFakeConfigAPI(current())
		res := runAdaptiveCmd(t, newContractLoader(t, api.ServeHTTP), false, "config", "update", "-f", path)
		require.ErrorContains(t, res.err, "opening file "+path)
		require.ErrorIs(t, res.err, os.ErrNotExist)
		assert.Empty(t, res.stdout)
		requests, _ := api.snapshot()
		assert.Zero(t, requests)
	})

	t.Run("missing --filename is a usage error before any request", func(t *testing.T) {
		api := newFakeConfigAPI(current())
		res := runAdaptiveCmd(t, newContractLoader(t, api.ServeHTTP), true, "config", "update")

		var usageErr *gcxerrors.UsageError
		require.ErrorAs(t, res.err, &usageErr)
		assert.Contains(t, usageErr.Message, "--filename/-f is required")
		assert.Empty(t, res.stdout)
		requests, _ := api.snapshot()
		assert.Zero(t, requests)
	})

	t.Run("oversized stdin fails before any request", func(t *testing.T) {
		oversized := "default_sampling_percentage: 10\n#" + strings.Repeat("x", traces.MaxConfigFileSize)

		api := newFakeConfigAPI(current())
		res := runAdaptiveCmdWithStdin(t, newContractLoader(t, api.ServeHTTP), false, oversized,
			"config", "update", "-f", "-")
		require.ErrorContains(t, res.err, "stdin: config payload exceeds the 512 KiB limit")
		assert.Empty(t, res.stdout)
		requests, _ := api.snapshot()
		assert.Zero(t, requests)
	})
}
