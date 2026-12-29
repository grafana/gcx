package faro

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	dsquery "github.com/grafana/gcx/internal/datasources/query"
	"github.com/grafana/gcx/internal/query/pinot"
	querysql "github.com/grafana/gcx/internal/query/sql"
	"golang.org/x/sync/errgroup"
)

const (
	journeyPinotEventsTable     = "faro_pinot_events_v2"
	journeyPinotExceptionsTable = "faro_pinot_exceptions_v1"
	journeyPinotNumGroupsLimit  = 5000000
	journeyPinotQueryPrefix     = "SET useMultistageEngine = true; SET numGroupsLimit = 5000000; SET errorOnNumGroupsLimit = true;"

	journeyViewFunnel  = "funnel"
	journeyViewSummary = "summary"
	journeyViewTrend   = "trend"

	pinotHTTPTracingEvents = "('faro.tracing.fetch', 'faro.tracing.xml-http-request')"
	pinotHTTPRouteCol      = `"attributesJson.url.template_path"`
	pinotHTTPTemplateCol   = `"attributesJson.url.template"`
	pinotHTTPSchemeCol     = `"attributesJson.http.scheme"`
	pinotHTTPHostCol       = `"attributesJson.http.host"`
	pinotHTTPMethodCol     = `"attributesJson.http.method"`
	pinotHTTPStatusCol     = `"attributesJson.http.status_code"`

	pinotHTTPRouteFallbackExpr = `REGEXP_REPLACE(` + pinotHTTPTemplateCol + `, '^[a-zA-Z][a-zA-Z0-9+.-]*://[^/?#]*|[?#].*$', '')`
	pinotHTTPRouteMissingExpr  = `(` + pinotHTTPRouteCol + ` IS NULL OR ` + pinotHTTPRouteCol + ` = '' OR ` + pinotHTTPRouteCol + ` = 'null')`
	pinotHTTPTemplateMissing   = `(` + pinotHTTPTemplateCol + ` IS NULL OR ` + pinotHTTPTemplateCol + ` = '' OR ` + pinotHTTPTemplateCol + ` = 'null')`
	pinotHTTPRouteOrFallback   = `CASE WHEN ` + pinotHTTPRouteCol + ` <> '' AND ` + pinotHTTPRouteCol + ` <> 'null' THEN ` + pinotHTTPRouteCol + ` ELSE ` + pinotHTTPRouteFallbackExpr + ` END`
	pinotHTTPFastCanonicalExpr = `REGEXP_LIKE(` + pinotHTTPTemplateCol + `, '^https?://[a-z0-9._:-]+(/[^?#]*)?$')`
	pinotHTTPHasAbsoluteExpr   = `REGEXP_LIKE(` + pinotHTTPTemplateCol + `, '^[hH][tT][tT][pP][sS]?://')`
	pinotHTTPOriginExpr        = `REGEXP_REPLACE(` + pinotHTTPTemplateCol + `, '^([^:]+://[^/?#]+).*$', '$1')`
	pinotHTTPAuthorityExpr     = `(` + pinotHTTPHostCol + ` <> '' AND ` + pinotHTTPHostCol + ` <> 'null' AND ` + pinotHTTPSchemeCol + ` <> '' AND ` + pinotHTTPSchemeCol + ` <> 'null')`
	pinotHTTPStripQueryExpr    = `REGEXP_REPLACE(` + pinotHTTPTemplateCol + `, '[?#].*$', '')`
	pinotHTTPCanonicalExpr     = `(CASE` +
		` WHEN ` + pinotHTTPTemplateMissing + ` THEN ''` +
		` WHEN ` + pinotHTTPFastCanonicalExpr + ` THEN ` + pinotHTTPTemplateCol +
		` WHEN ` + pinotHTTPHasAbsoluteExpr + ` THEN LOWER(` + pinotHTTPOriginExpr + `) || ` + pinotHTTPRouteOrFallback +
		` WHEN ` + pinotHTTPAuthorityExpr + ` THEN LOWER(` + pinotHTTPSchemeCol + `) || '://' || LOWER(` + pinotHTTPHostCol + `) || ` + pinotHTTPRouteOrFallback +
		` ELSE ` + pinotHTTPStripQueryExpr + ` END)`
)

var absoluteHTTPTemplateRe = regexp.MustCompile(`^(?i)(https?)://([^/?#]+)(.*)$`)

// executedJourneyQuery tracks one Pinot query executed for a view so Explore
// links can include every underlying query for that view.
type executedJourneyQuery struct {
	RefID     string
	TableName string
	SQL       string
}

// JourneyFunnelStepResult is one step row in the funnel view.
type JourneyFunnelStepResult struct {
	Step              int             `json:"step" yaml:"step"`
	Type              JourneyStepType `json:"type" yaml:"type"`
	Event             string          `json:"event" yaml:"event"`
	Reached           int64           `json:"reached" yaml:"reached"`
	PercentOfStarts   *float64        `json:"percent_of_starts" yaml:"percent_of_starts"`
	PercentOfPrevious *float64        `json:"percent_of_previous" yaml:"percent_of_previous"`
	LostToNext        int64           `json:"lost_to_next" yaml:"lost_to_next"`
}

// JourneyFunnelView holds the step-by-step ordered funnel results.
type JourneyFunnelView struct {
	Entrants       int64                     `json:"entrants" yaml:"entrants"`
	Completed      int64                     `json:"completed" yaml:"completed"`
	Incomplete     int64                     `json:"incomplete" yaml:"incomplete"`
	CompletionRate *float64                  `json:"completion_rate" yaml:"completion_rate"`
	Steps          []JourneyFunnelStepResult `json:"steps" yaml:"steps"`
}

