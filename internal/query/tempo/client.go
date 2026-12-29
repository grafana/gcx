package tempo

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/httputils"
	"github.com/grafana/gcx/internal/queryerror"
	"k8s.io/client-go/rest"
)

// Client is a client for executing Tempo queries via Grafana's datasource proxy API.
type Client struct {
	restConfig config.NamespacedRESTConfig
	httpClient *http.Client
}

// NewClient creates a new Tempo query client.
func NewClient(cfg config.NamespacedRESTConfig) (*Client, error) {
	httpClient, err := rest.HTTPClientFor(&cfg.Config)
	if err != nil {
		return nil, fmt.Errorf("failed to create HTTP client: %w", err)
	}

	return &Client{
		restConfig: cfg,
		httpClient: httpClient,
	}, nil
}

// Search searches for traces matching a TraceQL query.
func (c *Client) Search(ctx context.Context, datasourceUID string, req SearchRequest) (*SearchResponse, error) {
	respBody, err := c.doSearch(ctx, datasourceUID, req.Query, req.Start, req.End, req.Limit, 0, "search query")
	if err != nil {
		return nil, err
	}

	var result SearchResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}

	return &result, nil
}

// SearchSpans runs a TraceQL span search with ExceptionsSpansPerTrace spans
// per span set, the same Tempo parameter the datasource plugin sends for
// tableType=spans.
func (c *Client) SearchSpans(ctx context.Context, datasourceUID string, req SpanSearchRequest) (*SpanSearchResponse, error) {
	respBody, err := c.doSearch(ctx, datasourceUID, req.Query, req.Start, req.End, req.Limit, ExceptionsSpansPerTrace, "span search")
	if err != nil {
		return nil, err
	}

	var result SpanSearchResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}

	return &result, nil
}

func (c *Client) doSearch(ctx context.Context, datasourceUID, query string, start, end time.Time, limit, spss int, operation string) ([]byte, error) {
	apiPath := c.buildResourcePath(datasourceUID, "api/search")

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.restConfig.Host+apiPath, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	q := httpReq.URL.Query()
	if query != "" {
		q.Set("q", query)
	}
	if !start.IsZero() {
		q.Set("start", strconv.FormatInt(start.Unix(), 10))
	}
	if !end.IsZero() {
		q.Set("end", strconv.FormatInt(end.Unix(), 10))
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if spss > 0 {
		q.Set("spss", strconv.Itoa(spss))
	}
	httpReq.URL.RawQuery = q.Encode()

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to search traces: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputils.ReadResponseBody(resp.Body, httputils.DefaultResponseLimit)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, queryerror.FromBody("tempo", operation, resp.StatusCode, respBody)
	}

	return respBody, nil
}

// GetTrace retrieves a trace by its ID.
func (c *Client) GetTrace(ctx context.Context, datasourceUID string, req GetTraceRequest) (*GetTraceResponse, error) {
	apiPath := c.buildResourcePath(datasourceUID, "api/v2/traces/"+url.PathEscape(req.TraceID))

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.restConfig.Host+apiPath, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	q := httpReq.URL.Query()
	if !req.Start.IsZero() {
		q.Set("start", strconv.FormatInt(req.Start.Unix(), 10))
	}
	if !req.End.IsZero() {
		q.Set("end", strconv.FormatInt(req.End.Unix(), 10))
	}
	if req.Query != "" {
		q.Set("q", req.Query)
		if req.KeepHierarchy != nil {
			q.Set("keep_hierarchy", strconv.FormatBool(*req.KeepHierarchy))
		}
		if req.MatchDepth != nil {
			q.Set("match_depth", strconv.Itoa(*req.MatchDepth))
		}
		if req.AncestorDepth != nil {
			q.Set("ancestor_depth", strconv.Itoa(*req.AncestorDepth))
		}
	}
	q.Set("span_pruning", strconv.FormatBool(req.SpanPruning))
	if req.SpanPruningGroupBy != "" {
		q.Set("span_pruning_group_by", req.SpanPruningGroupBy)
	}
	if req.SpanPruningMinSpans != nil {
		q.Set("span_pruning_min_spans", strconv.Itoa(*req.SpanPruningMinSpans))
	}
	if req.SpanPruningMaxParentDepth != nil {
		q.Set("span_pruning_max_parent_depth", strconv.Itoa(*req.SpanPruningMaxParentDepth))
	}
	httpReq.URL.RawQuery = q.Encode()

	if req.LLMFormat {
		httpReq.Header.Set("Accept", AcceptLLM)
	}

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to get trace: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputils.ReadResponseBody(resp.Body, httputils.DefaultResponseLimit)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, queryerror.FromBody("tempo", "get trace", resp.StatusCode, respBody)
	}

	var result GetTraceResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}

	return &result, nil
}

