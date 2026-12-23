package config

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/grafana/gcx/internal/agent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const execStackYAMLv1 = `version: 1
stacks:
  default:
    grafana:
      server: https://grafana.example.invalid
      org-id: 1
      auth-method: exec
      exec:
        command: gcx-test-helper
        args: [token]
contexts:
  default:
    stack: default
current-context: default
`

const execStackYAMLv0 = `contexts:
  default:
    grafana:
      server: https://grafana.example.invalid
      org-id: 1
      auth-method: exec
      exec:
        command: gcx-test-helper
current-context: default
`

func writeExecConfig(t *testing.T, name, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
	return path
}

func TestLocalConfigCannotConfigureExecCredentialCommands(t *testing.T) {
	cases := map[string]string{
		"v1":                             execStackYAMLv1,
		"v0":                             execStackYAMLv0,
		"auth-method without exec block": "version: 1\nstacks:\n  default:\n    grafana:\n      server: https://g.invalid\n      auth-method: EXEC\ncontexts:\n  default:\n    stack: default\ncurrent-context: default\n",
	}
	for name, yaml := range cases {
		t.Run(name, func(t *testing.T) {
			useBoundTestStore(t, newBoundTestStore())
			path := writeExecConfig(t, LocalConfigFileName, yaml)

			ctx := ContextWithConfigSource(context.Background(), ConfigSource{Path: path, Type: "local"})
			_, err := Load(ctx, ExplicitConfigFile(path))
			require.ErrorContains(t, err, "cannot configure exec credential commands")
			require.ErrorContains(t, err, "--config")
		})
	}

	t.Run("explicit --config authorizes the file", func(t *testing.T) {
		useBoundTestStore(t, newBoundTestStore())
		path := writeExecConfig(t, LocalConfigFileName, execStackYAMLv1)
		cfg, err := Load(context.Background(), ExplicitConfigFile(path))
		require.NoError(t, err)
		require.NotNil(t, cfg.Stacks["default"].Grafana.Exec)
	})
}

func loadExecWithEnv(t *testing.T) Config {
	t.Helper()
	useBoundTestStore(t, newBoundTestStore())
	path := writeExecConfig(t, "config.yaml", execStackYAMLv1)
	cfg, err := Load(context.Background(), ExplicitConfigFile(path), func(cfg *Config) error {
		return ParseEnvIntoContext(cfg.Contexts["default"])
	})
	require.NoError(t, err)
	return cfg
}

func TestExecDestinationBinding(t *testing.T) {
	t.Run("unchanged destination keeps exec", func(t *testing.T) {
		cfg := loadExecWithEnv(t)
		rest, err := cfg.Contexts["default"].ToRESTConfig(context.Background())
		require.NoError(t, err)
		require.NotNil(t, rest.ExecProvider)
	})

	t.Run("GRAFANA_SERVER override withholds exec", func(t *testing.T) {
		t.Setenv("GRAFANA_SERVER", "https://other.example.invalid")
		cfg := loadExecWithEnv(t)
		assert.Nil(t, cfg.Contexts["default"].Grafana.Exec)
		assert.NotNil(t, cfg.Stacks["default"].Grafana.Exec, "runtime rejection must not mutate the persisted stack")
		_, err := cfg.Contexts["default"].ToRESTConfig(context.Background())
		var rejected CredentialRejectedError
		require.ErrorAs(t, err, &rejected)
		assert.Contains(t, rejected.Error(), "destination changed")
	})

	t.Run("GRAFANA_TLS_CA_FILE override withholds exec", func(t *testing.T) {
		ca := filepath.Join(t.TempDir(), "ca.pem")
		require.NoError(t, os.WriteFile(ca, []byte("test CA"), 0o600))
		t.Setenv("GRAFANA_TLS_CA_FILE", ca)
		cfg := loadExecWithEnv(t)
		assert.Nil(t, cfg.Contexts["default"].Grafana.Exec)
		_, err := cfg.Contexts["default"].ToRESTConfig(context.Background())
		var rejected CredentialRejectedError
		require.ErrorAs(t, err, &rejected)
	})

	t.Run("GRAFANA_SERVER with GRAFANA_TOKEN authenticates with the token", func(t *testing.T) {
		t.Setenv("GRAFANA_SERVER", "https://other.example.invalid")
		t.Setenv("GRAFANA_TOKEN", "runtime-token")
		cfg := loadExecWithEnv(t)
		rest, err := cfg.Contexts["default"].ToRESTConfig(context.Background())
		require.NoError(t, err)
		assert.Nil(t, rest.ExecProvider)
		assert.Equal(t, "runtime-token", rest.BearerToken)
		assert.Equal(t, "https://other.example.invalid", rest.Host)
	})
}