// JourneySummaryView holds whole-journey KPI aggregates.
type JourneySummaryView struct {
	Entrants           int64    `json:"entrants" yaml:"entrants"`
	Completed          int64    `json:"completed" yaml:"completed"`
	Incomplete         int64    `json:"incomplete" yaml:"incomplete"`
	CompletionRate     *float64 `json:"completion_rate" yaml:"completion_rate"`
	P75DurationSeconds *float64 `json:"p75_duration_seconds" yaml:"p75_duration_seconds"`
	ErrorCount         int64    `json:"error_count" yaml:"error_count"`
	ErrorSessions      int64    `json:"error_sessions" yaml:"error_sessions"`
	ErrorRate          *float64 `json:"error_rate" yaml:"error_rate"`
}

// JourneyTrendBucket is one entry-time bucket in the trend view.
type JourneyTrendBucket struct {
	Time           time.Time `json:"time" yaml:"time"`
	Entrants       int64     `json:"entrants" yaml:"entrants"`
	Completions    int64     `json:"completions" yaml:"completions"`
	ConversionRate *float64  `json:"conversion_rate" yaml:"conversion_rate"`
	Provisional    bool      `json:"provisional" yaml:"provisional"`
}

// JourneyTrendView holds conversion-over-time results.
type JourneyTrendView struct {
	Interval        string               `json:"interval" yaml:"interval"`
	IntervalMs      int64                `json:"interval_ms" yaml:"interval_ms"`
	HasProvisional  bool                 `json:"has_provisional" yaml:"has_provisional"`
	ProvisionalNote string               `json:"provisional_note,omitempty" yaml:"provisional_note,omitempty"`
	Buckets         []JourneyTrendBucket `json:"buckets" yaml:"buckets"`
}

// JourneyQueryResult is the finite result envelope for query-journey.
type JourneyQueryResult struct {
	Type                 string              `json:"type" yaml:"type"`
	SchemaVersion        string              `json:"schema_version" yaml:"schema_version"`
	AppID                string              `json:"app_id" yaml:"app_id"`
	AppName              string              `json:"app_name" yaml:"app_name"`
	Source               string              `json:"source" yaml:"source"`
	JourneyID            string              `json:"journey_id,omitempty" yaml:"journey_id,omitempty"`
	JourneyName          string              `json:"journey_name" yaml:"journey_name"`
	DefaultWindowSeconds int                 `json:"default_window_seconds" yaml:"default_window_seconds"`
	DatasourceUID        string              `json:"datasource_uid" yaml:"datasource_uid"`
	From                 time.Time           `json:"from" yaml:"from"`
	To                   time.Time           `json:"to" yaml:"to"`
	View                 string              `json:"view" yaml:"view"`
	Funnel               *JourneyFunnelView  `json:"funnel,omitempty" yaml:"funnel,omitempty"`
	Summary              *JourneySummaryView `json:"summary,omitempty" yaml:"summary,omitempty"`
	Trend                *JourneyTrendView   `json:"trend,omitempty" yaml:"trend,omitempty"`
}

func pinotStringPresentExpr(col string) string {
	return col + ` <> '' AND ` + col + ` <> 'null'`
}

func pinotJSONExtractScalarExpr(col, key string) string {
	return fmt.Sprintf("JSON_EXTRACT_SCALAR(%s, '$[''%s'']', 'STRING', '')", col, pinot.EscapeSQLString(key))
}

func normalizeAbsoluteHTTPTemplate(value string) (string, string, bool) {
	m := absoluteHTTPTemplateRe.FindStringSubmatch(value)
	if m == nil {
		return "", "", false
	}
	return strings.ToLower(m[1]) + "://" + strings.ToLower(m[2]) + m[3], m[3], true
}

// buildJourneyPinotStepCondition translates one validated JourneyStep into a
// PinotQL boolean predicate matching Frontend Observability's buildPinotStepCondition.
func buildJourneyPinotStepCondition(step JourneyStep) (string, error) {
	switch step.Type {
	case JourneyStepNavigation:
		return fmt.Sprintf("(eventName = 'faro.performance.navigation' AND pageId = '%s')", pinot.EscapeSQLString(step.Value)), nil
	case JourneyStepUserAction:
		return fmt.Sprintf("(eventName = 'faro.user.action' AND actionName = '%s')", pinot.EscapeSQLString(step.Value)), nil
	case JourneyStepCustomEvent:
		return fmt.Sprintf("(eventName = '%s')", pinot.EscapeSQLString(step.Value)), nil
	case JourneyStepNavigationTransition:
		return fmt.Sprintf(
			"(eventName = 'faro.navigation' AND %s = '%s' AND %s = '%s')",
			pinotJSONExtractScalarExpr("attributesJson", "fromUrl_page_id"),
			pinot.EscapeSQLString(step.FromPageID),
			pinotJSONExtractScalarExpr("attributesJson", "toUrl_page_id"),
			pinot.EscapeSQLString(step.ToPageID),
		), nil
	case JourneyStepHTTPRequest:
		var templateCond string
		if canonical, routePath, isAbs := normalizeAbsoluteHTTPTemplate(step.Value); isAbs {
			var routePrefilter string
			if routePath != "" && !strings.ContainsAny(routePath, "?#") {
				routePrefilter = fmt.Sprintf(
					"(%s = '%s' OR %s IS NULL OR %s = '' OR %s = 'null') AND ",
					pinotHTTPRouteCol, pinot.EscapeSQLString(routePath), pinotHTTPRouteCol, pinotHTTPRouteCol, pinotHTTPRouteCol,
				)
			}
			templateCond = fmt.Sprintf("%s%s = '%s'", routePrefilter, pinotHTTPCanonicalExpr, pinot.EscapeSQLString(canonical))
		} else {
			escaped := pinot.EscapeSQLString(step.Value)
			templateCond = fmt.Sprintf(
				"(%s = '%s' OR (%s AND %s = '%s'))",
				pinotHTTPRouteCol, escaped, pinotHTTPRouteMissingExpr, pinotHTTPRouteFallbackExpr, escaped,
			)
		}

		var methodCond string
		if step.Method != "" {
			methodCond = fmt.Sprintf(" AND %s = '%s'", pinotHTTPMethodCol, pinot.EscapeSQLString(step.Method))
		}
		var resultCond string
		if step.ResultFilter == JourneyHTTPResultSuccess {
			resultCond = fmt.Sprintf(" AND %s >= 200 AND %s < 300", pinotHTTPStatusCol, pinotHTTPStatusCol)
		}
		return fmt.Sprintf("(eventName IN %s AND %s%s%s)", pinotHTTPTracingEvents, templateCond, methodCond, resultCond), nil
	default:
		return "", fmt.Errorf("unsupported journey step type %q", step.Type)
	}
}

