package azure

import (
	"fmt"

	dsclient "github.com/grafana/gcx/internal/datasources"
)

const (
	// azureMonitorDatasourceType is the plugin type for Azure Monitor.
	azureMonitorDatasourceType = "grafana-azure-monitor-datasource"
	// logAnalyticsDatasourceType is the plugin type for Log Analytics.
	logAnalyticsDatasourceType = "grafana-azure-monitor-datasource"
)

// Step represents a planned datasource action.
type Step struct {
	// Action is the operation to perform: create, update, adopt, or skip.
	Action string
	// UID is the datasource UID (for update/adopt/skip).
	UID string
	// Name is the datasource name (for display).
	Name string
	// Manifest is the datasource to create or update.
	Manifest *dsclient.DataSourceManifest
	// Reason is the user-facing explanation for this action.
	Reason string
}

// Plan represents the planned datasource operations.
type Plan struct {
	Steps []*Step
}

const (
	ActionCreate = "create"
	ActionUpdate = "update"
	ActionAdopt  = "adopt"
	ActionSkip   = "skip"
)

// BuildManifests creates datasource manifests for Azure Monitor and Log Analytics.
// subscriptions is a list of target subscriptions to query (not currently used for Azure).
// Returns a Plan with create/update/adopt/skip decisions for each datasource.
func BuildManifests(discovery *Discovery, cred *ServicePrincipalCredential, subscriptions []string, existing []*dsclient.Datasource) *Plan {
	plan := &Plan{Steps: make([]*Step, 0)}

	// Azure Monitor datasource
	if discovery.AzureMonitorAvailable {
		step := buildMonitorStep(cred, existing)
		plan.Steps = append(plan.Steps, step)
	}

	// Log Analytics datasource
	if discovery.LogAnalyticsAvailable {
		step := buildLogsStep(cred, existing)
		plan.Steps = append(plan.Steps, step)
	}

	return plan
}

// buildMonitorStep plans the Azure Monitor datasource action.
func buildMonitorStep(cred *ServicePrincipalCredential, existing []*dsclient.Datasource) *Step {
	name := "Azure Monitor"
	uid := generateUID(cred, "monitor")

	// Check for existing datasources
	found, action, reason := findExistingDatasource(name, cred, azureMonitorDatasourceType, existing)
	if action != ActionCreate {
		uid = found.UID  // Use existing UID for updates
	}

	// Always build manifest (needed for create and update)
	manifest := &dsclient.DataSourceManifest{
		APIVersion: "v1",
		Kind:       "DataSource",
		Metadata:   dsclient.DataSourceMetadata{Name: uid},
		Spec: dsclient.DataSourceSpec{
			Type: azureMonitorDatasourceType,
			Title: name,
		},
	}
	cred.Apply(manifest)
	
	// Set Azure Monitor specific configuration
	if manifest.Spec.JSONData == nil {
		manifest.Spec.JSONData = map[string]any{}
	}
	manifest.Spec.JSONData["cloudName"] = "azuremonitor"

	return &Step{
		Action:   action,
		UID:      uid,
		Name:     name,
		Manifest: manifest,
		Reason:   reason,
	}
}

// buildLogsStep plans the Log Analytics datasource action.
func buildLogsStep(cred *ServicePrincipalCredential, existing []*dsclient.Datasource) *Step {
	name := "Azure Logs"
	uid := generateUID(cred, "logs")

	// Check for existing datasources
	found, action, reason := findExistingDatasource(name, cred, logAnalyticsDatasourceType, existing)
	if action != ActionCreate {
		uid = found.UID  // Use existing UID for updates
	}

	// Always build manifest (needed for create and update)
	manifest := &dsclient.DataSourceManifest{
		APIVersion: "v1",
		Kind:       "DataSource",
		Metadata:   dsclient.DataSourceMetadata{Name: uid},
		Spec: dsclient.DataSourceSpec{
			Type: logAnalyticsDatasourceType,
			Title: name,
		},
	}
	cred.Apply(manifest)
	
	// Set Log Analytics specific configuration
	if manifest.Spec.JSONData == nil {
		manifest.Spec.JSONData = map[string]any{}
	}
	manifest.Spec.JSONData["cloudName"] = "azuremonitor"
	manifest.Spec.JSONData["logType"] = "analytics"

	return &Step{
		Action:   action,
		UID:      uid,
		Name:     name,
		Manifest: manifest,
		Reason:   reason,
	}
}

// findExistingDatasource looks for existing datasources and determines action.
// Returns: (found datasource or nil, action, reason)
func findExistingDatasource(
	name string,
	cred *ServicePrincipalCredential,
	dsType string,
	existing []*dsclient.Datasource,
) (*dsclient.Datasource, string, string) {
	// Look for datasource with same type and authentication
	for _, ds := range existing {
		if ds.Type != dsType {
			continue
		}

		if cred.Owns(ds) {
			// Same credentials, same type → update it
			return ds, ActionUpdate, fmt.Sprintf("Updating existing %s datasource %q", name, ds.Name)
		}

		// Same type but different credentials → skip to avoid conflicts
		if ds.Name == name {
			return ds, ActionSkip, fmt.Sprintf("Skipping %q (uses different credentials)", ds.Name)
		}
	}

	// No existing datasource found
	return nil, ActionCreate, ""
}

// generateUID creates a unique datasource UID based on service principal and service.
func generateUID(cred *ServicePrincipalCredential, service string) string {
	// Format: azure-{service}-{clientid-hash}
	// Hash first 8 chars of client ID for readability
	idHash := cred.Identity()
	if len(idHash) > 8 {
		idHash = idHash[:8]
	}
	return fmt.Sprintf("azure-%s-%s", service, idHash)
}
