package faro //nolint:testpackage // Tests SQL builders, interval selection, and response parsers directly.

import (
	"math"
	"net/url"
	"strings"
	"testing"
	"time"

	querysql "github.com/grafana/gcx/internal/query/sql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildJourneyPinotStepCondition_AllFiveTypesAndEscaping(t *testing.T) {
	tests := []struct {
		name     string
		step     JourneyStep
		contains []string
	}{
		{
			name:     "navigation escapes single quote",
			step:     JourneyStep{Type: JourneyStepNavigation, Value: "/d/a'b/*"},
			contains: []string{"eventName = 'faro.performance.navigation'", "pageId = '/d/a''b/*'"},
		},
		{
			name:     "user_action",
			step:     JourneyStep{Type: JourneyStepUserAction, Value: "add-to-cart"},
			contains: []string{"eventName = 'faro.user.action'", "actionName = 'add-to-cart'"},
		},
		{
			name:     "custom_event",
			step:     JourneyStep{Type: JourneyStepCustomEvent, Value: "order_confirmed"},
			contains: []string{"eventName = 'order_confirmed'"},
		},
		{
			name: "navigation_transition",
			step: JourneyStep{Type: JourneyStepNavigationTransition, FromPageID: "/cart", ToPageID: "/checkout"},
			contains: []string{
				"eventName = 'faro.navigation'",
				"JSON_EXTRACT_SCALAR(attributesJson, '$[''fromUrl_page_id'']', 'STRING', '') = '/cart'",
				"JSON_EXTRACT_SCALAR(attributesJson, '$[''toUrl_page_id'']', 'STRING', '') = '/checkout'",
			},
		},
		{
			name: "http_request route with method and success filter",
			step: JourneyStep{Type: JourneyStepHTTPRequest, Value: "/api/payments", Method: "POST", ResultFilter: JourneyHTTPResultSuccess},
			contains: []string{
				"eventName IN ('faro.tracing.fetch', 'faro.tracing.xml-http-request')",
				`"attributesJson.url.template_path" = '/api/payments'`,
				`"attributesJson.http.method" = 'POST'`,
				`"attributesJson.http.status_code" >= 200 AND "attributesJson.http.status_code" < 300`,
			},
		},
		{
			name: "http_request absolute URL canonicalizes scheme and host",
			step: JourneyStep{Type: JourneyStepHTTPRequest, Value: "HTTPS://API.Example.com/v1/orders", ResultFilter: JourneyHTTPResultAll},
			contains: []string{
				`"attributesJson.url.template_path" = '/v1/orders'`,
				"= 'https://api.example.com/v1/orders'",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cond, err := buildJourneyPinotStepCondition(tc.step)
			require.NoError(t, err)
			for _, want := range tc.contains {
				assert.Contains(t, cond, want)
			}
		})
	}
}

func TestBuildJourneyFunnelSQL_InvariantsAndTenSteps(t *testing.T) {
	steps := make([]JourneyStep, 10)
	for i := range steps {
		steps[i] = JourneyStep{Type: JourneyStepCustomEvent, Value: "step_" + string(rune('a'+i))}
	}

	sql, err := buildJourneyFunnelSQL("159", steps, 1800)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(sql, journeyPinotQueryPrefix))
	assert.Contains(t, sql, "FROM faro_pinot_events_v2")
	assert.Contains(t, sql, "WHERE appId = 159")
	assert.Contains(t, sql, "'1800000'")
	assert.Contains(t, sql, "LIMIT 12")
	assert.Contains(t, sql, "sessionId <> '' AND sessionId <> 'null'")

	_, err = buildJourneyFunnelSQL("159; DROP TABLE x", steps, 1800)
	require.Error(t, err)
}