func prepareJourneyQueryParts(appID string, steps []JourneyStep, windowSeconds int) (string, int64, []string, error) {
	sqlAppID, err := pinot.FormatSQLInt(appID)
	if err != nil {
		return "", 0, nil, fmt.Errorf("invalid app id %q: %w", appID, err)
	}
	if len(steps) < journeyMinSteps || len(steps) > journeyMaxSteps {
		return "", 0, nil, fmt.Errorf("journey must have %d..%d steps, got %d", journeyMinSteps, journeyMaxSteps, len(steps))
	}
	if windowSeconds <= 0 {
		return "", 0, nil, fmt.Errorf("windowSeconds must be positive, got %d", windowSeconds)
	}
	windowMs := int64(windowSeconds) * 1000
	conds := make([]string, len(steps))
	for i, step := range steps {
		conds[i], err = buildJourneyPinotStepCondition(step)
		if err != nil {
			return "", 0, nil, err
		}
	}
	return sqlAppID, windowMs, conds, nil
}

// buildJourneyFunnelSQL builds the PinotQL query returning (level, users) for all reached levels.
// The explicit outer LIMIT strictly exceeds len(steps)+1 so Pinot's default 10-row limit
// never truncates a 10-step journey's goal level (levels 0..10 = 11 rows).
func buildJourneyFunnelSQL(appID string, steps []JourneyStep, windowSeconds int) (string, error) {
	sqlAppID, windowMs, conds, err := prepareJourneyQueryParts(appID, steps, windowSeconds)
	if err != nil {
		return "", err
	}
	condList := strings.Join(conds, ",\n      ")
	stepFilter := strings.Join(conds, " OR ")
	limit := len(steps) + 2

	return fmt.Sprintf(`%s
SELECT level, COUNT(*) AS users
FROM (
  SELECT
    sessionId,
    FUNNEL_MAX_STEP(
      "timestamp",
      '%d',
      %d,
      %s
    ) AS level
  FROM %s
  WHERE appId = %s
    AND $__timeFilter("timestamp")
    AND (%s)
    AND %s
  GROUP BY sessionId
) AS f
GROUP BY level
ORDER BY level ASC
LIMIT %d`,
		journeyPinotQueryPrefix,
		windowMs, len(steps), condList,
		journeyPinotEventsTable, sqlAppID, stepFilter, pinotStringPresentExpr("sessionId"),
		limit,
	), nil
}

func buildJourneyOverviewKPIsSQL(appID string, steps []JourneyStep, windowSeconds int) (string, error) {
	sqlAppID, windowMs, conds, err := prepareJourneyQueryParts(appID, steps, windowSeconds)
	if err != nil {
		return "", err
	}
	stepCount := len(steps)
	condList := strings.Join(conds, ",\n      ")
	stepFilter := strings.Join(conds, " OR ")
	levelExpr := fmt.Sprintf("FUNNEL_MAX_STEP(\n      \"timestamp\",\n      '%d',\n      %d,\n      %s\n    )", windowMs, stepCount, condList)
	completedExpr := fmt.Sprintf("COALESCE(SUM(CASE WHEN level >= %d THEN 1 ELSE 0 END), 0)", stepCount)

	return fmt.Sprintf(`%s
SELECT
  COUNT(*) AS entrants,
  %s AS completed,
  COALESCE(SUM(CASE WHEN level < %d THEN 1 ELSE 0 END), 0) AS dropped_off,
  FLOOR(%s * 10000.0 / GREATEST(COUNT(*), 1) + 0.5) / 100 AS completion_rate
FROM (
  SELECT
    sessionId,
    %s AS level
  FROM %s
  WHERE appId = %s
    AND $__timeFilter("timestamp")
    AND (%s)
    AND %s
  GROUP BY sessionId
  HAVING %s >= 1
) AS f
LIMIT 1`,
		journeyPinotQueryPrefix,
		completedExpr, stepCount, completedExpr,
		levelExpr, journeyPinotEventsTable, sqlAppID, stepFilter, pinotStringPresentExpr("sessionId"),
		levelExpr,
	), nil
}