// Tags returns all trace tag names, optionally filtered by scope and query.
func (c *Client) Tags(ctx context.Context, datasourceUID string, req TagsRequest) (*TagsResponse, error) {
	apiPath := c.buildResourcePath(datasourceUID, "api/v2/search/tags")

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.restConfig.Host+apiPath, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	q := httpReq.URL.Query()
	if req.Scope != "" {
		q.Set("scope", req.Scope)
	}
	if req.Query != "" {
		q.Set("q", req.Query)
	}
	setRangeParams(q, req.Start, req.End)
	httpReq.URL.RawQuery = q.Encode()

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to get tags: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputils.ReadResponseBody(resp.Body, httputils.DefaultResponseLimit)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, queryerror.FromBody("tempo", "tags query", resp.StatusCode, respBody)
	}

	var result TagsResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}

	return &result, nil
}

// TagValues returns values for a specific trace tag.
func (c *Client) TagValues(ctx context.Context, datasourceUID string, req TagValuesRequest) (*TagValuesResponse, error) {
	identifier := traceQLIdentifier(req.Tag, req.Scope)
	apiPath := c.buildResourcePath(datasourceUID, "api/v2/search/tag/"+url.PathEscape(identifier)+"/values")

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.restConfig.Host+apiPath, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	q := httpReq.URL.Query()
	if req.Query != "" {
		q.Set("q", req.Query)
	}
	setRangeParams(q, req.Start, req.End)
	httpReq.URL.RawQuery = q.Encode()

	if req.LLMFormat {
		httpReq.Header.Set("Accept", AcceptLLM)
	}

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to get tag values: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputils.ReadResponseBody(resp.Body, httputils.DefaultResponseLimit)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, queryerror.FromBody("tempo", "tag values query", resp.StatusCode, respBody)
	}

	llmContentType := isLLMContentType(resp.Header.Get("Content-Type"))
	result, err := decodeTagValuesResponse(respBody, llmContentType)
	if err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}
	result.LLMFormat = req.LLMFormat || llmContentType

	return result, nil
}

// MetricsRange executes a TraceQL metrics range query.
func (c *Client) MetricsRange(ctx context.Context, datasourceUID string, req MetricsRequest) (*MetricsResponse, error) {
	apiPath := c.buildResourcePath(datasourceUID, "api/metrics/query_range")

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.restConfig.Host+apiPath, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	q := httpReq.URL.Query()
	q.Set("query", req.Query)
	if !req.Start.IsZero() {
		q.Set("start", strconv.FormatInt(req.Start.Unix(), 10))
	}
	if !req.End.IsZero() {
		q.Set("end", strconv.FormatInt(req.End.Unix(), 10))
	}
	if req.Step != "" {
		q.Set("step", req.Step)
	}
	httpReq.URL.RawQuery = q.Encode()

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to query metrics: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputils.ReadResponseBody(resp.Body, httputils.DefaultResponseLimit)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, queryerror.FromBody("tempo", "metrics query", resp.StatusCode, respBody)
	}

	var result MetricsResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}
	result.Instant = false

	return &result, nil
}

// MetricsInstant executes a TraceQL metrics instant query.
func (c *Client) MetricsInstant(ctx context.Context, datasourceUID string, req MetricsRequest) (*MetricsResponse, error) {
	apiPath := c.buildResourcePath(datasourceUID, "api/metrics/query")

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.restConfig.Host+apiPath, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	q := httpReq.URL.Query()
	q.Set("query", req.Query)
	if !req.Start.IsZero() {
		q.Set("start", strconv.FormatInt(req.Start.Unix(), 10))
	}
	if !req.End.IsZero() {
		q.Set("end", strconv.FormatInt(req.End.Unix(), 10))
	}
	httpReq.URL.RawQuery = q.Encode()

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to query metrics: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputils.ReadResponseBody(resp.Body, httputils.DefaultResponseLimit)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, queryerror.FromBody("tempo", "metrics query", resp.StatusCode, respBody)
	}

	var result MetricsResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}
	result.Instant = true

	return &result, nil
}