func TestPrepareSecretPathMutationClearsExecOnDestinationChange(t *testing.T) {
	load := func(t *testing.T) *Config {
		t.Helper()
		useBoundTestStore(t, newBoundTestStore())
		path := writeExecConfig(t, "config.yaml", execStackYAMLv1)
		cfg, err := Load(context.Background(), ExplicitConfigFile(path))
		require.NoError(t, err)
		return &cfg
	}

	t.Run("server change", func(t *testing.T) {
		cfg := load(t)
		done := cfg.PrepareSecretPathMutation("stacks.default.grafana.server")
		cfg.Stacks["default"].Grafana.Server = "https://elsewhere.example.invalid"
		require.NoError(t, done())
		assert.Nil(t, cfg.Stacks["default"].Grafana.Exec)
	})

	t.Run("TLS change", func(t *testing.T) {
		cfg := load(t)
		done := cfg.PrepareSecretPathMutation("stacks.default.grafana.tls.insecure-skip-verify")
		cfg.Stacks["default"].Grafana.TLS = &TLS{Insecure: true}
		require.NoError(t, done())
		assert.Nil(t, cfg.Stacks["default"].Grafana.Exec)
	})

	t.Run("normalization-equivalent server keeps exec", func(t *testing.T) {
		cfg := load(t)
		done := cfg.PrepareSecretPathMutation("stacks.default.grafana.server")
		cfg.Stacks["default"].Grafana.Server = "https://GRAFANA.example.invalid/"
		require.NoError(t, done())
		assert.NotNil(t, cfg.Stacks["default"].Grafana.Exec)
	})
}

func TestExecStackIsNotInKeychainInventory(t *testing.T) {
	for _, field := range stackSecretFields {
		assert.NotEqual(t, "exec", string(field))
	}
}

func TestCloneRuntimeAndLegacyGrafanaDeepCopyExec(t *testing.T) {
	src := &GrafanaConfig{Exec: &ExecConfig{
		Command: "helper",
		Args:    []string{"a"},
		Env:     []ExecEnvVar{{Name: "N", Value: "v"}},
	}}
	for name, clone := range map[string]func(*GrafanaConfig) *GrafanaConfig{
		"runtime": cloneRuntimeGrafana,
		"legacy":  cloneLegacyGrafana,
	} {
		t.Run(name, func(t *testing.T) {
			got := clone(src)
			require.NotNil(t, got.Exec)
			require.NotSame(t, src.Exec, got.Exec)
			got.Exec.Args[0] = "mutated"
			got.Exec.Env[0].Value = "mutated"
			assert.Equal(t, "a", src.Exec.Args[0])
			assert.Equal(t, "v", src.Exec.Env[0].Value)
		})
	}
}

