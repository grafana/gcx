package auth_test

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
	"sync/atomic"
	"testing"
	"time"

	"github.com/grafana/gcx/cmd/gcx/auth"
	"github.com/grafana/gcx/cmd/gcx/fail"
	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/terminal"
	"github.com/grafana/gcx/internal/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type grafanaFake struct {
	server       *httptest.Server
	refreshCalls atomic.Int32
	otherCalls   atomic.Int32
}

func newGrafanaFake(t *testing.T) *grafanaFake {
	t.Helper()
	fake := &grafanaFake{}
	fake.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/cli/v1/auth/refresh" {
			fake.otherCalls.Add(1)
			http.NotFound(w, r)
			return
		}
		fake.refreshCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"token":              "gat_test_refreshed",
				"expires_at":         "2099-01-01T00:00:00Z",
				"refresh_token":      "gar_test_rotated",
				"refresh_expires_at": "2099-02-01T00:00:00Z",
			},
		})
	}))
	t.Cleanup(fake.server.Close)
	return fake
}

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(strings.TrimSpace(content)+"\n"), 0o600))
	return path
}

func runToken(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	cmd := auth.Command()
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	var stdout, stderr bytes.Buffer
	cmd.SetIn(&bytes.Buffer{})
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(append([]string{"token"}, args...))
	err := cmd.Execute()
	return stdout.String(), stderr.String(), err
}

func decodeOne(t *testing.T, stdout string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(stdout))
	var obj map[string]any
	require.NoError(t, dec.Decode(&obj), "stdout is not one JSON object:\n%s", stdout)
	var extra any
	require.ErrorIs(t, dec.Decode(&extra), io.EOF, "stdout holds more than one JSON value:\n%s", stdout)
	return obj
}

func oauthStack(serverURL, extra string) string {
	return `
version: 1
stacks:
  prod:
    grafana:
      server: "` + serverURL + `"
      proxy-endpoint: "` + serverURL + `"
` + extra + `
contexts:
  prod:
    stack: prod
current-context: prod
`
}

