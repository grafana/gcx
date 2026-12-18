package login

import (
	"testing"

	"github.com/grafana/gcx/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMergeGrafanaAuthClearsStaleExecOnReLogin(t *testing.T) {
	cfg := config.Config{}
	cfg.SetStack("prod", config.StackConfig{
		Grafana: &config.GrafanaConfig{
			Server:     "https://prod.example.invalid",
			OrgID:      1,
			AuthMethod: "exec",
			Exec:       &config.ExecConfig{Command: "gcx-test-helper"},
		},
	})
	cfg.SetContext("prod", true, config.Context{})
	existing := cfg.Contexts["prod"]

	err := mergeGrafanaAuthIntoStack(&cfg, existing, &config.GrafanaConfig{
		Server:     "https://prod.example.invalid",
		APIToken:   "fresh-token",
		AuthMethod: "token",
	}, 0, "")
	require.NoError(t, err)

	grafana := cfg.Stacks["prod"].Grafana
	assert.Nil(t, grafana.Exec, "switching auth methods must not leave a stale exec command behind")
	assert.Equal(t, "token", grafana.AuthMethod)
	assert.Equal(t, "fresh-token", grafana.APIToken)
}
