package azure

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/grafana/gcx/internal/datasources/onboard/flow"
)

// API versions used. They are pinned so a service change cannot alter behaviour.
const (
	versionSubscriptions   = "2022-12-01"
	versionResourceGroups  = "2021-04-01"
	versionAuthorization   = "2022-04-01"
	maxResponseBytes       = 4 << 20
	roleAssignmentAttempts = 8
)

// URLs are the Azure endpoint base URLs. Tests point them at a fake server.
type URLs struct {
	ARM   string
	Graph string
	Login string
}

// DefaultURLs returns the public cloud endpoints.
func DefaultURLs() URLs {
	return URLs{
		ARM:   "https://management.azure.com",
		Graph: "https://graph.microsoft.com",
		Login: "https://login.microsoftonline.com",
	}
}

// SecretValue is a credential. Printing it with any fmt verb shows a
// placeholder, so it cannot leak through a log line or an error.
type SecretValue string

// String implements fmt.Stringer.
func (SecretValue) String() string { return flow.Redacted }

// GoString implements fmt.GoStringer.
func (SecretValue) GoString() string { return flow.Redacted }

// Reveal returns the credential. Call it only where it is handed to Grafana.
func (s SecretValue) Reveal() string { return string(s) }

// APIError is a non-2xx response from an Azure API. The body is redacted and
// truncated, and the request is never included.
type APIError struct {
	Method string
	Path   string
	Status int
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s %s: HTTP %d: %s", e.Method, e.Path, e.Status, e.Body)
}

// API calls Azure Resource Manager and Microsoft Graph with bearer tokens. The
// tokens belong to the signed-in person; the new app registration's own token is
// only used by Verify.
type API struct {
	HTTP       *http.Client
	ARMToken   SecretValue
	GraphToken SecretValue
	URLs       URLs
	// PollInterval is the wait between retries.
	PollInterval time.Duration
}

// NewAPI returns an API using the public cloud endpoints.
func NewAPI(client *http.Client, armToken, graphToken string) *API {
	return &API{HTTP: client, ARMToken: SecretValue(armToken), GraphToken: SecretValue(graphToken), URLs: DefaultURLs(), PollInterval: 3 * time.Second}
}

// WithARMToken returns a copy that calls Resource Manager with token.
func (a *API) WithARMToken(token string) *API {
	c := *a
	c.ARMToken = SecretValue(token)
	return &c
}

func (a *API) do(ctx context.Context, method, base string, token SecretValue, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token.Reveal())
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg := flow.Redact(string(data))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return &APIError{Method: method, Path: path, Status: resp.StatusCode, Body: msg}
	}
	if out == nil || len(data) == 0 {
		return nil
	}
	return json.Unmarshal(data, out)
}

func (a *API) sleep(ctx context.Context) error {
	if a.PollInterval <= 0 {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(a.PollInterval):
		return nil
	}
}

// nextPath returns the path and query of a paging link, but only when the link
// points at the expected base. A link to any other host is refused so the
// bearer token is never sent elsewhere.
func nextPath(link, base string) (string, error) {
	if link == "" {
		return "", nil
	}
	if !strings.HasPrefix(link, base+"/") {
		return "", errors.New("a paging link points outside the expected Azure endpoint")
	}
	return strings.TrimPrefix(link, base), nil
}

// SubscriptionInfo is a subscription the person can see.
type SubscriptionInfo struct {
	ID       string `json:"subscriptionId"`
	Name     string `json:"displayName"`
	State    string `json:"state"`
	TenantID string `json:"tenantId"`
}

// ListSubscriptions returns the enabled subscriptions the person can see.
func (a *API) ListSubscriptions(ctx context.Context) ([]SubscriptionInfo, error) {
	var out []SubscriptionInfo
	path := "/subscriptions?api-version=" + versionSubscriptions
	for path != "" {
		var resp struct {
			Value    []SubscriptionInfo `json:"value"`
			NextLink string             `json:"nextLink"`
		}
		if err := a.do(ctx, http.MethodGet, a.URLs.ARM, a.ARMToken, path, nil, &resp); err != nil {
			return nil, err
		}
		for _, s := range resp.Value {
			if strings.EqualFold(s.State, "Enabled") {
				s.ID = strings.ToLower(s.ID)
				s.TenantID = strings.ToLower(s.TenantID)
				out = append(out, s)
			}
		}
		next, err := nextPath(resp.NextLink, a.URLs.ARM)
		if err != nil {
			return nil, err
		}
		path = next
	}
	return out, nil
}