func buildJourneyDurationP75SQL(appID string, steps []JourneyStep, windowSeconds int) (string, error) {
	sqlAppID, windowMs, conds, err := prepareJourneyQueryParts(appID, steps, windowSeconds)
	if err != nil {
		return "", err
	}
	stepCount := len(steps)
	condList := strings.Join(conds, ",\n      ")
	stepFilter := strings.Join(conds, " OR ")

	return fmt.Sprintf(`%s
SELECT PERCENTILE(CAST(goal_ts - entry_ts AS DOUBLE) / 1000.0, 75) AS p75_seconds
FROM (
  SELECT
    sessionId,
    FUNNEL_MAX_STEP(
      "timestamp",
      '%d',
      %d,
      %s
    ) AS level,
    MIN("timestamp") FILTER (WHERE %s) AS entry_ts,
    MIN("timestamp") FILTER (WHERE %s) AS goal_ts
  FROM %s
  WHERE appId = %s
    AND $__timeFilter("timestamp")
    AND (%s)
    AND %s
  GROUP BY sessionId
) AS f
WHERE level >= %d
  AND goal_ts >= entry_ts
  AND goal_ts - entry_ts <= %d
LIMIT 1`,
		journeyPinotQueryPrefix,
		windowMs, stepCount, condList,
		conds[0], conds[stepCount-1],
		journeyPinotEventsTable, sqlAppID, stepFilter, pinotStringPresentExpr("sessionId"),
		stepCount, windowMs,
	), nil
}

func buildJourneyErrorsSQL(appID string, steps []JourneyStep, windowSeconds int) (string, error) {
	sqlAppID, windowMs, conds, err := prepareJourneyQueryParts(appID, steps, windowSeconds)
	if err != nil {
		return "", err
	}
	stepCount := len(steps)
	condList := strings.Join(conds, ",\n        ")
	stepFilter := strings.Join(conds, " OR ")

	return fmt.Sprintf(`%s
WITH funnel AS (
  SELECT session_id
  FROM (
    SELECT
      sessionId AS session_id,
      FUNNEL_MAX_STEP(
        "timestamp",
        '%d',
        %d,
        %s
      ) AS level
    FROM %s
    WHERE appId = %s
      AND $__timeFilter("timestamp")
      AND (%s)
      AND %s
    GROUP BY sessionId
  ) AS levels
  WHERE level >= 1
),
sess_errors AS (
  SELECT sessionId AS session_id, exceptionHash AS hash
  FROM %s
  WHERE appId = %s
    AND $__timeFilter("timestamp")
    AND %s AND exceptionHash <> '0'
    AND %s
    AND %s
  GROUP BY sessionId, exceptionHash
)
SELECT
  COUNT(*) AS error_count,
  COUNT(DISTINCT session_id) AS error_sessions
FROM sess_errors
WHERE session_id IN (SELECT session_id FROM funnel)
LIMIT 1`,
		journeyPinotQueryPrefix,
		windowMs, stepCount, condList,
		journeyPinotEventsTable, sqlAppID, stepFilter, pinotStringPresentExpr("sessionId"),
		journeyPinotExceptionsTable, sqlAppID,
		pinotStringPresentExpr("exceptionHash"), pinotStringPresentExpr("exceptionType"), pinotStringPresentExpr("sessionId"),
	), nil
}

// chooseJourneyTrendInterval picks the smallest clean duration such that the
// aligned bucket count across [start, end] is at most journeyMaxTrendBuckets (120).
func chooseJourneyTrendInterval(start, end time.Time) time.Duration {
	candidates := []time.Duration{
		time.Minute,
		5 * time.Minute,
		10 * time.Minute,
		15 * time.Minute,
		30 * time.Minute,
		time.Hour,
		2 * time.Hour,
		3 * time.Hour,
		6 * time.Hour,
		8 * time.Hour,
		12 * time.Hour,
		24 * time.Hour,
	}
	startMs := start.UnixMilli()
	endMs := end.UnixMilli()
	for _, d := range candidates {
		ms := d.Milliseconds()
		buckets := (endMs / ms) - (startMs / ms) + 1
		if buckets <= journeyMaxTrendBuckets {
			return d
		}
	}
	return 24 * time.Hour
}

func formatTrendInterval(d time.Duration) string {
	switch {
	case d%(24*time.Hour) == 0:
		return fmt.Sprintf("%dd", d/(24*time.Hour))
	case d%time.Hour == 0:
		return fmt.Sprintf("%dh", d/time.Hour)
	case d%time.Minute == 0:
		return fmt.Sprintf("%dm", d/time.Minute)
	default:
		return d.String()
	}
}

