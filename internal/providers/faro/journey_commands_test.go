package faro //nolint:testpackage // Drives unexported journey command constructors through loader seams.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grafana/gcx/internal/agent"
	internalconfig "github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/query/pinot"
	querysql "github.com/grafana/gcx/internal/query/sql"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

type fakeJourneyConfigLoader struct {
	grafanaURL string
	pinotUID   string
	savedKind  string
	savedUID   string
}

func (f *fakeJourneyConfigLoader) LoadFullConfig(context.Context) (*internalconfig.Config, error) {
	ds := map[string]string{}
	if f.pinotUID != "" {
		ds[datasourcePinot] = f.pinotUID
	}
	return &internalconfig.Config{
		CurrentContext: "test",
		Contexts: map[string]*internalconfig.Context{
			"test": {
				Grafana:     &internalconfig.GrafanaConfig{Server: f.grafanaURL, OrgID: 1},
				Datasources: ds,
			},
		},
	}, nil
}

func (f *fakeJourneyConfigLoader) LoadGrafanaConfig(context.Context) (internalconfig.NamespacedRESTConfig, error) {
	return internalconfig.NamespacedRESTConfig{
		Config:     rest.Config{Host: f.grafanaURL},
		Namespace:  "stack-1",
		GrafanaURL: f.grafanaURL,
	}, nil
}

func (f *fakeJourneyConfigLoader) SaveDatasourceUID(_ context.Context, kind, uid string) error {
	f.savedKind = kind
	f.savedUID = uid
	return nil
}

type fakePinotRunner struct {
	mu      sync.Mutex
	calls   []pinot.QueryRequest
	handler func(req pinot.QueryRequest) (*querysql.QueryResponse, error)
}

func (r *fakePinotRunner) Query(_ context.Context, _ string, req pinot.QueryRequest) (*querysql.QueryResponse, error) {
	r.mu.Lock()
	r.calls = append(r.calls, req)
	r.mu.Unlock()
	return r.handler(req)
}

type journeyTestServer struct {
	*httptest.Server

	mu          sync.Mutex
	apps        []map[string]any
	journeys    map[string]map[string]any
	lastPost    map[string]any
	lastPut     map[string]any
	reqCount    int
	postCount   int
	putCount    int
	postStatus  int
	putStatus   int
	routeAbsent bool
	denyWrite   bool
}

