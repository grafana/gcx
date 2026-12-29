package gcp

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"

	dsclient "github.com/grafana/gcx/internal/datasources"
)

// Plugin IDs of the datasources this package creates.
const (
	CloudMonitoringPluginID = "stackdriver"
	BigQueryPluginID        = "grafana-bigquery-datasource"
)

// BuildManifests returns one manifest per available service. These plugins
// pick the project per query, so one datasource per service covers every
// project the identity can see; the discovered project is only the default.
func BuildManifests(d *Discovery, cred Credential) []*dsclient.DataSourceManifest {
	var out []*dsclient.DataSourceManifest
	if d.CloudMonitoring.Available {
		out = append(out, newManifest(CloudMonitoringPluginID, "cloudmonitoring", "Google Cloud Monitoring", d.ProjectID, cred))
	}
	if d.BigQuery.Available {
		out = append(out, newManifest(BigQueryPluginID, "bigquery", "Google BigQuery", d.ProjectID, cred))
	}
	return out
}

func newManifest(pluginID, short, title, project string, cred Credential) *dsclient.DataSourceManifest {
	m := &dsclient.DataSourceManifest{
		APIVersion: dsclient.GroupForPluginID(pluginID) + "/v0alpha1",
		Kind:       "DataSource",
		Metadata:   dsclient.DataSourceMetadata{Name: uid(short, cred.Identity())},
		Spec: dsclient.DataSourceSpec{
			Type:     pluginID,
			Title:    title + " (" + cred.Identity() + ")",
			Access:   "proxy",
			JSONData: map[string]any{"defaultProject": project},
		},
	}
	cred.Apply(m)
	return m
}

var nonUID = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

// uid derives a stable datasource UID from the service and identity, so
// re-running onboarding finds the same datasource. The hash keeps identities
// with the same local name apart; Grafana limits UIDs to 40 characters.
func uid(short, identity string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(identity)))
	suffix := "-" + hex.EncodeToString(sum[:])[:8]
	local, _, _ := strings.Cut(identity, "@")
	base := strings.Trim(nonUID.ReplaceAllString("gcp-"+short+"-"+local, "-"), "-")
	if limit := 40 - len(suffix); len(base) > limit {
		base = strings.TrimRight(base[:limit], "-")
	}
	return base + suffix
}

// Action is what onboarding does with one manifest.
type Action string

const (
	ActionCreate Action = "create"
	ActionUpdate Action = "update"
	ActionAdopt  Action = "adopt"
	ActionSkip   Action = "skip"
)

// Step is the planned action for one manifest. UID is the datasource the
// action targets.
type Step struct {
	Manifest *dsclient.DataSourceManifest
	Action   Action
	UID      string
	// Name is the existing datasource name kept when adopting.
	Name string
	// Reason explains a skip or adopt.
	Reason string
}

// Plan decides, per manifest, whether to create, update, adopt, or skip, given
// the datasources already in Grafana:
//   - a datasource with the manifest's UID was created by onboarding: update it.
//   - another datasource of the same type already uses the identity, or
//     already has the same default project: skip it, so a datasource set up
//     elsewhere keeps its settings, unless adopt is set.
//   - otherwise: create.
func Plan(manifests []*dsclient.DataSourceManifest, existing []*dsclient.Datasource, cred Credential, adopt bool) []Step {
	steps := make([]Step, 0, len(manifests))
	for _, m := range manifests {
		steps = append(steps, planOne(m, existing, cred, adopt))
	}
	return steps
}

func planOne(m *dsclient.DataSourceManifest, existing []*dsclient.Datasource, cred Credential, adopt bool) Step {
	for _, ds := range existing {
		if ds.UID == m.Metadata.Name {
			return Step{Manifest: m, Action: ActionUpdate, UID: ds.UID}
		}
	}
	project, _ := m.Spec.JSONData["defaultProject"].(string)
	// A datasource using the same identity is the closer match, so check it first.
	for _, match := range []struct {
		ok   func(*dsclient.Datasource) bool
		what string
	}{
		{cred.Owns, "already uses " + cred.Identity()},
		{func(ds *dsclient.Datasource) bool { return project != "" && defaultProject(ds) == project },
			"already has default project " + project},
	} {
		for _, ds := range existing {
			if ds.Type != m.PluginType() || !match.ok(ds) {
				continue
			}
			reason := "datasource " + ds.UID + " (" + ds.Name + ") " + match.what
			if adopt {
				return Step{Manifest: m, Action: ActionAdopt, UID: ds.UID, Name: ds.Name,
					Reason: reason + "; its credentials are replaced with " + cred.Identity()}
			}
			return Step{Manifest: m, Action: ActionSkip, UID: ds.UID,
				Reason: reason + "; pass --adopt to update it"}
		}
	}
	return Step{Manifest: m, Action: ActionCreate, UID: m.Metadata.Name}
}

func defaultProject(ds *dsclient.Datasource) string {
	p, _ := ds.JSONData["defaultProject"].(string)
	return p
}
