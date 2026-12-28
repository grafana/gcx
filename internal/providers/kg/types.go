// Package kg provides a client for the Grafana Knowledge Graph (Asserts) API.
package kg

import (
	"encoding/json"

	kgquery "github.com/grafana/gcx/internal/query/kg"
)

// Status, SanityCheckResult, SanityStepResult, and APIError now live in
// internal/query/kg (the shared transport package); aliased here so existing
// callers, tests, and errors.As targets in this package keep compiling.
type (
	Status            = kgquery.Status
	SanityCheckResult = kgquery.SanityCheckResult
	SanityStepResult  = kgquery.SanityStepResult
	APIError          = kgquery.APIError
)

// EntityKey identifies an entity in the Knowledge Graph.
type EntityKey struct {
	Type  string         `json:"type" yaml:"type"`
	Name  string         `json:"name" yaml:"name"`
	Scope map[string]any `json:"scope,omitempty" yaml:"scope,omitempty"`
}

// EntityCountRequest is the request body for POST /v1/entity_type/count.
type EntityCountRequest struct {
	TimeCriteria     *TimeCriteria     `json:"timeCriteria,omitempty"`
	ScopeCriteria    *ScopeCriteria    `json:"scopeCriteria,omitempty"`
	PropertyMatchers []PropertyMatcher `json:"propertyMatchers,omitempty"`
}

// TimeCriteria defines a time range for search queries.
type TimeCriteria struct {
	Instant int64 `json:"instant,omitempty" yaml:"instant,omitempty"`
	Start   int64 `json:"start,omitempty" yaml:"start,omitempty"`
	End     int64 `json:"end,omitempty" yaml:"end,omitempty"`
}

// ScopeCriteria filters by label values.
type ScopeCriteria struct {
	NameAndValues map[string][]string `json:"nameAndValues,omitempty" yaml:"nameAndValues,omitempty"`
}

// PropertyMatcher is a filter on an entity property.
type PropertyMatcher struct {
	ID    int    `json:"id" yaml:"id"`
	Name  string `json:"name" yaml:"name"`
	Op    string `json:"op" yaml:"op"`
	Type  string `json:"type" yaml:"type"`
	Value string `json:"value" yaml:"value"`
}

// EntityMatcher filters entities by type and optional property matchers.
type EntityMatcher struct {
	EntityType                 string            `json:"entityType" yaml:"entityType"`
	PropertyMatchers           []PropertyMatcher `json:"propertyMatchers,omitempty" yaml:"propertyMatchers,omitempty"`
	HavingAssertion            bool              `json:"havingAssertion,omitempty" yaml:"havingAssertion,omitempty"`
	HavingPropagatedAssertions bool              `json:"havingPropagatedAssertions,omitempty" yaml:"havingPropagatedAssertions,omitempty"`
}

// SearchRequest is the request body for POST /v1/search.
type SearchRequest struct {
	DefinitionId   *int              `json:"definitionId,omitempty" yaml:"definitionId,omitempty"`
	TimeCriteria   *TimeCriteria     `json:"timeCriteria,omitempty" yaml:"timeCriteria,omitempty"`
	ScopeCriteria  *ScopeCriteria    `json:"scopeCriteria,omitempty" yaml:"scopeCriteria,omitempty"`
	FilterCriteria []EntityMatcher   `json:"filterCriteria" yaml:"filterCriteria"`
	Bindings       map[string]string `json:"bindings,omitempty" yaml:"bindings,omitempty"`
	PageNum        int               `json:"pageNum" yaml:"pageNum"`
}

// SampleSearchRequest is the request body for POST /v1/search/sample.
type SampleSearchRequest struct {
	TimeCriteria   *TimeCriteria   `json:"timeCriteria,omitempty" yaml:"timeCriteria,omitempty"`
	ScopeCriteria  *ScopeCriteria  `json:"scopeCriteria,omitempty" yaml:"scopeCriteria,omitempty"`
	FilterCriteria []EntityMatcher `json:"filterCriteria" yaml:"filterCriteria"`
	SampleSize     int             `json:"sampleSize" yaml:"sampleSize"`
}