func newJourneyTestServer(t *testing.T) *journeyTestServer {
	t.Helper()

	updatedAt := "2026-12-16T09:00:00Z"
	desc := "From cart to confirmed order"
	s := &journeyTestServer{
		apps: []map[string]any{
			{"id": 42, "name": "shop", "appType": "web", "datasource": "pinot"},
			{"id": 99, "name": "legacy-web", "appType": "web", "datasource": "loki"},
		},
		journeys: map[string]map[string]any{
			"17": {
				"id":                   17,
				"name":                 "Checkout",
				"description":          desc,
				"defaultWindowSeconds": 1800,
				"updatedAt":            updatedAt,
				"steps": []map[string]any{
					{"position": 2, "type": "custom_event", "value": "order_confirmed", "isGoal": true},
					{"position": 1, "type": "navigation", "value": "/cart", "isGoal": false},
				},
			},
			"18": {
				"id":                   18,
				"name":                 "Onboarding",
				"description":          "Sign-up completion",
				"defaultWindowSeconds": 900,
				"updatedAt":            updatedAt,
				"steps": []map[string]any{
					{"position": 1, "type": "navigation", "value": "/signup", "isGoal": false},
					{"position": 2, "type": "user_action", "value": "complete-profile", "isGoal": true},
				},
			},
		},
	}

	writeJSON := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		if err := json.NewEncoder(w).Encode(v); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc(basePath, func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.reqCount++
		writeJSON(w, http.StatusOK, s.apps)
	})
	mux.HandleFunc("/api/datasources", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		s.reqCount++
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, []map[string]any{
			{"uid": "pinot-1", "type": "startree-pinot-datasource", "name": "Pinot"},
		})
	})
	mux.HandleFunc("/api/datasources/uid/pinot-1", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		s.reqCount++
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"uid": "pinot-1", "type": "startree-pinot-datasource", "name": "Pinot",
		})
	})
	mux.HandleFunc(basePath+"/", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.reqCount++
		if s.routeAbsent {
			http.Error(w, "404 page not found", http.StatusNotFound)
			return
		}
		trimmed := strings.TrimPrefix(r.URL.Path, basePath+"/")
		parts := strings.Split(trimmed, "/")
		if len(parts) < 2 || parts[1] != "journeys" {
			http.NotFound(w, r)
			return
		}
		appID := parts[0]
		if len(parts) == 2 {
			switch r.Method {
			case http.MethodGet:
				if appID == "99" {
					writeJSON(w, http.StatusOK, []map[string]any{})
					return
				}
				list := make([]map[string]any, 0, len(s.journeys))
				for _, id := range []string{"17", "18", "19"} {
					if j, ok := s.journeys[id]; ok {
						list = append(list, j)
					}
				}
				writeJSON(w, http.StatusOK, list)
			case http.MethodPost:
				s.postCount++
				if s.denyWrite {
					writeJSON(w, http.StatusForbidden, map[string]any{"message": "plugin proxy route access denied"})
					return
				}
				if s.postStatus != 0 {
					writeJSON(w, s.postStatus, map[string]any{"error": "a journey with this name already exists for this app"})
					return
				}
				var payload map[string]any
				_ = json.NewDecoder(r.Body).Decode(&payload)
				s.lastPost = payload
				payload["id"] = 25
				writeJSON(w, http.StatusCreated, payload)
			}
			return
		}
		jID := parts[2]
		switch r.Method {
		case http.MethodGet:
			j, ok := s.journeys[jID]
			if !ok {
				writeJSON(w, http.StatusNotFound, map[string]any{"error": "journey not found"})
				return
			}
			writeJSON(w, http.StatusOK, j)
		case http.MethodPut:
			s.putCount++
			if s.denyWrite {
				writeJSON(w, http.StatusForbidden, map[string]any{"message": "plugin proxy route access denied"})
				return
			}
			if s.putStatus != 0 {
				writeJSON(w, s.putStatus, map[string]any{"error": "journey not found"})
				return
			}
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			s.lastPut = payload
			payload["id"] = 17
			writeJSON(w, http.StatusOK, payload)
		}
	})

	s.Server = httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func runJourneyCmd(t *testing.T, cmd *cobra.Command, stdin string, args []string) (string, string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetArgs(args)
	err := cmd.Execute()
	return stdout.String(), stderr.String(), err
}

