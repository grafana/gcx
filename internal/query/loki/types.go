package loki

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/grafana/gcx/internal/query/dataframe"
)

// QueryRequest represents a Loki query request.
type QueryRequest struct {
	Query string
	Start time.Time
	End   time.Time
	Step  time.Duration
	Limit int
	// Instant forces an instant query even when Start and End are set (for
	// example an instant query evaluated at a --time timestamp).
	Instant bool
}

// IsRange returns true if this is a range query.
func (r QueryRequest) IsRange() bool {
	return !r.Instant && !r.Start.IsZero() && !r.End.IsZero()
}

// QueryResponse represents the response from a Loki query.
type QueryResponse struct {
	Status    string          `json:"status"`
	Data      QueryResultData `json:"data"`
	ErrorType string          `json:"errorType,omitempty"`
	Error     string          `json:"error,omitempty"`
}

// QueryResultData holds the query result data.
type QueryResultData struct {
	ResultType string        `json:"resultType"`
	Result     []StreamEntry `json:"result"`
	Stats      *QueryStats   `json:"stats,omitempty"`
	Notices    []FrameNotice `json:"notices,omitempty"`
}

// StreamEntry represents a single log stream from the query result.
//
// Stream holds ONLY the indexed stream labels — the labels that are valid
// inside a {...} LogQL selector. Structured metadata and query-time parsed
// labels are per-line (they can differ between lines that share the same
// indexed labels), so they live on each LogEntry in Values, not here.
type StreamEntry struct {
	Stream map[string]string `json:"stream"`
	Values []LogEntry        `json:"values"`
}

// LogEntry is a single log line within a stream. It carries the line body plus
// the two categories of non-indexed key/value data Loki attaches per line:
//
//   - StructuredMetadata: attached at ingest, not indexed. Only usable as a
//     post-pipe label filter (e.g. `{app="x"} | detected_level="error"`),
//     never inside a {...} selector.
//   - Parsed: extracted at query time by a parser stage (`| json`, `| logfmt`).
//
// Keeping them distinct from the indexed Stream labels lets callers build valid
// LogQL instead of dropping a structured-metadata key into a {...} selector
// (which matches nothing).
type LogEntry struct {
	Timestamp          string            `json:"timestamp"`
	Line               string            `json:"line"`
	StructuredMetadata map[string]string `json:"structuredMetadata,omitempty"`
	Parsed             map[string]string `json:"parsed,omitempty"`
}

// QueryStats contains statistics about the query execution.
type QueryStats struct {
	Summary QuerySummary `json:"summary"`
}

// QuerySummary contains summary statistics.
type QuerySummary struct {
	BytesProcessedPerSecond int64   `json:"bytesProcessedPerSecond,omitempty"`
	LinesProcessedPerSecond int64   `json:"linesProcessedPerSecond,omitempty"`
	TotalBytesProcessed     int64   `json:"totalBytesProcessed,omitempty"`
	TotalLinesProcessed     int64   `json:"totalLinesProcessed,omitempty"`
	ExecTime                float64 `json:"execTime,omitempty"`
}

// LabelsResponse represents the response from the Loki labels API.
type LabelsResponse struct {
	Status string   `json:"status"`
	Data   []string `json:"data"`
}

// SeriesResponse represents the response from the Loki series API.
type SeriesResponse struct {
	Status string              `json:"status"`
	Data   []map[string]string `json:"data"`
}

// PatternsResponse represents the response from the Loki detected-patterns API.
type PatternsResponse struct {
	Status string    `json:"status"`
	Data   []Pattern `json:"data"`

	// Filter records a client-side level filter applied to Data. gcx-only: it
	// is not in Loki's response and is kept out of JSON/YAML output.
	Filter *PatternsFilter `json:"-"`
}

// PatternsFilter describes what a client-side level filter did to a
// PatternsResponse, so empty results can say the filter, not Loki, emptied them.
type PatternsFilter struct {
	Levels    []string // requested levels, in CanonicalLevel spelling
	Dropped   int      // patterns Loki returned that the filter removed
	Available []string // distinct levels among the dropped patterns, sorted; empty when Loki reported none
}