func TestAuthToken(t *testing.T) {
	strptr := func(s string) *string { return &s }
	soon := time.Now().Add(4 * time.Minute).UTC().Format(time.RFC3339)

	tests := []struct {
		name   string
		config func(serverURL string) string
		args   []string
		env    map[string]string

		wantAuthMethod string
		wantBaseURL    func(serverURL string) string
		wantToken      string
		wantExpiresAt  *string
		wantRefresh    int32
		wantConfigHas  string
	}{
		{
			name: "token context prints its token without a request",
			config: func(serverURL string) string {
				return `
contexts:
  on-prem:
    grafana:
      server: "` + serverURL + `"
      token: glsa_test_config
current-context: on-prem
`
			},
			wantAuthMethod: "token",
			wantBaseURL:    func(serverURL string) string { return serverURL },
			wantToken:      "glsa_test_config",
		},
		{
			name: "GRAFANA_TOKEN gives a token context",
			config: func(serverURL string) string {
				return `
contexts:
  on-prem:
    grafana:
      server: "` + serverURL + `"
current-context: on-prem
`
			},
			env:            map[string]string{"GRAFANA_TOKEN": "glsa_test_env"},
			wantAuthMethod: "token",
			wantBaseURL:    func(serverURL string) string { return serverURL },
			wantToken:      "glsa_test_env",
		},
		{
			name: "valid oauth token with stack-id 0 sends no discovery request",
			config: func(serverURL string) string {
				return oauthStack(serverURL, `      oauth-token: gat_test_valid
      oauth-refresh-token: gar_test_valid
      oauth-token-expires-at: "2099-01-01T00:00:00Z"
      oauth-refresh-expires-at: "2099-02-01T00:00:00Z"`)
			},
			wantAuthMethod: "oauth",
			wantBaseURL:    func(serverURL string) string { return serverURL + "/api/cli/v1/proxy" },
			wantToken:      "gat_test_valid",
			wantExpiresAt:  strptr("2099-01-01T00:00:00Z"),
		},
		{
			name: "oauth token near expiry is refreshed and the rotation is persisted",
			config: func(serverURL string) string {
				return oauthStack(serverURL, `      oauth-token: gat_test_old
      oauth-refresh-token: gar_test_old
      oauth-token-expires-at: "`+soon+`"
      oauth-refresh-expires-at: "2099-02-01T00:00:00Z"`)
			},
			wantAuthMethod: "oauth",
			wantBaseURL:    func(serverURL string) string { return serverURL + "/api/cli/v1/proxy" },
			wantToken:      "gat_test_refreshed",
			wantExpiresAt:  strptr("2099-01-01T00:00:00Z"),
			wantRefresh:    1,
			wantConfigHas:  "gar_test_rotated",
		},
		{
			name: "oauth token with no known expiry is printed without a refresh",
			config: func(serverURL string) string {
				return oauthStack(serverURL, `      oauth-token: gat_test_unknown
      oauth-refresh-token: gar_test_unknown`)
			},
			wantAuthMethod: "oauth",
			wantBaseURL:    func(serverURL string) string { return serverURL + "/api/cli/v1/proxy" },
			wantToken:      "gat_test_unknown",
		},
		{
			name: "oauth login with only a refresh token is refreshed first",
			config: func(serverURL string) string {
				return oauthStack(serverURL, `      oauth-refresh-token: gar_test_only
      oauth-refresh-expires-at: "2099-02-01T00:00:00Z"`)
			},
			wantAuthMethod: "oauth",
			wantBaseURL:    func(serverURL string) string { return serverURL + "/api/cli/v1/proxy" },
			wantToken:      "gat_test_refreshed",
			wantExpiresAt:  strptr("2099-01-01T00:00:00Z"),
			wantRefresh:    1,
			wantConfigHas:  "gar_test_rotated",
		},
		{
			name:           "positional context overrides the current context",
			config:         twoTokenContexts,
			args:           []string{"two"},
			wantAuthMethod: "token",
			wantBaseURL:    func(serverURL string) string { return serverURL },
			wantToken:      "glsa_test_two",
		},
		{
			name:           "--context selects the context",
			config:         twoTokenContexts,
			args:           []string{"--context", "two"},
			wantAuthMethod: "token",
			wantBaseURL:    func(serverURL string) string { return serverURL },
			wantToken:      "glsa_test_two",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fake, configPath := sandboxToken(t, tc.env, tc.config)

			stdout, _, err := runToken(t, append([]string{"--config", configPath}, tc.args...)...)

			require.NoError(t, err)
			obj := decodeOne(t, stdout)
			assert.Equal(t, tc.wantAuthMethod, obj["auth_method"])
			assert.Equal(t, tc.wantBaseURL(fake.server.URL), obj["base_url"])
			assert.Equal(t, tc.wantToken, obj["token"])
			if tc.wantExpiresAt == nil {
				assert.Contains(t, obj, "expires_at")
				assert.Nil(t, obj["expires_at"])
			} else {
				assert.Equal(t, *tc.wantExpiresAt, obj["expires_at"])
			}
			assert.Equal(t, tc.wantRefresh, fake.refreshCalls.Load())
			assert.Zero(t, fake.otherCalls.Load(), "the command must send no request other than a refresh")
			if tc.wantConfigHas != "" {
				raw, err := os.ReadFile(configPath)
				require.NoError(t, err)
				assert.Contains(t, string(raw), tc.wantConfigHas)
			}
		})
	}
}