func TestBuildJourneySummaryAndTrendSQL_Invariants(t *testing.T) {
	steps := []JourneyStep{
		{Type: JourneyStepNavigation, Value: "/cart"},
		{Type: JourneyStepHTTPRequest, Value: "/api/payments", Method: "POST", ResultFilter: JourneyHTTPResultSuccess},
		{Type: JourneyStepCustomEvent, Value: "order_confirmed"},
	}

	kpiSQL, err := buildJourneyOverviewKPIsSQL("42", steps, 900)
	require.NoError(t, err)
	assert.Contains(t, kpiSQL, "FROM faro_pinot_events_v2")
	assert.Contains(t, kpiSQL, "'900000'")
	assert.Contains(t, kpiSQL, "LIMIT 1")

	p75SQL, err := buildJourneyDurationP75SQL("42", steps, 900)
	require.NoError(t, err)
	assert.Contains(t, p75SQL, "PERCENTILE(CAST(goal_ts - entry_ts AS DOUBLE) / 1000.0, 75) AS p75_seconds")
	assert.Contains(t, p75SQL, "goal_ts - entry_ts <= 900000")

	errorsSQL, err := buildJourneyErrorsSQL("42", steps, 900)
	require.NoError(t, err)
	assert.Contains(t, errorsSQL, "FROM faro_pinot_exceptions_v1")
	assert.Contains(t, errorsSQL, "GROUP BY sessionId, exceptionHash")
	assert.Contains(t, errorsSQL, "COUNT(*) AS error_count")
	assert.Contains(t, errorsSQL, "COUNT(DISTINCT session_id) AS error_sessions")

	trendSQL, err := buildJourneyTrendSQL("42", steps, 900, 3600000)
	require.NoError(t, err)
	assert.Contains(t, trendSQL, "FLOOR(entry_ts / 3600000) * 3600000")
	assert.NotContains(t, trendSQL, "$__interval_ms")
	assert.Contains(t, trendSQL, "LIMIT 121")
}

func TestChooseJourneyTrendInterval_NeverExceeds120Buckets(t *testing.T) {
	end := time.Date(2026, 12, 16, 15, 37, 0, 0, time.UTC)
	for _, span := range []time.Duration{
		30 * time.Minute,
		2 * time.Hour,
		24 * time.Hour,
		7 * 24 * time.Hour,
		30 * 24 * time.Hour,
	} {
		start := end.Add(-span)
		d := chooseJourneyTrendInterval(start, end)
		ms := d.Milliseconds()
		buckets := (end.UnixMilli() / ms) - (start.UnixMilli() / ms) + 1
		assert.LessOrEqual(t, buckets, int64(journeyMaxTrendBuckets), "span %s picked %s (%d buckets)", span, d, buckets)
	}
}

