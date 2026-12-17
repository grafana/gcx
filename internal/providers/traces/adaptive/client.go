package traces

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers"
)

const (
	policiesPath             = "/adaptive-traces/api/v1/policies"
	policyByIDPathFmt        = policiesPath + "/%s"
	recommendationsPath      = "/adaptive-traces/api/v1/recommendations"
	recommendationApplyFmt   = recommendationsPath + "/%s/apply"
	recommendationDismissFmt = recommendationsPath + "/%s/dismiss"
	configPath               = "/adaptive-traces/api/v1/config"
)

// Client is an HTTP client for the Adaptive Traces API.
type Client struct {
	baseURL    string
	tenantID   int
	apiToken   string
	httpClient *http.Client
}

// NewClient creates a new Adaptive Traces client.
func NewClient(baseURL string, tenantID int, apiToken string, httpClient *http.Client) *Client {
	return &Client{
		baseURL:    strings.TrimRight(baseURL, "/"),
		tenantID:   tenantID,
		apiToken:   apiToken,
		httpClient: httpClient,
	}
}

// ListPolicies returns all sampling policies.
func (c *Client) ListPolicies(ctx context.Context) ([]Policy, error) {
	resp, err := c.doRequest(ctx, http.MethodGet, policiesPath, nil)
	if err != nil {
		return nil, fmt.Errorf("listing policies: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("adaptive-traces: list policies: %w", handleErrorResponse(resp))
	}

	var policies []Policy
	if err := json.NewDecoder(resp.Body).Decode(&policies); err != nil {
		return nil, fmt.Errorf("decoding policy list: %w", err)
	}

	if policies == nil {
		return []Policy{}, nil
	}

	return policies, nil
}

// GetPolicy returns a single policy by ID.
func (c *Client) GetPolicy(ctx context.Context, id string) (*Policy, error) {
	resp, err := c.doRequest(ctx, http.MethodGet, fmt.Sprintf(policyByIDPathFmt, url.PathEscape(id)), nil)
	if err != nil {
		return nil, fmt.Errorf("getting policy %q: %w", id, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("adaptive-traces: get policy: %w", handleErrorResponse(resp))
	}

	var policy Policy
	if err := json.NewDecoder(resp.Body).Decode(&policy); err != nil {
		return nil, fmt.Errorf("decoding policy: %w", err)
	}

	return &policy, nil
}

// CreatePolicy creates a new sampling policy.
func (c *Client) CreatePolicy(ctx context.Context, p *Policy) (*Policy, error) {
	body, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("marshalling policy: %w", err)
	}

	resp, err := c.doRequest(ctx, http.MethodPost, policiesPath, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("creating policy: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("adaptive-traces: create policy: %w", handleErrorResponse(resp))
	}

	var created Policy
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		return nil, fmt.Errorf("decoding created policy: %w", err)
	}

	return &created, nil
}

// UpdatePolicy updates an existing sampling policy by ID.
func (c *Client) UpdatePolicy(ctx context.Context, id string, p *Policy) (*Policy, error) {
	body, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("marshalling policy: %w", err)
	}

	resp, err := c.doRequest(ctx, http.MethodPut, fmt.Sprintf(policyByIDPathFmt, url.PathEscape(id)), bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("updating policy %q: %w", id, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("adaptive-traces: update policy: %w", handleErrorResponse(resp))
	}

	var updated Policy
	if err := json.NewDecoder(resp.Body).Decode(&updated); err != nil {
		return nil, fmt.Errorf("decoding updated policy: %w", err)
	}

	return &updated, nil
}

// DeletePolicy deletes a sampling policy by ID.
func (c *Client) DeletePolicy(ctx context.Context, id string) error {
	resp, err := c.doRequest(ctx, http.MethodDelete, fmt.Sprintf(policyByIDPathFmt, url.PathEscape(id)), nil)
	if err != nil {
		return fmt.Errorf("deleting policy %q: %w", id, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("adaptive-traces: delete policy: %w", handleErrorResponse(resp))
	}

	return nil
}

// ListRecommendations returns all sampling recommendations.
func (c *Client) ListRecommendations(ctx context.Context) ([]Recommendation, error) {
	resp, err := c.doRequest(ctx, http.MethodGet, recommendationsPath, nil)
	if err != nil {
		return nil, fmt.Errorf("listing recommendations: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("adaptive-traces: list recommendations: %w", handleErrorResponse(resp))
	}

	var recs []Recommendation
	if err := json.NewDecoder(resp.Body).Decode(&recs); err != nil {
		return nil, fmt.Errorf("decoding recommendation list: %w", err)
	}

	if recs == nil {
		return []Recommendation{}, nil
	}

	return recs, nil
}

// ApplyRecommendation applies a recommendation by ID.
func (c *Client) ApplyRecommendation(ctx context.Context, id string) error {
	resp, err := c.doRequest(ctx, http.MethodPost, fmt.Sprintf(recommendationApplyFmt, url.PathEscape(id)), nil)
	if err != nil {
		return fmt.Errorf("applying recommendation %q: %w", id, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("adaptive-traces: apply recommendation: %w", handleErrorResponse(resp))
	}

	return nil
}

// DismissRecommendation dismisses a recommendation by ID.
func (c *Client) DismissRecommendation(ctx context.Context, id string) error {
	resp, err := c.doRequest(ctx, http.MethodPost, fmt.Sprintf(recommendationDismissFmt, url.PathEscape(id)), nil)
	if err != nil {
		return fmt.Errorf("dismissing recommendation %q: %w", id, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("adaptive-traces: dismiss recommendation: %w", handleErrorResponse(resp))
	}

	return nil
}

// GetConfig returns the Adaptive Traces tenant configuration.
func (c *Client) GetConfig(ctx context.Context) (Config, error) {
	resp, err := c.doRequest(ctx, http.MethodGet, configPath, nil)
	if err != nil {
		return nil, fmt.Errorf("getting config: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("adaptive-traces: get config: %w", configErrorResponse(resp))
	}

	var cfg Config
	if err := json.NewDecoder(resp.Body).Decode(&cfg); err != nil {
		return nil, fmt.Errorf("decoding config: %w", err)
	}
	if cfg == nil {
		cfg = Config{}
	}
	return cfg, nil
}

// UpdateConfig replaces the Adaptive Traces tenant configuration with a PUT.
// The API resets every writable field missing from cfg to its default, so cfg
// must be the complete desired document.
func (c *Client) UpdateConfig(ctx context.Context, cfg Config) error {
	// OTTL conditions are full of < and >; HTML escaping would turn each into a
	// six-byte \u003c sequence and push a payload under gcx's cap over the API's.
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(cfg); err != nil {
		return fmt.Errorf("marshalling config: %w", err)
	}

	resp, err := c.doRequest(ctx, http.MethodPut, configPath, &body)
	if err != nil {
		return fmt.Errorf("updating config: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("adaptive-traces: update config: %w", configErrorResponse(resp))
	}

	return nil
}

// maxConfigErrorBodyBytes caps how much of a failed config response is read.
const maxConfigErrorBodyBytes = 1 << 20

// codeTenantNotFound is the error code the API returns, with a 404, for a stack
// that has no Adaptive Traces tenant.
const codeTenantNotFound = "tenant_not_found"

// errTenantNotFound matches a config response carrying codeTenantNotFound.
var errTenantNotFound = errors.New("the Adaptive Traces API has no tenant for this stack")

// configErrorResponse returns the shared typed HTTP error for a failed config
// request. When the API reports a missing tenant, the error also matches
// errTenantNotFound; the error code is the stable signal, not the message text.
func configErrorResponse(resp *http.Response) error {
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxConfigErrorBodyBytes))
	if err != nil {
		return fmt.Errorf("%w (could not read body: %w)", providers.FormatError(resp.StatusCode, nil), err)
	}

	statusErr := providers.FormatError(resp.StatusCode, body)
	if typed, ok := errors.AsType[*gcxerrors.HTTPStatusError](statusErr); ok {
		typed.ContentType = resp.Header.Get("Content-Type")
	}

	var apiErr struct {
		Code string `json:"code"`
	}
	if resp.StatusCode == http.StatusNotFound && json.Unmarshal(body, &apiErr) == nil && apiErr.Code == codeTenantNotFound {
		return fmt.Errorf("%w: %w", errTenantNotFound, statusErr)
	}
	return statusErr
}

func (c *Client) doRequest(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}

	req.SetBasicAuth(strconv.Itoa(c.tenantID), c.apiToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("executing request: %w", err)
	}

	return resp, nil
}

// handleErrorResponse reads the error response body and returns an error.
func handleErrorResponse(resp *http.Response) error {
	body, _ := io.ReadAll(resp.Body)
	return fmt.Errorf("unexpected status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
}
