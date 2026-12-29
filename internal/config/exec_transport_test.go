package config_test

import (
	"context"
	"encoding/pem"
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
		"NewExecHTTPClient": func(t *testing.T, server string, exec *config.ExecConfig) *http.Client {
			t.Helper()
			setAgentMode(t, false)
			cfgCtx := &config.Context{Name: "prod", Grafana: &config.GrafanaConfig{Server: server, AuthMethod: "exec", Exec: exec}}
			client, err := cfgCtx.NewExecHTTPClient(t.Context())
			require.NoError(t, err)
			return client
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
	srv, rec := newDiscoveryServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+whoamiTestPath, http.StatusFound)
	}, nil)
	execCfg, _ := helperExecConfig(t, "leak", false)

	restCfg, err := config.NewNamespacedRESTConfig(t.Context(), config.Context{
		Name:    "test",
		Grafana: &config.GrafanaConfig{Server: srv.URL, AuthMethod: "exec", Exec: execCfg},
	})
	require.NoError(t, err)
	require.Equal(t, 1, rec.snapshot().whoamiHits)
	require.Equal(t, "Bearer leak-1", rec.snapshot().authHeader, "the origin must receive the minted token before redirecting")
	require.NotEqual(t, "stacks-1", restCfg.Namespace, "the cross-origin redirect must not be followed")

	mu.Lock()
	defer mu.Unlock()
	require.Empty(t, otherAuth)
}

func TestNewExecHTTPClient_RequiresExec(t *testing.T) {
	cfgCtx := &config.Context{Name: "x", Grafana: &config.GrafanaConfig{Server: "https://grafana.example.invalid", AuthMethod: "exec"}}
	_, err := cfgCtx.NewExecHTTPClient(context.Background())
	require.Error(t, err)
}

func TestNewExecHTTPClient_InvalidServerURL(t *testing.T) {
	execCfg, _ := helperExecConfig(t, "bad-url", false)
	cfgCtx := &config.Context{Name: "x", Grafana: &config.GrafanaConfig{Server: "https://bad host\x7f", AuthMethod: "exec", Exec: execCfg}}
	_, err := cfgCtx.NewExecHTTPClient(context.Background())
	require.Error(t, err)

	setAgentMode(t, false)
	_, err = config.NewNamespacedRESTConfig(t.Context(), config.Context{
		Name:    "x",
		Grafana: &config.GrafanaConfig{Server: "https://bad host\x7f", StackID: 1, AuthMethod: "exec", Exec: execCfg},
	})
	require.Error(t, err)
}

func TestExecClients_CustomCAWithStaleClientCertificate(t *testing.T) {
	setAgentMode(t, false)
	var got atomic.Value
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store(r.Header.Get("Authorization"))
	}))
	t.Cleanup(srv.Close)
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caFile, caPEM, 0o600))

	for name, tlsCfg := range map[string]*config.TLS{
		"CAData": {CAData: caPEM, CertData: []byte("stale"), KeyData: []byte("stale")},
		"CAFile": {CAFile: caFile, CertData: []byte("stale"), KeyData: []byte("stale")},
	} {
		t.Run(name, func(t *testing.T) {
			for clientName, build := range map[string]func(*config.ExecConfig) (*http.Client, error){
				"NewExecHTTPClient": func(execCfg *config.ExecConfig) (*http.Client, error) {
					cfgCtx := &config.Context{Name: "tls", Grafana: &config.GrafanaConfig{Server: srv.URL, AuthMethod: "exec", Exec: execCfg, TLS: tlsCfg}}
					return cfgCtx.NewExecHTTPClient(t.Context())
				},
				"NewNamespacedRESTConfig": func(execCfg *config.ExecConfig) (*http.Client, error) {
					cfg, err := config.NewNamespacedRESTConfig(t.Context(), config.Context{
						Name:    "tls",
						Grafana: &config.GrafanaConfig{Server: srv.URL, StackID: 1, AuthMethod: "exec", Exec: execCfg, TLS: tlsCfg},
					})
					if err != nil {
						return nil, err
					}
					return rest.HTTPClientFor(&cfg.Config)
				},
			} {
				t.Run(clientName, func(t *testing.T) {
					execCfg, _ := helperExecConfig(t, "tls", false)
					client, err := build(execCfg)
					require.NoError(t, err)
					resp, err := doGet(t, client, srv.URL+"/api/health")
					require.NoError(t, err, "the custom CA must verify the server and stale client certs must be ignored")
					_ = resp.Body.Close()
					require.Equal(t, "Bearer tls-1", got.Load())
				})
			}
		})
	}

	t.Run("untrusted server fails verification", func(t *testing.T) {
		execCfg, _ := helperExecConfig(t, "untrusted", false)
		cfgCtx := &config.Context{Name: "tls", Grafana: &config.GrafanaConfig{Server: srv.URL, AuthMethod: "exec", Exec: execCfg}}
		client, err := cfgCtx.NewExecHTTPClient(t.Context())
		require.NoError(t, err)
		resp, err := doGet(t, client, srv.URL)
		if resp != nil {
			_ = resp.Body.Close()
		}
		require.Error(t, err)
	})

	t.Run("invalid CAFile", func(t *testing.T) {
		execCfg, _ := helperExecConfig(t, "badca", false)
		tlsCfg := &config.TLS{CAFile: filepath.Join(t.TempDir(), "missing.pem")}
		cfgCtx := &config.Context{Name: "tls", Grafana: &config.GrafanaConfig{Server: srv.URL, AuthMethod: "exec", Exec: execCfg, TLS: tlsCfg}}
		_, err := cfgCtx.NewExecHTTPClient(t.Context())
		require.Error(t, err)
		_, err = config.NewNamespacedRESTConfig(t.Context(), config.Context{
			Name:    "tls",
			Grafana: &config.GrafanaConfig{Server: srv.URL, StackID: 1, AuthMethod: "exec", Exec: execCfg, TLS: tlsCfg},
		})
		require.Error(t, err)
	})
}
