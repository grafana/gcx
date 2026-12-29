package kg_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/query/kg"
	"github.com/grafana/gcx/internal/retry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

const (
	assertsProxy = kg.PluginResourcePath + "/asserts/"
	searchPath   = assertsProxy + "api-server/v1/search"
	writeAPIPath = kg.PluginResourcePath + "/apis/kg.grafana.com/v1alpha1/namespaces/stacks-1/entities"
)

func dsSearch(uid string) string {
	return "/api/datasources/uid/" + uid + "/resources/api-server/v1/search"
}

// routingServer serves a datasource list and per-UID probe answers, and
// counts both. A UID without an answer is unknown to Grafana (404). Any other
// request fails the test.
type routingServer struct {
	*httptest.Server

	mu         sync.Mutex
	probe      map[string]int // uid → status
	list       string
	listStatus int
	probes     map[string]int // uid → count
	lists      atomic.Int32
	delay      time.Duration
	// sequence and listSequence are answered first, one status per
	// request, before probe and listStatus apply.
	sequence     map[string][]int
	listSequence []int
}

func newRoutingServer(t *testing.T, probe map[string]int, list string) *routingServer {
	t.Helper()
	s := &routingServer{probe: probe, list: list, listStatus: http.StatusOK, probes: map[string]int{}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/datasources" {
			s.lists.Add(1)
			s.mu.Lock()
			status := s.listStatus
			if len(s.listSequence) > 0 {
				status, s.listSequence = s.listSequence[0], s.listSequence[1:]
			}
			s.mu.Unlock()
			w.WriteHeader(status)
			_, _ = w.Write([]byte(s.list))
			return
		}
		uid, ok := strings.CutPrefix(r.URL.Path, "/api/datasources/uid/")
		uid, rest, _ := strings.Cut(uid, "/")
		if !ok || rest != "resources/api-server/v1/stack/status" {
			t.Errorf("unexpected request %s", r.URL.Path)
			return
		}
		s.mu.Lock()
		s.probes[uid]++
		status, known := s.probe[uid]
		if seq := s.sequence[uid]; len(seq) > 0 {
			status, known, s.sequence[uid] = seq[0], true, seq[1:]
		}
		s.mu.Unlock()
		if s.delay > 0 {
			time.Sleep(s.delay)
		}
		if !known {
			status = http.StatusNotFound
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *routingServer) probeCount(uid string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.probes[uid]
}

// clientFor builds a client whose transport retries like production's
// (config.NamespacedRESTConfig.ToRESTConfig wraps it in retry.Transport), so
// a probe that retried would show up in the probe counts.
func clientFor(t *testing.T, s *routingServer, opts ...kg.Option) *kg.Client {
	t.Helper()
	cfg := config.NamespacedRESTConfig{
		Config: rest.Config{
			Host:          s.URL,
			WrapTransport: func(rt http.RoundTripper) http.RoundTripper { return &retry.Transport{Base: rt} },
		},
		Namespace: "stacks-1",
	}
	c, err := kg.NewClient(cfg, opts...)
	require.NoError(t, err)
	return c
}

type fakeRouteLoader struct {
	providerCfg map[string]string
	providerErr error
	datasources map[string]string
	stackSlug   string
}

func (l fakeRouteLoader) LoadFullConfig(context.Context) (*config.Config, error) {
	cur := &config.Context{Datasources: l.datasources}
	if l.stackSlug != "" {
		cur.StackEntry = &config.StackConfig{Slug: l.stackSlug}
	}
	return &config.Config{CurrentContext: "test", Contexts: map[string]*config.Context{"test": cur}}, nil
}

func (l fakeRouteLoader) LoadProviderConfig(context.Context, string) (map[string]string, string, error) {
	return l.providerCfg, "stacks-1", l.providerErr
}

func routing(t *testing.T, l fakeRouteLoader) kg.Option {
	t.Helper()
	opt, err := kg.WithRouting(context.Background(), l)
	require.NoError(t, err)
	return opt
}

const (
	provisioned = kg.ProvisionedDatasourceUID
	oneKG       = `[{"uid":"kg-1","name":"kg","type":"grafana-knowledgegraph-datasource"}]`
	noKG        = `[{"uid":"prom","name":"prom","type":"prometheus"}]`
)

// urlOf returns the routed URL for path and fails the test on a routing error.
func urlOf(t *testing.T, c *kg.Client, ctx context.Context, path string) string {
	t.Helper()
	u, err := c.URL(ctx, path)
	require.NoError(t, err)
	return u
}

func TestClient_URL_Rewrite(t *testing.T) {
	s := newRoutingServer(t, map[string]int{"kg-1": http.StatusOK}, "")
	c := clientFor(t, s, kg.WithDatasource("kg-1"))
	ctx := context.Background()
	base := "/api/datasources/uid/kg-1/resources/"

	for _, tt := range []struct{ path, want string }{
		{searchPath, base + "api-server/v1/search"},
		{assertsProxy + "kg-quality/v1/entities/quality-reports", assertsProxy + "kg-quality/v1/entities/quality-reports"},
		{assertsProxy + "api-server/v1/config/prom-rules?skipPromQLEval=true", base + "api-server/v1/config/prom-rules?skipPromQLEval=true"},
		{writeAPIPath, writeAPIPath},
		{"/api/datasources", "/api/datasources"},
	} {
		assert.Equal(t, s.URL+tt.want, urlOf(t, c, ctx, tt.path), tt.path)
	}
	assert.Equal(t, 1, s.probeCount("kg-1"), "the datasource is probed once per client")
}

func TestWithRouting_Candidates(t *testing.T) {
	tests := []struct {
		name      string
		loader    fakeRouteLoader
		probe     map[string]int
		list      string
		want      string
		wantLists int32
	}{
		{
			name:  "provisioned datasource needs no lookup",
			probe: map[string]int{provisioned: http.StatusOK},
			want:  dsSearch(provisioned),
		},
		{
			name:      "discovered datasource when none is provisioned",
			probe:     map[string]int{"kg-1": http.StatusOK},
			list:      oneKG,
			want:      dsSearch("kg-1"),
			wantLists: 1,
		},
		{
			name:   "configured datasource comes first",
			loader: fakeRouteLoader{datasources: map[string]string{"knowledgegraph": "kg-1"}},
			probe:  map[string]int{"kg-1": http.StatusOK, provisioned: http.StatusOK},
			want:   dsSearch("kg-1"),
		},
		{
			name:      "no Knowledge Graph datasource keeps the plugin proxy",
			list:      noKG,
			want:      searchPath,
			wantLists: 1,
		},
		{
			name:      "datasource on a plugin without passthrough keeps the plugin proxy",
			probe:     map[string]int{"kg-1": http.StatusNotFound},
			list:      oneKG,
			want:      searchPath,
			wantLists: 1,
		},
		{
			name:   "plugin route never probes",
			loader: fakeRouteLoader{providerCfg: map[string]string{"route": " Plugin "}},
			probe:  map[string]int{provisioned: http.StatusOK},
			want:   searchPath,
		},
		{
			name:   "unreadable provider config keeps the plugin proxy",
			loader: fakeRouteLoader{providerErr: errors.New("boom")},
			probe:  map[string]int{provisioned: http.StatusOK},
			want:   searchPath,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.probe == nil {
				tt.probe = map[string]int{}
			}
			s := newRoutingServer(t, tt.probe, tt.list)
			c := clientFor(t, s, routing(t, tt.loader))
			assert.Equal(t, s.URL+tt.want, urlOf(t, c, context.Background(), searchPath))
			assert.Equal(t, s.URL+tt.want, urlOf(t, c, context.Background(), searchPath))
			assert.Equal(t, tt.wantLists, s.lists.Load())
		})
	}
}

