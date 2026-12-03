package login_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/grafana/gcx/cmd/gcx/login"
	"github.com/grafana/gcx/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseHeaderFlags(t *testing.T) {
	tests := []struct {
		name    string
		flags   []string
		want    map[string]string
		wantErr string
	}{
		{"no flags", nil, nil, ""},
		{"single", []string{"X-Auth-Token=abc"}, map[string]string{"X-Auth-Token": "abc"}, ""},
		{"multiple", []string{"X-A=1", "X-B=2"}, map[string]string{"X-A": "1", "X-B": "2"}, ""},
		{"value with equals", []string{"X-A=a=b"}, map[string]string{"X-A": "a=b"}, ""},
		{"missing separator", []string{"X-Auth-Token"}, nil, "Name=Value"},
		{"empty name", []string{"=value"}, nil, "must not be empty"},
		{"authorization", []string{"Authorization=Bearer x"}, nil, "must not be set"},
		{"crlf value", []string{"X-A=value\r\nInjected"}, nil, "newline"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := login.ParseHeaderFlags(tt.flags)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// loginHeaderServer records which request paths carried the expected gateway
// header and answers the endpoints a token login hits. Returns the server and
// a snapshot function returning the observed paths split by header presence.
func loginHeaderServer(t *testing.T, headerName string) (*httptest.Server, func() (withHeader, withoutHeader []string)) {
	t.Helper()
	var mu sync.Mutex
	var with, without []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		if r.Header.Get(headerName) != "" {
			with = append(with, r.URL.Path)
		} else {
			without = append(without, r.URL.Path)
		}
		mu.Unlock()
		switch r.URL.Path {
		case "/api/health":
			_, _ = w.Write([]byte(`{"version":"12.0.0"}`))
		case "/api", "/apis":
			_, _ = w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server, func() ([]string, []string) {
		mu.Lock()
		defer mu.Unlock()
		withHeader := append([]string(nil), with...)
		withoutHeader := append([]string(nil), without...)
		sort.Strings(withHeader)
		sort.Strings(withoutHeader)
		return withHeader, withoutHeader
	}
}

func isolatedLoginEnv(t *testing.T) {
	t.Helper()
	t.Setenv("GCX_KEYCHAIN", "off")
	t.Setenv("GCX_CONFIG", "")
	t.Setenv("GCX_DISCOVERY_CACHE_DIR", t.TempDir())
	t.Setenv("GRAFANA_TOKEN", "")
	t.Setenv(config.GrafanaHeadersEnvVar, "")
	t.Setenv("GRAFANA_CLOUD_TOKEN", "")
	t.Setenv("GRAFANA_PASSWORD", "")
	t.Setenv("GRAFANA_USER", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
}

func TestLoginCustomHeadersSentAndPersisted(t *testing.T) {
	isolatedLoginEnv(t)
	server, state := loginHeaderServer(t, "X-Auth-Token")
	path := filepath.Join(t.TempDir(), "config.yaml")

	cmd := login.Command()
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	cmd.SetArgs([]string{
		"local", "--config", path, "--server", server.URL,
		"--token", "glsa_new", "--yes", "-o", "json",
		"--header", "X-Auth-Token=secret",
	})
	err := cmd.ExecuteContext(t.Context())
	require.NoError(t, err)

	// Every request the login made carried the gateway header.
	withHeader, withoutHeader := state()
	assert.NotEmpty(t, withHeader, "expected the header on the health, discovery and namespace probes")
	assert.Empty(t, withoutHeader, "no request may lack the configured header")

	// The headers are saved with the rest of the stack config (plaintext yaml).
	cfg, err := config.Load(t.Context(), config.ExplicitConfigFile(path))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"X-Auth-Token": "secret"}, cfg.Contexts["local"].Grafana.Headers)
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(raw), "X-Auth-Token: secret")
}

func TestLoginReauthReusesStoredHeaders(t *testing.T) {
	isolatedLoginEnv(t)
	server, state := loginHeaderServer(t, "X-Auth-Token")
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`version: 1
stacks:
  local:
    grafana:
      server: `+server.URL+`
      org-id: 1
      auth-method: token
      token: glsa_stored
      headers:
        X-Auth-Token: stored-secret
contexts:
  local:
    stack: local
current-context: local
`), 0o600))

	cmd := login.Command()
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	cmd.SetArgs([]string{
		"local", "--config", path, "--server", server.URL,
		"--token", "glsa_new", "--yes", "-o", "json",
	})
	err := cmd.ExecuteContext(t.Context())
	require.NoError(t, err)

	// No --header given: the stored gateway header was reused on every request.
	withHeader, withoutHeader := state()
	assert.NotEmpty(t, withHeader, "stored headers must be sent on re-auth")
	assert.Empty(t, withoutHeader)
	cfg, err := config.Load(t.Context(), config.ExplicitConfigFile(path))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"X-Auth-Token": "stored-secret"}, cfg.Contexts["local"].Grafana.Headers)
}