// ListResourceGroups returns the names of the resource groups in a subscription.
func (a *API) ListResourceGroups(ctx context.Context, subscription string) ([]string, error) {
	if !guidPattern.MatchString(subscription) {
		return nil, fmt.Errorf("invalid subscription ID %q", subscription)
	}
	var out []string
	path := "/subscriptions/" + subscription + "/resourcegroups?api-version=" + versionResourceGroups
	for path != "" {
		var resp struct {
			Value []struct {
				Name string `json:"name"`
			} `json:"value"`
			NextLink string `json:"nextLink"`
		}
		if err := a.do(ctx, http.MethodGet, a.URLs.ARM, a.ARMToken, path, nil, &resp); err != nil {
			return nil, err
		}
		for _, g := range resp.Value {
			out = append(out, g.Name)
		}
		next, err := nextPath(resp.NextLink, a.URLs.ARM)
		if err != nil {
			return nil, err
		}
		path = next
	}
	return out, nil
}

// Permission is one entry of the caller's effective permissions on a scope.
type Permission struct {
	Actions    []string `json:"actions"`
	NotActions []string `json:"notActions"`
}

// Permissions returns the caller's effective permissions on a scope.
func (a *API) Permissions(ctx context.Context, scope Scope) ([]Permission, error) {
	if err := scope.validate(); err != nil {
		return nil, err
	}
	var resp struct {
		Value []Permission `json:"value"`
	}
	path := scope.ID() + "/providers/Microsoft.Authorization/permissions?api-version=" + versionAuthorization
	if err := a.do(ctx, http.MethodGet, a.URLs.ARM, a.ARMToken, path, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Value, nil
}

// RoleDefinitionID looks up the ID of a built-in role by name.
func (a *API) RoleDefinitionID(ctx context.Context, subscription, role string) (string, error) {
	if !guidPattern.MatchString(subscription) {
		return "", fmt.Errorf("invalid subscription ID %q", subscription)
	}
	if role != RoleMonitoringReader && role != RoleLogAnalyticsReader {
		return "", fmt.Errorf("unknown role %q", role)
	}
	var resp struct {
		Value []struct {
			ID string `json:"id"`
		} `json:"value"`
	}
	filter := url.QueryEscape("roleName eq '" + role + "'")
	path := "/subscriptions/" + subscription + "/providers/Microsoft.Authorization/roleDefinitions?$filter=" + filter + "&api-version=" + versionAuthorization
	if err := a.do(ctx, http.MethodGet, a.URLs.ARM, a.ARMToken, path, nil, &resp); err != nil {
		return "", err
	}
	if len(resp.Value) == 0 || resp.Value[0].ID == "" {
		return "", fmt.Errorf("role %q was not found", role)
	}
	return resp.Value[0].ID, nil
}

// AssignmentName derives a stable GUID for a role assignment, so assigning the
// same role to the same principal on the same scope twice is idempotent.
func AssignmentName(scope, roleDefinitionID, principalID string) string {
	sum := sha256.Sum256([]byte(scope + "|" + roleDefinitionID + "|" + principalID))
	h := hex.EncodeToString(sum[:16])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// AssignRole assigns a role to a service principal on a scope. An existing
// identical assignment is not an error. A new service principal can take a
// moment to become visible, so a "principal not found" answer is retried.
func (a *API) AssignRole(ctx context.Context, scope Scope, roleDefinitionID, principalID string) error {
	if err := scope.validate(); err != nil {
		return err
	}
	if !guidPattern.MatchString(principalID) {
		return fmt.Errorf("invalid principal ID %q", principalID)
	}
	name := AssignmentName(scope.ID(), roleDefinitionID, principalID)
	path := scope.ID() + "/providers/Microsoft.Authorization/roleAssignments/" + name + "?api-version=" + versionAuthorization
	body := map[string]any{"properties": map[string]string{
		"roleDefinitionId": roleDefinitionID, "principalId": principalID, "principalType": "ServicePrincipal",
	}}
	var err error
	for range roleAssignmentAttempts {
		err = a.do(ctx, http.MethodPut, a.URLs.ARM, a.ARMToken, path, body, nil)
		var apiErr *APIError
		if err == nil {
			return nil
		}
		if !errors.As(err, &apiErr) {
			return err
		}
		if apiErr.Status == http.StatusConflict && strings.Contains(apiErr.Body, "RoleAssignmentExists") {
			return nil
		}
		if apiErr.Status != http.StatusBadRequest || !strings.Contains(apiErr.Body, "PrincipalNotFound") {
			return err
		}
		if serr := a.sleep(ctx); serr != nil {
			return serr
		}
	}
	return err
}

// DeleteRoleAssignment removes an assignment made by AssignRole. An assignment
// that is already gone is not an error.
func (a *API) DeleteRoleAssignment(ctx context.Context, scope Scope, roleDefinitionID, principalID string) error {
	if err := scope.validate(); err != nil {
		return err
	}
	name := AssignmentName(scope.ID(), roleDefinitionID, principalID)
	path := scope.ID() + "/providers/Microsoft.Authorization/roleAssignments/" + name + "?api-version=" + versionAuthorization
	err := a.do(ctx, http.MethodDelete, a.URLs.ARM, a.ARMToken, path, nil, nil)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
		return nil
	}
	return err
}

// App is an app registration.
type App struct {
	// ObjectID identifies the registration in Graph; ClientID is its application
	// (client) ID.
	ObjectID string `json:"id"`
	ClientID string `json:"appId"`
}

// CreateApplication creates a single-tenant app registration.
func (a *API) CreateApplication(ctx context.Context, displayName string) (App, error) {
	if !namePattern.MatchString(displayName) {
		return App{}, fmt.Errorf("invalid app registration name %q", displayName)
	}
	var app App
	body := map[string]string{"displayName": displayName, "signInAudience": "AzureADMyOrg"}
	if err := a.do(ctx, http.MethodPost, a.URLs.Graph, a.GraphToken, "/v1.0/applications", body, &app); err != nil {
		return App{}, err
	}
	if !guidPattern.MatchString(app.ObjectID) || !guidPattern.MatchString(app.ClientID) {
		return App{}, errors.New("the app registration response held no usable IDs")
	}
	return app, nil
}

// CreateServicePrincipal creates the service principal for an app registration
// and returns its object ID.
func (a *API) CreateServicePrincipal(ctx context.Context, clientID string) (string, error) {
	if !guidPattern.MatchString(clientID) {
		return "", fmt.Errorf("invalid client ID %q", clientID)
	}
	var resp struct {
		ID string `json:"id"`
	}
	if err := a.do(ctx, http.MethodPost, a.URLs.Graph, a.GraphToken, "/v1.0/servicePrincipals", map[string]string{"appId": clientID}, &resp); err != nil {
		return "", err
	}
	if !guidPattern.MatchString(resp.ID) {
		return "", errors.New("the service principal response held no usable ID")
	}
	return resp.ID, nil
}

// AddSecret creates a client secret that expires at expiry. The value is only
// returned once, here.
func (a *API) AddSecret(ctx context.Context, appObjectID string, expiry time.Time) (SecretValue, error) {
	if !guidPattern.MatchString(appObjectID) {
		return "", fmt.Errorf("invalid app object ID %q", appObjectID)
	}
	var resp struct {
		SecretText string `json:"secretText"`
	}
	body := map[string]any{"passwordCredential": map[string]string{
		"displayName": "gcx-grafana", "endDateTime": expiry.UTC().Format(time.RFC3339),
	}}
	if err := a.do(ctx, http.MethodPost, a.URLs.Graph, a.GraphToken, "/v1.0/applications/"+appObjectID+"/addPassword", body, &resp); err != nil {
		return "", err
	}
	if resp.SecretText == "" {
		return "", errors.New("the secret response held no credential")
	}
	return SecretValue(resp.SecretText), nil
}

// DeleteApplication deletes an app registration, which also removes its secrets
// and, with it, the service principal's ability to sign in. An application that
// is already gone is not an error.
func (a *API) DeleteApplication(ctx context.Context, appObjectID string) error {
	if !guidPattern.MatchString(appObjectID) {
		return fmt.Errorf("invalid app object ID %q", appObjectID)
	}
	err := a.do(ctx, http.MethodDelete, a.URLs.Graph, a.GraphToken, "/v1.0/applications/"+appObjectID, nil, nil)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
		return nil
	}
	return err
}
