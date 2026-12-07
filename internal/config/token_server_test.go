package config_test

import (
	"context"
	"errors"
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
		require.True(t, errors.As(err, &tokenErr))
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
		require.True(t, errors.As(err, &tokenErr))
		assert.Contains(t, err.Error(), "GRAFANA_SERVER")
		assert.NotContains(t, err.Error(), secretToken)
	})
}
