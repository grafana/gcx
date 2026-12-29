package loki

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"time"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/httputils"
	"github.com/grafana/gcx/internal/query/dataframe"
	"github.com/grafana/gcx/internal/query/grafanaquery"
	"github.com/grafana/gcx/internal/queryerror"
	"k8s.io/client-go/rest"
)

// queryTagsHeader carries Loki query tags. Loki records "Source=<value>" in its
// query logs, which is how gcx traffic is identified for requests to
// /api/datasources/.../resources paths. For /api/ds/query requests, this has no
// effect (loki reads the source from the request body instead).
const queryTagsHeader = "X-Query-Tags"

// queryTagsTransport tags every Loki request as coming from gcx unless the
// caller already set tags.
type queryTagsTransport struct {
	base http.RoundTripper
}

func (t *queryTagsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	if req.Header.Get(queryTagsHeader) != "" {
		return base.RoundTrip(req)
	}
	clone := req.Clone(req.Context())
	clone.Header.Set(queryTagsHeader, "Source=gcx")
	return base.RoundTrip(clone)
}

type Client struct {
	restConfig  config.NamespacedRESTConfig
	httpClient  *http.Client
	queryClient *grafanaquery.Client
}

var contentFields = map[string]bool{ //nolint:gochecknoglobals // constant-like lookup table
	"Line": true, "line": true, "body": true, "Body": true, "value": true,
}

func NewClient(cfg config.NamespacedRESTConfig) (*Client, error) {
	httpClient, err := rest.HTTPClientFor(&cfg.Config)
	if err != nil {
		return nil, fmt.Errorf("failed to create HTTP client: %w", err)
	}

	httpClient.Transport = &queryTagsTransport{base: httpClient.Transport}

	return &Client{
		restConfig:  cfg,
		httpClient:  httpClient,
		queryClient: grafanaquery.NewClientWithHTTPClient(cfg, httpClient),
	}, nil
}

func (c *Client) Query(ctx context.Context, datasourceUID string, req QueryRequest) (*QueryResponse, error) {
	body, err := buildLogQueryBody(datasourceUID, req)
	if err != nil {
		return nil, err
	}

	grafanaResp, err := c.executeQuery(ctx, body, "query")
	if err != nil {
		return nil, err
	}

	for _, frame := range grafanaResp.Results["A"].Frames {
		var hasTime, hasValue, hasLine bool
		for _, field := range frame.Schema.Fields {
			hasTime = hasTime || field.Type == "time"
			hasValue = hasValue || field.Type == "number"
			hasLine = hasLine || contentFields[field.Name]
		}
		if hasTime && hasValue && !hasLine {
			return nil, errors.New("query returned metrics instead of log streams; use `gcx logs metrics` with the same datasource and expression")
		}
	}

	return convertGrafanaResponse(grafanaResp), nil
}

// MetricQuery executes a metric LogQL query and returns a Prometheus-compatible time-series response.
// Metric LogQL expressions (e.g., rate, count_over_time) return time-series data rather than log streams.
func (c *Client) MetricQuery(ctx context.Context, datasourceUID string, req QueryRequest) (*MetricQueryResponse, error) {
	body, err := buildMetricQueryBody(datasourceUID, req)
	if err != nil {
		return nil, err
	}

	grafanaResp, err := c.executeQuery(ctx, body, "metric query")
	if err != nil {
		return nil, err
	}

	return convertMetricResponse(grafanaResp, req.IsRange()), nil
}

// buildLogQueryBody builds the request body for a log query. Loki rejects
// instant log queries, so a log query with no time range runs as a range query
// over the last minute.
func buildLogQueryBody(datasourceUID string, req QueryRequest) ([]byte, error) {
	return queryBody(datasourceUID, req, "range", req.Limit)
}

// buildMetricQueryBody builds the request body for a metric query. With no
// time range it is an instant query. Line limits do not apply.
func buildMetricQueryBody(datasourceUID string, req QueryRequest) ([]byte, error) {
	queryType := "instant"
	if req.IsRange() {
		queryType = "range"
	}
	return queryBody(datasourceUID, req, queryType, 0)
}

