package config_test

import (
	"testing"

	"github.com/grafana/gcx/internal/config"
	"github.com/stretchr/testify/require"
)

func TestSetValueExecEnvReturnsErrorInsteadOfPanicking(t *testing.T) {
	cfg := config.Config{Stacks: map[string]*config.StackConfig{
		"prod": {Grafana: &config.GrafanaConfig{Exec: &config.ExecConfig{Command: "helper"}}},
	}}

	require.NotPanics(t, func() {
		err := config.SetValue(&cfg, "stacks.prod.grafana.exec.env", "A=b")
		require.ErrorContains(t, err, "edit the config file directly")
	})
	require.NotPanics(t, func() {
		_ = config.UnsetValue(&cfg, "stacks.prod.grafana.exec.env")
	})

	// Scalar and string-list exec fields remain editable.
	require.NoError(t, config.SetValue(&cfg, "stacks.prod.grafana.exec.command", "other"))
	require.NoError(t, config.SetValue(&cfg, "stacks.prod.grafana.exec.args", "a,b"))
	require.Equal(t, "other", cfg.Stacks["prod"].Grafana.Exec.Command)
	require.Equal(t, []string{"a", "b"}, cfg.Stacks["prod"].Grafana.Exec.Args)
}
