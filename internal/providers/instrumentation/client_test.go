package instrumentation_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/cloud"
	"github.com/grafana/gcx/internal/fleet"
	"github.com/grafana/gcx/internal/providers/instrumentation"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newTestClient creates an instrumentation Client pointed at the given test server URL.
func newTestClient(serverURL string) *instrumentation.Client {
	f := fleet.NewClient(context.Background(), serverURL, nil)
	return instrumentation.NewClient(f)
}

// captureHandler returns an http.HandlerFunc that captures the request and writes
// the provided JSON response body with the given status code.
func captureHandler(t *testing.T, statusCode int, respBody string) (http.HandlerFunc, *capturedRequest) {
	t.Helper()
	cr := &capturedRequest{}
	return func(w http.ResponseWriter, r *http.Request) {
		cr.Method = r.Method
		cr.Path = r.URL.Path
		cr.ContentType = r.Header.Get("Content-Type")
		cr.Accept = r.Header.Get("Accept")
		b, _ := io.ReadAll(r.Body)
		cr.Body = string(b)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(statusCode)
		_, _ = w.Write([]byte(respBody))
	}, cr
}

type capturedRequest struct {
	Method      string
	Path        string
	ContentType string
	Accept      string
	Body        string
}

// assertConnectRequest verifies that a captured request conforms to the Connect RPC
// over HTTP POST contract (NC-006): POST method, application/json content type and accept.
func assertConnectRequest(t *testing.T, cr *capturedRequest, wantPath string) {
	t.Helper()
	assert.Equal(t, http.MethodPost, cr.Method, "must use POST")
	assert.Equal(t, "application/json", cr.ContentType, "must set Content-Type: application/json")
	assert.Equal(t, "application/json", cr.Accept, "must set Accept: application/json")
	assert.True(t, strings.HasSuffix(cr.Path, wantPath), "expected path suffix %q, got %q", wantPath, cr.Path)
}

func TestClient_GetAppInstrumentation(t *testing.T) {
	tests := []struct {
		name        string
		clusterName string
		respStatus  int
		respBody    string
		wantErr     bool
		wantNSCount int
	}{
		{
			name:        "returns namespaces on 200",
			clusterName: "prod-1",
			respStatus:  http.StatusOK,
			respBody:    `{"cluster":{"name":"prod-1","namespaces":[{"name":"default","autoinstrument":true,"tracing":true}]}}`,
			wantNSCount: 1,
		},
		{
			name:        "empty namespaces on 200",
			clusterName: "empty-cluster",
			respStatus:  http.StatusOK,
			respBody:    `{"cluster":{"name":"empty-cluster"}}`,
			wantNSCount: 0,
		},
		{
			name:        "HTTP error returns error",
			clusterName: "bad-cluster",
			respStatus:  http.StatusInternalServerError,
			respBody:    `{"error":"internal"}`,
			wantErr:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler, cr := captureHandler(t, tt.respStatus, tt.respBody)
			srv := httptest.NewServer(handler)
			defer srv.Close()

			client := newTestClient(srv.URL)
			resp, err := client.GetAppInstrumentation(context.Background(), tt.clusterName)

			assertConnectRequest(t, cr, "/instrumentation.v1.InstrumentationService/GetAppInstrumentation")
			assert.Contains(t, cr.Body, tt.clusterName)

			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Len(t, resp.Namespaces, tt.wantNSCount)
		})
	}
}