// Diff compares two traces (base vs compare) via the Tempo trace-diff API.
// Delta semantics are compare - base (B - A). The endpoint is experimental and
// Grafana Cloud-only; when it is absent the datasource proxy returns a non-2xx
// status, which the caller maps to an actionable error.
func (c *Client) Diff(ctx context.Context, datasourceUID string, req DiffRequest) (DiffResponse, error) {
	apiPath := c.buildResourcePath(datasourceUID, "api/v2/traces/diff")

	payload := diffPayload{
		Base:    diffTarget{TraceID: req.BaseTraceID},
		Compare: diffTarget{TraceID: req.CompareTraceID},
	}
	if !req.Start.IsZero() {
		payload.Base.Start = req.Start.Unix()
		payload.Compare.Start = req.Start.Unix()
	}
	if !req.End.IsZero() {
		payload.Base.End = req.End.Unix()
		payload.Compare.End = req.End.Unix()
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("failed to encode diff request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.restConfig.Host+apiPath, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to diff traces: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputils.ReadResponseBody(resp.Body, httputils.DefaultResponseLimit)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		// The trace-diff endpoint is experimental and Grafana Cloud-only; carry
		// those facts so the CLI can explain a route-absent failure clearly.
		return nil, queryerror.FromBody("tempo", "trace diff", resp.StatusCode, respBody).WithAvailability(true, true)
	}

	var result DiffResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}

	return result, nil
}

// tempoDefaultMaxSearch is Tempo's default limit on a search window.
const tempoDefaultMaxSearch = 7 * 24 * time.Hour

// setRangeParams sets start and end in whole Unix seconds. A zero bound is
// omitted. The start rounds down and the end rounds up, so the range still
// covers what was asked. If that pushes a range of 7 days or less over Tempo's
// default search limit, the end is pulled back to the limit. A range that would
// collapse to one second gets an end one second after the start. Tempo reads a
// start or end of 0 as "not set", so a start at or before the epoch goes out as 1.
func setRangeParams(q url.Values, start, end time.Time) {
	var startSec int64
	if !start.IsZero() {
		startSec = max(start.Unix(), 1)
		q.Set("start", strconv.FormatInt(startSec, 10))
	}
	if !end.IsZero() {
		q.Set("end", strconv.FormatInt(max(endSeconds(start, end, startSec), 1), 10))
	}
}

// endSeconds rounds end up to whole seconds, then applies the collapse and
// search-limit rules of setRangeParams. startSec is 0 when there is no start.
func endSeconds(start, end time.Time, startSec int64) int64 {
	endSec := end.Unix()
	if end.Nanosecond() > 0 {
		endSec++
	}
	if startSec == 0 {
		return endSec
	}
	if endSec <= startSec && !end.Before(start) {
		endSec = startSec + 1
	}
	limit := int64(tempoDefaultMaxSearch / time.Second)
	if end.Sub(start) <= tempoDefaultMaxSearch && endSec-startSec > limit {
		endSec = startSec + limit
	}
	return endSec
}

func (c *Client) buildResourcePath(datasourceUID, resourcePath string) string {
	return fmt.Sprintf("/api/datasources/proxy/uid/%s/%s",
		datasourceUID, resourcePath)
}

func decodeTagValuesResponse(data []byte, llmContentType bool) (*TagValuesResponse, error) {
	if llmContentType {
		return decodeLLMTagValuesResponse(data)
	}
	return decodeStandardTagValuesResponse(data)
}

func isLLMContentType(contentType string) bool {
	mediaType := strings.TrimSpace(strings.ToLower(contentType))
	if i := strings.IndexByte(mediaType, ';'); i >= 0 {
		mediaType = strings.TrimSpace(mediaType[:i])
	}
	return mediaType == AcceptLLM || mediaType == AcceptLLM+"+json"
}

// traceQLIdentifier constructs a fully-qualified TraceQL identifier.
// If tag already contains a known scope prefix (e.g. "resource.service.name"), it is returned as-is.
// Otherwise, if scope is provided, it prepends the scope (e.g. scope="resource", tag="service.name" -> "resource.service.name").
func traceQLIdentifier(tag, scope string) string {
	if scope == "" {
		return tag
	}
	for _, s := range tagScopes {
		if strings.HasPrefix(tag, s+".") {
			return tag
		}
	}
	return scope + "." + tag
}
