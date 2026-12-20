package gcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/grafana/gcx/internal/datasources/onboard/flow"
)

// URLs are the Google Cloud API base URLs. Tests point them at a fake server.
type URLs struct {
	ResourceManager string
	ServiceUsage    string
	IAM             string
}

// DefaultURLs returns the production endpoints.
func DefaultURLs() URLs {
	return URLs{
		ResourceManager: "https://cloudresourcemanager.googleapis.com",
		ServiceUsage:    "https://serviceusage.googleapis.com",
		IAM:             "https://iam.googleapis.com",
	}
}

// APIError is a non-2xx response from a Google Cloud API. It never includes
// the request, so credentials cannot leak through it.
type APIError struct {
	Method string
	Path   string
	Status int
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s %s: HTTP %d: %s", e.Method, e.Path, e.Status, e.Body)
}

// API calls the Google Cloud REST APIs with a bearer token.
type API struct {
	HTTP  *http.Client
	Token string
	URLs  URLs
	// PollInterval is the wait between polls and retries.
	PollInterval time.Duration
}

// NewAPI returns an API using the production endpoints.
func NewAPI(client *http.Client, token string) *API {
	return &API{HTTP: client, Token: token, URLs: DefaultURLs(), PollInterval: 2 * time.Second}
}

// maxAttempts bounds how often one request is sent when Google Cloud asks the
// caller to slow down. Onboarding many projects can hit per-minute quotas.
const maxAttempts = 4

// retryable reports whether a response status is safe to send again. A 429
// means the request was not processed, so any method may be retried. A gateway
// or availability error may have been processed, so only reads are retried:
// repeating a key creation could leave a second long-lived key behind.
func retryable(method string, status int) bool {
	switch status {
	case http.StatusTooManyRequests:
		return true
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return method == http.MethodGet
	}
	return false
}

func (a *API) do(ctx context.Context, method, base, path string, in, out any) error {
	var payload []byte
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		payload = b
	}
	for attempt := 1; ; attempt++ {
		status, data, err := a.send(ctx, method, base, path, payload)
		if err != nil {
			return err
		}
		if status >= 200 && status <= 299 {
			if out == nil || len(data) == 0 {
				return nil
			}
			return json.Unmarshal(data, out)
		}
		if attempt < maxAttempts && retryable(method, status) {
			if err := a.sleep(ctx); err != nil {
				return err
			}
			continue
		}
		msg := flow.Redact(string(data))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return &APIError{Method: method, Path: path, Status: status, Body: msg}
	}
}

func (a *API) send(ctx context.Context, method, base, path string, payload []byte) (int, []byte, error) {
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, body)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.Token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.HTTP.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, data, nil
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