// buildJourneyTrendSQL builds the conversion-over-time query bucketed by first start time.
// intervalMs is interpolated directly as a validated integer because StarTree Pinot's backend
// does not expand Grafana's frontend $__interval_ms template variable.
func buildJourneyTrendSQL(appID string, steps []JourneyStep, windowSeconds int, intervalMs int64) (string, error) {
	if intervalMs <= 0 {
		return "", fmt.Errorf("trend intervalMs must be positive, got %d", intervalMs)
	}
	sqlAppID, windowMs, conds, err := prepareJourneyQueryParts(appID, steps, windowSeconds)
	if err != nil {
		return "", err
	}
	stepCount := len(steps)
	condList := strings.Join(conds, ",\n      ")
	stepFilter := strings.Join(conds, " OR ")
	bucket := fmt.Sprintf("FLOOR(entry_ts / %d) * %d", intervalMs, intervalMs)

	return fmt.Sprintf(`%s
SELECT
  %s AS "time",
  COUNT(*) AS entrants,
  SUM(CASE WHEN level >= %d THEN 1 ELSE 0 END) AS completions,
  FLOOR(SUM(CASE WHEN level >= %d THEN 1 ELSE 0 END) * 10000.0 / COUNT(*) + 0.5) / 100 AS conversion_rate
FROM (
  SELECT
    sessionId,
    FUNNEL_MAX_STEP(
      "timestamp",
      '%d',
      %d,
      %s
    ) AS level,
    MIN("timestamp") FILTER (WHERE %s) AS entry_ts
  FROM %s
  WHERE appId = %s
    AND $__timeFilter("timestamp")
    AND (%s)
    AND %s
  GROUP BY sessionId
) AS f
WHERE level >= 1
GROUP BY %s
ORDER BY "time" ASC
LIMIT %d`,
		journeyPinotQueryPrefix,
		bucket, stepCount, stepCount,
		windowMs, stepCount, condList, conds[0],
		journeyPinotEventsTable, sqlAppID, stepFilter, pinotStringPresentExpr("sessionId"),
		bucket, journeyMaxTrendBuckets+1,
	), nil
}

// ---------------------------------------------------------------------------
// Execution and response parsing
// ---------------------------------------------------------------------------

func checkJourneyQueryResponse(resp *querysql.QueryResponse, label string) error {
	if resp == nil {
		return fmt.Errorf("faro: %s query returned nil response", label)
	}
	if len(resp.Notices) > 0 {
		return fmt.Errorf("faro: %s query returned incomplete/warning notice(s): %s", label, strings.Join(resp.Notices, "; "))
	}
	return nil
}

func columnIndexMap(resp *querysql.QueryResponse, required ...string) (map[string]int, error) {
	idx := make(map[string]int, len(resp.Columns))
	for i, c := range resp.Columns {
		idx[strings.ToLower(c.Name)] = i
	}
	for _, name := range required {
		if _, ok := idx[strings.ToLower(name)]; !ok {
			return nil, fmt.Errorf("query response missing required column %q", name)
		}
	}
	return idx, nil
}

func toInt64(v any) (int64, error) {
	switch x := v.(type) {
	case int:
		return int64(x), nil
	case int32:
		return int64(x), nil
	case int64:
		return x, nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, fmt.Errorf("non-finite number %v", x)
		}
		return int64(math.Round(x)), nil
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i, nil
		}
		f, err := x.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, fmt.Errorf("invalid numeric value %q", x)
		}
		return int64(math.Round(f)), nil
	case string:
		i, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid integer string %q", x)
		}
		return i, nil
	default:
		return 0, fmt.Errorf("expected integer, got %T (%v)", v, v)
	}
}

func toOptionalFloat64(v any) (float64, bool, error) {
	if v == nil {
		return 0, false, nil
	}
	var f float64
	switch x := v.(type) {
	case float64:
		f = x
	case float32:
		f = float64(x)
	case int:
		f = float64(x)
	case int32:
		f = float64(x)
	case int64:
		f = float64(x)
	case json.Number:
		parsed, err := x.Float64()
		if err != nil {
			return 0, false, fmt.Errorf("invalid numeric value %q", x)
		}
		f = parsed
	case string:
		trimmed := strings.TrimSpace(x)
		if trimmed == "" || strings.EqualFold(trimmed, "nan") || strings.EqualFold(trimmed, "null") {
			return 0, false, nil
		}
		parsed, err := strconv.ParseFloat(trimmed, 64)
		if err != nil {
			return 0, false, fmt.Errorf("invalid float string %q", x)
		}
		f = parsed
	default:
		return 0, false, fmt.Errorf("expected number or null, got %T (%v)", v, v)
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false, nil
	}
	return f, true, nil
}

func roundPercent(num, denom int64) *float64 {
	if denom <= 0 {
		return nil
	}
	v := math.Round(float64(num)*10000.0/float64(denom)) / 100.0
	return &v
}

func rowCell(row []any, cols map[string]int, colName string) (any, error) {
	idx, ok := cols[colName]
	if !ok || idx < 0 || idx >= len(row) {
		return nil, fmt.Errorf("row has %d cell(s), missing column %q at index %d", len(row), colName, idx)
	}
	return row[idx], nil
}

func parseJourneyFunnelCounts(resp *querysql.QueryResponse, stepCount int) ([]int64, error) {
	countsByLevel := make([]int64, stepCount+1)
	// StarTree Pinot returns zero frames (no columns, no rows) for valid empty GROUP BY queries.
	if len(resp.Columns) == 0 && len(resp.Rows) == 0 {
		return countsByLevel, nil
	}
	cols, err := columnIndexMap(resp, "level", "users")
	if err != nil {
		return nil, fmt.Errorf("faro: funnel %w", err)
	}
	if len(resp.Rows) > stepCount+1 {
		return nil, fmt.Errorf("faro: funnel query returned %d rows for a %d-step journey (unexpected result shape)", len(resp.Rows), stepCount)
	}
	seenLevels := make([]bool, stepCount+1)
	for _, row := range resp.Rows {
		lvlCell, err := rowCell(row, cols, "level")
		if err != nil {
			return nil, fmt.Errorf("faro: funnel %w", err)
		}
		usersCell, err := rowCell(row, cols, "users")
		if err != nil {
			return nil, fmt.Errorf("faro: funnel %w", err)
		}
		lvl, err := toInt64(lvlCell)
		if err != nil {
			return nil, fmt.Errorf("faro: funnel level: %w", err)
		}
		users, err := toInt64(usersCell)
		if err != nil {
			return nil, fmt.Errorf("faro: funnel users: %w", err)
		}
		if users < 0 {
			return nil, fmt.Errorf("faro: funnel returned negative user count %d for level %d", users, lvl)
		}
		if lvl < 0 || lvl > int64(stepCount) {
			return nil, fmt.Errorf("faro: funnel returned out-of-range level %d for %d-step journey", lvl, stepCount)
		}
		if lvl > math.MaxInt32 {
			return nil, fmt.Errorf("faro: funnel returned level %d that exceeds supported int index range", lvl)
		}
		idx := int(lvl)
		if seenLevels[idx] {
			return nil, fmt.Errorf("faro: funnel returned duplicate row for level %d", lvl)
		}
		seenLevels[idx] = true
		countsByLevel[idx] = users
	}
	return countsByLevel, nil
}

