package assistant_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveAssistantClientOptionsAcceptsExec(t *testing.T) {
	opts, err := resolveAssistantOptions(t, `
      auth-method: exec
      exec:
        command: gcx-test-helper
        interactive-mode: Never
      token: stale-service-account-token
      proxy-endpoint: https://assistant.example.invalid
      oauth-refresh-token: stale-refresh-token`)
	require.NoError(t, err)
	assert.Empty(t, opts.Token, "the exec transport supplies the bearer token")
	assert.Empty(t, opts.APIEndpoint, "exec uses the Grafana plugin proxy")
	assert.Equal(t, "https://example.grafana.net", opts.GrafanaURL)
	assert.Nil(t, opts.TokenRefresher)
	assert.NotNil(t, opts.HTTPClient)
}

func TestResolveAssistantClientOptionsExecRequiresCommand(t *testing.T) {
	_, err := resolveAssistantOptions(t, `
      auth-method: exec`)
	require.ErrorContains(t, err, "exec.command")
}
