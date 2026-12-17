package config_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/grafana/gcx/internal/config"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

// TestExecHelperProcess is not a real test: it is the credential helper that
// the exec transport tests re-execute from the test binary. Using the test
// binary keeps the tests cross-platform (no shell scripts).
func TestExecHelperProcess(t *testing.T) {
	if os.Getenv("GCX_EXEC_HELPER") != "1" {
		return
	}
	n := 1
	if counter := os.Getenv("GCX_EXEC_HELPER_COUNT"); counter != "" {
		f, err := os.OpenFile(counter, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0o600)
		if err == nil {
			_, _ = f.WriteString("x\n")
			data, _ := os.ReadFile(counter)
			n = strings.Count(string(data), "x")
			_ = f.Close()
		}
	}
	expiry := ""
	if v := os.Getenv("GCX_EXEC_HELPER_EXPIRED"); v == "1" {
		expiry = fmt.Sprintf(`,"expirationTimestamp":%q`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	}
	fmt.Fprintf(os.Stdout, `{"apiVersion":"client.authentication.k8s.io/v1","kind":"ExecCredential","status":{"token":"%s-%d"%s}}`,
		os.Getenv("GCX_EXEC_HELPER_TOKEN"), n, expiry)
	os.Exit(0)
}

// helperExecConfig returns an exec config re-running this test binary. The
// unique id keeps client-go's process-wide authenticator cache from sharing
// state between subtests.
func helperExecConfig(t *testing.T, token string, expired bool) (*config.ExecConfig, string) {
	t.Helper()
	counter := filepath.Join(t.TempDir(), "count")
	env := []config.ExecEnvVar{
		{Name: "GCX_EXEC_HELPER", Value: "1"},
		{Name: "GCX_EXEC_HELPER_TOKEN", Value: token},
		{Name: "GCX_EXEC_HELPER_COUNT", Value: counter},
		{Name: "GCX_EXEC_HELPER_UNIQUE", Value: t.Name()},
	}
	if expired {
		env = append(env, config.ExecEnvVar{Name: "GCX_EXEC_HELPER_EXPIRED", Value: "1"})
	}
	return &config.ExecConfig{
		Command:         os.Args[0],
		Args:            []string{"-test.run=^TestExecHelperProcess$", "--", t.Name()},
		Env:             env,
		InteractiveMode: "Never",
	}, counter
}

func helperRuns(t *testing.T, counter string) int {
	t.Helper()
	data, err := os.ReadFile(counter)
	if err != nil {
		return 0
	}
	return strings.Count(string(data), "x")
}

type execClientFactory func(t *testing.T, server string, exec *config.ExecConfig) *http.Client

func execClientFactories() map[string]execClientFactory {
	return map[string]execClientFactory{
		"NewGrafanaExecTransport": func(t *testing.T, server string, exec *config.ExecConfig) *http.Client {
			t.Helper()
			rt, err := config.NewGrafanaExecTransport(t.Context(), server, nil, exec)
			require.NoError(t, err)
			return &http.Client{Transport: rt}
		},
		"NewNamespacedRESTConfig": func(t *testing.T, server string, exec *config.ExecConfig) *http.Client {
			t.Helper()
			setAgentMode(t, false)
			cfg, err := config.NewNamespacedRESTConfig(t.Context(), config.Context{
				Name: "prod",
				Grafana: &config.GrafanaConfig{
					Server:     server,
					StackID:    1,
					AuthMethod: "exec",
					Exec:       exec,
				},
			})
			require.NoError(t, err)
			client, err := rest.HTTPClientFor(&cfg.Config)
			require.NoError(t, err)
			return client
		},
	}
}

func doGet(t *testing.T, client *http.Client, target string) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	require.NoError(t, err)
	return client.Do(req)
}

