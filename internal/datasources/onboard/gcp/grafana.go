package gcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// Grafana datasource plugin types.
const (
	TypeMonitoring = "stackdriver"
	TypeBigQuery   = "grafana-bigquery-datasource"
)

// Grafana is the part of the Grafana datasource API that onboarding uses. The
// command layer implements it with gcx's datasource client.
type Grafana interface {
	List(ctx context.Context) ([]ExistingDatasource, error)
	Create(ctx context.Context, spec DatasourceSpec) (uid string, err error)
	Health(ctx context.Context, uid string) (status, message string, err error)
}

// ExistingDatasource is a datasource already in Grafana. ClientEmail is the
// service account it authenticates as, when it is a Google Cloud datasource.
type ExistingDatasource struct {
	UID         string
	Name        string
	Type        string
	ClientEmail string
}

// DatasourceSpec describes a datasource to create. Secure holds credentials and
// must never be printed.
type DatasourceSpec struct {
	Name     string
	Type     string
	JSONData map[string]any
	Secure   map[string]string
}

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
		if e.Type == pluginType(service) && e.ClientEmail == email {
			return e, true
		}
	}
	return ExistingDatasource{}, false
}

func healthy(status string) bool {
	return status == "OK" || status == "ok" || status == "Ok"
}

func describe(r DatasourceResult) string {
	return fmt.Sprintf("%s (%s)", r.Name, r.Health)
}