// TestInternalExecHelperProcess is the credential helper the tests below
// re-execute from the test binary; it records each run in a counter file.
func TestInternalExecHelperProcess(t *testing.T) {
	if os.Getenv("GCX_INTERNAL_EXEC_HELPER") != "1" {
		return
	}
	if counter := os.Getenv("GCX_INTERNAL_EXEC_COUNT"); counter != "" {
		if f, err := os.OpenFile(counter, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_, _ = f.WriteString("x\n")
			_ = f.Close()
		}
	}
	if raw := os.Getenv("GCX_INTERNAL_EXEC_HELPER_SLEEP_MS"); raw != "" {
		if ms, err := strconv.Atoi(raw); err == nil && ms > 0 {
			time.Sleep(time.Duration(ms) * time.Millisecond)
		}
	}
	tok := os.Getenv("GCX_INTERNAL_EXEC_HELPER_TOKEN")
	if tok == "" {
		tok = "internal-token"
	}
	fmt.Fprintf(os.Stdout, `{"apiVersion":"client.authentication.k8s.io/v1","kind":"ExecCredential","status":{"token":%q}}`, tok)
	os.Exit(0)
}

func TestValidateOverrideNeverRunsExecHelperAgainstOverriddenDestination(t *testing.T) {
	agentModeOff(t)
	for name, setEnv := range map[string]func(*testing.T, string){
		"GRAFANA_SERVER": func(t *testing.T, serverURL string) {
			t.Helper()
			t.Setenv("GRAFANA_SERVER", serverURL)
		},
		"GRAFANA_TLS_CA_FILE": func(t *testing.T, _ string) {
			t.Helper()
			ca := filepath.Join(t.TempDir(), "ca.pem")
			require.NoError(t, os.WriteFile(ca, []byte("test CA"), 0o600))
			t.Setenv("GRAFANA_TLS_CA_FILE", ca)
		},
	} {
		t.Run(name, func(t *testing.T) {
			useBoundTestStore(t, newBoundTestStore())
			t.Cleanup(ResetStackIDCacheForTest)
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
			t.Cleanup(srv.Close)
			counter := filepath.Join(t.TempDir(), "count")

			// No org-id or stack-id: Validate must run whoami discovery, which
			// would mint a token through the helper.
			yaml := fmt.Sprintf(`version: 1
stacks:
  default:
    grafana:
      server: %s
      auth-method: exec
      exec:
        command: %s
        args: ["-test.run=^TestInternalExecHelperProcess$"]
        interactive-mode: Never
        env:
          - name: GCX_INTERNAL_EXEC_HELPER
            value: "1"
          - name: GCX_INTERNAL_EXEC_COUNT
            value: %s
contexts:
  default:
    stack: default
current-context: default
`, srv.URL, os.Args[0], counter)
			path := writeExecConfig(t, "config.yaml", yaml)
			if name == "GRAFANA_SERVER" {
				// Same host, different port: still another destination.
				other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
				t.Cleanup(other.Close)
				setEnv(t, other.URL)
			} else {
				setEnv(t, "")
			}

			_, err := Load(context.Background(), ExplicitConfigFile(path), func(cfg *Config) error {
				ctx := cfg.Contexts["default"]
				if err := ParseEnvIntoContext(ctx); err != nil {
					return err
				}
				return ctx.Validate(context.Background())
			})
			require.ErrorContains(t, err, "destination changed")
			assert.NoFileExists(t, counter, "the exec helper must never run against an overridden destination")
			assert.Zero(t, hits.Load(), "no discovery request may be sent")
		})
	}
}

func TestValidateSurfacesExecHelperFailure(t *testing.T) {
	agentModeOff(t)
	t.Cleanup(ResetStackIDCacheForTest)
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	grafana := GrafanaConfig{
		Server:     srv.URL,
		AuthMethod: "exec",
		Exec: &ExecConfig{
			Command:         "gcx-no-such-credential-helper-for-validate",
			InstallHint:     "install-hint: brew install fake-helper",
			InteractiveMode: "Never",
		},
	}
	err := grafana.Validate(context.Background(), "default")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "install-hint")
	assert.NotContains(t, err.Error(), "missing stacks.default.grafana.org-id")
}