func TestListJourneys_SearchLimitAndEmptyEnvelope(t *testing.T) {
	withPlainColors(t)
	agent.SetFlag(false)
	t.Cleanup(func() { agent.SetFlag(false) })

	srv := newJourneyTestServer(t)
	loader := &fakeJourneyConfigLoader{grafanaURL: srv.URL}

	t.Run("search filters before limit and attaches list_meta only when truncated", func(t *testing.T) {
		stdout, stderr, err := runJourneyCmd(t, newListJourneysCommand(loader), "", []string{"--app", "shop-42", "--limit", "1", "-o", "json"})
		require.NoError(t, err)
		doc := decodeSingleJSONValue(t, stdout)
		assert.Equal(t, journeyListResultType, doc["type"])
		assert.Equal(t, "1", doc["schema_version"])
		items, ok := doc["items"].([]any)
		require.True(t, ok)
		assert.Len(t, items, 1)
		meta, ok := doc["list_meta"].(map[string]any)
		require.True(t, ok, "truncated page must carry list_meta")
		assert.Equal(t, true, meta["truncated"])
		assert.Contains(t, stderr, "showing first 1 of 2")
	})

	t.Run("search match not truncated omits list_meta", func(t *testing.T) {
		stdout, stderr, err := runJourneyCmd(t, newListJourneysCommand(loader), "", []string{"--app", "shop-42", "--search", "SIGN-UP", "-o", "json"})
		require.NoError(t, err)
		doc := decodeSingleJSONValue(t, stdout)
		items, ok := doc["items"].([]any)
		require.True(t, ok)
		require.Len(t, items, 1)
		firstItem, ok := items[0].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "Onboarding", firstItem["name"])
		assert.NotContains(t, doc, "list_meta")
		assert.Empty(t, stderr)
	})

	t.Run("no matches returns items: []", func(t *testing.T) {
		stdout, _, err := runJourneyCmd(t, newListJourneysCommand(loader), "", []string{"--app", "shop-42", "--search", "does-not-exist", "-o", "json"})
		require.NoError(t, err)
		assert.Contains(t, stdout, `"items": []`)
	})

	t.Run("unavailable route distinguished from empty list", func(t *testing.T) {
		srv.routeAbsent = true
		t.Cleanup(func() { srv.routeAbsent = false })
		_, _, err := runJourneyCmd(t, newListJourneysCommand(loader), "", []string{"--app", "shop-42"})
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrJourneyRouteUnavailable)
	})

	t.Run("future step type on one stored journey does not break list", func(t *testing.T) {
		srv.mu.Lock()
		srv.journeys["19"] = map[string]any{
			"id":                   19,
			"name":                 "Future journey",
			"defaultWindowSeconds": 1800,
			"steps": []map[string]any{
				{"position": 1, "type": "future_signal", "value": "x", "isGoal": false},
				{"position": 2, "type": "navigation", "value": "/done", "isGoal": true},
			},
		}
		srv.mu.Unlock()
		t.Cleanup(func() {
			srv.mu.Lock()
			delete(srv.journeys, "19")
			srv.mu.Unlock()
		})

		stdout, _, err := runJourneyCmd(t, newListJourneysCommand(loader), "", []string{"--app", "shop-42", "-o", "json"})
		require.NoError(t, err)
		assert.Contains(t, stdout, `"Future journey"`)

		// Strict validation still applies when fetching the full definition.
		_, _, err = runJourneyCmd(t, newGetJourneyCommand(loader), "", []string{"19", "--app", "shop-42"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unsupported type")
	})
}

func TestGetJourney_DefaultsToYAMLAndSortsSteps(t *testing.T) {
	withPlainColors(t)
	agent.SetFlag(false)
	t.Cleanup(func() { agent.SetFlag(false) })

	srv := newJourneyTestServer(t)
	loader := &fakeJourneyConfigLoader{grafanaURL: srv.URL}

	stdout, _, err := runJourneyCmd(t, newGetJourneyCommand(loader), "", []string{"17", "--app", "shop-42"})
	require.NoError(t, err)
	assert.Contains(t, stdout, `id: "17"`)
	assert.Contains(t, stdout, `appId: "42"`)
	assert.Contains(t, stdout, "defaultWindowSeconds: 1800")
	// Step 1 (/cart) must precede step 2 (order_confirmed) even though server sent them reversed.
	assert.Less(t, strings.Index(stdout, "/cart"), strings.Index(stdout, "order_confirmed"))
	assert.NotContains(t, stdout, "position:")
	assert.NotContains(t, stdout, "isGoal:")

	// Not found returns ErrJourneyNotFound (not route unavailable).
	_, _, err = runJourneyCmd(t, newGetJourneyCommand(loader), "", []string{"999", "--app", "shop-42"})
	require.ErrorIs(t, err, ErrJourneyNotFound)

	// Route-absent 404 body is positively classified as ErrJourneyRouteUnavailable,
	// whereas generic service 404 bodies are not.
	assert.True(t, isJourneyRouteUnavailableBody([]byte("404 page not found\n")))
	assert.True(t, isJourneyRouteUnavailableBody([]byte(`{"message":"plugin not found"}`)))
	assert.False(t, isJourneyRouteUnavailableBody([]byte(`{"error":"app not found"}`)))
	assert.False(t, isJourneyRouteUnavailableBody([]byte(`{"error":"not found"}`)))
}

func TestCreateJourney_DryRunRealWriteAndRejections(t *testing.T) {
	withPlainColors(t)
	agent.SetFlag(false)
	t.Cleanup(func() { agent.SetFlag(false) })

	srv := newJourneyTestServer(t)
	loader := &fakeJourneyConfigLoader{grafanaURL: srv.URL}
	draftPath := writeTestFile(t, "new.yaml", `name: New checkout
steps:
  - type: navigation
    value: /cart
  - type: custom_event
    value: order_confirmed
`)

	t.Run("dry-run previews resolved definition without writing or inventing id", func(t *testing.T) {
		stdout, _, err := runJourneyCmd(t, newCreateJourneyCommand(loader), "", []string{"--app", "shop-42", "-f", draftPath, "--dry-run", "-o", "json"})
		require.NoError(t, err)
		assert.Equal(t, 0, srv.postCount)
		doc := decodeSingleJSONValue(t, stdout)
		assert.Equal(t, "gcx.mutation", doc["type"])
		assert.Equal(t, true, doc["dry_run"])
		target, ok := doc["target"].(map[string]any)
		require.True(t, ok)
		assert.NotContains(t, target, "id")
		proposed, ok := doc["proposed"].(map[string]any)
		require.True(t, ok)
		assert.InDelta(t, float64(1800), proposed["defaultWindowSeconds"], 0.001)
	})

	t.Run("inline --step flags create without a file", func(t *testing.T) {
		stdout, _, err := runJourneyCmd(t, newCreateJourneyCommand(loader), "", []string{
			"--app", "shop-42",
			"--name", "Inline checkout",
			"--description", "Created via flags",
			"--window", "15m",
			"--step", "type=navigation,value=/cart",
			"--step", "type=http_request,value=/api/payments,method=POST,result=success",
			"--step", "type=custom_event,value=order_confirmed",
			"--dry-run",
			"-o", "json",
		})
		require.NoError(t, err)
		doc := decodeSingleJSONValue(t, stdout)
		proposed, ok := doc["proposed"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "Inline checkout", proposed["name"])
		assert.Equal(t, "Created via flags", proposed["description"])
		assert.InDelta(t, float64(900), proposed["defaultWindowSeconds"], 0.001)
		steps, ok := proposed["steps"].([]any)
		require.True(t, ok)
		assert.Len(t, steps, 3)
	})

	t.Run("rejects combining -f with inline flags before network calls", func(t *testing.T) {
		beforeReqs := srv.reqCount
		_, _, err := runJourneyCmd(t, newCreateJourneyCommand(loader), "", []string{
			"--app", "shop-42", "-f", draftPath, "--name", "Conflict",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cannot be combined")
		assert.Equal(t, beforeReqs, srv.reqCount)
	})

	t.Run("validates invalid definition statically before network calls", func(t *testing.T) {
		badFile := writeTestFile(t, "one-step.yaml", `name: Too short
steps:
  - {type: navigation, value: /only-one}
`)
		beforeReqs := srv.reqCount
		_, _, err := runJourneyCmd(t, newCreateJourneyCommand(loader), "", []string{"--app", "shop-42", "-f", badFile})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "between 2 and 10 steps")
		assert.Equal(t, beforeReqs, srv.reqCount, "static validation must fail before hitting Grafana")
	})

	t.Run("real create returns SingleMutation and sends derived wire positions", func(t *testing.T) {
		agent.SetFlag(true)
		t.Cleanup(func() { agent.SetFlag(false) })
		stdout, _, err := runJourneyCmd(t, newCreateJourneyCommand(loader), "", []string{"--app", "shop-42", "-f", draftPath})
		require.NoError(t, err)
		assert.Equal(t, 1, srv.postCount)
		doc := decodeSingleJSONValue(t, stdout)
		assert.Equal(t, "gcx.mutation", doc["type"])
		assert.Equal(t, "created", doc["action"])
		target, ok := doc["target"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "25", target["id"])
		wireSteps, ok := srv.lastPost["steps"].([]any)
		require.True(t, ok)
		step0, ok := wireSteps[0].(map[string]any)
		require.True(t, ok)
		step1, ok := wireSteps[1].(map[string]any)
		require.True(t, ok)
		assert.InDelta(t, float64(1), step0["position"], 0.001)
		assert.Equal(t, false, step0["isGoal"])
		assert.InDelta(t, float64(2), step1["position"], 0.001)
		assert.Equal(t, true, step1["isGoal"])
	})

	t.Run("rejects file containing saved id", func(t *testing.T) {
		withID := writeTestFile(t, "with-id.yaml", `id: "17"
name: Duplicate
steps:
  - {type: navigation, value: /a}
  - {type: navigation, value: /b}
`)
		_, _, err := runJourneyCmd(t, newCreateJourneyCommand(loader), "", []string{"--app", "shop-42", "-f", withID})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "existing id")
	})

	t.Run("name conflict returns ErrJourneyConflict", func(t *testing.T) {
		srv.postStatus = http.StatusConflict
		t.Cleanup(func() { srv.postStatus = 0 })
		_, _, err := runJourneyCmd(t, newCreateJourneyCommand(loader), "", []string{"--app", "shop-42", "-f", draftPath})
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrJourneyConflict)
	})

	t.Run("plugin proxy write denial surfaces PluginRouteDeniedError", func(t *testing.T) {
		srv.denyWrite = true
		t.Cleanup(func() { srv.denyWrite = false })
		_, _, err := runJourneyCmd(t, newCreateJourneyCommand(loader), "", []string{"--app", "shop-42", "-f", draftPath})
		require.Error(t, err)
		var denied *providers.PluginRouteDeniedError
		require.ErrorAs(t, err, &denied)
		assert.Equal(t, appsWriteAction, denied.Action)
	})
}

