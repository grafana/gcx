package config_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/grafana/gcx/cmd/gcx/config"
	"github.com/grafana/gcx/cmd/gcx/fail"
	internalconfig "github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConfigSetRejectsTokenAsServer(t *testing.T) {
	const secretToken = "glsa_super_secret_token_value"
	cfgPath := filepath.Join(t.TempDir(), "gcx.yaml")
	initial := "version: 1\ncurrent-context: dev\nstacks:\n  dev:\n    grafana:\n      server: https://dev.example.invalid\ncontexts:\n  dev:\n    stack: dev\n"
	require.NoError(t, os.WriteFile(cfgPath, []byte(initial), 0o600))

	cmd := config.Command()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"set", "--config", cfgPath, "stacks.dev.grafana.server", secretToken})

	err := cmd.Execute()
	require.Error(t, err)

	var tokenErr internalconfig.TokenAsServerError
	require.True(t, errors.As(err, &tokenErr))

	detailed := fail.ErrorToDetailedError(err)
	require.NotNil(t, detailed)
	require.NotNil(t, detailed.ExitCode)
	assert.Equal(t, gcxerrors.ExitUsageError, *detailed.ExitCode)
	assert.NotContains(t, detailed.Details, secretToken)
	assert.NotContains(t, err.Error(), secretToken)

	after, readErr := os.ReadFile(cfgPath)
	require.NoError(t, readErr)
	assert.Equal(t, initial, string(after))
}

func TestConfigViewAndListContextsMaskTokenServer(t *testing.T) {
	const secretToken = "glsa_mask_this_token_in_output"
	cfgPath := filepath.Join(t.TempDir(), "gcx.yaml")
	cfgYAML := "version: 1\ncurrent-context: dev\nstacks:\n  dev:\n    grafana:\n      server: " + secretToken + "\ncontexts:\n  dev:\n    stack: dev\n"
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfgYAML), 0o600))

	t.Run("config view", func(t *testing.T) {
		cmd := config.Command()
		var stdout bytes.Buffer
		cmd.SetOut(&stdout)
		cmd.SetArgs([]string{"view", "--config", cfgPath})

		require.NoError(t, cmd.Execute())
		assert.NotContains(t, stdout.String(), secretToken)
		assert.Contains(t, stdout.String(), "<token hidden>")
	})

	t.Run("config list-contexts", func(t *testing.T) {
		cmd := config.Command()
		var stdout bytes.Buffer
		cmd.SetOut(&stdout)
		cmd.SetArgs([]string{"list-contexts", "--config", cfgPath})

		require.NoError(t, cmd.Execute())
		assert.NotContains(t, stdout.String(), secretToken)
		assert.Contains(t, stdout.String(), "<token hidden>")
	})
}