func TestWithRouting_ForbiddenListKeepsPluginProxy(t *testing.T) {
	s := newRoutingServer(t, map[string]int{}, oneKG)
	s.listStatus = http.StatusForbidden
	c := clientFor(t, s, routing(t, fakeRouteLoader{}))
	assert.Equal(t, s.URL+searchPath, urlOf(t, c, context.Background(), searchPath))
	assert.Equal(t, int32(1), s.lists.Load(), "a forbidden list is neither retried nor repeated")
}

func TestWithRouting_InvalidValue(t *testing.T) {
	_, err := kg.WithRouting(context.Background(), fakeRouteLoader{providerCfg: map[string]string{"route": "datsource"}})
	var detailed *gcxerrors.DetailedError
	require.ErrorAs(t, err, &detailed)
	assert.Equal(t, gcxerrors.SummaryInvalidConfiguration, detailed.Summary)
	assert.Contains(t, detailed.Details, `route="datsource"`)
	assert.NotEmpty(t, detailed.Suggestions)
}

func TestClient_URL_RejectedProbeIsFinal(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			s := newRoutingServer(t, map[string]int{"kg-1": status}, "")
			c := clientFor(t, s, kg.WithDiscoveredDatasource("kg-1"))
			for range 3 {
				assert.Equal(t, s.URL+searchPath, urlOf(t, c, context.Background(), searchPath))
			}
			assert.Equal(t, 1, s.probeCount("kg-1"))
		})
	}
}

