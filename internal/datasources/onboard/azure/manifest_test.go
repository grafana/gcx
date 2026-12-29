package azure

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	dsclient "github.com/grafana/gcx/internal/datasources"
)

func TestBuildManifests(t *testing.T) {
	discovery := &Discovery{
		SubscriptionID:         "sub-uuid",
		AzureMonitorAvailable:  true,
		LogAnalyticsAvailable:  true,
	}

	cred, err := ParseServicePrincipalCredential([]byte(`{
		"tenantId": "tenant-uuid",
		"clientId": "client-uuid",
		"clientSecret": "secret",
		"subscriptionId": "sub-uuid",
		"type": "servicePrincipal"
	}`))
	require.NoError(t, err)

	plan := BuildManifests(discovery, cred, nil, nil)

	require.Len(t, plan.Steps, 2)
	
	// Check Monitor step
	assert.Equal(t, ActionCreate, plan.Steps[0].Action)
	assert.Equal(t, "Azure Monitor", plan.Steps[0].Name)
	require.NotNil(t, plan.Steps[0].Manifest)
	assert.Equal(t, azureMonitorDatasourceType, plan.Steps[0].Manifest.Spec.Type)

	// Check Logs step
	assert.Equal(t, ActionCreate, plan.Steps[1].Action)
	assert.Equal(t, "Azure Logs", plan.Steps[1].Name)
	require.NotNil(t, plan.Steps[1].Manifest)
	assert.Equal(t, logAnalyticsDatasourceType, plan.Steps[1].Manifest.Spec.Type)
}

func TestBuildManifestsOnlyMonitor(t *testing.T) {
	discovery := &Discovery{
		SubscriptionID:         "sub-uuid",
		AzureMonitorAvailable:  true,
		LogAnalyticsAvailable:  false,
	}

	cred, err := ParseServicePrincipalCredential([]byte(`{
		"tenantId": "tenant-uuid",
		"clientId": "client-uuid",
		"clientSecret": "secret",
		"subscriptionId": "sub-uuid",
		"type": "servicePrincipal"
	}`))
	require.NoError(t, err)

	plan := BuildManifests(discovery, cred, nil, nil)
	require.Len(t, plan.Steps, 1)
	assert.Equal(t, "Azure Monitor", plan.Steps[0].Name)
}

func TestBuildManifestsNone(t *testing.T) {
	discovery := &Discovery{
		SubscriptionID:         "sub-uuid",
		AzureMonitorAvailable:  false,
		LogAnalyticsAvailable:  false,
	}

	cred, err := ParseServicePrincipalCredential([]byte(`{
		"tenantId": "tenant-uuid",
		"clientId": "client-uuid",
		"clientSecret": "secret",
		"subscriptionId": "sub-uuid",
		"type": "servicePrincipal"
	}`))
	require.NoError(t, err)

	plan := BuildManifests(discovery, cred, nil, nil)
	require.Len(t, plan.Steps, 0)
}

func TestFindExistingDatasource_Update(t *testing.T) {
	cred, err := ParseServicePrincipalCredential([]byte(`{
		"tenantId": "tenant-uuid",
		"clientId": "client-uuid",
		"clientSecret": "secret",
		"subscriptionId": "sub-uuid",
		"type": "servicePrincipal"
	}`))
	require.NoError(t, err)

	existing := []*dsclient.Datasource{
		{
			UID:  "existing-uid",
			Name: "Azure Monitor",
			Type: azureMonitorDatasourceType,
			JSONData: map[string]any{
				"clientId": "client-uuid",
				"tenantId": "tenant-uuid",
			},
		},
	}

	found, action, reason := findExistingDatasource("Azure Monitor", cred, azureMonitorDatasourceType, existing)
	assert.Equal(t, ActionUpdate, action)
	assert.Equal(t, "existing-uid", found.UID)
	assert.Contains(t, reason, "Updating")
}

func TestFindExistingDatasource_Skip(t *testing.T) {
	cred, err := ParseServicePrincipalCredential([]byte(`{
		"tenantId": "tenant-uuid",
		"clientId": "client-uuid",
		"clientSecret": "secret",
		"subscriptionId": "sub-uuid",
		"type": "servicePrincipal"
	}`))
	require.NoError(t, err)

	existing := []*dsclient.Datasource{
		{
			UID:  "other-uid",
			Name: "Azure Monitor",
			Type: azureMonitorDatasourceType,
			JSONData: map[string]any{
				"clientId": "different-client",
				"tenantId": "tenant-uuid",
			},
		},
	}

	found, action, reason := findExistingDatasource("Azure Monitor", cred, azureMonitorDatasourceType, existing)
	assert.Equal(t, ActionSkip, action)
	assert.Equal(t, "other-uid", found.UID)
	assert.Contains(t, reason, "different credentials")
}

func TestFindExistingDatasource_Create(t *testing.T) {
	cred := &ServicePrincipalCredential{
		tenantID:     "tenant-uuid",
		clientID:     "client-uuid",
		clientSecret: "secret",
	}

	found, action, reason := findExistingDatasource("Azure Monitor", cred, azureMonitorDatasourceType, nil)
	assert.Equal(t, ActionCreate, action)
	assert.Nil(t, found)
	assert.Equal(t, "", reason)
}

func TestGenerateUID(t *testing.T) {
	cred, err := ParseServicePrincipalCredential([]byte(`{
		"tenantId": "tenant-uuid",
		"clientId": "long-client-id-uuid-1234567890",
		"clientSecret": "secret",
		"subscriptionId": "sub-uuid",
		"type": "servicePrincipal"
	}`))
	require.NoError(t, err)

	uid := generateUID(cred, "monitor")
	assert.Equal(t, "azure-monitor-long-cli", uid)
}