// SearchResult is a single search result item.
type SearchResult struct {
	ID                 int                 `json:"id,omitempty"`
	Name               string              `json:"name"`
	Type               string              `json:"type"`
	EntityType         string              `json:"entityType,omitempty"`
	Active             bool                `json:"active,omitempty"`
	Scope              kgquery.ScopeLabels `json:"scope,omitempty"`
	Properties         map[string]any      `json:"properties,omitempty"`
	Assertion          map[string]any      `json:"assertion,omitempty"`
	ConnectedAssertion map[string]any      `json:"connectedAssertion,omitempty"`
}

// GraphEntity is the rich entity returned by entity get/lookup endpoints.
//
//nolint:recvcheck // Mixed receivers are intentional for Go generics TypedCRUD compatibility.
type GraphEntity struct {
	ID                   int64                  `json:"id,omitempty"`
	Type                 string                 `json:"type"`
	Name                 string                 `json:"name"`
	Active               bool                   `json:"active,omitempty"`
	Scope                kgquery.ScopeLabels    `json:"scope,omitempty"`
	Properties           map[string]any         `json:"properties,omitempty"`
	ConnectedEntityTypes map[string]int         `json:"connectedEntityTypes,omitempty"`
	Assertion            *GraphAssertionSummary `json:"assertion,omitempty"`
	ConnectedAssertion   *GraphAssertionSummary `json:"connectedAssertion,omitempty"`
	AssertionCount       int                    `json:"assertionCount,omitempty"`
}

// GraphAssertionSummary holds assertion info on an entity or its connected entities.
type GraphAssertionSummary struct {
	Severity   string           `json:"severity,omitempty"`
	Amend      bool             `json:"amend,omitempty"`
	Assertions []GraphAssertion `json:"assertions,omitempty"`
}

// GraphAssertion is a single active assertion within a GraphAssertionSummary.
type GraphAssertion struct {
	AssertionName string `json:"assertionName"`
	Severity      string `json:"severity"`
	Category      string `json:"category"`
	EntityType    string `json:"entityType"`
}

// AssertionTimeline is an entity's assertion timeline returned by /search/assertions.
type AssertionTimeline struct {
	Type                        string              `json:"type"`
	Name                        string              `json:"name"`
	Scope                       kgquery.ScopeLabels `json:"scope,omitempty"`
	TimeWindow                  *TimeCriteria       `json:"timeWindow,omitempty"`
	AllAssertions               []any               `json:"allAssertions,omitempty"`
	InboundClientErrorsBreached bool                `json:"inboundClientErrorsBreached,omitempty"`
}

// EntityMetricValue is a single data point in an entity metric series.
type EntityMetricValue struct {
	Time  int64   `json:"time"`
	Value float64 `json:"value"`
}

// EntityMetricSeries is a metric series from the entity-metric endpoint.
type EntityMetricSeries struct {
	Query     string              `json:"query"`
	Name      string              `json:"name"`
	FillZeros bool                `json:"fillZeros"`
	Metric    map[string]string   `json:"metric,omitempty"`
	Values    []EntityMetricValue `json:"values"`
}

// EntityMetricRequest is the request body for POST /v1/assertions/entity-metric.
type EntityMetricRequest struct {
	StartTime             int64             `json:"startTime" yaml:"startTime"`
	EndTime               int64             `json:"endTime" yaml:"endTime"`
	Labels                map[string]string `json:"labels" yaml:"labels"`
	ReferenceForThreshold bool              `json:"referenceForThreshold" yaml:"referenceForThreshold"`
}

// EntityMetricResponse is the response from POST /v1/assertions/entity-metric.
type EntityMetricResponse struct {
	TimeWindow         *TimeCriteria        `json:"timeWindow,omitempty"`
	TimeStepIntervalMs int64                `json:"timeStepIntervalMs,omitempty"`
	Thresholds         []any                `json:"thresholds"`
	Metrics            []EntityMetricSeries `json:"metrics"`
}

