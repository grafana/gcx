// Package knowledgegraph is the client for the Knowledge Graph datasource
// plugin (grafana-knowledgegraph-datasource): its KPI catalog resource and
// its KPI queries through Grafana's datasource query API.
package knowledgegraph

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/httputils"
	"github.com/grafana/gcx/internal/query/dataframe"
	"github.com/grafana/gcx/internal/query/grafanaquery"
	"github.com/grafana/gcx/internal/queryerror"
	"k8s.io/client-go/rest"
)

// Kind is the datasource kind gcx resolves the plugin under.
const Kind = "knowledgegraph"

// PluginID is the datasource plugin's ID.
const PluginID = "grafana-knowledgegraph-datasource"

// maxDataPoints bounds the points per series a KPI query returns. The query
// step is the window divided by it, so it is dense enough that the step stays
// near the 5m rate windows most KPIs use: a coarser step skips samples, and
// avg and max then miss short spikes.
const maxDataPoints = 300

// KPIDefinition is one KPI as the datasource's /kpis resource lists it.
type KPIDefinition struct {
	Name        string   `json:"name"`
	Title       string   `json:"title"`
	Unit        string   `json:"unit"`
	Description string   `json:"description"`
	Domain      string   `json:"domain"`
	For         []string `json:"for"`
	Source      string   `json:"source"`
}

// KPICatalog is the datasource's /kpis response.
type KPICatalog struct {
	Enabled bool            `json:"enabled"`
	Reason  string          `json:"reason,omitempty"`
	Message string          `json:"message,omitempty"`
	KPIs    []KPIDefinition `json:"kpis"`
}

// KPIPoint is one sample of a KPI series.
type KPIPoint struct {
	Time  time.Time `json:"time"`
	Value *float64  `json:"value"`
}

