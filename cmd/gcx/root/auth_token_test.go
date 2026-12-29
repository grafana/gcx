package root_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAuthTokenAgentModeProtocol(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the gcx binary")
	}
	config := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(config, []byte(`
contexts:
  on-prem:
    grafana:
      server: https://grafana.invalid
      token: glsa_test_root
  lab:
    grafana:
      server: https://grafana.invalid
      user: admin
      password: test-password
current-context: on-prem
`), 0o600))

	t.Run("token context prints one object", func(t *testing.T) {
		stdout, code := runGcx(t, "auth", "token", "on-prem", "--config", config)

		require.Equal(t, 0, code, "stdout:\n%s", stdout)
		document, ok := assertOneJSONValue(t, stdout).(map[string]any)
		require.True(t, ok)
		assert.Equal(t, map[string]any{
			"auth_method": "token",
			"base_url":    "https://grafana.invalid",
			"token":       "glsa_test_root",
			"expires_at":  nil,
		}, document)
	})

	t.Run("basic context prints one gcx.error", func(t *testing.T) {
		stdout, code := runGcx(t, "auth", "token", "lab", "--config", config)

		require.Equal(t, 3, code, "stdout:\n%s", stdout)
		document, ok := assertOneJSONValue(t, stdout).(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "gcx.error", document["type"])
		failure, ok := document["error"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "Authentication failed", failure["summary"])
		assert.EqualValues(t, 3, failure["exitCode"])
		assert.NotEmpty(t, failure["suggestions"])
		assert.NotContains(t, stdout, "test-password")
	})
}
