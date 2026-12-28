package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const argumentProcessHelper = "GCX_TEST_ARGUMENT_PROCESS"

func TestArgumentErrorsOmitRawValues(t *testing.T) {
	const sentinel = "sentinel-secret-value"
	tests := []struct {
		name string
		args []string
		want string
		omit string
		code int
	}{
		{"header", []string{"api", "/api/health", "-H", "X-First: example", "-H", "Authorization Bearer " + sentinel, "-H", "X-Last: example"}, "invalid header 2 of 3: expected Key: value", sentinel, gcxerrors.ExitGeneralError},
		{"unknown shorthand", []string{"login", "-Xhttps://u:p@host"}, "unknown shorthand flag: 'X'", "u:p", gcxerrors.ExitUsageError},
		{"bad flag syntax", []string{"login", "--=" + sentinel}, "bad flag syntax: expected --name", sentinel, gcxerrors.ExitUsageError},
		{"invalid flag value", []string{"login", "--no-color=" + sentinel}, "invalid value for --no-color: expected bool", sentinel, gcxerrors.ExitUsageError},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range []string{"false", "true"} {
				t.Run("agent="+mode, func(t *testing.T) {
					stdout, stderr, err := runArgumentProcess(t, "http://127.0.0.1:1", append([]string{"--agent=" + mode}, tc.args...)...)
					var exitErr *exec.ExitError
					require.ErrorAs(t, err, &exitErr)
					assert.Equal(t, tc.code, exitErr.ExitCode(), "stdout=%q stderr=%q", stdout, stderr)
					assert.NotContains(t, stdout, tc.omit)
					assert.NotContains(t, stderr, tc.omit)
					if mode == "true" {
						assert.Empty(t, stderr)
						var doc struct {
							Type  string `json:"type"`
							Error struct {
								Details string `json:"details"`
							} `json:"error"`
						}
						require.NoError(t, json.Unmarshal([]byte(stdout), &doc))
						assert.Equal(t, "gcx.error", doc.Type)
						assert.Contains(t, doc.Error.Details, tc.want)
					} else {
						assert.Empty(t, stdout)
						assert.Contains(t, stderr, tc.want)
					}
				})
			}
		})
	}
}

func runArgumentProcess(t *testing.T, server string, args ...string) (string, string, error) {
	t.Helper()
	home := t.TempDir()
	path := filepath.Join(home, "gcx.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`version: 1
stacks:
  local:
    grafana:
      server: `+server+`
      stack-id: 123
      auth-method: token
contexts:
  local:
    stack: local
current-context: local
`), 0o600))

	cmd := exec.CommandContext(t.Context(), os.Args[0], append([]string{"-test.run=^TestArgumentProcessHelper$", "--", "--config", path}, args...)...) //nolint:gosec // Re-exec the current test binary with test inputs.
	cmd.Dir = home
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "GRAFANA_") && !strings.HasPrefix(entry, "GCX_") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, argumentProcessHelper+"=1", "NO_COLOR=1", "GRAFANA_TOKEN=test-token",
		"GCX_TELEMETRY=disabled", "GCX_NO_UPDATE_NOTIFIER=1", "HOME="+home, "USERPROFILE="+home,
		"XDG_CONFIG_HOME="+home, "XDG_CONFIG_DIRS="+home, "XDG_CACHE_HOME="+home, "XDG_STATE_HOME="+home)
	var out, diag bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &diag
	err := cmd.Run()
	return out.String(), diag.String(), err
}

func TestArgumentProcessHelper(_ *testing.T) {
	if os.Getenv(argumentProcessHelper) == "1" {
		os.Args = append([]string{"gcx"}, os.Args[3:]...)
		main()
	}
}