// queryBody builds the Grafana datasource query API request body. Grafana's
// Loki datasource reads queryType and ignores the legacy instant field. With no
// time range the request covers the last minute: Grafana evaluates an instant
// query at "to", and "from" still feeds $__range and the step. A maxLines of 0
// omits the field.
func queryBody(datasourceUID string, req QueryRequest, queryType string, maxLines int) ([]byte, error) {
	query := map[string]any{
		"refId": "A",
		"datasource": map[string]any{
			"type": "loki",
			"uid":  datasourceUID,
		},
		"expr":                req.Query,
		"intervalMs":          60000,
		"queryType":           queryType,
		"supportingQueryType": "gcx",
	}
	from, to := "now-1m", "now"
	if req.IsRange() {
		from = strconv.FormatInt(req.Start.UnixMilli(), 10)
		to = strconv.FormatInt(req.End.UnixMilli(), 10)
		if req.Step > 0 {
			query["intervalMs"] = req.Step.Milliseconds()
		}
	}
	if maxLines > 0 {
		query["maxLines"] = maxLines
	}

	body, err := json.Marshal(map[string]any{
		"queries": []any{query},
		"from":    from,
		"to":      to,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}
	return body, nil
}

// executeQuery posts body to Grafana's datasource query API (fallback to the
// legacy endpoint is handled by grafanaquery.Client) and decodes the envelope,
// translating an embedded query-level error into a typed API error.
func (c *Client) executeQuery(ctx context.Context, body []byte, operation string) (*GrafanaQueryResponse, error) {
	respBody, err := c.queryClient.Execute(ctx, body, "loki", operation)
	if err != nil {
		return nil, err
	}

	var grafanaResp GrafanaQueryResponse
	if err := json.Unmarshal(respBody, &grafanaResp); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}

	if result, ok := grafanaResp.Results["A"]; ok {
		if result.Error != "" {
			status := result.Status
			if status == 0 {
				status = http.StatusBadRequest
			}
			return nil, queryerror.New("loki", operation, status, result.Error, result.ErrorSource)
		}
	}

	return &grafanaResp, nil
}

// Labels returns all label names. An optional query (LogQL stream selector)
// scopes the result to matching streams; empty means unscoped.
func (c *Client) Labels(ctx context.Context, datasourceUID, query string) (*LabelsResponse, error) {
	return c.LabelsInRange(ctx, datasourceUID, query, time.Time{}, time.Time{})
}

// LabelsInRange is Labels restricted to streams seen between start and end.
// A zero start or end is omitted, leaving that bound to the backend's default
// label window.
func (c *Client) LabelsInRange(ctx context.Context, datasourceUID, query string, start, end time.Time) (*LabelsResponse, error) {
	apiPath := c.buildLabelsPath(datasourceUID)

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.restConfig.Host+apiPath, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	q := httpReq.URL.Query()
	if query != "" {
		q.Set("query", query)
	}
	setRangeParams(q, start, end)
	httpReq.URL.RawQuery = q.Encode()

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
		return nil, queryerror.FromBody("loki", "labels query", resp.StatusCode, respBody)
	}

	var result LabelsResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}

	return &result, nil
}

// LabelValues returns the values a label takes. An optional query (LogQL
// stream selector) scopes the result to matching streams; empty means unscoped.
// A zero start or end is omitted, leaving that bound to the backend's default
// label window.
func (c *Client) LabelValues(ctx context.Context, datasourceUID, labelName, query string, start, end time.Time) (*LabelsResponse, error) {
	apiPath := c.buildLabelValuesPath(datasourceUID, labelName)

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.restConfig.Host+apiPath, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	q := httpReq.URL.Query()
	if query != "" {
		q.Set("query", query)
	}
	setRangeParams(q, start, end)
	httpReq.URL.RawQuery = q.Encode()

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
		return nil, queryerror.FromBody("loki", "label values query", resp.StatusCode, respBody)
	}

	var result LabelsResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}

	return &result, nil
}

// Series returns the streams matching any of the matchers. A zero start or end
// is omitted, leaving that bound to the backend's default window.
func (c *Client) Series(ctx context.Context, datasourceUID string, matchers []string, start, end time.Time) (*SeriesResponse, error) {
	apiPath := c.buildSeriesPath(datasourceUID)

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.restConfig.Host+apiPath, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	q := httpReq.URL.Query()
	for _, matcher := range matchers {
		q.Add("match[]", matcher)
	}
	setRangeParams(q, start, end)
	httpReq.URL.RawQuery = q.Encode()

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to get series: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputils.ReadResponseBody(resp.Body, httputils.DefaultResponseLimit)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, queryerror.FromBody("loki", "series query", resp.StatusCode, respBody)
	}

	var result SeriesResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}

	return &result, nil
}