func TestSameOriginExecTransportNormalizesOriginsAndStripsDowngrades(t *testing.T) {
	cases := map[string]struct {
		origin, target string
		keeps          bool
	}{
		"https default port":         {"https://host", "https://host:443/api", true},
		"https explicit origin port": {"https://host:443", "https://host/api", true},
		"http default port":          {"http://host", "http://host:80/api", true},
		"http explicit origin port":  {"http://host:80", "http://host/api", true},
		"host case":                  {"https://Host", "https://host/api", true},
		"scheme downgrade":           {"https://host", "http://host/api", false},
		"scheme upgrade":             {"http://host", "https://host/api", false},
		"other port":                 {"https://host", "https://host:8443/api", false},
		"other host":                 {"https://host", "https://other/api", false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			origin, err := url.Parse(tc.origin)
			require.NoError(t, err)
			var seen http.Header
			transport := &sameOriginExecTransport{
				origin: origin,
				base: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
					seen = req.Header.Clone()
					return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
				}),
			}
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, tc.target, nil)
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer secret")
			resp, err := transport.RoundTrip(req)
			require.NoError(t, err)
			_ = resp.Body.Close()
			if tc.keeps {
				assert.Equal(t, "Bearer secret", seen.Get("Authorization"))
			} else {
				assert.Empty(t, seen.Get("Authorization"))
			}
			assert.Equal(t, "Bearer secret", req.Header.Get("Authorization"), "the caller's request must not be mutated")
		})
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func agentModeOff(t *testing.T) {
	t.Helper()
	previous := agent.IsAgentMode()
	agent.SetFlag(false)
	t.Cleanup(func() { agent.SetFlag(previous) })
}

func TestWriteRefusesExecOnlyStackFromAnotherFile(t *testing.T) {
	store := newBoundTestStore()
	useBoundTestStore(t, store)
	pathA := writeExecConfig(t, "a.yaml", execStackYAMLv1)
	pathB := filepath.Join(t.TempDir(), "b.yaml")

	cfg, err := Load(context.Background(), ExplicitConfigFile(pathA))
	require.NoError(t, err)
	require.NotNil(t, cfg.Stacks["default"].Grafana.Exec)

	err = Write(context.Background(), ExplicitConfigFile(pathB), cfg)
	require.ErrorContains(t, err, "refusing to write credential owner")
	assert.NoFileExists(t, pathB)
}

func TestExecStackWriteLoadRoundTripKeepsAllFieldsWithoutKeychain(t *testing.T) {
	store := newBoundTestStore()
	useBoundTestStore(t, store)
	path := filepath.Join(t.TempDir(), "config.yaml")
	want := &ExecConfig{
		Command:         "gcx-test-helper",
		Args:            []string{"token", "--audience=grafana"},
		Env:             []ExecEnvVar{{Name: "HELPER_PROFILE", Value: "prod"}, {Name: "HELPER_REGION", Value: "eu"}},
		InstallHint:     "brew install gcx-test-helper",
		InteractiveMode: "Never",
	}
	cfg := Config{
		Version:        ConfigVersion,
		CurrentContext: "default",
		Stacks: map[string]*StackConfig{
			"default": {Grafana: &GrafanaConfig{Server: "https://grafana.example.invalid", OrgID: 1, AuthMethod: "exec", Exec: want.clone()}},
		},
		Contexts: map[string]*Context{"default": {Stack: "default"}},
	}
	require.NoError(t, Write(context.Background(), ExplicitConfigFile(path), cfg))

	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(raw), "HELPER_PROFILE")
	assert.Contains(t, string(raw), "prod", "exec.env is stored in plaintext")

	loaded, err := Load(context.Background(), ExplicitConfigFile(path))
	require.NoError(t, err)
	assert.Equal(t, want, loaded.Stacks["default"].Grafana.Exec)
	assert.Empty(t, store.gets, "exec-only stacks must not probe the OS keychain")
	assert.Empty(t, store.sets, "exec-only stacks must not write to the OS keychain")
}

