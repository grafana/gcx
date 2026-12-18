package kg_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/providers/kg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

const pluginProxy = "/api/plugins/grafana-asserts-app/resources/"

// routeFakeLoader satisfies the config access route resolution needs.
type routeFakeLoader struct {
	host        string
	providerCfg map[string]string
	datasources map[string]string
}

func (l *routeFakeLoader) LoadGrafanaConfig(context.Context) (config.NamespacedRESTConfig, error) {
	return config.NamespacedRESTConfig{Config: rest.Config{Host: l.host}, Namespace: "stacks-1"}, nil
}

func (l *routeFakeLoader) LoadFullConfig(context.Context) (*config.Config, error) {
	return &config.Config{
		CurrentContext: "test",
		Contexts:       map[string]*config.Context{"test": {Datasources: l.datasources}},
	}, nil
}

func (l *routeFakeLoader) LoadProviderConfig(context.Context, string) (map[string]string, string, error) {
	return l.providerCfg, "stacks-1", nil
}

// routeRecordingServer serves one Knowledge Graph datasource (kg-1, not the
// provisioned UID), answers every other request with an empty JSON object,
// and records request paths.
type routeRecordingServer struct {
	*httptest.Server

	mu    sync.Mutex
	paths []string
}

func newRouteRecordingServer(t *testing.T, probeStatus int) *routeRecordingServer {
	t.Helper()
	s := &routeRecordingServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.paths = append(s.paths, r.Method+" "+r.URL.Path)
		s.mu.Unlock()
		switch {
		case r.URL.Path == "/api/datasources":
			_, _ = w.Write([]byte(`[{"uid":"kg-1","name":"kg","type":"grafana-knowledgegraph-datasource"},{"uid":"prom","name":"prom","type":"prometheus"}]`))
		case r.URL.Path == "/api/datasources/uid/kg-1/resources/api-server/v1/stack/status":
			w.WriteHeader(probeStatus)
			_, _ = w.Write([]byte(`{}`))
		case strings.HasPrefix(r.URL.Path, "/api/datasources/uid/"):
			// No other datasource exists, the provisioned one included.
			w.WriteHeader(http.StatusNotFound)
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *routeRecordingServer) recorded() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.paths...)
}

// exercisedCalls is the number of requests exerciseClient makes; routedCalls
// is how many of them go through the datasource: all but kg-quality.
const (
	exercisedCalls = 7
	routedCalls    = exercisedCalls - 1
)

// exerciseClient calls client methods that each build their URL a different
// way: GetJSON, PostJSON, DoYAML with a query string, validateConfig,
// GetRelabelRules, the entity lookup with a query string, and kg-quality.
// Response decoding errors are irrelevant here; only request paths matter.
func exerciseClient(ctx context.Context, c *kg.Client) {
	_, _ = c.GetStatus(ctx)
	_, _ = c.Search(ctx, kg.SearchRequest{})
	_ = c.UploadPromRules(ctx, "groups: []", true)
	_ = c.ValidatePromRules(ctx, "groups: []", false)
	_, _ = c.GetRelabelRules(ctx, kg.RelabelRuleTypePrologue)
	_, _ = c.LookupEntity(ctx, "Service", "checkout", nil, "", 0, 0)
	_, _ = c.ListQualityReports(ctx, kg.QualityReportQuery{})
}

func TestNewClient_RoutesThroughDatasource(t *testing.T) {
	server := newRouteRecordingServer(t, http.StatusOK)
	loader := &routeFakeLoader{host: server.URL}
	cfg, _ := loader.LoadGrafanaConfig(t.Context())
	c, err := kg.NewClient(t.Context(), loader, cfg)
	require.NoError(t, err)

	exerciseClient(t.Context(), c)
	_ = c.DeleteEntity(t.Context(), "", "Service", "checkout", nil)

	var routed, probes, lists, writeAPI, quality int
	for _, p := range server.recorded() {
		switch {
		case p == "GET /api/datasources":
			lists++
		case strings.Contains(p, pluginProxy+"apis/kg.grafana.com/"):
			writeAPI++
		case strings.Contains(p, pluginProxy+"asserts/kg-quality/"):
			quality++
		case strings.Contains(p, pluginProxy):
			t.Errorf("request bypassed the datasource: %s", p)
		case strings.HasSuffix(p, "/api/datasources/uid/kg-1/resources/api-server/v1/stack/status") && probes == 0:
			probes++
		case strings.Contains(p, "/api/datasources/uid/kg-1/resources/"):
			routed++
		}
	}
	assert.Equal(t, 1, lists, "one datasource lookup per client")
	assert.Equal(t, 1, probes, "one probe per client")
	assert.Equal(t, 1, writeAPI, "the KG Write API stays on the plugin proxy")
	assert.Equal(t, 1, quality, "kg-quality stays on the plugin proxy")
	assert.Equal(t, routedCalls, routed, "every other exercised call is routed: %v", server.recorded())
}

func TestNewClient_ProbeFailureUsesPluginProxy(t *testing.T) {
	server := newRouteRecordingServer(t, http.StatusNotFound)
	loader := &routeFakeLoader{host: server.URL}
	cfg, _ := loader.LoadGrafanaConfig(t.Context())
	c, err := kg.NewClient(t.Context(), loader, cfg)
	require.NoError(t, err)

	exerciseClient(t.Context(), c)
	var plugin, probes int
	for _, p := range server.recorded() {
		switch {
		case strings.Contains(p, "/api/datasources/uid/"):
			assert.True(t, strings.HasSuffix(p, "/stack/status"), "only the probe may reach the datasource: %s", p)
			probes++
		case strings.Contains(p, pluginProxy):
			plugin++
		}
	}
	assert.Equal(t, 2, probes, "the provisioned UID, then the discovered one")
	assert.Equal(t, exercisedCalls, plugin)
}

func TestNewClient_InvalidRouteIsAnError(t *testing.T) {
	loader := &routeFakeLoader{host: "http://unused", providerCfg: map[string]string{"route": "datsource"}}
	cfg, _ := loader.LoadGrafanaConfig(t.Context())
	_, err := kg.NewClient(t.Context(), loader, cfg)
	require.ErrorContains(t, err, `route="datsource"`)
}
