package azure

import "github.com/grafana/gcx/internal/datasources/onboard/flow"

// TypeAzureMonitor is the Grafana plugin type of the Azure Monitor datasource.
const TypeAzureMonitor = "grafana-azure-monitor-datasource"

// IdentityKey is the datasource jsonData field used to match an existing
// datasource to a plan entry: the subscription it reads.
const IdentityKey = "subscriptionId"

func datasourceName(subscription string) string {
	return "Azure Monitor (" + subscription + ")"
}

// specFor builds the Azure Monitor datasource for a subscription. It follows
// the plugin's client secret schema: tenant, client and subscription IDs in
// jsonData, and the secret only in the secure fields.
func specFor(tenant, subscription, clientID string, secret SecretValue) flow.DatasourceSpec {
	return flow.DatasourceSpec{
		Name: datasourceName(subscription),
		Type: TypeAzureMonitor,
		JSONData: map[string]any{
			"azureAuthType":  "clientsecret",
			"cloudName":      "azuremonitor",
			"tenantId":       tenant,
			"clientId":       clientID,
			"subscriptionId": subscription,
		},
		Secure: map[string]string{"clientSecret": secret.Reveal()},
	}
}

// hasDatasource reports whether Grafana already has an Azure Monitor datasource
// for the subscription. Such a datasource is left alone, whoever created it.
func hasDatasource(existing []flow.ExistingDatasource, subscription string) bool {
	for _, e := range existing {
		if e.Type == TypeAzureMonitor && e.Identity == subscription {
			return true
		}
	}
	return false
}
