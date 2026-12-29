package kg_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grafana/gcx/internal/agent"
	internalconfig "github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers/kg"
	"github.com/grafana/gcx/internal/query/knowledgegraph"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

const kpiTestUID = "kg-1"

//nolint:gochecknoglobals // test fixture
var kpiTestDatasources = []map[string]any{
	{"uid": "prom-1", "name": "prom", "type": "prometheus"},
	{"uid": kpiTestUID, "name": "kg", "type": "grafana-knowledgegraph-datasource"},
}

// kpiQueryBody is the part of an /api/ds/query body the tests check.
type kpiQueryBody struct {
	From    string `json:"from"`
	To      string `json:"to"`
	Queries []struct {
		IntervalMs    int64 `json:"intervalMs"`
		MaxDataPoints int   `json:"maxDataPoints"`

		QueryType   string            `json:"queryType"`
		KPI         string            `json:"kpi"`
		QueryMode   string            `json:"queryMode"`
		CypherQuery string            `json:"cypherQuery"`
		Datasource  map[string]string `json:"datasource"`
	} `json:"queries"`
}

// writeKPIJSON writes v as the fake's response body.
func writeKPIJSON(t *testing.T, w http.ResponseWriter, v any) {
	t.Helper()
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Errorf("encode response: %v", err)
	}
}

// kpiFakeGrafana serves one Knowledge Graph datasource: its listing for
// datasource resolution, its /kpis resource and /api/ds/query.
type kpiFakeGrafana struct {
	// datasources is the datasource list; nil serves kpiTestDatasources.
	datasources []map[string]any
	catalog     knowledgegraph.KPICatalog
	query       func(t *testing.T, w http.ResponseWriter)
	mu          sync.Mutex
	types       []string
	queries     []kpiQueryBody
	requests    int
}

func (f *kpiFakeGrafana) list() []map[string]any {
	if f.datasources != nil {
		return f.datasources
	}
	return kpiTestDatasources
}

// kgUID is the Knowledge Graph datasource resolution picks from list.
func (f *kpiFakeGrafana) kgUID() string {
	if f.datasources != nil {
		return "grafanacloud-knowledgegraph"
	}
	return kpiTestUID
}