// Patterns queries Loki's patterns endpoint for a bare stream selector over the
// given time range; Loki rejects pipeline stages and metric expressions. step
// (a duration like "15s" or a float number of seconds) is optional; pass "" to
// let Loki choose a bucket size.
// Returned patterns carry a gcx-derived totalCount and sort by total descending, then pattern text, rather than backend order.
//
// The result is what the backend retained, not a complete inventory: Loki
// prunes low-volume patterns and caps results, and retention varies by
// deployment. The endpoint needs a Loki version with the patterns API and the
// pattern ingester/querier enabled; when it is unavailable the error is
// returned as-is, never converted to an empty result.
func (c *Client) Patterns(ctx context.Context, datasourceUID, query string, start, end time.Time, step string) (*PatternsResponse, error) {
	if !start.Before(end) {
		return nil, fmt.Errorf("invalid time range: start (%s) must be before end (%s)", start, end)
	}

	apiPath := c.buildPatternsPath(datasourceUID)

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.restConfig.Host+apiPath, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	q := httpReq.URL.Query()
	q.Set("query", query)
	q.Set("start", strconv.FormatInt(start.UnixNano(), 10))
	q.Set("end", strconv.FormatInt(end.UnixNano(), 10))
	if step != "" {
		q.Set("step", step)
	}
	httpReq.URL.RawQuery = q.Encode()

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to get patterns: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := httputils.ReadResponseBody(resp.Body, httputils.DefaultResponseLimit)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		// Experimental: lets the CLI explain an unambiguous route-absent response.
		apiErr := queryerror.FromBody("loki", "patterns query", resp.StatusCode, respBody).WithAvailability(false, true)
		if resp.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%w (HTTP 404 can mean the patterns endpoint is unavailable here: it needs a Loki version with the patterns API and the pattern ingester/querier enabled)", apiErr)
		}
		return nil, apiErr
	}

	var result PatternsResponse
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}

	summarizePatterns(result.Data)
	return &result, nil
}

func summarizePatterns(patterns []Pattern) {
	for i := range patterns {
		var total int64
		for _, sample := range patterns[i].Samples {
			if len(sample) >= 2 {
				total += sample[1]
			}
		}
		patterns[i].TotalCount = total
	}
	sort.Slice(patterns, func(i, j int) bool {
		if patterns[i].TotalCount != patterns[j].TotalCount {
			return patterns[i].TotalCount > patterns[j].TotalCount
		}
		// Break ties by text so backend ordering cannot make identical results awkward to diff.
		return patterns[i].Pattern < patterns[j].Pattern
	})
}

// setRangeParams sets start and end in Unix nanoseconds. A zero bound is
// omitted.
func setRangeParams(q url.Values, start, end time.Time) {
	if !start.IsZero() {
		q.Set("start", formatBound(start))
	}
	if !end.IsZero() {
		q.Set("end", formatBound(end))
	}
}

// formatBound writes t as Unix nanoseconds. Loki reads an integer of ten
// digits or fewer as seconds, so a time that close to the epoch goes out as
// RFC3339 instead.
func formatBound(t time.Time) string {
	ns := strconv.FormatInt(t.UnixNano(), 10)
	if len(ns) <= 10 && ns != "0" {
		return t.UTC().Format(time.RFC3339Nano)
	}
	return ns
}

func (c *Client) buildLabelsPath(datasourceUID string) string {
	return fmt.Sprintf("/api/datasources/uid/%s/resources/labels", url.PathEscape(datasourceUID))
}

func (c *Client) buildLabelValuesPath(datasourceUID, labelName string) string {
	return fmt.Sprintf("/api/datasources/uid/%s/resources/label/%s/values",
		url.PathEscape(datasourceUID), url.PathEscape(labelName))
}

func (c *Client) buildSeriesPath(datasourceUID string) string {
	return fmt.Sprintf("/api/datasources/uid/%s/resources/series", url.PathEscape(datasourceUID))
}

func (c *Client) buildPatternsPath(datasourceUID string) string {
	return fmt.Sprintf("/api/datasources/uid/%s/resources/patterns", url.PathEscape(datasourceUID))
}