func TestAuthTokenFails(t *testing.T) {
	past := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)

	tests := []struct {
		name   string
		config func(serverURL string) string
		args   []string
		env    map[string]string

		wantSummary string
		wantExit    int
	}{
		{
			name: "oauth token that needs a refresh without a refresh token fails",
			config: func(serverURL string) string {
				return oauthStack(serverURL, `      oauth-token: gat_test_expired
      oauth-token-expires-at: "`+past+`"`)
			},
			wantSummary: gcxerrors.SummaryAuthenticationFailed,
			wantExit:    gcxerrors.ExitAuthFailure,
		},
		{
			name: "oauth refresh with an unreachable proxy gives a network error",
			config: func(serverURL string) string {
				closed := httptest.NewServer(http.NotFoundHandler())
				closed.Close()
				return `
version: 1
stacks:
  prod:
    grafana:
      server: "` + serverURL + `"
      proxy-endpoint: "` + closed.URL + `"
      oauth-token: gat_test_expired
      oauth-refresh-token: gar_test_valid
      oauth-token-expires-at: "` + past + `"
      oauth-refresh-expires-at: "2099-02-01T00:00:00Z"
contexts:
  prod:
    stack: prod
current-context: prod
`
			},
			wantSummary: gcxerrors.SummaryNetworkError,
			wantExit:    gcxerrors.ExitGeneralError,
		},
		{
			name: "basic context fails without a request",
			config: func(serverURL string) string {
				return `
contexts:
  lab:
    grafana:
      server: "` + serverURL + `"
      user: admin
      password: test-password
current-context: lab
`
			},
			wantSummary: gcxerrors.SummaryAuthenticationFailed,
			wantExit:    gcxerrors.ExitAuthFailure,
		},
		{
			name: "mtls context fails without a request",
			config: func(serverURL string) string {
				return `
contexts:
  lab:
    grafana:
      server: "` + serverURL + `"
      auth-method: mtls
      tls:
        cert-file: /nonexistent/client.crt
        key-file: /nonexistent/client.key
current-context: lab
`
			},
			wantSummary: gcxerrors.SummaryAuthenticationFailed,
			wantExit:    gcxerrors.ExitAuthFailure,
		},
		{
			name: "oauth context with no server fails",
			config: func(serverURL string) string {
				return `
version: 1
stacks:
  prod:
    grafana:
      proxy-endpoint: "` + serverURL + `"
      oauth-token: gat_test_valid
      oauth-refresh-token: gar_test_valid
      oauth-token-expires-at: "2099-01-01T00:00:00Z"
contexts:
  prod:
    stack: prod
current-context: prod
`
			},
			wantSummary: gcxerrors.SummaryInvalidConfiguration,
			wantExit:    gcxerrors.ExitGeneralError,
		},
		{
			name: "GRAFANA_TOKEN with no server fails",
			config: func(string) string {
				return `
contexts:
  on-prem:
    grafana: {}
current-context: on-prem
`
			},
			env:         map[string]string{"GRAFANA_TOKEN": "glsa_test_env"},
			wantSummary: gcxerrors.SummaryInvalidConfiguration,
			wantExit:    gcxerrors.ExitGeneralError,
		},
		{
			name: "context that names an undefined stack fails as invalid configuration",
			config: func(string) string {
				return `
version: 1
contexts:
  typo:
    stack: nosuch
current-context: typo
`
			},
			wantSummary: gcxerrors.SummaryInvalidConfiguration,
			wantExit:    gcxerrors.ExitGeneralError,
		},
		{
			name: "token context whose server has no scheme fails",
			config: func(string) string {
				return `
contexts:
  on-prem:
    grafana:
      server: grafana.example.invalid
      token: glsa_test_config
current-context: on-prem
`
			},
			wantSummary: gcxerrors.SummaryInvalidConfiguration,
			wantExit:    gcxerrors.ExitGeneralError,
		},
		{
			name: "context with no authentication fails",
			config: func(serverURL string) string {
				return `
contexts:
  lab:
    grafana:
      server: "` + serverURL + `"
current-context: lab
`
			},
			wantSummary: gcxerrors.SummaryAuthenticationFailed,
			wantExit:    gcxerrors.ExitAuthFailure,
		},
		{
			name:        "positional context and --context together fail",
			config:      twoTokenContexts,
			args:        []string{"two", "--context", "one"},
			wantSummary: gcxerrors.SummaryInvalidCommandUsage,
			wantExit:    gcxerrors.ExitUsageError,
		},
		{
			name:        "-o yaml fails",
			config:      twoTokenContexts,
			args:        []string{"-o", "yaml"},
			wantSummary: gcxerrors.SummaryInvalidCommandUsage,
			wantExit:    gcxerrors.ExitUsageError,
		},
		{
			name:        "-o agents fails",
			config:      twoTokenContexts,
			args:        []string{"-o", "agents"},
			wantSummary: gcxerrors.SummaryInvalidCommandUsage,
			wantExit:    gcxerrors.ExitUsageError,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fake, configPath := sandboxToken(t, tc.env, tc.config)

			stdout, _, err := runToken(t, append([]string{"--config", configPath}, tc.args...)...)

			require.Error(t, err)
			detailed := fail.ErrorToDetailedError(err)
			require.NotNil(t, detailed, "error %v has no detailed form", err)
			assert.Equal(t, tc.wantSummary, detailed.Summary)
			exit := gcxerrors.ExitGeneralError
			if detailed.ExitCode != nil {
				exit = *detailed.ExitCode
			}
			assert.Equal(t, tc.wantExit, exit)
			assert.NotEmpty(t, detailed.Suggestions, "every failure gives a suggestion")
			assert.NotContains(t, stdout, "token")
			assert.Zero(t, fake.refreshCalls.Load())
			assert.Zero(t, fake.otherCalls.Load())
		})
	}
}