func parseJourneyFunnelResponse(resp *querysql.QueryResponse, steps []JourneyStep) (*JourneyFunnelView, error) {
	if err := checkJourneyQueryResponse(resp, "funnel"); err != nil {
		return nil, err
	}

	stepCount := len(steps)
	countsByLevel, err := parseJourneyFunnelCounts(resp, stepCount)
	if err != nil {
		return nil, err
	}

	// Cumulative reached per 1-based step k: sum of users at levels >= k (level 0 ignored).
	reached := make([]int64, stepCount)
	var running int64
	for k := stepCount; k >= 1; k-- {
		running += countsByLevel[k]
		reached[k-1] = running
	}

	entrants := reached[0]
	completed := reached[stepCount-1]
	stepRows := make([]JourneyFunnelStepResult, stepCount)
	for i, s := range steps {
		var pctPrev *float64
		if i > 0 {
			pctPrev = roundPercent(reached[i], reached[i-1])
		}
		var lost int64
		if i < stepCount-1 {
			lost = reached[i] - reached[i+1]
		}
		stepRows[i] = JourneyFunnelStepResult{
			Step:              i + 1,
			Type:              s.Type,
			Event:             s.DisplayLabel(),
			Reached:           reached[i],
			PercentOfStarts:   roundPercent(reached[i], entrants),
			PercentOfPrevious: pctPrev,
			LostToNext:        lost,
		}
	}

	return &JourneyFunnelView{
		Entrants:       entrants,
		Completed:      completed,
		Incomplete:     entrants - completed,
		CompletionRate: roundPercent(completed, entrants),
		Steps:          stepRows,
	}, nil
}

func parseSummaryKPIsRow(kpis *querysql.QueryResponse) (int64, int64, error) {
	if len(kpis.Columns) == 0 && len(kpis.Rows) == 0 {
		return 0, 0, nil
	}
	cols, err := columnIndexMap(kpis, "entrants", "completed", "dropped_off", "completion_rate")
	if err != nil {
		return 0, 0, fmt.Errorf("faro: summary KPIs %w", err)
	}
	if len(kpis.Rows) == 0 {
		return 0, 0, nil
	}
	entrantsCell, err := rowCell(kpis.Rows[0], cols, "entrants")
	if err != nil {
		return 0, 0, fmt.Errorf("faro: summary KPIs %w", err)
	}
	completedCell, err := rowCell(kpis.Rows[0], cols, "completed")
	if err != nil {
		return 0, 0, fmt.Errorf("faro: summary KPIs %w", err)
	}
	entrants, err := toInt64(entrantsCell)
	if err != nil {
		return 0, 0, fmt.Errorf("faro: summary entrants: %w", err)
	}
	if entrants < 0 {
		return 0, 0, fmt.Errorf("faro: summary returned negative entrants %d", entrants)
	}
	if entrants == 0 && completedCell == nil {
		return 0, 0, nil
	}
	completed, err := toInt64(completedCell)
	if err != nil {
		return 0, 0, fmt.Errorf("faro: summary completed: %w", err)
	}
	if completed < 0 {
		return 0, 0, fmt.Errorf("faro: summary returned negative completed %d", completed)
	}
	return entrants, completed, nil
}

func parseSummaryP75Row(p75 *querysql.QueryResponse, completed int64) (*float64, error) {
	if len(p75.Columns) == 0 && len(p75.Rows) == 0 {
		return nil, nil //nolint:nilnil // nil duration means no valid duration sample
	}
	cols, err := columnIndexMap(p75, "p75_seconds")
	if err != nil {
		return nil, fmt.Errorf("faro: summary p75 %w", err)
	}
	if len(p75.Rows) == 0 || completed <= 0 {
		return nil, nil //nolint:nilnil // nil duration means no completed sessions
	}
	p75Cell, err := rowCell(p75.Rows[0], cols, "p75_seconds")
	if err != nil {
		return nil, fmt.Errorf("faro: summary p75 %w", err)
	}
	val, ok, err := toOptionalFloat64(p75Cell)
	if err != nil {
		return nil, fmt.Errorf("faro: summary p75_seconds: %w", err)
	}
	if !ok {
		return nil, nil //nolint:nilnil // nil duration means NaN/null sample from Pinot
	}
	rounded := math.Round(val*1000.0) / 1000.0
	return &rounded, nil
}