func convertGrafanaResponse(grafanaResp *GrafanaQueryResponse) *QueryResponse {
	result := &QueryResponse{
		Status: "success",
		Data: QueryResultData{
			ResultType: "streams",
			Result:     []StreamEntry{},
		},
	}

	grafanaResult, ok := grafanaResp.Results["A"]
	if !ok {
		return result
	}

	for _, frame := range grafanaResult.Frames {
		// Extract stats and notices from frame metadata
		if frame.Schema.Meta != nil {
			frameStats := extractStats(frame.Schema.Meta.Stats)
			if frameStats != nil {
				if result.Data.Stats == nil {
					result.Data.Stats = frameStats
				} else {
					result.Data.Stats.Summary.BytesProcessedPerSecond += frameStats.Summary.BytesProcessedPerSecond
					result.Data.Stats.Summary.LinesProcessedPerSecond += frameStats.Summary.LinesProcessedPerSecond
					result.Data.Stats.Summary.TotalBytesProcessed += frameStats.Summary.TotalBytesProcessed
					result.Data.Stats.Summary.TotalLinesProcessed += frameStats.Summary.TotalLinesProcessed
					result.Data.Stats.Summary.ExecTime += frameStats.Summary.ExecTime
				}
			}
			result.Data.Notices = append(result.Data.Notices, frame.Schema.Meta.Notices...)
		}

		// Find field indices by name
		fieldIndices := make(map[string]int)
		for i, field := range frame.Schema.Fields {
			fieldIndices[field.Name] = i
		}

		labelsIdx, hasLabels := fieldIndices["labels"]

		// labelTypes is a companion field emitted by Grafana's Loki datasource
		// mapping each label name to its category ("I"=indexed, "S"=structured
		// metadata, "P"=parsed). It's absent on older Grafana; -1 means "treat
		// every label as indexed", which preserves the pre-categorization output.
		labelTypesIdx := -1
		if idx, ok := fieldIndices["labelTypes"]; ok {
			labelTypesIdx = idx
		}

		timestampIdx, hasTimestamp := fieldIndices["timestamp"]
		if !hasTimestamp {
			timestampIdx, hasTimestamp = fieldIndices["Time"]
		}

		bodyIdx, hasBody := fieldIndices["body"]
		if !hasBody {
			bodyIdx, hasBody = fieldIndices["Line"]
		}

		// Handle log-lines format (per-line labels in values)
		if hasLabels && hasTimestamp && hasBody {
			convertLogLines(frame, labelsIdx, labelTypesIdx, timestampIdx, bodyIdx, result)
			continue
		}

		// Fallback to legacy format (labels in field metadata)
		convertLegacyFormat(frame, result)
	}

	return result
}

func convertLogLines(frame DataFrame, labelsIdx, labelTypesIdx, timestampIdx, bodyIdx int, result *QueryResponse) {
	if len(frame.Data.Values) <= labelsIdx ||
		len(frame.Data.Values) <= timestampIdx ||
		len(frame.Data.Values) <= bodyIdx {
		return
	}

	labelsValues := frame.Data.Values[labelsIdx]
	timestampValues := frame.Data.Values[timestampIdx]
	bodyValues := frame.Data.Values[bodyIdx]

	var labelTypesValues []any
	if labelTypesIdx >= 0 && labelTypesIdx < len(frame.Data.Values) {
		labelTypesValues = frame.Data.Values[labelTypesIdx]
	}

	numEntries := len(timestampValues)
	if numEntries == 0 {
		return
	}

	// Get nanoseconds array if available
	var nanos []int
	if len(frame.Data.Nanos) > timestampIdx && frame.Data.Nanos[timestampIdx] != nil {
		nanos = frame.Data.Nanos[timestampIdx]
	}

	// Group entries by their INDEXED labels only. Structured metadata (e.g.
	// detected_level) and parsed labels are per-line and often high-cardinality
	// (e.g. a unique execution_id per line); grouping by the merged set would
	// explode one logical stream into one entry per line.
	streamMap := make(map[string]*StreamEntry)
	streamOrder := make([]string, 0)

	for i := range numEntries {
		merged := parseLabels(labelsValues[i])
		var types map[string]string
		if labelTypesValues != nil && i < len(labelTypesValues) {
			types = parseLabels(labelTypesValues[i])
		}
		indexed, structured, parsed := splitLabelsByType(merged, types)

		ts := formatTimestampWithNanos(timestampValues[i], nanos, i)
		body := toString(bodyValues[i])

		key := labelsKey(indexed)
		entry, exists := streamMap[key]
		if !exists {
			entry = &StreamEntry{
				Stream: indexed,
				Values: make([]LogEntry, 0),
			}
			streamMap[key] = entry
			streamOrder = append(streamOrder, key)
		}
		entry.Values = append(entry.Values, LogEntry{
			Timestamp:          ts,
			Line:               body,
			StructuredMetadata: nilIfEmpty(structured),
			Parsed:             nilIfEmpty(parsed),
		})
	}

	for _, key := range streamOrder {
		result.Data.Result = append(result.Data.Result, *streamMap[key])
	}
}

