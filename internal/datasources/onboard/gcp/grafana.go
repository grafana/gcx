package gcp

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/grafana/gcx/internal/datasources/onboard/flow"
)

// Grafana datasource plugin types.
const (
	TypeMonitoring = "stackdriver"
	TypeBigQuery   = "grafana-bigquery-datasource"
)

// Grafana, ExistingDatasource and DatasourceSpec are the cloud-neutral Grafana
// datasource types.
type (
	Grafana            = flow.Grafana
	ExistingDatasource = flow.ExistingDatasource
	DatasourceSpec     = flow.DatasourceSpec
)

func pluginType(service string) string {
	if service == ServiceBigQuery {
		return TypeBigQuery
	}
	return TypeMonitoring
}

func datasourceName(service, project string) string {
	if service == ServiceBigQuery {
		return "Google BigQuery (" + project + ")"
	}
	return "Google Cloud Monitoring (" + project + ")"
}

// specFor builds the datasource for a service from a service account key file.
func specFor(service, project string, credentials []byte) (DatasourceSpec, error) {
	var c struct {
		ClientEmail string `json:"client_email"`
		PrivateKey  string `json:"private_key"`
		TokenURI    string `json:"token_uri"`
	}
	if err := json.Unmarshal(credentials, &c); err != nil {
		return DatasourceSpec{}, errors.New("the key file is not valid JSON")
	}
	if c.ClientEmail == "" || c.PrivateKey == "" {
		return DatasourceSpec{}, errors.New("the key file has no client email or private key")
	}
	// The datasource sends a signed assertion to this endpoint, so only Google's
	// is accepted, whatever the key file says.
	if c.TokenURI == "" {
		c.TokenURI = googleOAuthEndpoint
	} else if c.TokenURI != googleOAuthEndpoint {
		return DatasourceSpec{}, errors.New("the key file names an unexpected token endpoint")
	}
	return DatasourceSpec{
		Name: datasourceName(service, project),
		Type: pluginType(service),
		JSONData: map[string]any{
			"authenticationType": "jwt",
			"defaultProject":     project,
			"clientEmail":        c.ClientEmail,
			"tokenUri":           c.TokenURI,
		},
		Secure: map[string]string{"privateKey": c.PrivateKey},
	}, nil
}

func findExisting(existing []ExistingDatasource, service, email string) (ExistingDatasource, bool) {
	for _, e := range existing {
		if e.Type == pluginType(service) && e.Identity == email {
			return e, true
		}
	}
	return ExistingDatasource{}, false
}

func healthy(status string) bool { return flow.Healthy(status) }

func describe(r DatasourceResult) string {
	return fmt.Sprintf("%s (%s)", r.Name, r.Health)
}
