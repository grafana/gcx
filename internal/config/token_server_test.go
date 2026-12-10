package config_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/grafana/gcx/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLooksLikeTokenAndDisplayServer(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		server string
		want   bool
	}{
		{name: "service account token", server: "glsa_secret_12345", want: true},
		{name: "cloud access policy token", server: "glc_secret_12345", want: true},
		{name: "legacy api key", server: "eyJrIjoiabcdef", want: true},
		{name: "quoted bearer token", server: `"Bearer glsa_secret_12345"`, want: true},
		{name: "https prefixed token", server: "https://glsa_secret_12345", want: true},
		{name: "valid grafana url", server: "https://my-stack.grafana.net", want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, config.LooksLikeToken(tc.server))
			if tc.want {
				assert.Equal(t, "<token hidden>", config.DisplayServer(tc.server))
			} else {
				assert.Equal(t, tc.server, config.DisplayServer(tc.server))
			}
		})
	}
}

func TestContextValidateRejectsTokenAsServerWithoutLeaking(t *testing.T) {
	const secretToken = "glsa_never_print_or_resolve_this_token"

	t.Run("saved server token", func(t *testing.T) {
		t.Setenv("GRAFANA_SERVER", "")
		cfgCtx := &config.Context{
			Name: "dev",
			Grafana: &config.GrafanaConfig{
				Server:   secretToken,
				APIToken: "some-token",
			},
		}
		err := cfgCtx.Validate(context.Background())
		require.Error(t, err)
		var tokenErr config.TokenAsServerError
		require.ErrorAs(t, err, &tokenErr)
		assert.NotContains(t, err.Error(), secretToken)
	})

	t.Run("GRAFANA_SERVER token", func(t *testing.T) {
		t.Setenv("GRAFANA_SERVER", secretToken)
		cfgCtx := &config.Context{
			Name: "dev",
			Grafana: &config.GrafanaConfig{
				Server:   secretToken,
				APIToken: "some-token",
			},
		}
		err := cfgCtx.Validate(context.Background())
		require.Error(t, err)
		var tokenErr config.TokenAsServerError
		require.ErrorAs(t, err, &tokenErr)
		assert.Contains(t, err.Error(), "GRAFANA_SERVER")
		assert.NotContains(t, err.Error(), secretToken)
	})
}

func TestLoadAndToRESTConfigRejectsTokenAsServerWithoutLeaking(t *testing.T) {
	const secretToken = "Bearer glsa_never_resolve_via_rest_config"

	t.Run("saved server token via Load and ToRESTConfig", func(t *testing.T) {
		t.Setenv("GRAFANA_SERVER", "")
		cfgPath := filepath.Join(t.TempDir(), "gcx.yaml")
		cfgYAML := "version: 1\ncurrent-context: dev\nstacks:\n  dev:\n    grafana:\n      server: " + secretToken + "\ncontexts:\n  dev:\n    stack: dev\n"
		require.NoError(t, os.WriteFile(cfgPath, []byte(cfgYAML), 0o600))

		loaded, err := config.Load(context.Background(), config.ExplicitConfigFile(cfgPath))
		require.NoError(t, err)

		_, err = loaded.GetCurrentContext().ToRESTConfig(context.Background())
		require.Error(t, err)
		var tokenErr config.TokenAsServerError
		require.ErrorAs(t, err, &tokenErr)
		assert.Contains(t, err.Error(), "configured server")
		assert.NotContains(t, err.Error(), secretToken)
	})

	t.Run("GRAFANA_SERVER override via ToRESTConfig", func(t *testing.T) {
		t.Setenv("GRAFANA_SERVER", secretToken)
		cfgCtx := &config.Context{
			Name: "dev",
			Grafana: &config.GrafanaConfig{
				Server:   secretToken,
				APIToken: "some-token",
			},
		}
		_, err := cfgCtx.ToRESTConfig(context.Background())
		require.Error(t, err)
		var tokenErr config.TokenAsServerError
		require.ErrorAs(t, err, &tokenErr)
		assert.Contains(t, err.Error(), "GRAFANA_SERVER")
		assert.NotContains(t, err.Error(), secretToken)
	})
}
