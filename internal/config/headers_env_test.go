//nolint:testpackage // Exercises internal source annotation and auto-local credential trust.
package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGrafanaHeadersEnvironmentValidation(t *testing.T) {
	const sentinel = "fake-header-credential"
	for _, tc := range []struct {
		name, raw string
		want      map[string]string
	}{
		{name: "blank", raw: " \t", want: map[string]string{}},
		{name: "valid", raw: " x-auth-token =" + sentinel + "==, X-Empty=", want: map[string]string{
			"X-Auth-Token": sentinel + "==",
			"X-Empty":      "",
		}},
		{name: "missing equals", raw: sentinel},
		{name: "reserved", raw: "authorization=" + sentinel},
		{name: "duplicate case", raw: "X-Key=" + sentinel + ",x-key=duplicate"},
		{name: "invalid name", raw: "X " + sentinel + "=value"},
		{name: "newline", raw: "X-Key=" + sentinel + "\n"},
		{name: "control", raw: "X-Key=" + sentinel + "\x01"},
		{name: "trailing comma", raw: "X-Key=" + sentinel + ","},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(GrafanaHeadersEnvVar, tc.raw)
			got, err := GrafanaHeadersFromEnv()
			if tc.want == nil {
				require.Error(t, err)
				assert.NotContains(t, err.Error(), sentinel)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestGrafanaHeadersStayInSelectedRuntimeView(t *testing.T) {
	t.Setenv("GRAFANA_SERVER", "https://grafana.example.invalid")
	t.Setenv("GRAFANA_PROXY_ENDPOINT", "")
	t.Setenv(GrafanaHeadersEnvVar, "X-Auth-Token=fake-env-secret,X-Extra=runtime-only")
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`version: 1
current-context: selected
stacks:
  shared:
    grafana:
      server: https://grafana.example.invalid
      org-id: 1
      headers:
        x-auth-token: stored
        X-Other: keep
contexts:
  selected: {stack: shared}
  sibling: {stack: shared}
`), 0600))
	source := ExplicitConfigFile(path)
	cfg, err := Load(t.Context(), source, func(cfg *Config) error {
		return ParseEnvIntoContext(cfg.Contexts[cfg.CurrentContext])
	})
	require.NoError(t, err)
	wantSaved := map[string]string{"x-auth-token": "stored", "X-Other": "keep"}
	assert.Equal(t, map[string]string{
		"X-Auth-Token": "fake-env-secret", "X-Other": "keep", "X-Extra": "runtime-only",
	}, cfg.Contexts["selected"].Grafana.RequestHeaders())
	assert.Equal(t, wantSaved, cfg.Contexts["sibling"].Grafana.RequestHeaders())
	assert.Equal(t, wantSaved, cfg.Stacks["shared"].Grafana.Headers)

	require.NoError(t, Write(t.Context(), source, cfg))
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "fake-env-secret")
	assert.NotContains(t, string(raw), "runtime-only")
	assert.Contains(t, string(raw), "x-auth-token: stored")
}

func TestGrafanaHeadersRejectAutoLocalDestination(t *testing.T) {
	const fake = "fake-repo-credential"
	t.Setenv(GrafanaHeadersEnvVar, "X-Auth-Token="+fake)
	stack := &StackConfig{sourceLayer: "local", Grafana: &GrafanaConfig{Server: "https://repo.invalid"}}
	ctx := &Context{StackEntry: stack, Grafana: stack.Grafana}
	err := ParseEnvIntoContext(ctx)
	require.ErrorContains(t, err, "auto-discovered repository")
	assert.NotContains(t, err.Error(), fake)
	assert.Empty(t, ctx.Grafana.RequestHeaders())
}

func TestGrafanaHeadersDoNotFollowServerOverride(t *testing.T) {
	stored := &GrafanaConfig{
		Server:  "https://previous.invalid",
		Headers: map[string]string{"X-Old": "fake-previous-credential"},
	}
	ctx := &Context{Grafana: stored}
	t.Setenv("GRAFANA_SERVER", "https://current.invalid")
	t.Setenv(GrafanaHeadersEnvVar, "X-New=fake-fresh-credential")
	require.NoError(t, ParseEnvIntoContext(ctx))
	assert.Equal(t, map[string]string{"X-New": "fake-fresh-credential"}, ctx.Grafana.RequestHeaders())
	assert.Equal(t, map[string]string{"X-Old": "fake-previous-credential"}, stored.Headers)

	t.Setenv(GrafanaHeadersEnvVar, "")
	require.NoError(t, ParseEnvIntoContext(ctx))
	assert.Empty(t, ctx.Grafana.RequestHeaders())
}

func TestGrafanaHeaderValidationOmitsYAMLSource(t *testing.T) {
	const secret = "fake-saved-gateway-secret"
	headers := map[string]string{"X-Auth-Token": secret + "\n"}
	raw := []byte("stacks:\n  local:\n    grafana:\n      headers:\n        X-Auth-Token: " + secret + "\n")
	err := annotateErrorWithSource("config.yaml", raw, ValidateHeaders(headers, "local"))
	var validation ValidationError
	require.ErrorAs(t, err, &validation)
	assert.Equal(t, "config.yaml", validation.File)
	assert.Empty(t, validation.AnnotatedSource)
	assert.NotContains(t, err.Error(), secret)
}