func TestClient_URL_ProbeTimeout(t *testing.T) {
	s := newRoutingServer(t, map[string]int{"kg-1": http.StatusOK}, "")
	s.delay = 200 * time.Millisecond
	c := clientFor(t, s, kg.WithDiscoveredDatasource("kg-1"), kg.WithProbeTimeout(20*time.Millisecond))
	assert.Equal(t, s.URL+searchPath, urlOf(t, c, context.Background(), searchPath), "a slow datasource is skipped")
}

func TestClient_URL_WithoutRoutingNeverProbes(t *testing.T) {
	s := newRoutingServer(t, map[string]int{provisioned: http.StatusOK}, "")
	c := clientFor(t, s)
	assert.Equal(t, s.URL+searchPath, urlOf(t, c, context.Background(), searchPath))
	assert.Zero(t, s.probeCount(provisioned))
}

func TestClient_URL_WriteAPINeverResolves(t *testing.T) {
	s := newRoutingServer(t, map[string]int{provisioned: http.StatusOK}, oneKG)
	c := clientFor(t, s, routing(t, fakeRouteLoader{}))
	assert.Equal(t, s.URL+writeAPIPath, urlOf(t, c, context.Background(), writeAPIPath))
	assert.Zero(t, s.lists.Load())
	assert.Zero(t, s.probeCount(provisioned))
}

func TestClient_URL_ConcurrentFirstUse(t *testing.T) {
	s := newRoutingServer(t, map[string]int{"kg-1": http.StatusOK}, "")
	c := clientFor(t, s, kg.WithDatasource("kg-1"))
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			assert.Equal(t, s.URL+dsSearch("kg-1"), urlOf(t, c, context.Background(), searchPath))
		})
	}
	wg.Wait()
	assert.Equal(t, 1, s.probeCount("kg-1"))
}