// SourceMetricsRequest is the request body for POST /v1/assertion/source-metrics.
// Labels selects the assertion to fetch source metrics for and typically contains
// at minimum "alertname" (the insight ID), "asserts_entity_type" and
// "asserts_entity_name", plus any scope labels (env/namespace/site).
type SourceMetricsRequest struct {
	StartTime int64             `json:"startTime" yaml:"startTime"`
	EndTime   int64             `json:"endTime" yaml:"endTime"`
	Labels    map[string]string `json:"labels" yaml:"labels"`
}

// SourceMetricMatcher is a single PromQL label matcher returned by the
// source-metrics endpoint (e.g. {label:"job", op:"=", value:"asserts/model-builder"}).
type SourceMetricMatcher struct {
	Label string `json:"label"`
	Op    string `json:"op"`
	Value string `json:"value"`
}

// SourceMetricsResponse is one entry from POST /v1/assertion/source-metrics:
// the metric name and the label matchers that together identify the underlying
// PromQL series sourcing the assertion.
type SourceMetricsResponse struct {
	MetricName string                `json:"metricName"`
	Labels     []SourceMetricMatcher `json:"labels"`
}

// GetResourceName returns the composite "Type--Name" identity for the entity.
func (e GraphEntity) GetResourceName() string { return e.Type + "--" + e.Name }

// SetResourceName sets the entity name (Type is set separately).
func (e *GraphEntity) SetResourceName(name string) { e.Name = name }

// Scope represents a scope dimension with its known values.
//
//nolint:recvcheck // Mixed receivers are intentional for Go generics TypedCRUD compatibility.
type Scope struct {
	Name   string   `json:"name"`
	Values []string `json:"values"`
}

// GetResourceName returns the scope dimension name.
func (s Scope) GetResourceName() string { return s.Name }

// SetResourceName sets the scope dimension name.
func (s *Scope) SetResourceName(name string) { s.Name = name }

// GetResourceName returns the rule name.
func (r Rule) GetResourceName() string { return r.Name }

// SetResourceName restores the rule name.
func (r *Rule) SetResourceName(name string) { r.Name = name }

// Rule represents a Knowledge Graph prom rule (matches
// PrometheusRulesDto on the backend). A rule is a named container of
// rule groups, each holding alert and/or recording rules.
//
//nolint:recvcheck // Mixed receivers are intentional for Go generics TypedCRUD compatibility.
type Rule struct {
	Name   string      `json:"name"`
	Groups []RuleGroup `json:"groups,omitempty"`
}

// ThresholdRulesDto is the structured per-category threshold view returned by the
// v1 threshold config API (GET /v1/config/threshold-rules/{request|resource}). It is
// a different wire type from the whole-config PrometheusRulesDto/[Rule] returned by
// GET /v1/config/threshold-rules.
type ThresholdRulesDto struct {
	CustomThresholds []Threshold `json:"customThresholds"`
	GlobalThresholds []Threshold `json:"globalThresholds"`
}

// Threshold is a single threshold rule within a [ThresholdRulesDto]. Global
// thresholds frequently omit Labels.
type Threshold struct {
	Active bool              `json:"active"`
	Record string            `json:"record"`
	Expr   string            `json:"expr"`
	Labels map[string]string `json:"labels,omitempty"`
}

// RuleGroup is a group of related Prometheus rules within a Rule file.
type RuleGroup struct {
	Name     string     `json:"name"`
	Interval string     `json:"interval,omitempty"`
	Rules    []PromRule `json:"rules,omitempty"`
}

// PromRule is a single alert or recording rule within a RuleGroup.
type PromRule struct {
	Record          string            `json:"record,omitempty"`
	Alert           string            `json:"alert,omitempty"`
	Expr            string            `json:"expr,omitempty"`
	Duration        string            `json:"for,omitempty"`
	Annotations     map[string]string `json:"annotations,omitempty"`
	Labels          map[string]string `json:"labels,omitempty"`
	DisableInGroups []string          `json:"disableInGroups,omitempty"`
}