// EmptyMessage explains an empty result that the level filter caused, or ""
// when the filter did not empty the response.
func (f *PatternsFilter) EmptyMessage() string {
	if f == nil || f.Dropped == 0 {
		return ""
	}
	flag := "--level " + strings.Join(f.Levels, ",")
	if len(f.Available) == 0 {
		return fmt.Sprintf("No patterns match %s: Loki returned %d, but reported no level for any of them (this Loki version may not report levels)", flag, f.Dropped)
	}
	return fmt.Sprintf("No patterns match %s: Loki returned %d, with levels %s", flag, f.Dropped, strings.Join(f.Available, ", "))
}

// FilterByLevel keeps only patterns whose level, spelled with CanonicalLevel,
// is one of levels (already in CanonicalLevel spelling). Patterns without a
// level never match. A no-op when levels is empty.
func (r *PatternsResponse) FilterByLevel(levels []string) {
	if len(levels) == 0 {
		return
	}
	want := make(map[string]bool, len(levels))
	for _, l := range levels {
		want[l] = true
	}

	kept := make([]Pattern, 0, len(r.Data))
	seen := map[string]bool{}
	for _, p := range r.Data {
		lvl := CanonicalLevel(p.Level)
		if want[lvl] {
			kept = append(kept, p)
			continue
		}
		if lvl != "" {
			seen[lvl] = true
		}
	}

	f := &PatternsFilter{Levels: levels, Dropped: len(r.Data) - len(kept)}
	for lvl := range seen {
		f.Available = append(f.Available, lvl)
	}
	sort.Strings(f.Available)
	r.Data = kept
	r.Filter = f
}

// Pattern is one detected log pattern (with "<_>" placeholders for the
// variable parts, directly reusable in a LogQL pattern filter) and its
// per-bucket sample counts. Each sample is a [timestamp, count] tuple with
// the timestamp in Unix seconds — unlike the nanosecond-epoch start/end
// request params this endpoint takes.
// gcx derives totalCount by summing sample counts; it is not part of Loki's response.
type Pattern struct {
	Pattern    string    `json:"pattern"`
	Level      string    `json:"level,omitempty"`
	Samples    [][]int64 `json:"samples"`
	TotalCount int64     `json:"totalCount"`
}

// MetricQueryResponse represents the response from a metric LogQL query.
// It uses the same structure as a Prometheus response (time-series with metric labels).
type MetricQueryResponse struct {
	Status string          `json:"status"`
	Data   MetricQueryData `json:"data"`
}

// MetricQueryData holds the metric query result data.
type MetricQueryData struct {
	ResultType string              `json:"resultType"`
	Result     []MetricQuerySample `json:"result"`
}

// MetricQuerySample represents a single time-series from a metric LogQL query.
type MetricQuerySample struct {
	Metric map[string]string `json:"metric"`
	Value  []any             `json:"value,omitempty"`  // [timestamp, value] for instant queries
	Values [][]any           `json:"values,omitempty"` // [[timestamp, value], ...] for range queries
}

// GrafanaQueryResponse is the top-level Grafana datasource query response.
type GrafanaQueryResponse = dataframe.Response

// GrafanaResult represents a single result from a Grafana query.
type GrafanaResult = dataframe.Result

// DataFrame represents a Grafana data frame.
type DataFrame = dataframe.Frame

// DataFrameSchema describes the structure of a data frame.
type DataFrameSchema = dataframe.Schema

// FrameMeta contains metadata about a data frame.
type FrameMeta = dataframe.Meta

// FrameStat represents a single statistic from query execution.
type FrameStat = dataframe.Stat

// FrameNotice represents a notice or warning from the query.
type FrameNotice = dataframe.Notice

// Field describes a field in a data frame.
type Field = dataframe.Field

// DataFrameData contains the actual data values.
type DataFrameData = dataframe.Data