func TestParseJourneyFunnelResponse_RFCWorkedExampleAndEmpty(t *testing.T) {
	steps := []JourneyStep{
		{Type: JourneyStepNavigation, Value: "/cart"},
		{Type: JourneyStepHTTPRequest, Value: "/api/payments", Method: "POST", ResultFilter: JourneyHTTPResultSuccess},
		{Type: JourneyStepCustomEvent, Value: "order_confirmed"},
	}

	t.Run("RFC 5-session worked example", func(t *testing.T) {
		// Levels: 0 -> 1 session (no start), 1 -> 2 sessions (skipped payment + in-progress),
		// 2 -> 1 session (cart+payment), 3 -> 1 session (full completion).
		resp := &querysql.QueryResponse{
			Columns: []querysql.Column{{Name: "level", Type: "number"}, {Name: "users", Type: "number"}},
			Rows:    [][]any{{int64(0), int64(1)}, {int64(1), int64(2)}, {int64(2), int64(1)}, {int64(3), int64(1)}},
		}
		got, err := parseJourneyFunnelResponse(resp, steps)
		require.NoError(t, err)
		assert.Equal(t, int64(4), got.Entrants)
		assert.Equal(t, int64(1), got.Completed)
		assert.Equal(t, int64(3), got.Incomplete)
		require.NotNil(t, got.CompletionRate)
		assert.InDelta(t, 25.0, *got.CompletionRate, 0.001)

		require.Len(t, got.Steps, 3)
		assert.Equal(t, int64(4), got.Steps[0].Reached)
		assert.InDelta(t, 100.0, *got.Steps[0].PercentOfStarts, 0.001)
		assert.Nil(t, got.Steps[0].PercentOfPrevious)
		assert.Equal(t, int64(2), got.Steps[0].LostToNext)

		assert.Equal(t, int64(2), got.Steps[1].Reached)
		assert.InDelta(t, 50.0, *got.Steps[1].PercentOfStarts, 0.001)
		assert.InDelta(t, 50.0, *got.Steps[1].PercentOfPrevious, 0.001)
		assert.Equal(t, int64(1), got.Steps[1].LostToNext)

		assert.Equal(t, int64(1), got.Steps[2].Reached)
		assert.InDelta(t, 25.0, *got.Steps[2].PercentOfStarts, 0.001)
		assert.InDelta(t, 50.0, *got.Steps[2].PercentOfPrevious, 0.001)
		assert.Equal(t, int64(0), got.Steps[2].LostToNext)
	})

	t.Run("no traffic empty response succeeds with nulls", func(t *testing.T) {
		got, err := parseJourneyFunnelResponse(&querysql.QueryResponse{}, steps)
		require.NoError(t, err)
		assert.Equal(t, int64(0), got.Entrants)
		assert.Nil(t, got.CompletionRate)
		require.Len(t, got.Steps, 3)
		assert.Nil(t, got.Steps[0].PercentOfStarts)
	})

	t.Run("rejects missing required column", func(t *testing.T) {
		_, err := parseJourneyFunnelResponse(&querysql.QueryResponse{
			Columns: []querysql.Column{{Name: "level", Type: "number"}},
			Rows:    [][]any{{int64(1)}},
		}, steps)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `missing required column "users"`)
	})

	t.Run("rejects incomplete notice", func(t *testing.T) {
		_, err := parseJourneyFunnelResponse(&querysql.QueryResponse{
			Notices: []string{"numGroupsLimit reached"},
		}, steps)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "incomplete/warning notice")
	})

	t.Run("rejects 64-bit out-of-range level safely", func(t *testing.T) {
		_, err := parseJourneyFunnelResponse(&querysql.QueryResponse{
			Columns: []querysql.Column{{Name: "level"}, {Name: "users"}},
			Rows:    [][]any{{int64(1) << 32, int64(5)}},
		}, steps)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "out-of-range level")
	})

	t.Run("rejects ragged row without panicking", func(t *testing.T) {
		_, err := parseJourneyFunnelResponse(&querysql.QueryResponse{
			Columns: []querysql.Column{{Name: "level"}, {Name: "users"}},
			Rows:    [][]any{{int64(1)}},
		}, steps)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `missing column "users"`)
	})

	t.Run("rejects duplicate levels and negative counts", func(t *testing.T) {
		_, err := parseJourneyFunnelResponse(&querysql.QueryResponse{
			Columns: []querysql.Column{{Name: "level"}, {Name: "users"}},
			Rows:    [][]any{{int64(1), int64(2)}, {int64(1), int64(3)}},
		}, steps)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "duplicate row for level 1")

		_, err = parseJourneyFunnelResponse(&querysql.QueryResponse{
			Columns: []querysql.Column{{Name: "level"}, {Name: "users"}},
			Rows:    [][]any{{int64(1), int64(-2)}},
		}, steps)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "negative user count")
	})
}