// ---------------------------------------------------------------------------
// Schema types
// ---------------------------------------------------------------------------

// GraphSchemaEntity is a node returned by the schema search query.
// Its Name field is the entity type name (e.g. "Service", "Pod"), not an instance name.
type GraphSchemaEntity struct {
	ID         *int64         `json:"id,omitempty"`
	Name       string         `json:"name"`
	Properties map[string]any `json:"properties,omitempty"`
}

// GraphSchemaEdge is a relationship between two entity type nodes in the schema response.
type GraphSchemaEdge struct {
	Source      int64  `json:"source"`
	Destination int64  `json:"destination"`
	Type        string `json:"type"`
}

// GraphSchemaResponse is the raw response from the schema search query (definitionId=6).
type GraphSchemaResponse struct {
	Data struct {
		Entities []GraphSchemaEntity `json:"entities"`
		Edges    []GraphSchemaEdge   `json:"edges"`
	} `json:"data"`
}

// ---------------------------------------------------------------------------
// Telemetry drilldown config types (v2 API)
// ---------------------------------------------------------------------------

// TelemetryConfigMatcher is a single match criterion in a drilldown config.
type TelemetryConfigMatcher struct {
	Property string   `json:"property"`
	Op       string   `json:"op"`
	Values   []string `json:"values,omitempty"`
}

// LogDrilldownConfig maps entity properties to Loki stream selector labels.
type LogDrilldownConfig struct {
	Name                            string                   `json:"name"`
	Match                           []TelemetryConfigMatcher `json:"match"`
	DefaultConfig                   bool                     `json:"defaultConfig"`
	DataSourceUID                   string                   `json:"dataSourceUid"`
	ErrorLabel                      string                   `json:"errorLabel,omitempty"`
	EntityPropertyToLogLabelMapping map[string]string        `json:"entityPropertyToLogLabelMapping"`
	FilterBySpanID                  bool                     `json:"filterBySpanId,omitempty"`
	FilterByTraceID                 bool                     `json:"filterByTraceId,omitempty"`
	Priority                        int                      `json:"priority"`
}

// TraceDrilldownConfig maps entity properties to Tempo trace query labels.
type TraceDrilldownConfig struct {
	Name                              string                   `json:"name"`
	Match                             []TelemetryConfigMatcher `json:"match"`
	DefaultConfig                     bool                     `json:"defaultConfig"`
	DataSourceUID                     string                   `json:"dataSourceUid"`
	EntityPropertyToTraceLabelMapping map[string]string        `json:"entityPropertyToTraceLabelMapping"`
	Priority                          int                      `json:"priority"`
}

// ProfileDrilldownConfig maps entity properties to Pyroscope profile query labels.
type ProfileDrilldownConfig struct {
	Name                                string                   `json:"name"`
	Match                               []TelemetryConfigMatcher `json:"match"`
	DefaultConfig                       bool                     `json:"defaultConfig"`
	DataSourceUID                       string                   `json:"dataSourceUid"`
	EntityPropertyToProfileLabelMapping map[string]string        `json:"entityPropertyToProfileLabelMapping"`
	Priority                            int                      `json:"priority"`
}

// LogConfigsResponse is the response from GET /v2/config/log.
type LogConfigsResponse struct {
	LogDrilldownConfigs []LogDrilldownConfig `json:"logDrilldownConfigs"`
}

// TraceConfigsResponse is the response from GET /v2/config/trace.
type TraceConfigsResponse struct {
	TraceDrilldownConfigs []TraceDrilldownConfig `json:"traceDrilldownConfigs"`
}

// ProfileConfigsResponse is the response from GET /v2/config/profile.
type ProfileConfigsResponse struct {
	ProfileDrilldownConfigs []ProfileDrilldownConfig `json:"profileDrilldownConfigs"`
}

