package loki //nolint:testpackage // white-box: exercises the unexported guard target resolution directly

import (
	"testing"

	"github.com/grafana/gcx/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveGuardTarget_ExecUsesPluginProxyRoute(t *testing.T) {
	SetPolicyURLOverride(t, "")
	execCtx := &config.Context{Grafana: &config.GrafanaConfig{
		Server:     "https://mystack.grafana.net/",
		AuthMethod: "exec",
		Exec:       &config.ExecConfig{Command: "gcx-test-helper"},
	}}

	src, ok := resolveGuardTarget(execCtx, config.NamespacedRESTConfig{})
	require.True(t, ok)
	assert.Equal(t, "https://mystack.grafana.net"+policyPathPlugin, src.url)
}