func sandboxToken(t *testing.T, env map[string]string, config func(serverURL string) string) (*grafanaFake, string) {
	t.Helper()
	testutils.SandboxConfigEnv(t)
	t.Setenv("GCX_KEYCHAIN", "off")
	t.Setenv("GCX_CONTEXT", "")
	for k, v := range env {
		t.Setenv(k, v)
	}
	fake := newGrafanaFake(t)
	return fake, writeConfig(t, config(fake.server.URL))
}

func twoTokenContexts(serverURL string) string {
	return `
contexts:
  one:
    grafana:
      server: "` + serverURL + `"
      token: glsa_test_one
  two:
    grafana:
      server: "` + serverURL + `"
      token: glsa_test_two
current-context: one
`
}

func TestAuthTokenHelpListsOnlyJSON(t *testing.T) {
	testutils.SandboxConfigEnv(t)
	token, _, err := auth.Command().Find([]string{"token"})
	require.NoError(t, err)
	flag := token.Flags().Lookup("output")
	require.NotNil(t, flag)
	assert.Contains(t, flag.Usage, "json")
	assert.NotContains(t, flag.Usage, "yaml")
	assert.NotContains(t, flag.Usage, "agents")
}

func TestAuthTokenAgentModeNeverSpills(t *testing.T) {
	testutils.SandboxConfigEnv(t)
	testutils.SetAgentMode(t, true)
	t.Setenv("GCX_KEYCHAIN", "off")
	t.Setenv("GCX_CONTEXT", "")
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("GCX_AGENT_SPILL_BYTES", "1")
	fake := newGrafanaFake(t)
	configPath := writeConfig(t, twoTokenContexts(fake.server.URL))

	stdout, _, err := runToken(t, "--config", configPath)

	require.NoError(t, err)
	obj := decodeOne(t, stdout)
	assert.Equal(t, "glsa_test_one", obj["token"])
	spills, err := filepath.Glob(filepath.Join(tmp, "gcx-results-*"))
	require.NoError(t, err)
	assert.Empty(t, spills)
}

func TestAuthTokenRefreshUsesContextTLS(t *testing.T) {
	testutils.SandboxConfigEnv(t)
	t.Setenv("GCX_KEYCHAIN", "off")
	var refreshCalls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/cli/v1/auth/refresh" {
			http.NotFound(w, r)
			return
		}
		refreshCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"token":              "gat_test_tls",
				"expires_at":         "2099-01-01T00:00:00Z",
				"refresh_token":      "gar_test_tls",
				"refresh_expires_at": "2099-02-01T00:00:00Z",
			},
		})
	}))
	defer server.Close()
	configPath := writeConfig(t, oauthStack(server.URL, `      oauth-token: gat_test_old
      oauth-refresh-token: gar_test_old
      oauth-token-expires-at: "2020-01-01T00:00:00Z"
      oauth-refresh-expires-at: "2099-02-01T00:00:00Z"
      tls:
        insecure-skip-verify: true`))

	stdout, _, err := runToken(t, "--config", configPath)

	require.NoError(t, err)
	assert.Equal(t, "gat_test_tls", decodeOne(t, stdout)["token"])
	assert.Equal(t, int32(1), refreshCalls.Load())
}

func TestAuthTokenHintTellsAgentsToPipeTheToken(t *testing.T) {
	token, _, err := auth.Command().Find([]string{"token"})
	require.NoError(t, err)
	assert.Contains(t, token.Annotations[agent.AnnotationLLMHint], "pipe stdout")
}

func TestAuthTokenWarnsOnlyWhenStdoutIsATerminal(t *testing.T) {
	for _, piped := range []bool{false, true} {
		t.Run(fmt.Sprintf("piped=%v", piped), func(t *testing.T) {
			testutils.SandboxConfigEnv(t)
			t.Setenv("GCX_KEYCHAIN", "off")
			t.Setenv("GCX_CONTEXT", "")
			terminal.SetPiped(piped)
			t.Cleanup(terminal.ResetForTesting)
			fake := newGrafanaFake(t)
			configPath := writeConfig(t, twoTokenContexts(fake.server.URL))

			stdout, stderr, err := runToken(t, "--config", configPath)

			require.NoError(t, err)
			assert.Equal(t, "glsa_test_one", decodeOne(t, stdout)["token"])
			assert.Equal(t, !piped, strings.Contains(stderr, "printing a token to the terminal"), "stderr:\n%s", stderr)
		})
	}
}