// ---------------------------------------------------------------------------
// Metadata output type
// ---------------------------------------------------------------------------

// EntityTypeSchema is one entity type entry in the formatted schema.
type EntityTypeSchema struct {
	Type       string   `json:"type"`
	Properties []string `json:"properties"`
}

// KGSchemaResult is the processed schema (entity types + relationship strings).
type KGSchemaResult struct {
	EntityTypes   []EntityTypeSchema `json:"entityTypes"`
	Relationships []string           `json:"relationships"`
}

// LLMSummaryRequest is the request body for POST /v1/assertions/llm-summary.
type LLMSummaryRequest struct {
	StartTime                                     int64       `json:"startTime"`
	EndTime                                       int64       `json:"endTime"`
	EntityKeys                                    []EntityKey `json:"entityKeys"`
	SuggestionSrcEntities                         []EntityKey `json:"suggestionSrcEntities"`
	AlertCategories                               []string    `json:"alertCategories,omitempty"`
	HideAssertionsOlderThanNHours                 int         `json:"hideAssertionsOlderThanNHours"`
	HideAssertionsPresentMoreThanPercentageOfTime int         `json:"hideAssertionsPresentMoreThanPercentageOfTime"`
	IncludeSuggestions                            bool        `json:"includeSuggestions"`
	IncludeRcaPatterns                            bool        `json:"includeRcaPatterns"`
	// IncludeHealthStates asks for each insight timeline's healthStates, and
	// IncludeTimelineFields for its onset, until, peakSeverity and presence;
	// the two are independent. A server that predates them ignores both and
	// returns healthStates only.
	IncludeHealthStates   bool `json:"includeHealthStates"`
	IncludeTimelineFields bool `json:"includeTimelineFields"`
}

// CypherInsight is a single insight on a Cypher search entity.
type CypherInsight struct {
	Name     string `json:"name"`
	Severity string `json:"severity"`
	Category string `json:"category"`
}

// CypherEntity is an entity returned by the Cypher search endpoint.
type CypherEntity struct {
	Type              string          `json:"type"`
	Name              string          `json:"name"`
	Scope             map[string]any  `json:"scope,omitempty"`
	Properties        map[string]any  `json:"properties,omitempty"`
	Insights          []CypherInsight `json:"insights,omitempty"`
	ConnectedInsights []CypherInsight `json:"connectedInsights,omitempty"`
}

// CypherEdge is a relationship returned by the Cypher search endpoint.
type CypherEdge struct {
	Type             string         `json:"type"`
	SourceName       string         `json:"sourceName"`
	SourceType       string         `json:"sourceType"`
	SourceScope      map[string]any `json:"sourceScope,omitempty"`
	DestinationName  string         `json:"destinationName"`
	DestinationType  string         `json:"destinationType"`
	DestinationScope map[string]any `json:"destinationScope,omitempty"`
}

// CypherQueryRequest is the body for POST /v1/query/cypher. Times are epoch milliseconds.
type CypherQueryRequest struct {
	Query string `json:"query"`
	Start int64  `json:"start"`
	End   int64  `json:"end"`
}

// CypherQueryResponse preserves projection order, duplicate columns, and arbitrary
// JSON values (including nodes, relationships, and paths). Raw cells avoid losing
// integer precision when the engine returns values larger than 2^53.
type CypherQueryResponse struct {
	Columns []string            `json:"columns"`
	Rows    [][]json.RawMessage `json:"rows"`
	Stats   CypherQueryStats    `json:"stats"`
}

// CypherQueryStats describes the returned result, not the total number of possible matches.
type CypherQueryStats struct {
	ColumnCount int   `json:"columnCount"`
	ElapsedMs   int64 `json:"elapsedMs"`
	RowCount    int   `json:"rowCount"`
}