func parseSummaryErrorsRow(resp *querysql.QueryResponse) (int64, int64, error) {
	if len(resp.Columns) == 0 && len(resp.Rows) == 0 {
		return 0, 0, nil
	}
	cols, err := columnIndexMap(resp, "error_count", "error_sessions")
	if err != nil {
		return 0, 0, fmt.Errorf("faro: summary errors %w", err)
	}
	if len(resp.Rows) == 0 {
		return 0, 0, nil
	}
	countCell, err := rowCell(resp.Rows[0], cols, "error_count")
	if err != nil {
		return 0, 0, fmt.Errorf("faro: summary errors %w", err)
	}
	sessionsCell, err := rowCell(resp.Rows[0], cols, "error_sessions")
	if err != nil {
		return 0, 0, fmt.Errorf("faro: summary errors %w", err)
	}
	errorCount, err := toInt64(countCell)
	if err != nil {
		return 0, 0, fmt.Errorf("faro: summary error_count: %w", err)
	}
	errorSessions, err := toInt64(sessionsCell)
	if err != nil {
		return 0, 0, fmt.Errorf("faro: summary error_sessions: %w", err)
	}
	if errorCount < 0 || errorSessions < 0 {
		return 0, 0, fmt.Errorf("faro: summary returned negative error totals (error_count=%d, error_sessions=%d)", errorCount, errorSessions)
	}
	return errorCount, errorSessions, nil
}

func parseJourneySummaryResponses(kpis, p75, errResp *querysql.QueryResponse) (*JourneySummaryView, error) {
	if err := checkJourneyQueryResponse(kpis, "summary KPIs"); err != nil {
		return nil, err
	}
	if err := checkJourneyQueryResponse(p75, "summary duration p75"); err != nil {
		return nil, err
	}
	if err := checkJourneyQueryResponse(errResp, "summary errors"); err != nil {
		return nil, err
	}

	entrants, completed, err := parseSummaryKPIsRow(kpis)
	if err != nil {
		return nil, err
	}
	p75Seconds, err := parseSummaryP75Row(p75, completed)
	if err != nil {
		return nil, err
	}
	errorCount, errorSessions, err := parseSummaryErrorsRow(errResp)
	if err != nil {
		return nil, err
	}

	return &JourneySummaryView{
		Entrants:           entrants,
		Completed:          completed,
		Incomplete:         entrants - completed,
		CompletionRate:     roundPercent(completed, entrants),
		P75DurationSeconds: p75Seconds,
		ErrorCount:         errorCount,
		ErrorSessions:      errorSessions,
		ErrorRate:          roundPercent(errorSessions, entrants),
	}, nil
}

func parseJourneyTrendBuckets(resp *querysql.QueryResponse, interval time.Duration, rangeEnd time.Time, window time.Duration) ([]JourneyTrendBucket, bool, error) {
	if len(resp.Columns) == 0 && len(resp.Rows) == 0 {
		return []JourneyTrendBucket{}, false, nil
	}
	cols, err := columnIndexMap(resp, "time", "entrants", "completions", "conversion_rate")
	if err != nil {
		return nil, false, fmt.Errorf("faro: trend %w", err)
	}
	if len(resp.Rows) > journeyMaxTrendBuckets {
		return nil, false, fmt.Errorf("faro: trend query exceeded %d buckets (result truncated)", journeyMaxTrendBuckets)
	}
	buckets := make([]JourneyTrendBucket, 0, len(resp.Rows))
	hasProvisional := false
	for _, row := range resp.Rows {
		timeCell, err := rowCell(row, cols, "time")
		if err != nil {
			return nil, false, fmt.Errorf("faro: trend %w", err)
		}
		entrantsCell, err := rowCell(row, cols, "entrants")
		if err != nil {
			return nil, false, fmt.Errorf("faro: trend %w", err)
		}
		completionsCell, err := rowCell(row, cols, "completions")
		if err != nil {
			return nil, false, fmt.Errorf("faro: trend %w", err)
		}
		tsMs, err := toInt64(timeCell)
		if err != nil {
			return nil, false, fmt.Errorf("faro: trend time: %w", err)
		}
		entrants, err := toInt64(entrantsCell)
		if err != nil {
			return nil, false, fmt.Errorf("faro: trend entrants: %w", err)
		}
		completions, err := toInt64(completionsCell)
		if err != nil {
			return nil, false, fmt.Errorf("faro: trend completions: %w", err)
		}
		if entrants < 0 || completions < 0 {
			return nil, false, fmt.Errorf("faro: trend returned negative counts (entrants=%d, completions=%d)", entrants, completions)
		}
		bucketStart := time.UnixMilli(tsMs).UTC()
		provisional := bucketStart.Add(interval).Add(window).After(rangeEnd)
		if provisional {
			hasProvisional = true
		}
		buckets = append(buckets, JourneyTrendBucket{
			Time:           bucketStart,
			Entrants:       entrants,
			Completions:    completions,
			ConversionRate: roundPercent(completions, entrants),
			Provisional:    provisional,
		})
	}
	return buckets, hasProvisional, nil
}

func parseJourneyTrendResponse(resp *querysql.QueryResponse, interval time.Duration, rangeEnd time.Time, windowSeconds int) (*JourneyTrendView, error) {
	if err := checkJourneyQueryResponse(resp, "trend"); err != nil {
		return nil, err
	}

	window := time.Duration(windowSeconds) * time.Second
	buckets, hasProvisional, err := parseJourneyTrendBuckets(resp, interval, rangeEnd, window)
	if err != nil {
		return nil, err
	}

	view := &JourneyTrendView{
		Interval:       formatTrendInterval(interval),
		IntervalMs:     interval.Milliseconds(),
		HasProvisional: hasProvisional,
		Buckets:        buckets,
	}
	if hasProvisional {
		view.ProvisionalNote = "Recent buckets marked provisional may still have sessions whose completion window extends past the query end time."
	}
	return view, nil
}