// splitLabelsByType partitions a merged Loki label map into indexed stream
// labels, structured metadata, and query-time parsed labels using Grafana's
// per-line labelTypes categorization ("I"=indexed, "S"=structured metadata,
// "P"=parsed). Keys with no type information — older Grafana that doesn't emit
// labelTypes — default to indexed, preserving the previous (merged) behaviour
// rather than silently moving labels out of the {...}-selectable set.
func splitLabelsByType(labels, types map[string]string) (map[string]string, map[string]string, map[string]string) {
	indexed := make(map[string]string)
	structured := make(map[string]string)
	parsed := make(map[string]string)
	for k, v := range labels {
		switch types[k] {
		case "S":
			structured[k] = v
		case "P":
			parsed[k] = v
		default:
			indexed[k] = v
		}
	}
	return indexed, structured, parsed
}

// nilIfEmpty returns nil for an empty map so that omitempty drops the field from
// JSON/YAML output instead of emitting an empty object.
func nilIfEmpty(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	return m
}

func convertLegacyFormat(frame DataFrame, result *QueryResponse) {
	if len(frame.Schema.Fields) < 2 || len(frame.Data.Values) < 2 {
		return
	}

	var timeIdx, valueIdx = -1, -1
	labels := make(map[string]string)

	var fallbackValueIdx = -1
	for i, field := range frame.Schema.Fields {
		switch field.Type {
		case "time":
			timeIdx = i
		case "string", "number":
			if contentFields[field.Name] {
				valueIdx = i
			} else if fallbackValueIdx == -1 {
				fallbackValueIdx = i
			}
		}
		if len(field.Labels) > 0 {
			labels = field.Labels
		}
	}
	if valueIdx == -1 {
		valueIdx = fallbackValueIdx
	}

	if timeIdx == -1 || valueIdx == -1 {
		return
	}

	timeValues := frame.Data.Values[timeIdx]
	dataValues := frame.Data.Values[valueIdx]

	if len(timeValues) == 0 || len(dataValues) == 0 {
		return
	}

	entry := StreamEntry{
		Stream: labels,
		Values: make([]LogEntry, 0, len(timeValues)),
	}

	for i := range timeValues {
		ts := formatTimestamp(timeValues[i])
		value := toString(dataValues[i])
		entry.Values = append(entry.Values, LogEntry{Timestamp: ts, Line: value})
	}

	result.Data.Result = append(result.Data.Result, entry)
}

func extractStats(frameStats []FrameStat) *QueryStats {
	if len(frameStats) == 0 {
		return nil
	}

	stats := &QueryStats{}
	for _, s := range frameStats {
		switch s.DisplayName {
		case "Summary: bytes processed per second":
			stats.Summary.BytesProcessedPerSecond = int64(s.Value)
		case "Summary: lines processed per second":
			stats.Summary.LinesProcessedPerSecond = int64(s.Value)
		case "Summary: total bytes processed":
			stats.Summary.TotalBytesProcessed = int64(s.Value)
		case "Summary: total lines processed":
			stats.Summary.TotalLinesProcessed = int64(s.Value)
		case "Summary: exec time":
			stats.Summary.ExecTime = s.Value
		}
	}
	return stats
}

