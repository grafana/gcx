package config_test

import (
	"testing"

	"github.com/grafana/gcx/internal/config"
	"github.com/stretchr/testify/require"
)

func TestMergeConfigs_V1StackReplacementPreservesExec(t *testing.T) {
	exec := &config.ExecConfig{
		Command: "helper",
		Args:    []string{"token"},
		Env:     []config.ExecEnvVar{{Name: "A", Value: "b"}},
	}
	base := config.Config{Stacks: map[string]*config.StackConfig{
		"prod": {Grafana: &config.GrafanaConfig{Server: "https://base.example.invalid", APIToken: "stale"}},
	}}
	over := config.Config{Stacks: map[string]*config.StackConfig{
		"prod": {Grafana: &config.GrafanaConfig{Server: "https://prod.example.invalid", AuthMethod: "exec", Exec: exec}},
	}}

	merged := config.MergeConfigs(base, over)

	grafana := merged.Stacks["prod"].Grafana
	require.Equal(t, "exec", grafana.AuthMethod)
	require.Equal(t, exec, grafana.Exec)
	require.Empty(t, grafana.APIToken, "v1 stacks are replaced atomically, never field-merged")
}