func TestClient_URL_CancelledAttemptIsRetriedLater(t *testing.T) {
	s := newRoutingServer(t, map[string]int{"kg-1": http.StatusOK}, "")
	c := clientFor(t, s, kg.WithDatasource("kg-1"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.URL(ctx, searchPath)
	require.ErrorIs(t, err, context.Canceled, "a cancelled caller gets its context's error")
	assert.Equal(t, s.URL+dsSearch("kg-1"), urlOf(t, c, context.Background(), searchPath), "and the next request probes again")
}

func TestClient_URL_ConfiguredDatasourceNeverFallsBack(t *testing.T) {
	for _, tt := range []struct {
		name     string
		status   int
		summary  string
		exitCode int // 0: the default
		details  string
		probes   int
	}{
		{"unauthenticated", http.StatusUnauthorized, gcxerrors.SummaryAuthenticationFailed, gcxerrors.ExitAuthFailure, "HTTP 401", 1},
		{"forbidden", http.StatusForbidden, gcxerrors.SummaryAuthorizationFailed, gcxerrors.ExitAuthFailure, "HTTP 403", 1},
		{"not found", http.StatusNotFound, gcxerrors.SummaryInvalidConfiguration, 0, "HTTP 404", 1},
		{"bad request", http.StatusBadRequest, gcxerrors.SummaryInvalidConfiguration, 0, "HTTP 400", 1},
		{"server error", http.StatusServiceUnavailable, gcxerrors.SummaryAPIError, 0, "HTTP 503", 2},
		{"rate limited", http.StatusTooManyRequests, gcxerrors.SummaryAPIError, 0, "HTTP 429", 2},
		{"request timeout", http.StatusRequestTimeout, gcxerrors.SummaryAPIError, 0, "HTTP 408", 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newRoutingServer(t, map[string]int{"kg-1": tt.status, provisioned: http.StatusOK}, oneKG)
			c := clientFor(t, s, routing(t, fakeRouteLoader{datasources: map[string]string{"knowledgegraph": "kg-1"}}))
			for range 3 {
				_, err := c.URL(context.Background(), searchPath)
				var detailed *gcxerrors.DetailedError
				require.ErrorAs(t, err, &detailed)
				assert.Equal(t, tt.summary, detailed.Summary)
				if tt.exitCode != 0 {
					require.NotNil(t, detailed.ExitCode)
					assert.Equal(t, tt.exitCode, *detailed.ExitCode)
				} else {
					assert.Nil(t, detailed.ExitCode)
				}
				assert.Contains(t, detailed.Details, `"kg-1"`)
				assert.Contains(t, detailed.Details, tt.details)
				assert.NotEmpty(t, detailed.Suggestions)
			}
			assert.Equal(t, tt.probes, s.probeCount("kg-1"), "only transient statuses are retried")
			assert.Zero(t, s.probeCount(provisioned), "no other datasource is tried")
			assert.Zero(t, s.lists.Load())
			assert.Equal(t, s.URL+writeAPIPath, urlOf(t, c, context.Background(), writeAPIPath), "paths outside the datasource route are unaffected")
		})
	}
}

func TestClient_URL_ConfiguredDatasourceForbiddenNamesThePermission(t *testing.T) {
	s := newRoutingServer(t, map[string]int{"kg-1": http.StatusForbidden}, "")
	c := clientFor(t, s, kg.WithDatasource("kg-1"))
	_, err := c.URL(context.Background(), searchPath)
	var detailed *gcxerrors.DetailedError
	require.ErrorAs(t, err, &detailed)
	assert.Contains(t, strings.Join(detailed.Suggestions, "\n"), "datasources:query")
	assert.NotContains(t, strings.Join(detailed.Suggestions, "\n"), "Retry", "a denial is not retried")
}

func TestClient_URL_ConfiguredDatasourceUnreachableIsANetworkError(t *testing.T) {
	s := newRoutingServer(t, map[string]int{"kg-1": http.StatusOK}, "")
	s.delay = 200 * time.Millisecond
	c := clientFor(t, s, kg.WithDatasource("kg-1"), kg.WithProbeTimeout(20*time.Millisecond))
	_, err := c.URL(context.Background(), searchPath)
	var detailed *gcxerrors.DetailedError
	require.ErrorAs(t, err, &detailed)
	assert.Equal(t, gcxerrors.SummaryNetworkError, detailed.Summary)
	assert.Contains(t, strings.Join(detailed.Suggestions, "\n"), "Retry")
}

func TestClient_URL_TransientProbeFailureIsRetriedBeforeTheFirstRequest(t *testing.T) {
	for _, tt := range []struct {
		name string
		opt  kg.Option
	}{
		{"discovered", kg.WithDiscoveredDatasource("kg-1")},
		{"configured", kg.WithDatasource("kg-1")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newRoutingServer(t, map[string]int{"kg-1": http.StatusOK}, "")
			s.sequence = map[string][]int{"kg-1": {http.StatusServiceUnavailable}}
			c := clientFor(t, s, tt.opt)
			for range 3 {
				assert.Equal(t, s.URL+dsSearch("kg-1"), urlOf(t, c, context.Background(), searchPath),
					"every request, the first included, takes the route the retry found")
			}
			assert.Equal(t, 2, s.probeCount("kg-1"), "the retry transport must not replay the probe")
		})
	}
}