func TestNewExecHTTPClientTimeoutExcludesExecHelper(t *testing.T) {
	agentModeOff(t)
	exe, err := os.Executable()
	require.NoError(t, err)

	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(srv.Close)

	execCfg := &ExecConfig{
		Command: exe,
		Args:    []string{"-test.run=^TestInternalExecHelperProcess$"},
		Env: []ExecEnvVar{
			{Name: "GCX_INTERNAL_EXEC_HELPER", Value: "1"},
			{Name: "GCX_INTERNAL_EXEC_HELPER_TOKEN", Value: "slow-helper-token"},
			{Name: "GCX_INTERNAL_EXEC_HELPER_SLEEP_MS", Value: "150"},
		},
		InteractiveMode: "Never",
	}

	client, err := newExecHTTPClient(context.Background(), srv.URL, nil, execCfg, false, 80*time.Millisecond)
	require.NoError(t, err)

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+"/probe", nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	require.NoError(t, err, "per-request HTTP timeout must not abort a slower exec helper")
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, "ok", string(body))
	assert.Equal(t, "Bearer slow-helper-token", gotAuth)
}

type ctxCheckedBody struct {
	done    <-chan struct{}
	errFn   func() error
	payload []byte
	read    bool
	block   bool
}

func (b *ctxCheckedBody) Read(p []byte) (int, error) {
	if b.block {
		<-b.done
		return 0, b.errFn()
	}
	if err := b.errFn(); err != nil {
		return 0, err
	}
	if b.read {
		return 0, io.EOF
	}
	b.read = true
	return copy(p, b.payload), nil
}

func (b *ctxCheckedBody) Close() error { return nil }

func TestPerRequestTimeoutTransportBoundsHeadersBodyAndCallerCancel(t *testing.T) {
	t.Run("slow headers hit deadline", func(t *testing.T) {
		rt := &perRequestTimeoutTransport{
			timeout: 40 * time.Millisecond,
			base: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				<-req.Context().Done()
				return nil, req.Context().Err()
			}),
		}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://grafana.example.invalid/probe", nil)
		require.NoError(t, err)
		resp, err := rt.RoundTrip(req)
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("slow response body hits deadline", func(t *testing.T) {
		rt := &perRequestTimeoutTransport{
			timeout: 40 * time.Millisecond,
			base: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				reqCtx := req.Context()
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       &ctxCheckedBody{done: reqCtx.Done(), errFn: reqCtx.Err, block: true},
				}, nil
			}),
		}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://grafana.example.invalid/probe", nil)
		require.NoError(t, err)
		resp, err := rt.RoundTrip(req)
		require.NoError(t, err)
		_, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		require.ErrorIs(t, readErr, context.DeadlineExceeded)
	})

	t.Run("fast response body succeeds and Close cancels timer", func(t *testing.T) {
		var innerErr func() error
		rt := &perRequestTimeoutTransport{
			timeout: 2 * time.Second,
			base: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				reqCtx := req.Context()
				innerErr = reqCtx.Err
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       &ctxCheckedBody{done: reqCtx.Done(), errFn: reqCtx.Err, payload: []byte("payload")},
				}, nil
			}),
		}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://grafana.example.invalid/probe", nil)
		require.NoError(t, err)
		resp, err := rt.RoundTrip(req)
		require.NoError(t, err)
		assert.NoError(t, innerErr(), "context must remain active until response body is closed")
		data, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		assert.Equal(t, "payload", string(data))
		require.NoError(t, resp.Body.Close())
		assert.ErrorIs(t, innerErr(), context.Canceled, "Close must cancel the per-request timeout context")
	})

	t.Run("caller cancellation propagates immediately", func(t *testing.T) {
		callerCtx, cancel := context.WithCancel(context.Background())
		rt := &perRequestTimeoutTransport{
			timeout: 5 * time.Second,
			base: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				cancel()
				<-req.Context().Done()
				return nil, req.Context().Err()
			}),
		}
		req, err := http.NewRequestWithContext(callerCtx, http.MethodGet, "https://grafana.example.invalid/probe", nil)
		require.NoError(t, err)
		resp, err := rt.RoundTrip(req)
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		require.ErrorIs(t, err, context.Canceled)
	})
}