// KPISeries is one entity's KPI series.
type KPISeries struct {
	Entity    string `json:"entity"`
	Type      string `json:"type"`
	Env       string `json:"env,omitempty"`
	Site      string `json:"site,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Unit      string `json:"unit,omitempty"`
	// Labels holds the series' other labels, such as asserts_request_type,
	// which tell apart the series of a KPI that has several per entity.
	Labels map[string]string `json:"labels,omitempty"`
	// Avg and Max summarize the window's non-null samples. Prefer them to
	// Last, whose sample can be a partial bucket at the end of the window.
	Avg  *float64  `json:"avg"`
	Max  *float64  `json:"max"`
	Last *KPIPoint `json:"last"`
	// Points holds every sample when the caller asked for them.
	Points []KPIPoint `json:"points,omitempty"`
}

// KPIResult is a KPI computed for the entities of a Cypher query.
type KPIResult struct {
	KPI        string      `json:"kpi"`
	Datasource string      `json:"datasource"`
	Series     []KPISeries `json:"series"`
	// Notices say why entities have no series, or that results are partial.
	Notices []string `json:"notices"`
	// Queries is the PromQL the datasource ran, as it reports it.
	Queries string `json:"queries,omitempty"`
}

// KPIQuery selects a KPI and the entities to compute it for.
type KPIQuery struct {
	KPI        string
	Cypher     string
	Start, End time.Time
	// Points keeps every sample in each series, not only the last one.
	Points bool
}

// Client calls one Knowledge Graph datasource.
type Client struct {
	cfg        config.NamespacedRESTConfig
	httpClient *http.Client
	uid        string
}

// NewClient returns a client for the datasource with the given UID.
func NewClient(cfg config.NamespacedRESTConfig, uid string) (*Client, error) {
	httpClient, err := rest.HTTPClientFor(&cfg.Config)
	if err != nil {
		return nil, fmt.Errorf("failed to create HTTP client: %w", err)
	}
	return &Client{cfg: cfg, httpClient: httpClient, uid: uid}, nil
}

// UID is the datasource's UID.
func (c *Client) UID() string { return c.uid }

// Catalog reads the datasource's KPI catalog, optionally for one entity type.
func (c *Client) Catalog(ctx context.Context, entityType string) (*KPICatalog, error) {
	path := fmt.Sprintf("/api/datasources/uid/%s/resources/kpis", url.PathEscape(c.uid))
	if entityType != "" {
		path += "?type=" + url.QueryEscape(entityType)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.Host+path, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to call %s: %w", path, err)
	}
	defer resp.Body.Close()
	body, err := httputils.ReadResponseBody(resp.Body, httputils.DefaultResponseLimit)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		apiErr := queryerror.FromBody(Kind, "list KPIs", resp.StatusCode, body)
		if resp.StatusCode == http.StatusNotFound {
			// A datasource plugin older than the KPI catalog has no /kpis route.
			apiErr = apiErr.WithAvailability(true, true)
		}
		return nil, apiErr
	}
	var catalog KPICatalog
	if err := json.Unmarshal(body, &catalog); err != nil {
		return nil, fmt.Errorf("invalid KPI catalog from datasource %s: %w", c.uid, err)
	}
	if catalog.KPIs == nil {
		// A missing or null kpis encodes as [], not null.
		catalog.KPIs = []KPIDefinition{}
	}
	return &catalog, nil
}

// kpiQueryRequest is a Grafana datasource query request for one KPI.
type kpiQueryRequest struct {
	From    string           `json:"from"`
	To      string           `json:"to"`
	Queries []map[string]any `json:"queries"`
}

// KPIQueryModel is the datasource query for q: the one QueryKPI sends, and
// the one a Grafana Explore link carries, so the two can't drift apart.
func KPIQueryModel(uid string, q KPIQuery) map[string]any {
	return map[string]any{
		"refId":       "A",
		"datasource":  map[string]any{"uid": uid, "type": PluginID},
		"queryType":   "metrics",
		"kpi":         q.KPI,
		"queryMode":   "cypher",
		"cypherQuery": q.Cypher,
	}
}

// QueryKPI computes a KPI for the entities a Cypher query returns.
func (c *Client) QueryKPI(ctx context.Context, q KPIQuery) (*KPIResult, error) {
	model := KPIQueryModel(c.uid, q)
	model["intervalMs"] = max(q.End.Sub(q.Start).Milliseconds()/maxDataPoints, 1000)
	model["maxDataPoints"] = maxDataPoints
	body, err := json.Marshal(kpiQueryRequest{
		From:    strconv.FormatInt(q.Start.UnixMilli(), 10),
		To:      strconv.FormatInt(q.End.UnixMilli(), 10),
		Queries: []map[string]any{model},
	})
	if err != nil {
		return nil, err
	}
	raw, err := grafanaquery.NewClientWithHTTPClient(c.cfg, c.httpClient).Execute(ctx, body, Kind, "query KPI")
	if err != nil {
		return nil, err
	}
	var resp dataframe.Response
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("invalid KPI query response: %w", err)
	}
	return resultFromResponse(q, c.uid, resp)
}

// resultFromResponse turns the datasource's time-series frames into one
// series per entity, with each notice once.
func resultFromResponse(q KPIQuery, uid string, resp dataframe.Response) (*KPIResult, error) {
	a, ok := resp.Results["A"]
	if !ok {
		return nil, queryerror.New(Kind, "query KPI", http.StatusBadGateway, "the response has no result", "")
	}
	if a.Error != "" {
		status := a.Status
		if status == 0 {
			status = http.StatusBadRequest
		}
		return nil, queryerror.New(Kind, "query KPI", status, a.Error, a.ErrorSource)
	}
	result := &KPIResult{KPI: q.KPI, Datasource: uid, Series: []KPISeries{}, Notices: []string{}}
	for _, f := range a.Frames {
		if m := f.Schema.Meta; m != nil {
			for _, n := range m.Notices {
				if !slices.Contains(result.Notices, n.Text) {
					result.Notices = append(result.Notices, n.Text)
				}
			}
			if result.Queries == "" {
				result.Queries = m.ExecutedQueryString
			}
		}
		result.Series = append(result.Series, frameSeries(f, q.Points)...)
	}
	slices.SortStableFunc(result.Series, func(a, b KPISeries) int {
		return cmp.Or(strings.Compare(a.Type, b.Type), strings.Compare(a.Entity, b.Entity),
			strings.Compare(a.Env, b.Env), strings.Compare(a.Site, b.Site),
			strings.Compare(a.Namespace, b.Namespace), strings.Compare(a.LabelString(), b.LabelString()))
	})
	return result, nil
}

// identityLabels are the labels KPISeries holds in its own fields.
//
//nolint:gochecknoglobals // read-only lookup table
var identityLabels = []string{"entity", "entity_type", "env", "site", "namespace"}

// LabelString renders Labels sorted by name, as k=v pairs joined by commas.
func (s KPISeries) LabelString() string {
	keys := slices.Sorted(maps.Keys(s.Labels))
	pairs := make([]string, len(keys))
	for i, k := range keys {
		pairs[i] = k + "=" + s.Labels[k]
	}
	return strings.Join(pairs, ",")
}

// frameSeries reads the series of a frame: one per numeric field, each
// sampled at the frame's time field and identified by its field's labels. A
// frame without a time field or a numeric field, such as the empty frame that
// carries a notice, has none.
func frameSeries(f dataframe.Frame, points bool) []KPISeries {
	timeIdx := slices.IndexFunc(f.Schema.Fields, func(field dataframe.Field) bool { return field.Type == "time" })
	if timeIdx < 0 || len(f.Data.Values) <= timeIdx {
		return nil
	}
	var series []KPISeries
	for i, field := range f.Schema.Fields {
		if field.Type == "number" && i < len(f.Data.Values) {
			series = append(series, fieldSeries(field, f.Data.Values[timeIdx], f.Data.Values[i], points))
		}
	}
	return series
}

// fieldSeries reads one numeric field as a series of samples at times.
func fieldSeries(field dataframe.Field, times, values []any, points bool) KPISeries {
	s := KPISeries{
		Entity:    field.Labels["entity"],
		Type:      field.Labels["entity_type"],
		Env:       field.Labels["env"],
		Site:      field.Labels["site"],
		Namespace: field.Labels["namespace"],
	}
	for k, v := range field.Labels {
		if !slices.Contains(identityLabels, k) {
			if s.Labels == nil {
				s.Labels = map[string]string{}
			}
			s.Labels[k] = v
		}
	}
	if field.Config != nil {
		s.Unit = field.Config.Unit
	}
	n := min(len(times), len(values))
	if points {
		s.Points = make([]KPIPoint, 0, n)
	}
	var last KPIPoint
	var sum, peak float64
	count := 0
	for i := range n {
		ms, ok := times[i].(float64)
		if !ok {
			continue
		}
		p := KPIPoint{Time: time.UnixMilli(int64(ms)).UTC()}
		if v, ok := values[i].(float64); ok {
			p.Value = &v
			last = p
			if count == 0 || v > peak {
				peak = v
			}
			sum += v
			count++
		}
		if points {
			s.Points = append(s.Points, p)
		}
	}
	if count > 0 {
		avg := sum / float64(count)
		s.Avg, s.Max, s.Last = &avg, &peak, &last
	}
	return s
}
