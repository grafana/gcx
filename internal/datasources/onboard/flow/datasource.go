package flow

import "context"

// Grafana is the part of the Grafana datasource API that onboarding uses. The
// command layer implements it with gcx's datasource client.
type Grafana interface {
	List(ctx context.Context) ([]ExistingDatasource, error)
	Create(ctx context.Context, spec DatasourceSpec) (uid string, err error)
	Health(ctx context.Context, uid string) (status, message string, err error)
}

// ExistingDatasource is a datasource already in Grafana. Identity is the cloud
// identity it authenticates as (a service account email or an application
// client ID), used to match datasources to plan entries.
type ExistingDatasource struct {
	UID      string
	Name     string
	Type     string
	Identity string
}

// DatasourceSpec describes a datasource to create. Secure holds credentials and
// must never be printed.
type DatasourceSpec struct {
	Name     string
	Type     string
	JSONData map[string]any
	Secure   map[string]string
}

// Healthy reports whether a Grafana datasource health status means success.
func Healthy(status string) bool {
	switch status {
	case "OK", "ok", "Ok":
		return true
	}
	return false
}