func TestClient_URL_TransientProbeFailureSettles(t *testing.T) {
	s := newRoutingServer(t, map[string]int{"kg-1": http.StatusBadGateway}, "")
	c := clientFor(t, s, kg.WithDiscoveredDatasource("kg-1"))
	for range 5 {
		assert.Equal(t, s.URL+searchPath, urlOf(t, c, context.Background(), searchPath))
	}
	assert.Equal(t, 2, s.probeCount("kg-1"), "both attempts run on first use, then the route is kept")
}

func TestWithRouting_TransientListFailureIsRetried(t *testing.T) {
	s := newRoutingServer(t, map[string]int{"kg-1": http.StatusOK}, oneKG)
	s.listSequence = []int{http.StatusBadGateway}
	c := clientFor(t, s, routing(t, fakeRouteLoader{}))
	assert.Equal(t, s.URL+dsSearch("kg-1"), urlOf(t, c, context.Background(), searchPath))
	assert.Equal(t, int32(2), s.lists.Load(), "one list per attempt; the retry transport must not replay it")
}

func TestWithRouting_FailedProvisionedDatasourceIsNotChosenAgain(t *testing.T) {
	list := `[{"uid":"` + provisioned + `","name":"kg","type":"grafana-knowledgegraph-datasource"},` +
		`{"uid":"kg-named","name":"grafanacloud-mystack-knowledgegraph","type":"grafana-knowledgegraph-datasource"}]`
	s := newRoutingServer(t, map[string]int{provisioned: http.StatusNotFound, "kg-named": http.StatusOK}, list)
	c := clientFor(t, s, routing(t, fakeRouteLoader{stackSlug: "mystack"}))
	assert.Equal(t, s.URL+dsSearch("kg-named"), urlOf(t, c, context.Background(), searchPath))
	assert.Equal(t, 1, s.probeCount(provisioned))
}

func TestWithRouting_FailedProvisionedDatasourceNeverPromotesAnotherStacks(t *testing.T) {
	list := `[{"uid":"` + provisioned + `","name":"kg","type":"grafana-knowledgegraph-datasource"},` +
		`{"uid":"kg-other","name":"other-stack-kg","type":"grafana-knowledgegraph-datasource"}]`
	for _, status := range []int{http.StatusNotFound, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			s := newRoutingServer(t, map[string]int{provisioned: status, "kg-other": http.StatusOK}, list)
			c := clientFor(t, s, routing(t, fakeRouteLoader{stackSlug: "mystack"}))
			assert.Equal(t, s.URL+searchPath, urlOf(t, c, context.Background(), searchPath), "the plugin proxy, not the other datasource")
			assert.Zero(t, s.probeCount("kg-other"))
		})
	}
}

// TestClient_URL_OneRoutePerBatch reproduces a batch of writes whose route was
// decided per request: with a probe answering 503 then 200, the first write
// went to the plugin proxy and the rest to the datasource.
func TestClient_URL_OneRoutePerBatch(t *testing.T) {
	s := newRoutingServer(t, map[string]int{provisioned: http.StatusOK}, "")
	s.sequence = map[string][]int{provisioned: {http.StatusServiceUnavailable}}
	c := clientFor(t, s, routing(t, fakeRouteLoader{}))
	routes := map[string]int{}
	for range 4 {
		routes[urlOf(t, c, context.Background(), assertsProxy+"api-server/v1/config/suppressions")]++
	}
	assert.Len(t, routes, 1, "every write in the batch takes the same route: %v", routes)
}