func TestUpdateJourney_MergeStaleConfirmationAndForce(t *testing.T) {
	withPlainColors(t)
	agent.SetFlag(false)
	t.Cleanup(func() { agent.SetFlag(false) })

	srv := newJourneyTestServer(t)
	loader := &fakeJourneyConfigLoader{grafanaURL: srv.URL}

	t.Run("dry-run preserves omitted fields and shows current and proposed", func(t *testing.T) {
		editFile := writeTestFile(t, "edit.yaml", `id: "17"
appId: "42"
name: Checkout v2
updatedAt: "2026-12-16T09:00:00Z"
steps:
  - type: navigation
    value: /cart
  - type: http_request
    value: /api/payments
    method: POST
    resultFilter: success
  - type: custom_event
    value: order_confirmed
`)
		stdout, _, err := runJourneyCmd(t, newUpdateJourneyCommand(loader), "", []string{"17", "--app", "shop-42", "-f", editFile, "--dry-run", "-o", "json"})
		require.NoError(t, err)
		assert.Equal(t, 0, srv.putCount)
		doc := decodeSingleJSONValue(t, stdout)
		assert.Equal(t, true, doc["dry_run"])
		proposed, ok := doc["proposed"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "From cart to confirmed order", proposed["description"])
		assert.InDelta(t, float64(1800), proposed["defaultWindowSeconds"], 0.001)
		assert.NotNil(t, doc["current"])
	})

	t.Run("inline flags update only specified fields", func(t *testing.T) {
		stdout, _, err := runJourneyCmd(t, newUpdateJourneyCommand(loader), "", []string{
			"17", "--app", "shop-42",
			"--window", "15m",
			"--step", "type=navigation,value=/cart",
			"--step", "type=user_action,value=submit-order",
			"--dry-run",
			"-o", "json",
		})
		require.NoError(t, err)
		doc := decodeSingleJSONValue(t, stdout)
		proposed, ok := doc["proposed"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "Checkout", proposed["name"])
		assert.Equal(t, "From cart to confirmed order", proposed["description"])
		assert.InDelta(t, float64(900), proposed["defaultWindowSeconds"], 0.001)
	})

	t.Run("validates bad update file statically before network calls", func(t *testing.T) {
		badFile := writeTestFile(t, "bad-update.yaml", `name: Bad
steps:
  - {type: navigation, value: /only-one}
`)
		beforeReqs := srv.reqCount
		_, _, err := runJourneyCmd(t, newUpdateJourneyCommand(loader), "", []string{"17", "--app", "shop-42", "-f", badFile, "--force"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "between 2 and 10 steps")
		assert.Equal(t, beforeReqs, srv.reqCount)
	})

	t.Run("explicit empty description clears description", func(t *testing.T) {
		clearFile := writeTestFile(t, "clear.yaml", `name: Checkout
description: ""
steps:
  - {type: navigation, value: /cart}
  - {type: custom_event, value: order_confirmed}
`)
		stdout, _, err := runJourneyCmd(t, newUpdateJourneyCommand(loader), "", []string{"17", "--app", "shop-42", "-f", clearFile, "--force", "-o", "json"})
		require.NoError(t, err)
		doc := decodeSingleJSONValue(t, stdout)
		assert.Equal(t, "updated", doc["action"])
		assert.NotContains(t, srv.lastPut, "description")
	})

	t.Run("rejects stale exported updatedAt", func(t *testing.T) {
		staleFile := writeTestFile(t, "stale.yaml", `id: "17"
name: Checkout
updatedAt: "2026-12-15T00:00:00Z"
steps:
  - {type: navigation, value: /cart}
  - {type: custom_event, value: order_confirmed}
`)
		_, _, err := runJourneyCmd(t, newUpdateJourneyCommand(loader), "", []string{"17", "--app", "shop-42", "-f", staleFile, "--force"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "changed since export")
	})

	t.Run("declined prompt exits 5 with no write", func(t *testing.T) {
		beforePuts := srv.putCount
		f := writeTestFile(t, "decline.yaml", `name: Checkout
steps:
  - {type: navigation, value: /cart}
  - {type: custom_event, value: order_confirmed}
`)
		_, _, err := runJourneyCmd(t, newUpdateJourneyCommand(loader), "n\n", []string{"17", "--app", "shop-42", "-f", f})
		require.Error(t, err)
		assert.Equal(t, beforePuts, srv.putCount)
		var detailed *gcxerrors.DetailedError
		require.ErrorAs(t, err, &detailed)
		require.NotNil(t, detailed.ExitCode)
		assert.Equal(t, gcxerrors.ExitCancelled, *detailed.ExitCode)
	})

	t.Run("agent mode without --force refuses write", func(t *testing.T) {
		agent.SetFlag(true)
		t.Cleanup(func() { agent.SetFlag(false) })
		beforePuts := srv.putCount
		f := writeTestFile(t, "agent.yaml", `name: Checkout
steps:
  - {type: navigation, value: /cart}
  - {type: custom_event, value: order_confirmed}
`)
		_, _, err := runJourneyCmd(t, newUpdateJourneyCommand(loader), "", []string{"17", "--app", "shop-42", "-f", f})
		require.Error(t, err)
		require.ErrorIs(t, err, providers.ErrAgentModeRequiresForce)
		assert.Equal(t, beforePuts, srv.putCount)
	})

	t.Run("stdin -f - requires --force", func(t *testing.T) {
		agent.SetFlag(false)
		beforePuts := srv.putCount
		stdinYAML := `name: Checkout
steps:
  - {type: navigation, value: /cart}
  - {type: custom_event, value: order_confirmed}
`
		_, _, err := runJourneyCmd(t, newUpdateJourneyCommand(loader), stdinYAML, []string{"17", "--app", "shop-42", "-f", "-"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "pass --force")
		assert.Equal(t, beforePuts, srv.putCount)
	})
}

func TestQueryJourney_SavedDraftViewsEligibilityAndExploreLinks(t *testing.T) {
	withPlainColors(t)
	agent.SetFlag(false)
	t.Cleanup(func() { agent.SetFlag(false) })

	fixedNow := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	origNow := journeyNow
	journeyNow = func() time.Time { return fixedNow }
	t.Cleanup(func() { journeyNow = origNow })

	srv := newJourneyTestServer(t)
	loader := &fakeJourneyConfigLoader{grafanaURL: srv.URL, pinotUID: "pinot-1"}

	t.Run("saved funnel query returns structured JSON and Explore link", func(t *testing.T) {
		runner := &fakePinotRunner{
			handler: func(_ pinot.QueryRequest) (*querysql.QueryResponse, error) {
				return &querysql.QueryResponse{
					Columns: []querysql.Column{{Name: "level"}, {Name: "users"}},
					Rows:    [][]any{{int64(1), int64(3)}, {int64(2), int64(7)}},
				}, nil
			},
		}
		origRunner := newJourneyPinotRunner
		newJourneyPinotRunner = func(internalconfig.NamespacedRESTConfig) (pinotQuerier, error) { return runner, nil }
		t.Cleanup(func() { newJourneyPinotRunner = origRunner })

		stdout, stderr, err := runJourneyCmd(t, newQueryJourneyCommand(loader), "", []string{"17", "--app", "shop-42", "--since", "24h", "--share-link", "-o", "json"})
		require.NoError(t, err)
		doc := decodeSingleJSONValue(t, stdout)
		assert.Equal(t, journeyQueryResultType, doc["type"])
		assert.Equal(t, "saved", doc["source"])
		assert.Equal(t, "17", doc["journey_id"])
		funnel, ok := doc["funnel"].(map[string]any)
		require.True(t, ok)
		assert.InDelta(t, float64(10), funnel["entrants"], 0.001)
		assert.InDelta(t, float64(7), funnel["completed"], 0.001)
		assert.Contains(t, stderr, "Explore link: "+srv.URL+"/explore?")
	})

	t.Run("inline --step query works without creating a file", func(t *testing.T) {
		runner := &fakePinotRunner{
			handler: func(_ pinot.QueryRequest) (*querysql.QueryResponse, error) {
				return &querysql.QueryResponse{
					Columns: []querysql.Column{{Name: "level"}, {Name: "users"}},
					Rows:    [][]any{{int64(1), int64(5)}, {int64(2), int64(5)}},
				}, nil
			},
		}
		origRunner := newJourneyPinotRunner
		newJourneyPinotRunner = func(internalconfig.NamespacedRESTConfig) (pinotQuerier, error) { return runner, nil }
		t.Cleanup(func() { newJourneyPinotRunner = origRunner })

		stdout, _, err := runJourneyCmd(t, newQueryJourneyCommand(loader), "", []string{
			"--app", "shop-42",
			"--since", "24h",
			"--window", "15m",
			"--name", "Quick checkout check",
			"--step", "type=navigation,value=/cart",
			"--step", "type=custom_event,value=order_confirmed",
			"-o", "json",
		})
		require.NoError(t, err)
		doc := decodeSingleJSONValue(t, stdout)
		assert.Equal(t, "draft", doc["source"])
		assert.Equal(t, "Quick checkout check", doc["journey_name"])
		assert.InDelta(t, float64(900), doc["default_window_seconds"], 0.001)
		assert.NotContains(t, doc, "journey_id")
	})

	t.Run("draft query with saved id but omitted window is rejected before network calls", func(t *testing.T) {
		badDraft := writeTestFile(t, "bad-draft.yaml", `id: "17"
name: Checkout edit
steps:
  - {type: navigation, value: /cart}
  - {type: custom_event, value: order_confirmed}
`)
		beforeReqs := srv.reqCount
		_, _, err := runJourneyCmd(t, newQueryJourneyCommand(loader), "", []string{"--app", "shop-42", "-f", badDraft, "--since", "1d"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "omits defaultWindowSeconds")
		assert.Equal(t, beforeReqs, srv.reqCount, "malformed draft must fail before resolving app or datasource")
	})

	t.Run("standalone draft defaults to 1800s and never calls write endpoints", func(t *testing.T) {
		runner := &fakePinotRunner{
			handler: func(_ pinot.QueryRequest) (*querysql.QueryResponse, error) {
				return &querysql.QueryResponse{}, nil
			},
		}
		origRunner := newJourneyPinotRunner
		newJourneyPinotRunner = func(internalconfig.NamespacedRESTConfig) (pinotQuerier, error) { return runner, nil }
		t.Cleanup(func() { newJourneyPinotRunner = origRunner })

		draft := writeTestFile(t, "draft.yaml", `name: Draft flow
steps:
  - {type: navigation, value: /a}
  - {type: custom_event, value: b}
`)
		beforePosts, beforePuts := srv.postCount, srv.putCount
		stdout, _, err := runJourneyCmd(t, newQueryJourneyCommand(loader), "", []string{"--app", "shop-42", "-f", draft, "--since", "1d", "-o", "json"})
		require.NoError(t, err)
		assert.Equal(t, beforePosts, srv.postCount)
		assert.Equal(t, beforePuts, srv.putCount)
		doc := decodeSingleJSONValue(t, stdout)
		assert.Equal(t, "draft", doc["source"])
		assert.NotContains(t, doc, "journey_id")
		assert.InDelta(t, float64(1800), doc["default_window_seconds"], 0.001)
	})

	t.Run("summary runs all queries atomically and fails if one fails", func(t *testing.T) {
		runner := &fakePinotRunner{
			handler: func(req pinot.QueryRequest) (*querysql.QueryResponse, error) {
				if strings.Contains(req.RawSQL, "p75_seconds") {
					return nil, errors.New("pinot timeout")
				}
				return &querysql.QueryResponse{}, nil
			},
		}
		origRunner := newJourneyPinotRunner
		newJourneyPinotRunner = func(internalconfig.NamespacedRESTConfig) (pinotQuerier, error) { return runner, nil }
		t.Cleanup(func() { newJourneyPinotRunner = origRunner })

		_, _, err := runJourneyCmd(t, newQueryJourneyCommand(loader), "", []string{"17", "--app", "shop-42", "--since", "24h", "--view", "summary"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "pinot timeout")
	})

	t.Run("rejects Loki-backed app without falling back", func(t *testing.T) {
		_, _, err := runJourneyCmd(t, newQueryJourneyCommand(loader), "", []string{"17", "--app", "legacy-web-99", "--since", "1d"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), `uses the "loki" telemetry backend`)
	})

	t.Run("rejects range exceeding 30-day retention", func(t *testing.T) {
		_, _, err := runJourneyCmd(t, newQueryJourneyCommand(loader), "", []string{"17", "--app", "shop-42", "--since", "31d"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "30-day")
	})

	t.Run("rejects multiple sources", func(t *testing.T) {
		draft := writeTestFile(t, "both.yaml", `name: Draft
steps:
  - {type: navigation, value: /a}
  - {type: navigation, value: /b}
`)
		_, _, err := runJourneyCmd(t, newQueryJourneyCommand(loader), "", []string{"17", "--app", "shop-42", "-f", draft, "--since", "1d"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "specify exactly one journey source")
	})

	t.Run("--since resolves against single journeyNow clock regardless of system date", func(t *testing.T) {
		farPast := time.Date(2025, 1, 15, 12, 0, 0, 0, time.UTC)
		prevNow := journeyNow
		journeyNow = func() time.Time { return farPast }
		t.Cleanup(func() { journeyNow = prevNow })

		runner := &fakePinotRunner{
			handler: func(_ pinot.QueryRequest) (*querysql.QueryResponse, error) {
				return &querysql.QueryResponse{}, nil
			},
		}
		origRunner := newJourneyPinotRunner
		newJourneyPinotRunner = func(internalconfig.NamespacedRESTConfig) (pinotQuerier, error) { return runner, nil }
		t.Cleanup(func() { newJourneyPinotRunner = origRunner })

		stdout, _, err := runJourneyCmd(t, newQueryJourneyCommand(loader), "", []string{"17", "--app", "shop-42", "--since", "24h", "-o", "json"})
		require.NoError(t, err)
		doc := decodeSingleJSONValue(t, stdout)
		assert.Equal(t, "2025-01-14T12:00:00Z", doc["from"])
		assert.Equal(t, "2025-01-15T12:00:00Z", doc["to"])
	})
}