func (f *kpiFakeGrafana) serve(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests++
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/datasources":
			writeKPIJSON(t, w, f.list())
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/datasources/uid/") && !strings.Contains(r.URL.Path, "/resources/"):
			uid := strings.TrimPrefix(r.URL.Path, "/api/datasources/uid/")
			for _, ds := range f.list() {
				if ds["uid"] == uid {
					writeKPIJSON(t, w, ds)
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodGet && r.URL.Path == "/api/datasources/uid/"+f.kgUID()+"/resources/kpis":
			f.types = append(f.types, r.URL.Query().Get("type"))
			writeKPIJSON(t, w, f.catalog)
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/apis/query.grafana.app/"):
			// The K8s query API isn't enabled; gcx falls back to /api/ds/query.
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodPost && r.URL.Path == "/api/ds/query":
			var body kpiQueryBody
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("invalid query body: %v", err)
			}
			f.queries = append(f.queries, body)
			f.query(t, w)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func runKPICommand(t *testing.T, srv *httptest.Server, args ...string) (string, error) {
	t.Helper()
	out, _, _, err := runKPICommandFull(t, srv, args...)
	return out, err
}

// runKPICommandFull runs a KPI command against srv and returns its stdout,
// its stderr, the loader, which records the datasources resolution saved, and
// the error.
func runKPICommandFull(t *testing.T, srv *httptest.Server, args ...string) (string, string, *kg.FakeWriteLoader, error) {
	t.Helper()
	t.Setenv("GCX_AGENT_MODE", "false")
	loader := &kg.FakeWriteLoader{Cfg: internalconfig.NamespacedRESTConfig{Config: rest.Config{Host: srv.URL}, Namespace: "stack-1"}}
	cmd := kg.NewKPICommand(loader)
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), errOut.String(), loader, err
}

func enabledCatalog() knowledgegraph.KPICatalog {
	return knowledgegraph.KPICatalog{Enabled: true, KPIs: []knowledgegraph.KPIDefinition{
		{Name: "RequestRate", Title: "Request rate", Unit: "reqps", Description: "Requests per second.", Domain: "metrics", For: []string{"metrics.Service"}, Source: "system"},
	}}
}

func disabledCatalog() knowledgegraph.KPICatalog {
	return knowledgegraph.KPICatalog{Enabled: false, Reason: "flag-off", Message: "KPIs are off for this stack.", KPIs: []knowledgegraph.KPIDefinition{}}
}

func TestKPIList(t *testing.T) {
	f := &kpiFakeGrafana{catalog: enabledCatalog()}
	srv := f.serve(t)

	out, err := runKPICommand(t, srv, "list", "--type", "Service", "-o", "json")
	require.NoError(t, err)
	var kpis []knowledgegraph.KPIDefinition
	require.NoError(t, json.Unmarshal([]byte(out), &kpis))
	assert.Equal(t, enabledCatalog().KPIs, kpis)
	assert.Equal(t, []string{"Service"}, f.types, "--type reaches the route")

	out, _, loader, err := runKPICommandFull(t, srv, "list")
	require.NoError(t, err)
	assert.Contains(t, out, "RequestRate")
	assert.Contains(t, out, "metrics.Service")
	assert.Empty(t, loader.SavedDatasources, "a discovered Knowledge Graph datasource is used, not saved")
}

func TestKPIList_NeverSavesTheDiscoveredDatasource(t *testing.T) {
	// Among several, the resolver picks the provisioned datasource, which it
	// marks for saving; the KPI commands must not save it.
	f := &kpiFakeGrafana{catalog: disabledCatalog(), datasources: []map[string]any{
		{"uid": "kg-other", "name": "other-stack", "type": "grafana-knowledgegraph-datasource"},
		{"uid": "grafanacloud-knowledgegraph", "name": "kg", "type": "grafana-knowledgegraph-datasource"},
	}}
	srv := f.serve(t)

	_, _, loader, err := runKPICommandFull(t, srv, "list")
	require.Error(t, err, "KPIs are disabled")
	assert.Empty(t, loader.SavedDatasources)

	f.catalog = enabledCatalog()
	_, _, loader, err = runKPICommandFull(t, srv, "list")
	require.NoError(t, err)
	assert.Empty(t, loader.SavedDatasources)
}

func TestKPIList_DisabledSuggestsAFixForTheReason(t *testing.T) {
	for reason, want := range map[string]string{
		"flag-off":              "feature flag",
		"managed-cross-stack":   "custom service account",
		"missing-credentials":   "service account token",
		"invalid-configuration": "KPI metrics settings",
	} {
		t.Run(reason, func(t *testing.T) {
			f := &kpiFakeGrafana{catalog: knowledgegraph.KPICatalog{Enabled: false, Reason: reason, Message: "KPIs are off.", KPIs: []knowledgegraph.KPIDefinition{}}}
			_, err := runKPICommand(t, f.serve(t), "list")
			var detailed *gcxerrors.DetailedError
			require.ErrorAs(t, err, &detailed)
			assert.Contains(t, detailed.Summary, reason)
			assert.Contains(t, strings.Join(detailed.Suggestions, "\n"), want)
			if reason != "flag-off" {
				assert.NotContains(t, strings.Join(detailed.Suggestions, "\n"), "feature flag", "only flag-off points at the flag")
			}
		})
	}
}

func TestKPIList_Disabled(t *testing.T) {
	srv := (&kpiFakeGrafana{catalog: disabledCatalog()}).serve(t)
	_, err := runKPICommand(t, srv, "list")
	var detailed *gcxerrors.DetailedError
	require.ErrorAs(t, err, &detailed)
	assert.Contains(t, detailed.Summary, "flag-off")
	assert.Contains(t, detailed.Summary, kpiTestUID)
	assert.Equal(t, "KPIs are off for this stack.", detailed.Details)
	assert.NotEmpty(t, detailed.Suggestions)
}

// kpiFrames answers a KPI query with one series per entity, in the shape the
// Knowledge Graph datasource returns, plus a notice.
func kpiFrames(t *testing.T, w http.ResponseWriter) {
	t.Helper()
	series := func(entity string, values []any) map[string]any {
		return map[string]any{
			"schema": map[string]any{
				"fields": []map[string]any{
					{"name": "Time", "type": "time"},
					{"name": "Request rate", "type": "number", "labels": map[string]string{"entity": entity, "entity_type": "Service", "env": "prod", "namespace": "shop"}, "config": map[string]string{"unit": "reqps"}},
				},
				"meta": map[string]any{"executedQueryString": "sum(rate(x[5m]))", "notices": []map[string]string{{"severity": "warning", "text": "Request rate isn't available for otel.Service entities."}}},
			},
			"data": map[string]any{"values": []any{[]any{1700000000000, 1700000060000, 1700000120000}, values}},
		}
	}
	writeKPIJSON(t, w, map[string]any{"results": map[string]any{"A": map[string]any{"frames": []any{
		series("checkout", []any{1.5, 2.5, nil}),
		series("cart", []any{0.25, 0.5, 0.75}),
	}}}})
}

func TestKPIQuery(t *testing.T) {
	f := &kpiFakeGrafana{catalog: enabledCatalog(), query: kpiFrames}
	srv := f.serve(t)
	cypher := "MATCH (n:Service {namespace: 'shop'}) RETURN n LIMIT 10"

	out, err := runKPICommand(t, srv, "query", "metrics.RequestRate", "--cypher", cypher, "--since", "2h", "--points", "-o", "json")
	require.NoError(t, err)

	require.Len(t, f.queries, 1)
	require.Len(t, f.queries[0].Queries, 1)
	q := f.queries[0].Queries[0]
	assert.Equal(t, "metrics", q.QueryType)
	assert.Equal(t, "metrics.RequestRate", q.KPI)
	assert.Equal(t, "cypher", q.QueryMode)
	assert.Equal(t, cypher, q.CypherQuery)
	assert.Equal(t, map[string]string{"uid": kpiTestUID, "type": "grafana-knowledgegraph-datasource"}, q.Datasource)
	from, err := strconv.ParseInt(f.queries[0].From, 10, 64)
	require.NoError(t, err)
	to, err := strconv.ParseInt(f.queries[0].To, 10, 64)
	require.NoError(t, err)
	assert.Equal(t, (2 * time.Hour).Milliseconds(), to-from, "--since 2h is the queried window")
	assert.Equal(t, 300, q.MaxDataPoints)
	assert.Equal(t, (2*time.Hour).Milliseconds()/300, q.IntervalMs, "the step spreads 300 samples over the window")

	var r knowledgegraph.KPIResult
	require.NoError(t, json.Unmarshal([]byte(out), &r))
	assert.Equal(t, kpiTestUID, r.Datasource)
	require.Len(t, r.Series, 2)
	assert.Equal(t, "cart", r.Series[0].Entity, "series are sorted by entity")
	checkout := r.Series[1]
	assert.Equal(t, "Service", checkout.Type)
	assert.Equal(t, "prod", checkout.Env)
	assert.Equal(t, "shop", checkout.Namespace)
	assert.Equal(t, "reqps", checkout.Unit)
	require.Len(t, checkout.Points, 3)
	assert.Nil(t, checkout.Points[2].Value, "a null sample stays null")
	require.NotNil(t, checkout.Last)
	assert.InDelta(t, 2.5, *checkout.Last.Value, 0, "last is the last non-null sample")
	assert.Equal(t, int64(1700000060000), checkout.Last.Time.UnixMilli())
	require.NotNil(t, checkout.Avg)
	assert.InDelta(t, 2.0, *checkout.Avg, 1e-9, "nulls don't count toward the average")
	require.NotNil(t, checkout.Max)
	assert.InDelta(t, 2.5, *checkout.Max, 0)
	assert.Equal(t, []string{"Request rate isn't available for otel.Service entities."}, r.Notices, "each notice once")
	assert.Equal(t, "sum(rate(x[5m]))", r.Queries)

	out, errOut, _, err := runKPICommandFull(t, srv, "query", "RequestRate", "--cypher", cypher)
	require.NoError(t, err)
	assert.Contains(t, out, "checkout")
	assert.Contains(t, out, "2.5")
	assert.NotContains(t, out, "isn't available", "the table holds only the series")
	assert.Contains(t, errOut, "Request rate isn't available for otel.Service entities.", "notices go to stderr with table output")

	out, err = runKPICommand(t, srv, "query", "RequestRate", "--cypher", cypher, "-o", "json")
	require.NoError(t, err)
	var lastOnly knowledgegraph.KPIResult
	require.NoError(t, json.Unmarshal([]byte(out), &lastOnly))
	require.Len(t, lastOnly.Series, 2)
	assert.Empty(t, lastOnly.Series[1].Points, "points only with --points")
	require.NotNil(t, lastOnly.Series[1].Last)
	assert.InDelta(t, 2.5, *lastOnly.Series[1].Last.Value, 0)
}

func TestKPI_DatasourceOfAnotherTypeIsRejected(t *testing.T) {
	f := &kpiFakeGrafana{catalog: enabledCatalog()}
	srv := f.serve(t)
	_, err := runKPICommand(t, srv, "list", "-d", "prom-1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not knowledgegraph")
	assert.Empty(t, f.types, "the catalog isn't requested")
}

func TestKPIQuery_DisabledExplainsWhy(t *testing.T) {
	f := &kpiFakeGrafana{catalog: disabledCatalog(), query: func(t *testing.T, w http.ResponseWriter) {
		t.Helper()
		w.WriteHeader(http.StatusBadRequest)
		writeKPIJSON(t, w, map[string]any{"results": map[string]any{"A": map[string]any{"error": "KPI queries are disabled", "status": 400}}})
	}}
	srv := f.serve(t)
	_, err := runKPICommand(t, srv, "query", "RequestRate", "--cypher", "MATCH (n:Service) RETURN n LIMIT 1")
	var detailed *gcxerrors.DetailedError
	require.ErrorAs(t, err, &detailed)
	assert.Contains(t, detailed.Summary, "flag-off")
	assert.Equal(t, "KPIs are off for this stack.", detailed.Details)
}

func TestKPIQuery_DisabledExplainsWhyOnServerError(t *testing.T) {
	catalog := disabledCatalog()
	catalog.Reason, catalog.Message = "missing-credentials", "KPI queries require a service account token."
	f := &kpiFakeGrafana{catalog: catalog, query: func(t *testing.T, w http.ResponseWriter) {
		t.Helper()
		w.WriteHeader(http.StatusInternalServerError)
		writeKPIJSON(t, w, map[string]any{"results": map[string]any{"A": map[string]any{"error": "KPI queries require a service account token", "status": 500}}})
	}}
	_, err := runKPICommand(t, f.serve(t), "query", "RequestRate", "--cypher", "MATCH (n:Service) RETURN n LIMIT 1")
	var detailed *gcxerrors.DetailedError
	require.ErrorAs(t, err, &detailed)
	assert.Contains(t, detailed.Summary, "missing-credentials", "a readiness failure reported as 5xx is explained too")
}

func TestKPIQuery_UnknownKPIPointsAtTheList(t *testing.T) {
	f := &kpiFakeGrafana{catalog: enabledCatalog(), query: func(t *testing.T, w http.ResponseWriter) {
		t.Helper()
		w.WriteHeader(http.StatusBadRequest)
		writeKPIJSON(t, w, map[string]any{"results": map[string]any{"A": map[string]any{"error": "unknown KPI: Foo", "status": 400}}})
	}}
	_, err := runKPICommand(t, f.serve(t), "query", "Foo", "--cypher", "MATCH (n:Service) RETURN n LIMIT 1")
	var detailed *gcxerrors.DetailedError
	require.ErrorAs(t, err, &detailed)
	assert.Equal(t, "unknown KPI: Foo", detailed.Summary)
	assert.Contains(t, strings.Join(detailed.Suggestions, "\n"), "gcx kg kpi list")
}

func TestKPIQuery_InBandErrorIsReported(t *testing.T) {
	f := &kpiFakeGrafana{catalog: enabledCatalog(), query: func(t *testing.T, w http.ResponseWriter) {
		t.Helper()
		writeKPIJSON(t, w, map[string]any{"results": map[string]any{"A": map[string]any{"error": "unknown KPI Foo"}}})
	}}
	srv := f.serve(t)
	_, err := runKPICommand(t, srv, "query", "Foo", "--cypher", "MATCH (n:Service) RETURN n LIMIT 1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown KPI Foo", "an error in a 200 response isn't lost, nor replaced while KPIs are on")
}

func TestKPIQuery_FieldDiscoveryNeedsNoQuery(t *testing.T) {
	f := &kpiFakeGrafana{}
	srv := f.serve(t)
	out, err := runKPICommand(t, srv, "query", "RequestRate", "--json", "?")
	require.NoError(t, err)
	assert.Contains(t, out, "series")
	assert.Zero(t, f.requests, "no --cypher needed and no request")
}

func TestKPIQuery_TableShowsSeveralSeriesPerEntity(t *testing.T) {
	f := &kpiFakeGrafana{catalog: enabledCatalog(), query: func(t *testing.T, w http.ResponseWriter) {
		t.Helper()
		frame := func(requestType string, v float64) map[string]any {
			return map[string]any{
				"schema": map[string]any{"fields": []map[string]any{
					{"name": "Time", "type": "time"},
					{"name": "v", "type": "number", "labels": map[string]string{"entity": "checkout", "entity_type": "Service", "asserts_request_type": requestType}},
				}},
				"data": map[string]any{"values": []any{[]any{1700000000000}, []any{v}}},
			}
		}
		writeKPIJSON(t, w, map[string]any{"results": map[string]any{"A": map[string]any{"frames": []any{frame("outbound", 12345.678), frame("inbound", 1)}}}})
	}}
	srv := f.serve(t)
	out, err := runKPICommand(t, srv, "query", "RequestRate", "--cypher", "MATCH (n:Service) RETURN n LIMIT 1")
	require.NoError(t, err)
	assert.Contains(t, out, "SERIES")
	assert.Contains(t, out, "asserts_request_type=inbound")
	assert.Contains(t, out, "asserts_request_type=outbound")
	assert.Contains(t, out, "12345.7")
}

func TestKPIQuery_ValidatesBeforeCallingGrafana(t *testing.T) {
	for _, args := range [][]string{
		{"query", "RequestRate"},
		{"query", "RequestRate", "--cypher", "  "},
		{"query", " ", "--cypher", "MATCH (n) RETURN n LIMIT 1"},
		{"query", "RequestRate", "--cypher", "MATCH (n) RETURN n LIMIT 1", "--since", "1h", "--from", "now-2h", "--to", "now"},
	} {
		f := &kpiFakeGrafana{}
		srv := f.serve(t)
		_, err := runKPICommand(t, srv, args...)
		var usage *gcxerrors.UsageError
		require.ErrorAs(t, err, &usage, "a usage error, exit 2, for args %v", args)
		assert.Zero(t, f.requests, "no request for args %v", args)
	}
}

func TestKPIQuery_PointsWithTableIsRejected(t *testing.T) {
	f := &kpiFakeGrafana{}
	srv := f.serve(t)
	_, err := runKPICommand(t, srv, "query", "RequestRate", "--cypher", "MATCH (n) RETURN n LIMIT 1", "--points")
	var usage *gcxerrors.UsageError
	require.ErrorAs(t, err, &usage)
	assert.Contains(t, err.Error(), "-o json")
	assert.Zero(t, f.requests)
}

func TestKPICommandsAreExperimental(t *testing.T) {
	cmd := kg.NewKPICommand(&kg.FakeWriteLoader{})
	seen := 0
	agent.WalkCommands(cmd, func(c *cobra.Command) {
		seen++
		assert.Equal(t, agent.StabilityExperimental, c.Annotations[agent.AnnotationStability], c.CommandPath())
	})
	assert.Equal(t, 3, seen, "kpi, kpi list and kpi query")
}