func TestParseJourneySummaryResponses_ErrorMathAndNulls(t *testing.T) {
	t.Run("normal values including error dedup rate", func(t *testing.T) {
		kpis := &querysql.QueryResponse{
			Columns: []querysql.Column{{Name: "entrants"}, {Name: "completed"}, {Name: "dropped_off"}, {Name: "completion_rate"}},
			Rows:    [][]any{{float64(4), float64(1), float64(3), float64(25)}},
		}
		p75 := &querysql.QueryResponse{
			Columns: []querysql.Column{{Name: "p75_seconds"}},
			Rows:    [][]any{{float64(12.3456)}},
		}
		errResp := &querysql.QueryResponse{
			Columns: []querysql.Column{{Name: "error_count"}, {Name: "error_sessions"}},
			Rows:    [][]any{{float64(2), float64(1)}},
		}
		got, err := parseJourneySummaryResponses(kpis, p75, errResp)
		require.NoError(t, err)
		assert.Equal(t, int64(4), got.Entrants)
		assert.Equal(t, int64(1), got.Completed)
		assert.Equal(t, int64(3), got.Incomplete)
		assert.InDelta(t, 25.0, *got.CompletionRate, 0.001)
		assert.InDelta(t, 12.346, *got.P75DurationSeconds, 0.001)
		assert.Equal(t, int64(2), got.ErrorCount)
		assert.Equal(t, int64(1), got.ErrorSessions)
		assert.InDelta(t, 25.0, *got.ErrorRate, 0.001)
	})

	t.Run("zero entrants with NULL SUM and NaN p75 yield zero counts and nulls", func(t *testing.T) {
		kpis := &querysql.QueryResponse{
			Columns: []querysql.Column{{Name: "entrants"}, {Name: "completed"}, {Name: "dropped_off"}, {Name: "completion_rate"}},
			Rows:    [][]any{{int64(0), nil, nil, nil}},
		}
		p75 := &querysql.QueryResponse{
			Columns: []querysql.Column{{Name: "p75_seconds"}},
			Rows:    [][]any{{math.NaN()}},
		}
		errResp := &querysql.QueryResponse{
			Columns: []querysql.Column{{Name: "error_count"}, {Name: "error_sessions"}},
			Rows:    [][]any{{int64(0), int64(0)}},
		}
		got, err := parseJourneySummaryResponses(kpis, p75, errResp)
		require.NoError(t, err)
		assert.Nil(t, got.CompletionRate)
		assert.Nil(t, got.P75DurationSeconds)
		assert.Nil(t, got.ErrorRate)
	})
}

func TestParseJourneyTrendResponse_ProvisionalAndEmpty(t *testing.T) {
	end := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	b1 := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	b2 := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)

	resp := &querysql.QueryResponse{
		Columns: []querysql.Column{{Name: "time"}, {Name: "entrants"}, {Name: "completions"}, {Name: "conversion_rate"}},
		Rows: [][]any{
			{b1.UnixMilli(), int64(100), int64(50), float64(50)},
			{b2.UnixMilli(), int64(80), int64(20), float64(25)},
		},
	}
	got, err := parseJourneyTrendResponse(resp, time.Hour, end, 1800)
	require.NoError(t, err)
	assert.Equal(t, "1h", got.Interval)
	assert.True(t, got.HasProvisional)
	require.Len(t, got.Buckets, 2)
	// b1 ends at 11:00; +30m = 11:30 <= 12:00 -> complete
	assert.False(t, got.Buckets[0].Provisional)
	// b2 ends at 12:00; +30m = 12:30 > 12:00 -> provisional
	assert.True(t, got.Buckets[1].Provisional)

	empty, err := parseJourneyTrendResponse(&querysql.QueryResponse{}, time.Hour, end, 1800)
	require.NoError(t, err)
	assert.NotNil(t, empty.Buckets)
	assert.Empty(t, empty.Buckets)
	assert.False(t, empty.HasProvisional)
}

func TestBuildJourneyExploreURL_IncludesAllSummaryQueries(t *testing.T) {
	start := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	executed := []executedJourneyQuery{
		{RefID: "A", TableName: journeyPinotEventsTable, SQL: "SELECT 1"},
		{RefID: "B", TableName: journeyPinotEventsTable, SQL: "SELECT 2"},
		{RefID: "C", TableName: journeyPinotEventsTable, SQL: "SELECT 3"},
	}

	raw := buildJourneyExploreURL("https://example.grafana.net", 1, "pinot-uid", "startree-pinot-datasource", start, end, executed)
	require.NotEmpty(t, raw)
	parsed, err := url.Parse(raw)
	require.NoError(t, err)
	panes := parsed.Query().Get("panes")
	assert.Contains(t, panes, `"refId":"A"`)
	assert.Contains(t, panes, `"refId":"B"`)
	assert.Contains(t, panes, `"refId":"C"`)
}