func parseLabels(v any) map[string]string {
	if v == nil {
		return map[string]string{}
	}
	if m, ok := v.(map[string]any); ok {
		labels := make(map[string]string, len(m))
		for k, val := range m {
			labels[k] = toString(val)
		}
		return labels
	}
	if m, ok := v.(map[string]string); ok {
		if m == nil {
			return map[string]string{}
		}
		return m
	}
	if s, ok := v.(string); ok && len(s) > 0 && s[0] == '{' {
		var labels map[string]string
		if err := json.Unmarshal([]byte(s), &labels); err == nil {
			return labels
		}
	}
	return map[string]string{}
}

func labelsKey(labels map[string]string) string {
	if len(labels) == 0 {
		return ""
	}
	b, err := json.Marshal(labels)
	if err != nil {
		return ""
	}
	return string(b)
}

func formatTimestampWithNanos(v any, nanos []int, idx int) string {
	var millis int64
	switch val := v.(type) {
	case float64:
		millis = int64(val)
	case int64:
		millis = val
	case int:
		millis = int64(val)
	default:
		return fmt.Sprintf("%v", v)
	}

	// Convert to nanoseconds: millis * 1e6 + nanos
	nanosTotal := millis * 1e6
	if nanos != nil && idx < len(nanos) {
		nanosTotal += int64(nanos[idx])
	}
	return strconv.FormatInt(nanosTotal, 10)
}

func formatTimestamp(v any) string {
	switch val := v.(type) {
	case float64:
		nanos := int64(val * 1e6)
		return strconv.FormatInt(nanos, 10)
	case int64:
		return strconv.FormatInt(val*1e6, 10)
	case string:
		return val
	default:
		return fmt.Sprintf("%v", v)
	}
}

func toString(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case float64:
		return strconv.FormatFloat(val, 'f', -1, 64)
	case int64:
		return strconv.FormatInt(val, 10)
	default:
		return fmt.Sprintf("%v", v)
	}
}

// convertMetricResponse converts a Grafana query response to a MetricQueryResponse
// for metric LogQL queries (time-series data frames). The result type follows
// the request, not the shape of the data: a range query is always a matrix
// (even when empty, or when a series has a single point), an instant query a
// vector. Deriving it from point counts mixed Value and Values in one result.
func convertMetricResponse(grafanaResp *GrafanaQueryResponse, isRange bool) *MetricQueryResponse {
	resultType := "vector"
	if isRange {
		resultType = "matrix"
	}
	result := &MetricQueryResponse{
		Status: "success",
		Data: MetricQueryData{
			ResultType: resultType,
			Result:     []MetricQuerySample{},
		},
	}

	grafanaResult, ok := grafanaResp.Results["A"]
	if !ok {
		return result
	}

	for _, frame := range grafanaResult.Frames {
		if len(frame.Schema.Fields) < 2 || len(frame.Data.Values) < 2 {
			continue
		}

		var timeIdx, valueIdx = -1, -1
		var labels map[string]string

		for i, field := range frame.Schema.Fields {
			if field.Type == "time" {
				timeIdx = i
			} else if field.Type == "number" || field.Name == "Value" {
				valueIdx = i
				labels = field.Labels
			}
		}

		if timeIdx == -1 || valueIdx == -1 {
			continue
		}

		timeValues := frame.Data.Values[timeIdx]
		valueValues := frame.Data.Values[valueIdx]

		if len(timeValues) == 0 || len(valueValues) == 0 {
			continue
		}

		sample := MetricQuerySample{
			Metric: labels,
		}

		nonFinite := frame.Data.NonFiniteColumnValues(valueIdx)
		if isRange {
			sample.Values = make([][]any, len(timeValues))
			for i := range timeValues {
				ts := toFloat64(timeValues[i]) / 1000.0
				var rawVal any
				if i < len(valueValues) {
					rawVal = valueValues[i]
				}
				val := dataframe.MetricValueWithLookup(rawVal, nonFinite, i)
				sample.Values[i] = []any{ts, val}
			}
		} else {
			ts := toFloat64(timeValues[0]) / 1000.0
			val := dataframe.MetricValueWithLookup(valueValues[0], nonFinite, 0)
			sample.Value = []any{ts, val}
		}

		result.Data.Result = append(result.Data.Result, sample)
	}

	return result
}

func toFloat64(v any) float64 {
	switch val := v.(type) {
	case float64:
		return val
	case int:
		return float64(val)
	case int64:
		return float64(val)
	case string:
		f, _ := strconv.ParseFloat(val, 64)
		return f
	default:
		return 0
	}
}