func TestExecTransport(t *testing.T) {
	for name, factory := range execClientFactories() {
		t.Run(name+"/attaches bearer token", func(t *testing.T) {
			var got atomic.Value
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got.Store(r.Header.Get("Authorization"))
			}))
			defer srv.Close()

			execCfg, _ := helperExecConfig(t, "tok-"+name, false)
			resp, err := doGet(t, factory(t, srv.URL, execCfg), srv.URL+"/api/health")
			require.NoError(t, err)
			_ = resp.Body.Close()
			require.Equal(t, "Bearer tok-"+name+"-1", got.Load())
		})

		t.Run(name+"/cross-origin redirect does not receive token", func(t *testing.T) {
			var thirdPartyAuth atomic.Value
			thirdPartyAuth.Store("unset")
			thirdParty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				thirdPartyAuth.Store(r.Header.Get("Authorization"))
			}))
			defer thirdParty.Close()

			var firstAuth atomic.Value
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				firstAuth.Store(r.Header.Get("Authorization"))
				http.Redirect(w, r, thirdParty.URL+"/landing", http.StatusFound)
			}))
			defer origin.Close()

			execCfg, _ := helperExecConfig(t, "secret-"+name, false)
			resp, err := doGet(t, factory(t, origin.URL, execCfg), origin.URL+"/api/health")
			require.NoError(t, err)
			_ = resp.Body.Close()
			require.Equal(t, "Bearer secret-"+name+"-1", firstAuth.Load())
			require.Empty(t, thirdPartyAuth.Load(), "the minted token must never reach another origin")
		})

		t.Run(name+"/expired credentials re-run the helper", func(t *testing.T) {
			var seen []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seen = append(seen, r.Header.Get("Authorization"))
			}))
			defer srv.Close()

			execCfg, counter := helperExecConfig(t, "exp-"+name, true)
			client := factory(t, srv.URL, execCfg)
			for range 2 {
				resp, err := doGet(t, client, srv.URL)
				require.NoError(t, err)
				_ = resp.Body.Close()
			}
			require.GreaterOrEqual(t, helperRuns(t, counter), 2)
			require.Equal(t, []string{"Bearer exp-" + name + "-1", "Bearer exp-" + name + "-2"}, seen)
		})

		t.Run(name+"/missing command reports install hint", func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			defer srv.Close()

			execCfg := &config.ExecConfig{
				Command:         "gcx-no-such-credential-helper-" + strings.ReplaceAll(t.Name(), "/", "-"),
				InstallHint:     "install-hint: brew install fake-helper-" + name,
				InteractiveMode: "Never",
			}
			resp, err := doGet(t, factory(t, srv.URL, execCfg), srv.URL)
			if resp != nil {
				_ = resp.Body.Close()
			}
			require.Error(t, err)
			require.Contains(t, err.Error(), "install-hint")
		})
	}
}

func TestNamespaceDiscovery_ExecAttachesBearerToken(t *testing.T) {
	setAgentMode(t, false)
	srv, rec := newDiscoveryServer(t, whoamiNamespace("stacks-77"), nil)
	execCfg, _ := helperExecConfig(t, "disc", false)

	restCfg, err := config.NewNamespacedRESTConfig(t.Context(), config.Context{
		Name:    "test",
		Grafana: &config.GrafanaConfig{Server: srv.URL, AuthMethod: "exec", Exec: execCfg},
	})
	require.NoError(t, err)
	require.Equal(t, "stacks-77", restCfg.Namespace)
	require.Equal(t, "Bearer disc-1", rec.snapshot().authHeader)
}

func TestNamespaceDiscovery_ExecRefusesCrossOriginRedirect(t *testing.T) {
	setAgentMode(t, false)
	var otherAuth []string
	var mu sync.Mutex
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		otherAuth = append(otherAuth, r.Header.Get("Authorization"))
		mu.Unlock()
		whoamiNamespace("stacks-1")(w, r)
	}))
	t.Cleanup(other.Close)
	srv, _ := newDiscoveryServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+whoamiTestPath, http.StatusFound)
	}, nil)
	execCfg, _ := helperExecConfig(t, "leak", false)

	_, _ = config.NewNamespacedRESTConfig(t.Context(), config.Context{
		Name:    "test",
		Grafana: &config.GrafanaConfig{Server: srv.URL, AuthMethod: "exec", Exec: execCfg},
	})

	mu.Lock()
	defer mu.Unlock()
	require.Empty(t, otherAuth)
}

func TestNewGrafanaExecTransport_RequiresExec(t *testing.T) {
	_, err := config.NewGrafanaExecTransport(context.Background(), "https://grafana.example.invalid", nil, nil)
	require.Error(t, err)
}
