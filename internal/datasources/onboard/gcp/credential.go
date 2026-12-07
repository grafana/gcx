// Package gcp discovers GCP data sources and builds Grafana datasource
// manifests for them. It talks to GCP APIs directly and needs no Grafana
// plugin besides the target datasource plugins.
package gcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	dsclient "github.com/grafana/gcx/internal/datasources"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/jwt"
)

const defaultTokenURI = "https://oauth2.googleapis.com/token"

// DiscoveryScopes are the OAuth scopes of the discovery token. The Monitoring
// API rejects cloud-platform.read-only, so it needs its own read scope;
// BigQuery and Resource Manager accept cloud-platform.read-only.
var DiscoveryScopes = []string{
	"https://www.googleapis.com/auth/monitoring.read",
	"https://www.googleapis.com/auth/cloud-platform.read-only",
}

// Credential is how gcx authenticates to GCP during discovery and how the
// created datasource authenticates at query time. Implementations are
// additive: a new auth method adds a type without changing discovery or
// manifest building.
type Credential interface {
	// Method is the auth method name shown to users.
	Method() string
	// ProjectID is the project the credential belongs to, or "" if unknown.
	ProjectID() string
	// Identity names the GCP principal, e.g. a service account email.
	// Datasources are created per identity, not per project.
	Identity() string
	// Owns reports whether ds already authenticates as this identity.
	Owns(ds *dsclient.Datasource) bool
	// HTTPClient returns a client that authorizes requests to GCP APIs.
	HTTPClient(ctx context.Context, base *http.Client) (*http.Client, error)
	// Apply writes the datasource auth settings into m.
	Apply(m *dsclient.DataSourceManifest)
}

// ServiceAccountKey authenticates with a GCP service account JSON key. The
// datasource stores the private key as a secure value.
type ServiceAccountKey struct {
	Type         string `json:"type"`
	Project      string `json:"project_id"`
	PrivateKeyID string `json:"private_key_id"`
	PrivateKey   string `json:"private_key"`
	ClientEmail  string `json:"client_email"`
	TokenURI     string `json:"token_uri"`
}

var _ Credential = (*ServiceAccountKey)(nil)

// LoadServiceAccountKey reads and validates a service account key file.
func LoadServiceAccountKey(path string) (*ServiceAccountKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read key file: %w", err)
	}
	return ParseServiceAccountKey(data)
}

// ParseServiceAccountKey validates a service account key JSON document.
func ParseServiceAccountKey(data []byte) (*ServiceAccountKey, error) {
	var k ServiceAccountKey
	if err := json.Unmarshal(data, &k); err != nil {
		return nil, fmt.Errorf("key file is not valid JSON: %w", err)
	}
	if k.Type != "service_account" {
		return nil, fmt.Errorf("key file type is %q, want \"service_account\"", k.Type)
	}
	switch {
	case k.ClientEmail == "":
		return nil, errors.New("key file is missing client_email")
	case k.PrivateKey == "":
		return nil, errors.New("key file is missing private_key")
	}
	if k.TokenURI == "" {
		k.TokenURI = defaultTokenURI
	}
	return &k, nil
}

func (k *ServiceAccountKey) Method() string    { return "service-account-key" }
func (k *ServiceAccountKey) ProjectID() string { return k.Project }
func (k *ServiceAccountKey) Identity() string  { return k.ClientEmail }

func (k *ServiceAccountKey) Owns(ds *dsclient.Datasource) bool {
	email, _ := ds.JSONData["clientEmail"].(string)
	return strings.EqualFold(email, k.ClientEmail)
}

func (k *ServiceAccountKey) HTTPClient(ctx context.Context, base *http.Client) (*http.Client, error) {
	cfg := &jwt.Config{
		Email:        k.ClientEmail,
		PrivateKey:   []byte(k.PrivateKey),
		PrivateKeyID: k.PrivateKeyID,
		TokenURL:     k.TokenURI,
		Scopes:       DiscoveryScopes,
	}
	// The token exchange uses base too, so it shares gcx's transport.
	ctx = context.WithValue(ctx, oauth2.HTTPClient, base)
	return oauth2.NewClient(ctx, cfg.TokenSource(ctx)), nil
}

// Apply configures JWT auth, the field names shared by the Cloud Monitoring
// and BigQuery plugins.
func (k *ServiceAccountKey) Apply(m *dsclient.DataSourceManifest) {
	if m.Spec.JSONData == nil {
		m.Spec.JSONData = map[string]any{}
	}
	m.Spec.JSONData["authenticationType"] = "jwt"
	m.Spec.JSONData["clientEmail"] = k.ClientEmail
	m.Spec.JSONData["tokenUri"] = k.TokenURI
	if m.Secure == nil {
		m.Secure = map[string]dsclient.SecureValue{}
	}
	m.Secure["privateKey"] = dsclient.SecureValue{Create: k.PrivateKey}
}