// CypherSearchRequest is the request body for POST /v1/search/cypher.
type CypherSearchRequest struct {
	CypherQuery   string         `json:"cypherQuery"`
	TimeCriteria  *TimeCriteria  `json:"timeCriteria,omitempty"`
	ScopeCriteria *ScopeCriteria `json:"scopeCriteria,omitempty"`
	PageNum       int            `json:"pageNum,omitempty"`
	WithInsights  bool           `json:"withInsights,omitempty"`
}

// CypherSearchResponse is the response from POST /v1/search/cypher.
type CypherSearchResponse struct {
	Entities []CypherEntity `json:"entities"`
	Edges    []CypherEdge   `json:"edges"`
	PageNum  int            `json:"pageNum"`
	LastPage bool           `json:"lastPage"`
}

// AlertInspectionRequest is the request body for POST /v1/alert-inspection.
//
// Each entry in AlertLabels is one firing alert's label set; the backend
// resolves each to its affected entity (scope-enriched labels → raw labels).
// Query is a PromQL fallback that is deferred from the CLI for now — the
// backend fallback path currently 500s (see issue #972) — so it is reserved
// but never populated by the correlate command yet.
type AlertInspectionRequest struct {
	AlertLabels  []map[string]string `json:"alertLabels,omitempty"`
	Query        string              `json:"query,omitempty"`
	TimeCriteria *TimeCriteria       `json:"timeCriteria,omitempty"`
}

// AlertInspectionResponse is the response from POST /v1/alert-inspection.
//
// It is a graph envelope: the correlated entities live under Data.Entities.
// Unlike the flat CypherSearchResponse, the payload is wrapped in `data` with
// a top-level `type` and echoed `timeCriteria`.
type AlertInspectionResponse struct {
	Type         string              `json:"type"`
	TimeCriteria TimeCriteria        `json:"timeCriteria"`
	Data         AlertInspectionData `json:"data"`
}

// AlertInspectionData is the graph payload inside an AlertInspectionResponse.
//
// The correlated entities carry the rich GraphEntity shape (id, scope,
// connectedEntityTypes impact counts). Edges is empty in practice for the
// label path — connectivity is surfaced per-entity via ConnectedEntityTypes.
type AlertInspectionData struct {
	Entities                 []GraphEntity `json:"entities"`
	Edges                    []CypherEdge  `json:"edges"`
	PageNum                  int           `json:"pageNum"`
	LastPage                 bool          `json:"lastPage"`
	SearchResultsMaxLimitHit bool          `json:"searchResultsMaxLimitHit"`
}

// KGMetadataOutput is the structured output from gcx kg metadata.
type KGMetadataOutput struct {
	Schema   *KGSchemaResult          `json:"schema,omitempty"`
	Scopes   map[string][]string      `json:"scopes,omitempty"`
	Logs     []LogDrilldownConfig     `json:"logConfigs,omitempty"`
	Traces   []TraceDrilldownConfig   `json:"traceConfigs,omitempty"`
	Profiles []ProfileDrilldownConfig `json:"profileConfigs,omitempty"`
	Metrics  *AssertsMetricGuide      `json:"metricGuide,omitempty"`

	// Errors reports sections that failed to load, keyed by section name
	// (schema, scopes, logs, traces, profiles). `kg meta all` fetches
	// sections best-effort: a failed section is omitted from the fields
	// above and recorded here, so a stdout-only consumer can distinguish
	// "failed to load" from "empty". Never set by the single-section
	// commands, which fail outright instead.
	Errors map[string]string `json:"errors,omitempty"`

	// Notes explains an empty drill-down section, keyed by section name
	// (logs, traces, profiles): set when the server returned no configs for
	// it, so an empty result is not mistaken for a failed read.
	Notes map[string]string `json:"notes,omitempty"`
}

// ModelRuleNames is the response shape for GET /v1/config/model-rules (ModelRuleNamesDto).
type ModelRuleNames struct {
	RuleNames []string `json:"ruleNames" yaml:"ruleNames"`
}