// TestClient_GetAppInstrumentation_Converts verifies that wire bool fields are
// converted to *bool in the domain type (D-06).
func TestClient_GetAppInstrumentation_Converts(t *testing.T) {
	respBody := `{"cluster":{"name":"c1","namespaces":[{"name":"default","autoinstrument":true,"tracing":true,"logging":false,"processmetrics":false,"extendedmetrics":false,"profiling":false}]}}`

	handler, _ := captureHandler(t, http.StatusOK, respBody)
	srv := httptest.NewServer(handler)
	defer srv.Close()

	resp, err := newTestClient(srv.URL).GetAppInstrumentation(context.Background(), "c1")
	require.NoError(t, err)
	require.Len(t, resp.Namespaces, 1)

	ns := resp.Namespaces[0]
	assert.Equal(t, "default", ns.Name)
	// Wire bool true → *bool true
	require.NotNil(t, ns.Autoinstrument)
	assert.True(t, *ns.Autoinstrument)
	// Wire bool false → *bool false (not nil)
	require.NotNil(t, ns.Logging)
	assert.False(t, *ns.Logging)
}

func TestClient_SetAppInstrumentation(t *testing.T) {
	tests := []struct {
		name        string
		clusterName string
		namespaces  []instrumentation.App
		respStatus  int
		respBody    string
		wantErr     bool
	}{
		{
			name:        "successful set",
			clusterName: "prod-1",
			namespaces: []instrumentation.App{
				{Name: "default", Autoinstrument: boolPtr(true), Tracing: boolPtr(true)}, //nolint:modernize // ptr() creates pointer to value, not pointer to type like new()
			},
			respStatus: http.StatusOK,
			respBody:   `{}`,
		},
		{
			name:        "HTTP error returns error",
			clusterName: "bad-cluster",
			respStatus:  http.StatusBadRequest,
			respBody:    `{"error":"bad request"}`,
			wantErr:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler, cr := captureHandler(t, tt.respStatus, tt.respBody)
			srv := httptest.NewServer(handler)
			defer srv.Close()

			client := newTestClient(srv.URL)
			urls := instrumentation.BackendURLs{OTLPURL: "https://otlp-gateway.example/otlp"}
			err := client.SetAppInstrumentation(context.Background(), tt.clusterName, tt.namespaces, urls)

			assertConnectRequest(t, cr, "/instrumentation.v1.InstrumentationService/SetAppInstrumentation")
			assert.Contains(t, cr.Body, tt.clusterName)

			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

// SetAppInstrumentation rejects empty otlp_url/otlp_username with HTTP 400, so
// BackendURLs must reach the wire.
func TestClient_SetAppInstrumentation_SendsBackendURLs(t *testing.T) {
	handler, cr := captureHandler(t, http.StatusOK, `{}`)
	srv := httptest.NewServer(handler)
	defer srv.Close()

	urls := instrumentation.BackendURLs{
		MimirURL:     "https://prometheus.example/api/prom/push",
		OTLPURL:      "https://otlp-gateway.example/otlp",
		OTLPUsername: "1075384",
	}
	err := newTestClient(srv.URL).SetAppInstrumentation(
		context.Background(), "prod-1",
		[]instrumentation.App{{Name: "default"}}, urls)
	require.NoError(t, err)

	assert.Contains(t, cr.Body, `"otlp_url":"https://otlp-gateway.example/otlp"`)
	assert.Contains(t, cr.Body, `"otlp_username":"1075384"`)
	assert.Contains(t, cr.Body, `"mimir_url":"https://prometheus.example/api/prom/push"`)
}

// An unresolved OTLP URL is rejected before any request is sent, so the caller
// gets an actionable error instead of the server's opaque HTTP 400.
func TestClient_SetAppInstrumentation_EmptyOTLPURLFailsFast(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("server must not be called when the OTLP URL is unresolved")
	}))
	defer srv.Close()

	err := newTestClient(srv.URL).SetAppInstrumentation(
		context.Background(), "prod-1",
		[]instrumentation.App{{Name: "default"}}, instrumentation.BackendURLs{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "OTLP gateway URL")
}

func TestBackendURLsFromStack_Pyroscope(t *testing.T) {
	got := instrumentation.BackendURLsFromStack(cloud.StackInfo{
		HPInstanceID:  123456,
		HPInstanceURL: "https://profiles-prod-008.grafana.net/",
	})
	assert.Equal(t, "https://profiles-prod-008.grafana.net", got.PyroscopeURL)
	assert.Equal(t, "123456", got.PyroscopeUsername)

	assert.Empty(t, instrumentation.BackendURLsFromStack(cloud.StackInfo{}).PyroscopeURL)
}

func TestBackendURLsFromStack_OTLP(t *testing.T) {
	got := instrumentation.BackendURLsFromStack(cloud.StackInfo{
		ID:                1075384,
		RegionSlug:        "prod-us-east-0",
		HMInstancePromURL: "https://prometheus-prod-13-prod-us-east-0.grafana.net",
	})
	assert.Equal(t, "https://otlp-gateway-prod-us-east-0.grafana.net/otlp", got.OTLPURL)
	assert.Equal(t, "1075384", got.OTLPUsername)

	// Domain follows the environment rather than defaulting to prod.
	got = instrumentation.BackendURLsFromStack(cloud.StackInfo{
		RegionSlug:        "dev-us-central-0",
		HMInstancePromURL: "https://prometheus-dev-01-dev-us-central-0.grafana-dev.net",
	})
	assert.Equal(t, "https://otlp-gateway-dev-us-central-0.grafana-dev.net/otlp", got.OTLPURL)

	// Domain sourced from a non-metrics ingest URL when the prom URL is absent.
	got = instrumentation.BackendURLsFromStack(cloud.StackInfo{
		RegionSlug:    "prod-us-east-0",
		HLInstanceURL: "https://logs-prod-006.grafana.net",
	})
	assert.Equal(t, "https://otlp-gateway-prod-us-east-0.grafana.net/otlp", got.OTLPURL)

	assert.Empty(t, instrumentation.BackendURLsFromStack(cloud.StackInfo{}).OTLPURL)
	assert.Empty(t, instrumentation.BackendURLsFromStack(cloud.StackInfo{RegionSlug: "prod-us-east-0"}).OTLPURL)
}

func TestClient_GetK8SInstrumentation(t *testing.T) {
	tests := []struct {
		name        string
		clusterName string
		respStatus  int
		respBody    string
		wantErr     bool
		wantCost    bool
	}{
		{
			name:        "returns k8s config on 200",
			clusterName: "prod-1",
			respStatus:  http.StatusOK,
			respBody:    `{"cluster":{"name":"prod-1","selection":"SELECTION_INCLUDED","costmetrics":true,"clusterevents":false}}`,
			wantCost:    true,
		},
		{
			name:        "HTTP error returns error",
			clusterName: "bad",
			respStatus:  http.StatusNotFound,
			respBody:    `{}`,
			wantErr:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler, cr := captureHandler(t, tt.respStatus, tt.respBody)
			srv := httptest.NewServer(handler)
			defer srv.Close()

			client := newTestClient(srv.URL)
			resp, err := client.GetK8SInstrumentation(context.Background(), tt.clusterName)

			assertConnectRequest(t, cr, "/instrumentation.v1.InstrumentationService/GetK8SInstrumentation")
			assert.Contains(t, cr.Body, tt.clusterName)

			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, resp.Cluster.CostMetrics)
			assert.Equal(t, tt.wantCost, *resp.Cluster.CostMetrics)
			// Selection must always be populated from the wire response (FR-013)
			assert.Equal(t, "SELECTION_INCLUDED", resp.Cluster.Selection)
		})
	}
}