func executeJourneyQueryView(
	ctx context.Context,
	runner pinotQuerier,
	datasourceUID, appID string,
	def JourneyDefinition,
	view string,
	start, end time.Time,
) (*JourneyFunnelView, *JourneySummaryView, *JourneyTrendView, []executedJourneyQuery, error) {
	windowSeconds := def.effectiveWindowSeconds()

	switch view {
	case journeyViewFunnel:
		sqlStr, err := buildJourneyFunnelSQL(appID, def.Steps, windowSeconds)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		resp, err := runner.Query(ctx, datasourceUID, pinot.QueryRequest{
			RawSQL:    sqlStr,
			TableName: journeyPinotEventsTable,
			Start:     start,
			End:       end,
		})
		if err != nil {
			return nil, nil, nil, nil, err
		}
		funnel, err := parseJourneyFunnelResponse(resp, def.Steps)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		return funnel, nil, nil, []executedJourneyQuery{{RefID: "A", TableName: journeyPinotEventsTable, SQL: sqlStr}}, nil

	case journeyViewSummary:
		kpiSQL, err := buildJourneyOverviewKPIsSQL(appID, def.Steps, windowSeconds)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		p75SQL, err := buildJourneyDurationP75SQL(appID, def.Steps, windowSeconds)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		errorsSQL, err := buildJourneyErrorsSQL(appID, def.Steps, windowSeconds)
		if err != nil {
			return nil, nil, nil, nil, err
		}

		// Summary is one atomic result: if any component query fails, cancel peers and fail the command.
		g, gctx := errgroup.WithContext(ctx)
		g.SetLimit(3)

		var kpiResp, p75Resp, errorsResp *querysql.QueryResponse
		g.Go(func() error {
			var qErr error
			kpiResp, qErr = runner.Query(gctx, datasourceUID, pinot.QueryRequest{
				RawSQL: kpiSQL, TableName: journeyPinotEventsTable, Start: start, End: end,
			})
			return qErr
		})
		g.Go(func() error {
			var qErr error
			p75Resp, qErr = runner.Query(gctx, datasourceUID, pinot.QueryRequest{
				RawSQL: p75SQL, TableName: journeyPinotEventsTable, Start: start, End: end,
			})
			return qErr
		})
		g.Go(func() error {
			var qErr error
			errorsResp, qErr = runner.Query(gctx, datasourceUID, pinot.QueryRequest{
				RawSQL: errorsSQL, TableName: journeyPinotEventsTable, Start: start, End: end,
			})
			return qErr
		})
		if err := g.Wait(); err != nil {
			return nil, nil, nil, nil, err
		}

		summary, err := parseJourneySummaryResponses(kpiResp, p75Resp, errorsResp)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		executed := []executedJourneyQuery{
			{RefID: "A", TableName: journeyPinotEventsTable, SQL: kpiSQL},
			{RefID: "B", TableName: journeyPinotEventsTable, SQL: p75SQL},
			{RefID: "C", TableName: journeyPinotEventsTable, SQL: errorsSQL},
		}
		return nil, summary, nil, executed, nil

	case journeyViewTrend:
		interval := chooseJourneyTrendInterval(start, end)
		sqlStr, err := buildJourneyTrendSQL(appID, def.Steps, windowSeconds, interval.Milliseconds())
		if err != nil {
			return nil, nil, nil, nil, err
		}
		resp, err := runner.Query(ctx, datasourceUID, pinot.QueryRequest{
			RawSQL:     sqlStr,
			TableName:  journeyPinotEventsTable,
			Start:      start,
			End:        end,
			IntervalMs: interval.Milliseconds(),
		})
		if err != nil {
			return nil, nil, nil, nil, err
		}
		trend, err := parseJourneyTrendResponse(resp, interval, end, windowSeconds)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		return nil, nil, trend, []executedJourneyQuery{{RefID: "A", TableName: journeyPinotEventsTable, SQL: sqlStr}}, nil

	default:
		return nil, nil, nil, nil, errors.New("unsupported view: " + view)
	}
}

// buildJourneyExploreURL builds a single Grafana Explore pane containing every
// Pinot query executed for the selected view over the exact absolute range.
func buildJourneyExploreURL(host string, orgID int64, dsUID, dsType string, start, end time.Time, executed []executedJourneyQuery) string {
	if strings.TrimSpace(host) == "" || dsUID == "" || len(executed) == 0 {
		return ""
	}
	if dsType == "" {
		dsType = pinot.DatasourceType
	}
	queries := make([]any, 0, len(executed))
	for _, q := range executed {
		queries = append(queries, map[string]any{
			"refId":       q.RefID,
			"queryType":   "PinotQL",
			"editorMode":  "Code",
			"displayType": "TABLE",
			"tableName":   q.TableName,
			"pinotQlCode": q.SQL,
			"datasource":  dsquery.ExploreDatasource(dsType, dsUID),
		})
	}
	from := strconv.FormatInt(start.UnixMilli(), 10)
	to := strconv.FormatInt(end.UnixMilli(), 10)
	return dsquery.BuildExploreURL(host, orgID, dsquery.SinglePane(dsUID, queries, from, to, nil), nil)
}