// ModelRules is a single custom model rules configuration (ModelRulesDto).
// Entities and Relations are kept as raw JSON to preserve fidelity without
// coupling this CLI to the full nested DTO tree.
//
//nolint:recvcheck // Mixed receivers are intentional for Go generics TypedCRUD compatibility.
type ModelRules struct {
	Name      string          `json:"name" yaml:"name"`
	Entities  json.RawMessage `json:"entities,omitempty" yaml:"entities,omitempty"`
	Relations json.RawMessage `json:"relations,omitempty" yaml:"relations,omitempty"`
	ManagedBy string          `json:"managedBy,omitempty" yaml:"managedBy,omitempty"`
}

// GetResourceName returns the model rules configuration name.
func (m ModelRules) GetResourceName() string { return m.Name }

// SetResourceName sets the model rules configuration name.
func (m *ModelRules) SetResourceName(name string) { m.Name = name }

// ---------------------------------------------------------------------------
// KG Write API types (custom, API-origin entities and relationships)
// ---------------------------------------------------------------------------

// EntityWriteRequest is the body for POST .../entities (upsert).
// TTLSeconds: >0 expiry now+ttl, 0 expire-immediately, negative never-expire.
// It is a pointer so the file (-f) path can distinguish an absent ttlSeconds
// (defaulted to never-expire, matching the flag default) from an explicit 0
// (expire immediately); it is always non-nil by the time the request is sent.
type EntityWriteRequest struct {
	Domain     string            `json:"domain"     yaml:"domain"`
	Type       string            `json:"type"       yaml:"type"`
	Name       string            `json:"name"       yaml:"name"`
	Scope      map[string]string `json:"scope,omitempty"      yaml:"scope,omitempty"`
	Properties map[string]string `json:"properties,omitempty" yaml:"properties,omitempty"`
	TTLSeconds *int64            `json:"ttlSeconds" yaml:"ttlSeconds"`
}

// EntityWriteResponse is returned by entity upsert.
type EntityWriteResponse struct {
	Domain     string            `json:"domain"`
	Type       string            `json:"type"`
	Name       string            `json:"name"`
	Scope      map[string]string `json:"scope,omitempty"`
	Properties map[string]any    `json:"properties,omitempty"`
}

// EntityRef identifies an entity by (domain, type, name, scope).
type EntityRef struct {
	Domain string            `json:"domain"         yaml:"domain"`
	Type   string            `json:"type"           yaml:"type"`
	Name   string            `json:"name"           yaml:"name"`
	Scope  map[string]string `json:"scope,omitempty" yaml:"scope,omitempty"`
}

// RelationshipWriteRequest is the body for POST .../relationships (upsert).
type RelationshipWriteRequest struct {
	Domain     string            `json:"domain"              yaml:"domain"`
	Type       string            `json:"type"                yaml:"type"`
	From       EntityRef         `json:"from"                yaml:"from"`
	To         EntityRef         `json:"to"                  yaml:"to"`
	Properties map[string]string `json:"properties,omitempty" yaml:"properties,omitempty"`
	TTLSeconds *int64            `json:"ttlSeconds"          yaml:"ttlSeconds"`
}

// RelationshipWriteResponse is returned by relationship upsert.
type RelationshipWriteResponse struct {
	Domain     string         `json:"domain"`
	Type       string         `json:"type"`
	From       EntityRef      `json:"from"`
	To         EntityRef      `json:"to"`
	Properties map[string]any `json:"properties,omitempty"`
}

// QualityState is the outcome state of a single KG quality check.
type QualityState string

const (
	QualityStateSuccess QualityState = "SUCCESS"
	QualityStateWarning QualityState = "WARNING"
	QualityStateInfo    QualityState = "INFO"
)

// QualityCheckReference links a quality check to an external specification
// (e.g. the OpenTelemetry Instrumentation Score spec).
type QualityCheckReference struct {
	Title string `json:"title" yaml:"title"`
	URL   string `json:"url"   yaml:"url"`
}

