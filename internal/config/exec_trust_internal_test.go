package config

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const execStackYAMLv1 = `version: 1
stacks:
  default:
    grafana:
      server: https://grafana.example.invalid
      org-id: 1
      auth-method: exec
      exec:
        command: gcx-test-helper
        args: [token]
contexts:
  default:
    stack: default
current-context: default
`

const execStackYAMLv0 = `contexts:
  default:
    grafana:
      server: https://grafana.example.invalid
      org-id: 1
      auth-method: exec
      exec:
        command: gcx-test-helper
current-context: default
`

func writeExecConfig(t *testing.T, name, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
	return path
}

func TestLocalConfigCannotConfigureExecCredentialCommands(t *testing.T) {
	cases := map[string]string{
		"v1":                             execStackYAMLv1,
		"v0":                             execStackYAMLv0,
		"auth-method without exec block": "version: 1\nstacks:\n  default:\n    grafana:\n      server: https://g.invalid\n      auth-method: EXEC\ncontexts:\n  default:\n    stack: default\ncurrent-context: default\n",
	}
	for name, yaml := range cases {
		t.Run(name, func(t *testing.T) {
			useBoundTestStore(t, newBoundTestStore())
			path := writeExecConfig(t, LocalConfigFileName, yaml)

			ctx := ContextWithConfigSource(context.Background(), ConfigSource{Path: path, Type: "local"})
			_, err := Load(ctx, ExplicitConfigFile(path))
			require.ErrorContains(t, err, "cannot configure exec credential commands")
			require.ErrorContains(t, err, "--config")
		})
	}

	t.Run("explicit --config authorizes the file", func(t *testing.T) {
		useBoundTestStore(t, newBoundTestStore())
		path := writeExecConfig(t, LocalConfigFileName, execStackYAMLv1)
		cfg, err := Load(context.Background(), ExplicitConfigFile(path))
		require.NoError(t, err)
		require.NotNil(t, cfg.Stacks["default"].Grafana.Exec)
	})
}

func loadExecWithEnv(t *testing.T) Config {
	t.Helper()
	useBoundTestStore(t, newBoundTestStore())
	path := writeExecConfig(t, "config.yaml", execStackYAMLv1)
	cfg, err := Load(context.Background(), ExplicitConfigFile(path), func(cfg *Config) error {
		return ParseEnvIntoContext(cfg.Contexts["default"])
	})
	require.NoError(t, err)
	return cfg
}

func TestExecDestinationBinding(t *testing.T) {
	t.Run("unchanged destination keeps exec", func(t *testing.T) {
		cfg := loadExecWithEnv(t)
		rest, err := cfg.Contexts["default"].ToRESTConfig(context.Background())
		require.NoError(t, err)
		require.NotNil(t, rest.ExecProvider)
	})

	t.Run("GRAFANA_SERVER override withholds exec", func(t *testing.T) {
		t.Setenv("GRAFANA_SERVER", "https://other.example.invalid")
		cfg := loadExecWithEnv(t)
		assert.Nil(t, cfg.Contexts["default"].Grafana.Exec)
		assert.NotNil(t, cfg.Stacks["default"].Grafana.Exec, "runtime rejection must not mutate the persisted stack")
		_, err := cfg.Contexts["default"].ToRESTConfig(context.Background())
		var rejected CredentialRejectedError
		require.ErrorAs(t, err, &rejected)
		assert.Contains(t, rejected.Error(), "destination changed")
	})

	t.Run("GRAFANA_TLS_CA_FILE override withholds exec", func(t *testing.T) {
		ca := filepath.Join(t.TempDir(), "ca.pem")
		require.NoError(t, os.WriteFile(ca, []byte("test CA"), 0o600))
		t.Setenv("GRAFANA_TLS_CA_FILE", ca)
		cfg := loadExecWithEnv(t)
		assert.Nil(t, cfg.Contexts["default"].Grafana.Exec)
		_, err := cfg.Contexts["default"].ToRESTConfig(context.Background())
		var rejected CredentialRejectedError
		require.ErrorAs(t, err, &rejected)
	})

	t.Run("GRAFANA_SERVER with GRAFANA_TOKEN authenticates with the token", func(t *testing.T) {
		t.Setenv("GRAFANA_SERVER", "https://other.example.invalid")
		t.Setenv("GRAFANA_TOKEN", "runtime-token")
		cfg := loadExecWithEnv(t)
		rest, err := cfg.Contexts["default"].ToRESTConfig(context.Background())
		require.NoError(t, err)
		assert.Nil(t, rest.ExecProvider)
		assert.Equal(t, "runtime-token", rest.BearerToken)
		assert.Equal(t, "https://other.example.invalid", rest.Host)
	})
}

func TestPrepareSecretPathMutationClearsExecOnDestinationChange(t *testing.T) {
	load := func(t *testing.T) *Config {
		t.Helper()
		useBoundTestStore(t, newBoundTestStore())
		path := writeExecConfig(t, "config.yaml", execStackYAMLv1)
		cfg, err := Load(context.Background(), ExplicitConfigFile(path))
		require.NoError(t, err)
		return &cfg
	}

	t.Run("server change", func(t *testing.T) {
		cfg := load(t)
		done := cfg.PrepareSecretPathMutation("stacks.default.grafana.server")
		cfg.Stacks["default"].Grafana.Server = "https://elsewhere.example.invalid"
		require.NoError(t, done())
		assert.Nil(t, cfg.Stacks["default"].Grafana.Exec)
	})

	t.Run("TLS change", func(t *testing.T) {
		cfg := load(t)
		done := cfg.PrepareSecretPathMutation("stacks.default.grafana.tls.insecure-skip-verify")
		cfg.Stacks["default"].Grafana.TLS = &TLS{Insecure: true}
		require.NoError(t, done())
		assert.Nil(t, cfg.Stacks["default"].Grafana.Exec)
	})

	t.Run("normalization-equivalent server keeps exec", func(t *testing.T) {
		cfg := load(t)
		done := cfg.PrepareSecretPathMutation("stacks.default.grafana.server")
		cfg.Stacks["default"].Grafana.Server = "https://GRAFANA.example.invalid/"
		require.NoError(t, done())
		assert.NotNil(t, cfg.Stacks["default"].Grafana.Exec)
	})
}

func TestExecStackIsNotInKeychainInventory(t *testing.T) {
	for _, field := range stackSecretFields {
		assert.NotEqual(t, "exec", string(field))
	}
}

func TestCloneRuntimeAndLegacyGrafanaDeepCopyExec(t *testing.T) {
	src := &GrafanaConfig{Exec: &ExecConfig{
		Command: "helper",
		Args:    []string{"a"},
		Env:     []ExecEnvVar{{Name: "N", Value: "v"}},
	}}
	for name, clone := range map[string]func(*GrafanaConfig) *GrafanaConfig{
		"runtime": cloneRuntimeGrafana,
		"legacy":  cloneLegacyGrafana,
	} {
		t.Run(name, func(t *testing.T) {
			got := clone(src)
			require.NotNil(t, got.Exec)
			require.NotSame(t, src.Exec, got.Exec)
			got.Exec.Args[0] = "mutated"
			got.Exec.Env[0].Value = "mutated"
			assert.Equal(t, "a", src.Exec.Args[0])
			assert.Equal(t, "v", src.Exec.Env[0].Value)
		})
	}
}