// ListProjects returns the IDs of every active project the caller can see.
func (a *API) ListProjects(ctx context.Context) ([]string, error) {
	var ids []string
	token := ""
	for {
		path := "/v3/projects:search?pageSize=500"
		if token != "" {
			path += "&pageToken=" + url.QueryEscape(token)
		}
		var resp struct {
			Projects []struct {
				ProjectID string `json:"projectId"`
				State     string `json:"state"`
			} `json:"projects"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := a.do(ctx, http.MethodGet, a.URLs.ResourceManager, path, nil, &resp); err != nil {
			return nil, err
		}
		for _, p := range resp.Projects {
			if p.ProjectID != "" && (p.State == "" || p.State == "ACTIVE") {
				ids = append(ids, p.ProjectID)
			}
		}
		if resp.NextPageToken == "" {
			return ids, nil
		}
		token = resp.NextPageToken
	}
}

type operation struct {
	Name  string `json:"name"`
	Done  bool   `json:"done"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// EnableServices enables the given APIs on a project and waits for completion.
func (a *API) EnableServices(ctx context.Context, project string, services []string) error {
	var op operation
	path := "/v1/projects/" + url.PathEscape(project) + "/services:batchEnable"
	if err := a.do(ctx, http.MethodPost, a.URLs.ServiceUsage, path, map[string]any{"serviceIds": services}, &op); err != nil {
		return err
	}
	for i := 0; !op.Done && i < 60; i++ {
		if err := a.sleep(ctx); err != nil {
			return err
		}
		if err := a.do(ctx, http.MethodGet, a.URLs.ServiceUsage, "/v1/"+op.Name, nil, &op); err != nil {
			return err
		}
	}
	if !op.Done {
		return errors.New("timed out waiting for the APIs to be enabled")
	}
	if op.Error != nil {
		return fmt.Errorf("enabling APIs: %s", op.Error.Message)
	}
	return nil
}

// CreateServiceAccount creates the account. It reports false when the account
// already exists, which is not an error.
func (a *API) CreateServiceAccount(ctx context.Context, project, accountID, displayName string) (bool, error) {
	path := "/v1/projects/" + url.PathEscape(project) + "/serviceAccounts"
	body := map[string]any{"accountId": accountID, "serviceAccount": map[string]string{"displayName": displayName}}
	err := a.do(ctx, http.MethodPost, a.URLs.IAM, path, body, nil)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusConflict {
		return false, nil
	}
	return err == nil, err
}

// AddBinding grants role to member on a project. It does nothing when the
// binding already exists. A new service account can take a moment to become
// visible to IAM, and a concurrent change to the policy makes Google Cloud
// answer 409 (the policy changed since it was read), so those rejections are
// retried a few times with a fresh read of the policy.
func (a *API) AddBinding(ctx context.Context, project, role, member string) error {
	var err error
	for range 5 {
		err = a.addBindingOnce(ctx, project, role, member)
		var apiErr *APIError
		if err == nil || !errors.As(err, &apiErr) || (apiErr.Status != http.StatusBadRequest && apiErr.Status != http.StatusNotFound && apiErr.Status != http.StatusConflict) {
			return err
		}
		if serr := a.sleep(ctx); serr != nil {
			return serr
		}
	}
	return err
}

func (a *API) addBindingOnce(ctx context.Context, project, role, member string) error {
	base := "/v3/projects/" + url.PathEscape(project)
	var policy map[string]any
	if err := a.do(ctx, http.MethodPost, a.URLs.ResourceManager, base+":getIamPolicy",
		map[string]any{"options": map[string]any{"requestedPolicyVersion": 3}}, &policy); err != nil {
		return err
	}
	if policy == nil {
		policy = map[string]any{}
	}
	bindings, _ := policy["bindings"].([]any)
	for _, raw := range bindings {
		b, _ := raw.(map[string]any)
		if b["role"] != role || b["condition"] != nil {
			continue
		}
		members, _ := b["members"].([]any)
		for _, m := range members {
			if m == member {
				return nil
			}
		}
		b["members"] = append(members, member)
		return a.do(ctx, http.MethodPost, a.URLs.ResourceManager, base+":setIamPolicy", map[string]any{"policy": policy}, nil)
	}
	policy["bindings"] = append(bindings, map[string]any{"role": role, "members": []any{member}})
	return a.do(ctx, http.MethodPost, a.URLs.ResourceManager, base+":setIamPolicy", map[string]any{"policy": policy}, nil)
}

// Key is a service account key. Credentials holds the key file contents and
// must be kept out of logs and output.
type Key struct {
	// Name is the key's resource name, used to revoke it.
	Name        string
	Credentials []byte
}

// keyNamePattern is the shape of a service account key resource name. It is
// checked before the name is placed in a request path.
var keyNamePattern = regexp.MustCompile(`^projects/[a-z0-9-]+/serviceAccounts/[A-Za-z0-9@._-]+/keys/[A-Za-z0-9_-]+$`)

// CreateKey creates a JSON key for the account.
func (a *API) CreateKey(ctx context.Context, project, email string) (Key, error) {
	path := "/v1/projects/" + url.PathEscape(project) + "/serviceAccounts/" + url.PathEscape(email) + "/keys"
	var resp struct {
		Name           string `json:"name"`
		PrivateKeyData string `json:"privateKeyData"`
	}
	body := map[string]string{"keyAlgorithm": "KEY_ALG_RSA_2048", "privateKeyType": "TYPE_GOOGLE_CREDENTIALS_FILE"}
	if err := a.do(ctx, http.MethodPost, a.URLs.IAM, path, body, &resp); err != nil {
		return Key{}, err
	}
	creds, err := base64.StdEncoding.DecodeString(resp.PrivateKeyData)
	if err != nil || len(creds) == 0 {
		return Key{}, errors.New("the key response held no credentials")
	}
	return Key{Name: resp.Name, Credentials: creds}, nil
}

// DeleteKey revokes a key created by CreateKey. A key that is already gone is
// not an error.
func (a *API) DeleteKey(ctx context.Context, name string) error {
	if !keyNamePattern.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("refusing to delete a key with an unexpected name %q", name)
	}
	err := a.do(ctx, http.MethodDelete, a.URLs.IAM, "/v1/"+name, nil, nil)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
		return nil
	}
	return err
}

// TestPermissions implements PermissionTester through the Resource Manager
// testIamPermissions call.
func (a *API) TestPermissions(ctx context.Context, scope Scope, permissions []string) ([]string, error) {
	var collection string
	switch scope.Kind {
	case ScopeProject:
		collection = "projects"
	case ScopeFolder:
		collection = "folders"
	case ScopeOrganization:
		collection = "organizations"
	default:
		return nil, fmt.Errorf("unknown scope kind %q", scope.Kind)
	}
	var resp struct {
		Permissions []string `json:"permissions"`
	}
	path := "/v3/" + collection + "/" + url.PathEscape(scope.ID) + ":testIamPermissions"
	if err := a.do(ctx, http.MethodPost, a.URLs.ResourceManager, path, map[string]any{"permissions": permissions}, &resp); err != nil {
		return nil, err
	}
	return resp.Permissions, nil
}