// CheckCondition is a sub-condition of a quality check. It carries the resolved
// query template (PromQL, LogQL, etc.) the UI uses to evaluate the condition.
type CheckCondition struct {
	ID                   string       `json:"id"                             yaml:"id"`
	State                QualityState `json:"state"                          yaml:"state"`
	ServiceQueryTemplate string       `json:"serviceQueryTemplate,omitempty" yaml:"serviceQueryTemplate,omitempty"`
}

// QualityCheckResult is a single check within an entity's quality report.
type QualityCheckResult struct {
	ID          string                 `json:"id"                    yaml:"id"`
	State       QualityState           `json:"state"                 yaml:"state"`
	Title       string                 `json:"title"                 yaml:"title"`
	Description string                 `json:"description,omitempty" yaml:"description,omitempty"`
	DocURL      string                 `json:"docUrl,omitempty"      yaml:"docUrl,omitempty"`
	Reference   *QualityCheckReference `json:"reference,omitempty"   yaml:"reference,omitempty"`
	Impact      string                 `json:"impact,omitempty"      yaml:"impact,omitempty"`
	Conditions  []CheckCondition       `json:"conditions,omitempty"  yaml:"conditions,omitempty"`
}

// QualityReportData wraps the per-check results of an entity quality report.
type QualityReportData struct {
	Results []QualityCheckResult `json:"results" yaml:"results"`
}

// QualityReport is a full KG quality report for a single entity, returned by
// the get-quality-report endpoint.
type QualityReport struct {
	EntityName     string             `json:"entityName"               yaml:"entityName"`
	EntityType     string             `json:"entityType"               yaml:"entityType"`
	Namespace      string             `json:"namespace,omitempty"      yaml:"namespace,omitempty"`
	Env            string             `json:"env,omitempty"            yaml:"env,omitempty"`
	Site           string             `json:"site,omitempty"           yaml:"site,omitempty"`
	FailedCheckIDs []string           `json:"failedCheckIds,omitempty" yaml:"failedCheckIds,omitempty"`
	ReportData     *QualityReportData `json:"reportData,omitempty"     yaml:"reportData,omitempty"`
	QualityPercent int                `json:"qualityPercent"           yaml:"qualityPercent"`
	Created        string             `json:"created,omitempty"        yaml:"created,omitempty"`
	Updated        string             `json:"updated,omitempty"        yaml:"updated,omitempty"`
}

// QualityReportListItem is a slim quality report entry returned by the
// list-quality-reports endpoint (no reportData/timestamps).
type QualityReportListItem struct {
	EntityName     string   `json:"entityName"               yaml:"entityName"`
	EntityType     string   `json:"entityType"               yaml:"entityType"`
	Namespace      string   `json:"namespace,omitempty"      yaml:"namespace,omitempty"`
	Env            string   `json:"env,omitempty"            yaml:"env,omitempty"`
	Site           string   `json:"site,omitempty"           yaml:"site,omitempty"`
	QualityPercent int      `json:"qualityPercent"           yaml:"qualityPercent"`
	FailedCheckIDs []string `json:"failedCheckIds,omitempty" yaml:"failedCheckIds,omitempty"`
}

// QualityReportPage is the Spring Data page envelope wrapping a list of quality
// report items.
type QualityReportPage struct {
	Content          []QualityReportListItem `json:"content"                    yaml:"content"`
	TotalElements    int64                   `json:"totalElements"              yaml:"totalElements"`
	TotalPages       int                     `json:"totalPages"                 yaml:"totalPages"`
	Number           int                     `json:"number"                     yaml:"number"`
	Size             int                     `json:"size"                       yaml:"size"`
	First            bool                    `json:"first"                      yaml:"first"`
	Last             bool                    `json:"last"                       yaml:"last"`
	NumberOfElements int                     `json:"numberOfElements,omitempty" yaml:"numberOfElements,omitempty"`
	Empty            bool                    `json:"empty,omitempty"            yaml:"empty,omitempty"`
}
