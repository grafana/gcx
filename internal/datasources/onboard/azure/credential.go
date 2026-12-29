// Package azure discovers Azure data sources and builds Grafana datasource
// manifests for them. It talks to Azure Resource Manager API directly and
// requires an Azure service principal with appropriate RBAC roles.
package azure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	dsclient "github.com/grafana/gcx/internal/datasources"
)

const (
	// armScope is the scope for Azure Resource Manager API.
	armScope = "https://management.azure.com/.default"
)

var (
	// defaultTokenEndpoint is the Azure AD token endpoint.
	defaultTokenEndpoint = "https://login.microsoftonline.com/%s/oauth2/v2.0/token"
)

// Credential authenticates with Azure during discovery and in created datasources.
// Implementations follow the same pattern as GCP credentials.
type Credential interface {
	// Method is the auth method name shown to users.
	Method() string
	// TenantID returns the Azure AD tenant ID.
	TenantID() string
	// SubscriptionID returns the subscription ID, or "" if unknown.
	SubscriptionID() string
	// Identity names the Azure principal (service principal ID).
	Identity() string
	// Owns reports whether ds already authenticates as this identity.
	Owns(ds *dsclient.Datasource) bool
	// HTTPClient returns a client that authorizes requests to Azure APIs.
	HTTPClient(ctx context.Context, base *http.Client) (*http.Client, error)
	// Apply writes the datasource auth settings into m.
	Apply(m *dsclient.DataSourceManifest)
}

// ServicePrincipalCredential authenticates with Azure using a service principal
// (app registration) and client secret. The secret is stored as a secure value.
type ServicePrincipalCredential struct {
	tenantID       string
	clientID       string
	clientSecret   string
	subscriptionID string
}

var _ Credential = (*ServicePrincipalCredential)(nil)

// LoadServicePrincipalCredential reads and validates a service principal credential file.
func LoadServicePrincipalCredential(path string) (*ServicePrincipalCredential, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read credential file: %w", err)
	}
	return ParseServicePrincipalCredential(data)
}

// ParseServicePrincipalCredential validates a service principal credential JSON document.
func ParseServicePrincipalCredential(data []byte) (*ServicePrincipalCredential, error) {
	type rawSP struct {
		TenantID       string `json:"tenantId"`
		ClientID       string `json:"clientId"`
		ClientSecret   string `json:"clientSecret"`
		SubscriptionID string `json:"subscriptionId"`
		Type           string `json:"type"`
	}
	var r rawSP
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("credential file is not valid JSON: %w", err)
	}
	if r.Type != "servicePrincipal" && r.Type != "" {
		return nil, fmt.Errorf("credential type is %q, want \"servicePrincipal\"", r.Type)
	}
	switch {
	case r.TenantID == "":
		return nil, errors.New("credential is missing tenantId")
	case r.ClientID == "":
		return nil, errors.New("credential is missing clientId")
	case r.ClientSecret == "":
		return nil, errors.New("credential is missing clientSecret")
	}
	return &ServicePrincipalCredential{
		tenantID:       r.TenantID,
		clientID:       r.ClientID,
		clientSecret:   r.ClientSecret,
		subscriptionID: r.SubscriptionID,
	}, nil
}

func (sp *ServicePrincipalCredential) Method() string            { return "service-principal" }
func (sp *ServicePrincipalCredential) TenantID() string          { return sp.tenantID }
func (sp *ServicePrincipalCredential) SubscriptionID() string    { return sp.subscriptionID }
func (sp *ServicePrincipalCredential) Identity() string {
	return fmt.Sprintf("%s@%s", sp.clientID, sp.tenantID)
}

func (sp *ServicePrincipalCredential) Owns(ds *dsclient.Datasource) bool {
	if ds.JSONData == nil {
		return false
	}
	clientID, _ := ds.JSONData["clientId"].(string)
	tenantID, _ := ds.JSONData["tenantId"].(string)
	return clientID == sp.clientID && tenantID == sp.tenantID
}

// HTTPClient returns an authenticated client for Azure ARM API calls.
func (sp *ServicePrincipalCredential) HTTPClient(ctx context.Context, base *http.Client) (*http.Client, error) {
	token, err := sp.getAccessToken(ctx, base)
	if err != nil {
		return nil, fmt.Errorf("get access token: %w", err)
	}

	return &http.Client{
		Transport: &tokenInjector{
			token:    token,
			delegate: base.Transport,
		},
		Timeout: base.Timeout,
	}, nil
}

// getAccessToken obtains an OAuth2 access token from Azure AD.
func (sp *ServicePrincipalCredential) getAccessToken(ctx context.Context, base *http.Client) (string, error) {
	tokenEndpoint := fmt.Sprintf(defaultTokenEndpoint, sp.tenantID)

	data := url.Values{
		"client_id":     {sp.clientID},
		"client_secret": {sp.clientSecret},
		"grant_type":    {"client_credentials"},
		"scope":         {armScope},
	}

	req, err := http.NewRequestWithContext(ctx, "POST", tokenEndpoint, strings.NewReader(data.Encode()))
	if err != nil {
		return "", fmt.Errorf("create token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := base.Do(req)
	if err != nil {
		return "", fmt.Errorf("call token endpoint: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("read token response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		var errResp struct {
			Error            string `json:"error"`
			ErrorDescription string `json:"error_description"`
		}
		_ = json.Unmarshal(body, &errResp)
		return "", fmt.Errorf("token endpoint error (%d): %s - %s", resp.StatusCode, errResp.Error, errResp.ErrorDescription)
	}

	var tokenResp struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tokenResp); err != nil {
		return "", fmt.Errorf("parse token response: %w", err)
	}

	if tokenResp.AccessToken == "" {
		return "", errors.New("token endpoint returned empty access_token")
	}

	return tokenResp.AccessToken, nil
}

// tokenInjector wraps an HTTP transport and injects Bearer token into all requests.
type tokenInjector struct {
	token    string
	delegate http.RoundTripper
}

func (ti *tokenInjector) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", ti.token))
	
	delegate := ti.delegate
	if delegate == nil {
		delegate = http.DefaultTransport
	}
	return delegate.RoundTrip(req)
}

// Apply configures Azure auth in the datasource manifest.
func (sp *ServicePrincipalCredential) Apply(m *dsclient.DataSourceManifest) {
	if m.Spec.JSONData == nil {
		m.Spec.JSONData = map[string]any{}
	}
	m.Spec.JSONData["authenticationType"] = "servicePrincipal"
	m.Spec.JSONData["clientId"] = sp.clientID
	m.Spec.JSONData["tenantId"] = sp.tenantID
	m.Spec.JSONData["subscriptionId"] = sp.subscriptionID
	
	if m.Secure == nil {
		m.Secure = map[string]dsclient.SecureValue{}
	}
	m.Secure["clientSecret"] = dsclient.SecureValue{Create: sp.clientSecret}
}
