package prometheus

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/httputils"
	"github.com/grafana/gcx/internal/query/grafanaquery"
	"github.com/grafana/gcx/internal/queryerror"
	"k8s.io/client-go/rest"
)

// Client is a client for executing Prometheus queries via Grafana's datasource API.
type Client struct {
	restConfig  config.NamespacedRESTConfig
	httpClient  *http.Client
	queryClient *grafanaquery.Client
}

// NewClient creates a new Prometheus query client.
func NewClient(cfg config.NamespacedRESTConfig) (*Client, error) {
	httpClient, err := rest.HTTPClientFor(&cfg.Config)
	if err != nil {
		return nil, fmt.Errorf("failed to create HTTP client: %w", err)
	}

	return &Client{
		restConfig:  cfg,
		httpClient:  httpClient,
		queryClient: grafanaquery.NewClientWithHTTPClient(cfg, httpClient),
	}, nil
}

// Query executes a Prometheus query against the specified datasource.
func (c *Client) Query(ctx context.Context, datasourceUID string, req QueryRequest) (*QueryResponse, error) {
	maxDataPoints, err := req.maxDataPoints()
	if err != nil {
		return nil, err
	}
	// Build the query object with datasource info
	query := map[string]any{
		"refId": "A",
		"datasource": map[string]any{
			"type": "prometheus",
			"uid":  datasourceUID,
		},
		"expr":       req.Query,
		"intervalMs": 60000,
	}

	// Determine time range
	var from, to string
	if req.IsRange() {
		from = strconv.FormatInt(req.Start.UnixMilli(), 10)
		to = strconv.FormatInt(req.End.UnixMilli(), 10)
		if req.Step > 0 {
			query["intervalMs"] = req.Step.Milliseconds()
			// Grafana otherwise selects a coarser interval from its default point budget.
			query["maxDataPoints"] = maxDataPoints
		}
	} else {
		query["instant"] = true
		if !req.Start.IsZero() {
			// Instant query at a specific time
			ts := strconv.FormatInt(req.Start.UnixMilli(), 10)
			from = ts
			to = ts
		} else {
			from = "now-1m"
			to = "now"
		}
	}

	// Build request body
	bodyMap := map[string]any{
		"queries": []any{query},
		"from":    from,
		"to":      to,
	}

	body, err := json.Marshal(bodyMap)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}

	respBody, err := c.queryClient.Execute(ctx, body, "prometheus", "query")
	if err != nil {
		return nil, err
	}

	// Parse the Grafana datasource response format
	var grafanaResp GrafanaQueryResponse
	if err := json.Unmarshal(respBody, &grafanaResp); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}

	// Check for errors in the response
	if result, ok := grafanaResp.Results["A"]; ok {
		if result.Error != "" {
			status := result.Status
			if status == 0 {
				status = http.StatusBadRequest
			}
			return nil, queryerror.New("prometheus", "query", status, result.Error, result.ErrorSource)
		}
	}

	// Convert to Prometheus-style response. Pass the request intent so the result
	// type reflects what was asked (range -> matrix, instant -> vector), not the
	// shape of the data that came back.
	result := convertGrafanaResponse(&grafanaResp, req.IsRange())
	if req.IsRange() && req.Step > 0 {
		result.setResolution(req.Step)
	}
	return result, nil
}

// Labels returns all label names. Optional match selectors scope the result
// to labels present on matching series. A zero start or end omits that bound,
// leaving it to the backend's default.
func (c *Client) Labels(ctx context.Context, datasourceUID string, match []string, start, end time.Time) (*LabelsResponse, error) {
	apiPath := c.buildLabelsPath(datasourceUID)

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.restConfig.Host+apiPath, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	addMatchParams(httpReq, match)
	addRangeParams(httpReq, start, end)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to get labels: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputils.ReadResponseBody(resp.Body, httputils.DefaultResponseLimit)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, queryerror.FromBody("prometheus", "labels query", resp.StatusCode, respBody)
	}

	var result LabelsResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}

	return &result, nil
}

// LabelValues returns values for a specific label. Optional match selectors
// scope the result to values present on matching series. A zero start or end
// omits that bound, leaving it to the backend's default.
func (c *Client) LabelValues(ctx context.Context, datasourceUID, labelName string, match []string, start, end time.Time) (*LabelsResponse, error) {
	apiPath := c.buildLabelValuesPath(datasourceUID, labelName)

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.restConfig.Host+apiPath, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	addMatchParams(httpReq, match)
	addRangeParams(httpReq, start, end)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to get label values: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputils.ReadResponseBody(resp.Body, httputils.DefaultResponseLimit)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, queryerror.FromBody("prometheus", "label values query", resp.StatusCode, respBody)
	}

	var result LabelsResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}

	return &result, nil
}

// Metadata returns metric metadata.
func (c *Client) Metadata(ctx context.Context, datasourceUID string, metric string) (*MetadataResponse, error) {
	apiPath := c.buildMetadataPath(datasourceUID)

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.restConfig.Host+apiPath, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	if metric != "" {
		q := httpReq.URL.Query()
		q.Set("metric", metric)
		httpReq.URL.RawQuery = q.Encode()
	}

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to get metadata: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputils.ReadResponseBody(resp.Body, httputils.DefaultResponseLimit)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, queryerror.FromBody("prometheus", "metadata query", resp.StatusCode, respBody)
	}

	var result MetadataResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}

	return &result, nil
}

// addMatchParams appends each selector as a match[] query parameter.
func addMatchParams(httpReq *http.Request, match []string) {
	if len(match) == 0 {
		return
	}
	q := httpReq.URL.Query()
	for _, m := range match {
		q.Add("match[]", m)
	}
	httpReq.URL.RawQuery = q.Encode()
}

// addRangeParams sets start and end in Unix seconds, keeping milliseconds
// (Prometheus' own precision). A zero bound is omitted.
func addRangeParams(httpReq *http.Request, start, end time.Time) {
	if start.IsZero() && end.IsZero() {
		return
	}
	q := httpReq.URL.Query()
	if !start.IsZero() {
		q.Set("start", unixSeconds(start))
	}
	if !end.IsZero() {
		q.Set("end", unixSeconds(end))
	}
	httpReq.URL.RawQuery = q.Encode()
}

func unixSeconds(t time.Time) string {
	// Round, not truncate: a fractional Unix input arrives a few nanoseconds
	// short of its millisecond because it passes through a float.
	return strconv.FormatFloat(float64(t.Round(time.Millisecond).UnixMilli())/1000, 'f', -1, 64)
}

func (c *Client) buildLabelsPath(datasourceUID string) string {
	return fmt.Sprintf("/api/datasources/uid/%s/resources/api/v1/labels", url.PathEscape(datasourceUID))
}

func (c *Client) buildLabelValuesPath(datasourceUID, labelName string) string {
	return fmt.Sprintf("/api/datasources/uid/%s/resources/api/v1/label/%s/values",
		url.PathEscape(datasourceUID), url.PathEscape(labelName))
}

func (c *Client) buildMetadataPath(datasourceUID string) string {
	return fmt.Sprintf("/api/datasources/uid/%s/resources/api/v1/metadata", url.PathEscape(datasourceUID))
}
