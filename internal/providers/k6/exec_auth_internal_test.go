package k6

import (
	"context"
	"testing"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/providers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cloudTrackingLoader records whether the Cloud config was resolved.
type cloudTrackingLoader struct {
	*mockLoader

	resolved bool
}

func (l *cloudTrackingLoader) LoadDirectProviderSnapshot(ctx context.Context, policy providers.DirectProviderPolicy) (providers.DirectProviderSnapshot, error) {
	snapshot, err := l.mockLoader.LoadDirectProviderSnapshot(ctx, policy)
	resolve := snapshot.ResolveCloudConfig
	snapshot.ResolveCloudConfig = func(ctx context.Context) (providers.CloudRESTConfig, error) {
		l.resolved = true
		return resolve(ctx)
	}
	return snapshot, err
}

func TestAuthenticatedClient_ExecAuthFailsBeforeCloudConfigOrCache(t *testing.T) {
	restCfg, err := config.NewNamespacedRESTConfig(t.Context(), config.Context{Name: "exec", Grafana: &config.GrafanaConfig{
		Server:     "https://stack.example",
		StackID:    123,
		AuthMethod: "exec",
		Exec:       &config.ExecConfig{Command: "gcx-test-helper"},
	}})
	require.NoError(t, err)
	require.NotNil(t, restCfg.ExecProvider)

	loader := &cloudTrackingLoader{mockLoader: &mockLoader{
		grafanaCfg:  restCfg,
		providerCfg: map[string]string{"api-domain": "https://api.k6.invalid"},
	}}

	client, namespace, err := authenticatedClient(t.Context(), loader)
	require.ErrorContains(t, err, `auth-method "exec" is not supported by direct api.k6.io authentication`)
	assert.Nil(t, client)
	assert.Empty(t, namespace)
	assert.False(t, loader.resolved, "Cloud config must not be resolved for exec auth")
	assert.Empty(t, loader.saved, "no k6 cache entry may be touched")
}