func TestClient_SetK8SInstrumentation(t *testing.T) {
	tests := []struct {
		name        string
		clusterName string
		k8s         instrumentation.Cluster
		respStatus  int
		respBody    string
		wantErr     bool
	}{
		{
			name:        "successful set",
			clusterName: "prod-1",
			k8s:         instrumentation.Cluster{CostMetrics: boolPtr(true), NodeLogs: boolPtr(true)}, //nolint:modernize // ptr() creates pointer to value, not pointer to type like new()
			respStatus:  http.StatusOK,
			respBody:    `{}`,
		},
		{
			name:        "HTTP error returns error",
			clusterName: "bad",
			respStatus:  http.StatusInternalServerError,
			respBody:    `{"error":"server error"}`,
			wantErr:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler, cr := captureHandler(t, tt.respStatus, tt.respBody)
			srv := httptest.NewServer(handler)
			defer srv.Close()

			client := newTestClient(srv.URL)
			urls := instrumentation.BackendURLs{
				OTLPURL:      "https://otlp-gateway.example/otlp",
				OTLPUsername: "1075384",
			}
			err := client.SetK8SInstrumentation(context.Background(), tt.clusterName, tt.k8s, urls)

			assertConnectRequest(t, cr, "/instrumentation.v1.InstrumentationService/SetK8SInstrumentation")
			assert.Contains(t, cr.Body, tt.clusterName)
			// BackendURLs is shared, so the K8s endpoint receives OTLP too (it ignores it).
			assert.Contains(t, cr.Body, `"otlp_url":"https://otlp-gateway.example/otlp"`)
			assert.Contains(t, cr.Body, `"otlp_username":"1075384"`)

			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

// TestGetK8SInstrumentation_SelectionRoundTrip verifies that the response mapper
// correctly preserves SELECTION_EXCLUDED when the server returns it.
// This is the symmetric case for SELECTION_INCLUDED tested in TestClient_GetK8SInstrumentation.
// Theme E (2026-04-30): if the live stack returns "" after clusters remove, the bug
// is server-side — not in this mapper. See docs/rfcs/2026-05-08-instrumentation-cli-redesign.md § "E — Selection enum hygiene".
func TestGetK8SInstrumentation_SelectionRoundTrip(t *testing.T) {
	wireResp := `{"cluster":{"name":"test-cluster","selection":"SELECTION_EXCLUDED","costmetrics":false,"energymetrics":false,"clusterevents":false,"nodelogs":false}}`
	handler, _ := captureHandler(t, http.StatusOK, wireResp)
	srv := httptest.NewServer(handler)
	defer srv.Close()

	resp, err := newTestClient(srv.URL).GetK8SInstrumentation(context.Background(), "test-cluster")
	require.NoError(t, err)
	assert.Equal(t, "SELECTION_EXCLUDED", resp.Cluster.Selection,
		"Selection must survive wire→domain mapping")
}

// TestSetK8SInstrumentation_SendsSelectionExcluded verifies that SetK8SInstrumentation
// sends "SELECTION_EXCLUDED" verbatim in the request body when that value is set.
func TestSetK8SInstrumentation_SendsSelectionExcluded(t *testing.T) {
	var capturedBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		capturedBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	excluded := instrumentation.Cluster{
		Name:      "test-cluster",
		Selection: "SELECTION_EXCLUDED",
	}
	err := newTestClient(srv.URL).SetK8SInstrumentation(context.Background(), "test-cluster", excluded, instrumentation.BackendURLs{})
	require.NoError(t, err)
	assert.Contains(t, capturedBody, `"SELECTION_EXCLUDED"`,
		"SetK8SInstrumentation must send SELECTION_EXCLUDED in request body")
}

// TestClient_SetK8SInstrumentation_DefaultsSelection verifies that when Cluster.Selection
// is empty, the wire request uses SELECTION_INCLUDED.
func TestClient_SetK8SInstrumentation_DefaultsSelection(t *testing.T) {
	var capturedBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		capturedBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	err := newTestClient(srv.URL).SetK8SInstrumentation(context.Background(), "c1",
		instrumentation.Cluster{Name: "c1"}, instrumentation.BackendURLs{})
	require.NoError(t, err)
	assert.Contains(t, capturedBody, "SELECTION_INCLUDED", "empty Selection must default to SELECTION_INCLUDED")
}

func TestClient_SetupK8sDiscovery(t *testing.T) {
	tests := []struct {
		name       string
		respStatus int
		respBody   string
		wantErr    bool
	}{
		{
			name:       "successful setup",
			respStatus: http.StatusOK,
			respBody:   `{}`,
		},
		{
			name:       "HTTP error returns error",
			respStatus: http.StatusForbidden,
			respBody:   `{"error":"forbidden"}`,
			wantErr:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler, cr := captureHandler(t, tt.respStatus, tt.respBody)
			srv := httptest.NewServer(handler)
			defer srv.Close()

			client := newTestClient(srv.URL)
			err := client.SetupK8sDiscovery(context.Background(),
				instrumentation.BackendURLs{},
				instrumentation.PromHeaders{ClusterID: "42", InstanceID: "123"})

			assertConnectRequest(t, cr, "/discovery.v1.DiscoveryService/SetupK8sDiscovery")

			if tt.wantErr {
				require.Error(t, err)
				var httpErr *fleet.HTTPError
				require.ErrorAs(t, err, &httpErr)
				assert.Equal(t, "application/json", httpErr.ContentType)
				assert.Equal(t, tt.respBody, httpErr.Body)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestClient_RunK8sDiscovery(t *testing.T) {
	tests := []struct {
		name          string
		respStatus    int
		respBody      string
		wantErr       bool
		wantItemCount int
	}{
		{
			name:          "returns discovered items",
			respStatus:    http.StatusOK,
			respBody:      `{"items":[{"clusterName":"cluster-1","namespace":"default","name":"web","workloadType":"deployment","instrumentationStatus":"INSTRUMENTED"}]}`,
			wantItemCount: 1,
		},
		{
			name:          "empty discovery result",
			respStatus:    http.StatusOK,
			respBody:      `{}`,
			wantItemCount: 0,
		},
		{
			name:       "HTTP error returns error",
			respStatus: http.StatusInternalServerError,
			respBody:   `{"error":"server error"}`,
			wantErr:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler, cr := captureHandler(t, tt.respStatus, tt.respBody)
			srv := httptest.NewServer(handler)
			defer srv.Close()

			client := newTestClient(srv.URL)
			resp, err := client.RunK8sDiscovery(context.Background(),
				instrumentation.PromHeaders{ClusterID: "42", InstanceID: "123"})

			assertConnectRequest(t, cr, "/discovery.v1.DiscoveryService/RunK8sDiscovery")

			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Len(t, resp.Items, tt.wantItemCount)
		})
	}
}

// TestClient_IsNamespaceDiscovered verifies the IsNamespaceDiscovered helper
// that cross-references RunK8sDiscovery items for the (cluster, namespace) pair.
func TestClient_IsNamespaceDiscovered(t *testing.T) {
	// Discovery response with one item for cluster "c1" / namespace "ns1".
	discoveryBody := `{"items":[
		{"clusterName":"c1","namespace":"ns1","name":"web"},
		{"clusterName":"c1","namespace":"ns2","name":"api"},
		{"clusterName":"c2","namespace":"ns1","name":"svc"}
	]}`

	tests := []struct {
		name       string
		respStatus int
		respBody   string
		cluster    string
		namespace  string
		wantResult bool
		wantErr    bool
	}{
		{
			name:       "cluster present, namespace present — true",
			respStatus: http.StatusOK,
			respBody:   discoveryBody,
			cluster:    "c1",
			namespace:  "ns1",
			wantResult: true,
		},
		{
			name:       "cluster present, namespace absent — false",
			respStatus: http.StatusOK,
			respBody:   discoveryBody,
			cluster:    "c1",
			namespace:  "missing",
			wantResult: false,
		},
		{
			name:       "cluster absent — false",
			respStatus: http.StatusOK,
			respBody:   discoveryBody,
			cluster:    "unknown-cluster",
			namespace:  "ns1",
			wantResult: false,
		},
		{
			name:       "same namespace name under different cluster — false",
			respStatus: http.StatusOK,
			respBody:   discoveryBody,
			cluster:    "c2",
			namespace:  "ns2",
			wantResult: false,
		},
		{
			name:       "RPC error propagates",
			respStatus: http.StatusInternalServerError,
			respBody:   `{"error":"server error"}`,
			cluster:    "c1",
			namespace:  "ns1",
			wantErr:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler, _ := captureHandler(t, tt.respStatus, tt.respBody)
			srv := httptest.NewServer(handler)
			defer srv.Close()

			client := newTestClient(srv.URL)
			got, err := client.IsNamespaceDiscovered(context.Background(),
				instrumentation.PromHeaders{ClusterID: "1", InstanceID: "2"},
				tt.cluster, tt.namespace)

			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantResult, got)
		})
	}
}

// TestClient_RunK8sDiscovery_StatusConversion verifies that InstrumentationStatus
// is properly converted from wire string to typed constant.
func TestClient_RunK8sDiscovery_StatusConversion(t *testing.T) {
	respBody := `{"items":[{"clusterName":"c1","name":"web","instrumentationStatus":"PENDING_INSTRUMENTATION"}]}`
	handler, _ := captureHandler(t, http.StatusOK, respBody)
	srv := httptest.NewServer(handler)
	defer srv.Close()

	resp, err := newTestClient(srv.URL).RunK8sDiscovery(context.Background(),
		instrumentation.PromHeaders{ClusterID: "1", InstanceID: "2"})
	require.NoError(t, err)
	require.Len(t, resp.Items, 1)
	assert.Equal(t, instrumentation.StatusPendingInstrumentation, resp.Items[0].InstrumentationStatus)
}

func TestClient_RunK8sMonitoring(t *testing.T) {
	tests := []struct {
		name           string
		respStatus     int
		respBody       string
		wantErr        bool
		wantAction     string
		wantCluster    string
		wantClusterLen int
	}{
		{
			name:           "returns cluster states",
			respStatus:     http.StatusOK,
			respBody:       `{"clusters":[{"name":"prod-1","instrumentationStatus":"INSTRUMENTED"}]}`,
			wantCluster:    "prod-1",
			wantClusterLen: 1,
		},
		{
			name:       "empty response",
			respStatus: http.StatusOK,
			respBody:   `{}`,
		},
		{
			name:       "HTTP error returns error",
			respStatus: http.StatusInternalServerError,
			respBody:   `{"error":"server error"}`,
			wantErr:    true,
		},
		{
			name:       "backend forbidden has no known missing action",
			respStatus: http.StatusForbidden,
			respBody:   `{"message":"backend access denied"}`,
			wantErr:    true,
		},
		{
			name:       "plugin route forbidden requires admin",
			respStatus: http.StatusForbidden,
			respBody:   `{"message":"plugin proxy route access denied"}`,
			wantErr:    true,
			wantAction: fleet.CollectorAppAdminAction,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler, cr := captureHandler(t, tt.respStatus, tt.respBody)
			srv := httptest.NewServer(handler)
			defer srv.Close()

			client := newTestClient(srv.URL)
			resp, err := client.RunK8sMonitoring(context.Background(),
				instrumentation.PromHeaders{ClusterID: "42", InstanceID: "123"})

			assertConnectRequest(t, cr, "/discovery.v1.DiscoveryService/RunK8sMonitoring")

			if tt.wantErr {
				require.Error(t, err)
				var httpErr *fleet.HTTPError
				require.ErrorAs(t, err, &httpErr)
				assert.Equal(t, tt.wantAction, httpErr.RequiredAction)
				return
			}
			require.NoError(t, err)
			if tt.wantClusterLen > 0 {
				require.Len(t, resp.Clusters, tt.wantClusterLen)
				assert.Equal(t, tt.wantCluster, resp.Clusters[0].Name)
			}
		})
	}
}

func TestClient_ListPipelines(t *testing.T) {
	tests := []struct {
		name       string
		respStatus int
		respBody   string
		wantErr    bool
		wantCount  int
	}{
		{
			name:       "returns pipelines",
			respStatus: http.StatusOK,
			respBody:   `{"pipelines":[{"id":"abc","name":"k8s-monitoring","metadata":{"type":"k8s_monitoring","cluster":"prod-1"}}]}`,
			wantCount:  1,
		},
		{
			name:       "empty pipeline list",
			respStatus: http.StatusOK,
			respBody:   `{}`,
			wantCount:  0,
		},
		{
			name:       "HTTP error returns error",
			respStatus: http.StatusInternalServerError,
			respBody:   `{"error":"server error"}`,
			wantErr:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler, cr := captureHandler(t, tt.respStatus, tt.respBody)
			srv := httptest.NewServer(handler)
			defer srv.Close()

			client := newTestClient(srv.URL)
			pipelines, err := client.ListPipelines(context.Background())

			assertConnectRequest(t, cr, "/pipeline.v1.PipelineService/ListPipelines")

			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Len(t, pipelines, tt.wantCount)
		})
	}
}

// TestClient_ListPipelines_MetadataPreserved verifies that pipeline metadata
// is preserved so the enumerate helper can filter by it (D-14).
func TestClient_ListPipelines_MetadataPreserved(t *testing.T) {
	respBody := `{"pipelines":[{"id":"abc","name":"k8s-monitoring","metadata":{"type":"k8s_monitoring","cluster":"prod-1"}}]}`
	handler, _ := captureHandler(t, http.StatusOK, respBody)
	srv := httptest.NewServer(handler)
	defer srv.Close()

	pipelines, err := newTestClient(srv.URL).ListPipelines(context.Background())
	require.NoError(t, err)
	require.Len(t, pipelines, 1)
	assert.Equal(t, "abc", pipelines[0].ID)
	assert.Equal(t, "k8s_monitoring", pipelines[0].Metadata["type"])
	assert.Equal(t, "prod-1", pipelines[0].Metadata["cluster"])
}

// TestClient_AllEndpoints_RequestBodyContainsClusterName verifies that each
// relevant endpoint sends the cluster name in the request body.
func TestClient_AllEndpoints_RequestBodyContainsClusterName(t *testing.T) {
	tests := []struct {
		name           string
		invoke         func(client *instrumentation.Client) error
		wantPathSuffix string
		checkBody      func(t *testing.T, body map[string]json.RawMessage)
	}{
		{
			name: "GetAppInstrumentation sends cluster_name",
			invoke: func(client *instrumentation.Client) error {
				_, err := client.GetAppInstrumentation(context.Background(), "my-cluster")
				return err
			},
			wantPathSuffix: "/instrumentation.v1.InstrumentationService/GetAppInstrumentation",
			checkBody: func(t *testing.T, body map[string]json.RawMessage) {
				t.Helper()
				assert.Contains(t, body, "cluster_name", "request body must contain cluster_name field (snake_case)")
			},
		},
		{
			name: "SetK8SInstrumentation sends cluster envelope",
			invoke: func(client *instrumentation.Client) error {
				return client.SetK8SInstrumentation(context.Background(), "my-cluster",
					instrumentation.Cluster{}, instrumentation.BackendURLs{})
			},
			wantPathSuffix: "/instrumentation.v1.InstrumentationService/SetK8SInstrumentation",
			checkBody: func(t *testing.T, body map[string]json.RawMessage) {
				t.Helper()
				assert.Contains(t, body, "cluster", "request body must contain cluster envelope")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var capturedBody string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				capturedBody = string(b)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{}`))
			}))
			defer srv.Close()

			err := tt.invoke(newTestClient(srv.URL))
			require.NoError(t, err)

			var body map[string]json.RawMessage
			require.NoError(t, json.Unmarshal([]byte(capturedBody), &body))
			tt.checkBody(t, body)
		})
	}
}