func TestLoginDoesNotReuseStoredHeadersForDifferentServer(t *testing.T) {
	isolatedLoginEnv(t)
	serverA, _ := loginHeaderServer(t, "X-Auth-Token")
	// serverB records any request that carries the gateway credential: it must
	// never receive the header saved for serverA.
	var sawGatewayHeader bool
	serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("X-Auth-Token") != "" {
			sawGatewayHeader = true
		}
		switch r.URL.Path {
		case "/api/health":
			_, _ = w.Write([]byte(`{"version":"12.0.0"}`))
		case "/api", "/apis":
			_, _ = w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(serverB.Close)

	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`version: 1
stacks:
  local:
    grafana:
      server: `+serverA.URL+`
      org-id: 1
      auth-method: token
      token: glsa_stored
      headers:
        X-Auth-Token: stored-secret
contexts:
  local:
    stack: local
current-context: local
`), 0o600))

	cmd := login.Command()
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	cmd.SetArgs([]string{
		"local", "--config", path, "--server", serverB.URL,
		"--token", "glsa_new", "--allow-server-override", "--yes", "-o", "json",
	})
	err := cmd.ExecuteContext(t.Context())
	require.NoError(t, err)

	assert.False(t, sawGatewayHeader, "stored headers must not follow the context to another server")
	cfg, err := config.Load(t.Context(), config.ExplicitConfigFile(path))
	require.NoError(t, err)
	assert.Empty(t, cfg.Contexts["local"].Grafana.Headers, "old gateway credentials must not stay attached to the re-pointed context")
	assert.Equal(t, strings.TrimSuffix(serverB.URL, "/"), cfg.Contexts["local"].Grafana.Server)
}

func TestLoginEnvironmentHeadersStayOutOfYAML(t *testing.T) {
	const fakeEnvSecret = "fake-environment-credential"
	for _, tc := range []struct {
		name, env, want string
		stored          bool
		flags           []string
	}{
		{name: "new login", env: "x-auth-token=" + fakeEnvSecret, want: fakeEnvSecret},
		{name: "reauthentication", env: "x-auth-token=" + fakeEnvSecret, want: fakeEnvSecret, stored: true},
		{name: "explicit flag wins", env: "unusable-lower-priority", want: "explicit-fake",
			stored: true, flags: []string{"--header", "x-auth-token=explicit-fake"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolatedLoginEnv(t)
			t.Setenv(config.GrafanaHeadersEnvVar, tc.env)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Header.Get("X-Auth-Token") != tc.want ||
					(tc.stored && len(tc.flags) == 0 && r.Header.Get("X-Keep") != "saved") {
					http.Error(w, "missing expected gateway headers", http.StatusForbidden)
					return
				}
				switch r.URL.Path {
				case "/api/health":
					_, _ = w.Write([]byte(`{"version":"12.0.0"}`))
				case "/api", "/apis":
					_, _ = w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[]}`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			path := filepath.Join(t.TempDir(), "config.yaml")
			if tc.stored {
				require.NoError(t, os.WriteFile(path, []byte(`version: 1
current-context: local
contexts:
  local: {stack: local}
stacks:
  local:
    grafana:
      server: `+server.URL+`
      org-id: 1
      headers:
        X-Auth-Token: saved
        X-Keep: saved
`), 0600))
			}

			cmd := login.Command()
			cmd.SilenceUsage, cmd.SilenceErrors = true, true
			var output bytes.Buffer
			cmd.SetOut(&output)
			cmd.SetErr(&output)
			cmd.SetArgs(append([]string{"local", "--config", path, "--server", server.URL,
				"--token", "glsa_fake", "--yes", "-o", "json"}, tc.flags...))
			require.NoError(t, cmd.ExecuteContext(t.Context()))
			assert.NotContains(t, output.String(), fakeEnvSecret)

			raw, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.NotContains(t, string(raw), fakeEnvSecret)
			cfg, err := config.Load(t.Context(), config.ExplicitConfigFile(path))
			require.NoError(t, err)
			saved := cfg.Contexts["local"].Grafana.Headers
			switch {
			case len(tc.flags) > 0:
				assert.Equal(t, map[string]string{"x-auth-token": "explicit-fake"}, saved)
			case tc.stored:
				assert.Equal(t, map[string]string{"X-Auth-Token": "saved", "X-Keep": "saved"}, saved)
			default:
				assert.Empty(t, saved)
			}
		})
	}
}
