package prometheus_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/grafana/gcx/internal/query/prometheus"
	"github.com/grafana/gcx/internal/queryerror"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeNDJSON writes each frame as its own JSON line, matching the search
// API's streamed response shape (batches, then a trailer).
func writeNDJSON(w http.ResponseWriter, frames ...string) {
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	_, _ = w.Write([]byte(strings.Join(frames, "\n") + "\n"))
}

func TestClient_SearchMetricNames(t *testing.T) {
	var (
		capturedPath  string
		capturedQuery url.Values
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		capturedQuery = r.URL.Query()

		writeNDJSON(w,
			`{"results":[{"name":"up","score":95,"type":"gauge","help":"1 if up","unit":""}]}`,
			`{"results":[{"name":"go_goroutines","score":80}]}`,
			`{"status":"success","has_more":true,"warnings":["limit reached"]}`,
		)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)

	resp, err := client.SearchMetricNames(context.Background(), "grafanacloud-prom", prometheus.SearchOptions{
		Search:          []string{"up", "go"},
		Match:           []string{`{job="api"}`},
		Algorithm:       "jarowinkler",
		Threshold:       50,
		SortBy:          "score",
		Limit:           50,
		IncludeScore:    true,
		IncludeMetadata: true,
	})
	require.NoError(t, err)

	assert.Equal(t, "/api/datasources/uid/grafanacloud-prom/resources/api/v1/search/metric_names", capturedPath)
	// Each value goes under the parameter names from before and after the
	// search parameter rename.
	assert.Equal(t, []string{"up", "go"}, capturedQuery["search[]"])
	assert.Equal(t, []string{`"up" OR "go"`}, capturedQuery["search"])
	assert.Equal(t, []string{`{job="api"}`}, capturedQuery["match[]"])
	assert.Equal(t, []string{"jarowinkler"}, capturedQuery["fuzz_alg"])
	assert.Equal(t, []string{"jarowinkler"}, capturedQuery["algorithm"])
	assert.Equal(t, []string{"50"}, capturedQuery["fuzz_threshold"])
	assert.Equal(t, []string{"50"}, capturedQuery["threshold"])
	assert.Equal(t, "score", capturedQuery.Get("sort_by"))
	assert.Equal(t, "50", capturedQuery.Get("limit"))
	assert.Equal(t, "true", capturedQuery.Get("include_score"))
	assert.Equal(t, "true", capturedQuery.Get("include_metadata"))

	require.NotNil(t, resp)
	require.Len(t, resp.Results, 2)
	assert.Equal(t, "up", resp.Results[0].Name)
	assert.InDelta(t, 95.0, resp.Results[0].Score, 0)
	assert.Equal(t, "gauge", resp.Results[0].Type)
	assert.Equal(t, "1 if up", resp.Results[0].Help)
	assert.Equal(t, "go_goroutines", resp.Results[1].Name)
	assert.InDelta(t, 80.0, resp.Results[1].Score, 0)
	assert.True(t, resp.HasMore)
	assert.Equal(t, []string{"limit reached"}, resp.Warnings)
}

func TestClient_SearchMetricNames_OmitsUnsetOptionalParams(t *testing.T) {
	var capturedQuery url.Values

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedQuery = r.URL.Query()
		writeNDJSON(w, `{"status":"success","has_more":false}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)

	_, err := client.SearchMetricNames(context.Background(), "prom", prometheus.SearchOptions{})
	require.NoError(t, err)

	for _, key := range []string{"search[]", "search", "match[]", "start", "end", "fuzz_alg", "algorithm", "fuzz_threshold", "threshold", "sort_by", "sort_dir", "limit", "include_score", "include_metadata"} {
		_, present := capturedQuery[key]
		assert.False(t, present, "expected %q to be omitted", key)
	}
	// case_sensitive is always sent, since false differs from the server
	// default (true).
	assert.Equal(t, "false", capturedQuery.Get("case_sensitive"))
}

func TestClient_SearchMetricNames_CaseSensitive(t *testing.T) {
	for _, caseSensitive := range []bool{false, true} {
		t.Run(strconv.FormatBool(caseSensitive), func(t *testing.T) {
			var capturedQuery url.Values

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				capturedQuery = r.URL.Query()
				writeNDJSON(w, `{"status":"success"}`)
			}))
			defer srv.Close()

			_, err := newTestClient(t, srv.URL).SearchMetricNames(context.Background(), "prom", prometheus.SearchOptions{CaseSensitive: caseSensitive})
			require.NoError(t, err)

			assert.Equal(t, strconv.FormatBool(caseSensitive), capturedQuery.Get("case_sensitive"))
		})
	}
}

// TestClient_SearchMetricNames_TimeRange pins start and end to Unix seconds,
// the form both servers parse.
func TestClient_SearchMetricNames_TimeRange(t *testing.T) {
	var capturedQuery url.Values

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedQuery = r.URL.Query()
		writeNDJSON(w, `{"status":"success"}`)
	}))
	defer srv.Close()

	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	_, err := newTestClient(t, srv.URL).SearchMetricNames(context.Background(), "prom", prometheus.SearchOptions{
		Start: start,
		End:   start.Add(time.Hour),
	})
	require.NoError(t, err)

	assert.Equal(t, "1767225600", capturedQuery.Get("start"))
	assert.Equal(t, "1767229200", capturedQuery.Get("end"))
}

// TestClient_SearchMetricNames_FractionalScore proves Score decodes as
// float64, not int: the real search API returns fuzzy-match scores with
// fractional values (e.g. jarowinkler similarity), which an int field would
// truncate or fail to decode.
func TestClient_SearchMetricNames_FractionalScore(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeNDJSON(w,
			`{"results":[{"name":"up","score":0.925}]}`,
			`{"status":"success"}`,
		)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)

	resp, err := client.SearchMetricNames(context.Background(), "prom", prometheus.SearchOptions{})
	require.NoError(t, err)

	require.Len(t, resp.Results, 1)
	assert.InDelta(t, 0.925, resp.Results[0].Score, 0)
}

// TestClient_SearchMetricNames_IncompleteStreamReturnsPartialResults proves
// the full client path — not just the decoder — surfaces a trailerless
// stream (a server shutdown or interrupted upstream connection mid-batch) as
// a successful, truncated response instead of an error.
func TestClient_SearchMetricNames_IncompleteStreamReturnsPartialResults(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		_, _ = w.Write([]byte(`{"results":[{"name":"up"},{"name":"go_goroutines"}]}` + "\n"))
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)

	resp, err := client.SearchMetricNames(context.Background(), "prom", prometheus.SearchOptions{})
	require.NoError(t, err)
	require.Len(t, resp.Results, 2)
	assert.True(t, resp.HasMore, "an incomplete stream must be flagged as truncated, never silently reported as complete")
	require.Len(t, resp.Warnings, 1)
	assert.Contains(t, resp.Warnings[0], "without a completion trailer")
}

func TestClient_SearchLabelNames(t *testing.T) {
	var capturedPath string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		writeNDJSON(w,
			`{"results":[{"name":"job"},{"name":"instance"}]}`,
			`{"status":"success","has_more":false}`,
		)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)

	resp, err := client.SearchLabelNames(context.Background(), "prom", prometheus.SearchOptions{Search: []string{"job"}})
	require.NoError(t, err)

	assert.Equal(t, "/api/datasources/uid/prom/resources/api/v1/search/label_names", capturedPath)
	require.Len(t, resp.Results, 2)
	assert.Equal(t, "job", resp.Results[0].Name)
	assert.Equal(t, "instance", resp.Results[1].Name)
	assert.False(t, resp.HasMore)
}

func TestClient_SearchLabelValues(t *testing.T) {
	var (
		capturedPath  string
		capturedQuery url.Values
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		capturedQuery = r.URL.Query()
		writeNDJSON(w,
			`{"results":[{"value":"prometheus"},{"value":"node"}]}`,
			`{"status":"success","has_more":false}`,
		)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)

	resp, err := client.SearchLabelValues(context.Background(), "prom", "job", prometheus.SearchOptions{Search: []string{"pro"}})
	require.NoError(t, err)

	assert.Equal(t, "/api/datasources/uid/prom/resources/api/v1/search/label_values", capturedPath)
	assert.Equal(t, "job", capturedQuery.Get("label"))
	require.Len(t, resp.Results, 2)
	assert.Equal(t, "prometheus", resp.Results[0].Value)
	assert.Equal(t, "node", resp.Results[1].Value)
}

// TestClient_Search_ErrorTrailer proves an in-band error trailer (the
// storage backend failing mid-stream, after a 200 OK and at least one batch)
// routes through queryerror.APIError like every other search failure —
// datasource/operation framing, the errorType folded into the message, and
// Experimental/CloudOnly availability hints — rather than a bare, untyped
// error. StatusCode follows Prometheus's own getDefaultErrorCode mapping
// (web/api/v1/api.go) for the errorType, rather than being hardcoded to 500
// for every in-band failure regardless of cause.
func TestClient_Search_ErrorTrailer(t *testing.T) {
	tests := []struct {
		errorType  string
		wantStatus int
	}{
		{errorType: "bad_data", wantStatus: http.StatusBadRequest},
		{errorType: "execution", wantStatus: http.StatusUnprocessableEntity},
		{errorType: "canceled", wantStatus: 499},
		{errorType: "timeout", wantStatus: http.StatusServiceUnavailable},
		{errorType: "internal", wantStatus: http.StatusInternalServerError},
		{errorType: "some-future-errortype-unavailable-in-this-release", wantStatus: http.StatusInternalServerError},
	}

	for _, tc := range tests {
		t.Run(tc.errorType, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writeNDJSON(w,
					`{"results":[{"name":"up"}]}`,
					fmt.Sprintf(`{"status":"error","errorType":%q,"error":"context deadline exceeded"}`, tc.errorType),
				)
			}))
			defer srv.Close()

			client := newTestClient(t, srv.URL)

			_, err := client.SearchMetricNames(context.Background(), "prom", prometheus.SearchOptions{})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "context deadline exceeded")
			assert.Contains(t, err.Error(), tc.errorType, "the errorType is folded into the message, not carried in ErrorSource")

			var apiErr *queryerror.APIError
			require.ErrorAs(t, err, &apiErr)
			assert.Equal(t, tc.wantStatus, apiErr.StatusCode)
			assert.Empty(t, apiErr.ErrorSource, "ErrorSource is reserved for Grafana's downstream/plugin source, not the search API's errorType")
			assert.True(t, apiErr.Experimental)
			assert.False(t, apiErr.CloudOnly)
			assert.Equal(t, http.StatusOK, apiErr.TransportStatus, "the transport itself returned 200; only the in-band trailer failed")
		})
	}
}

// TestClient_Search_ErrorTrailer_EmptyFieldsDoNotProduceBlankMessage proves
// an error trailer with empty error/errorType fields (permitted by the wire
// contract, even if unusual) doesn't render as a bare "()" — the Message
// field is empty rather than a formatted "empty (empty)" string.
func TestClient_Search_ErrorTrailer_EmptyFieldsDoNotProduceBlankMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeNDJSON(w, `{"status":"error"}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)

	_, err := client.SearchMetricNames(context.Background(), "prom", prometheus.SearchOptions{})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "()")
	assert.NotContains(t, err.Error(), ": ")
}

// TestClient_Search_FeatureNotEnabled pins each server's real disabled
// response to the enable hint, and proves other failures don't get it.
func TestClient_Search_FeatureNotEnabled(t *testing.T) {
	tests := []struct {
		name     string
		status   int
		body     string
		wantHint bool
	}{
		{
			name:     "Mimir 404 feature_not_enabled",
			status:   http.StatusNotFound,
			body:     `{"status":"error","errorType":"feature_not_enabled","error":"the experimental search API is not enabled"}`,
			wantHint: true,
		},
		{
			// Prometheus maps errorType unavailable to HTTP 500 by default.
			name:     "Prometheus 500 search API disabled",
			status:   http.StatusInternalServerError,
			body:     `{"status":"error","errorType":"unavailable","error":"search API disabled"}`,
			wantHint: true,
		},
		{
			name:   "bare 404 from a server without the endpoint",
			status: http.StatusNotFound,
			body:   "404 page not found\n",
		},
		{
			// Same errorType and status as the disabled case, so only the
			// message may trigger the hint.
			name:   "Prometheus 500 TSDB not ready",
			status: http.StatusInternalServerError,
			body:   `{"status":"error","errorType":"unavailable","error":"TSDB not ready"}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			_, err := newTestClient(t, srv.URL).SearchMetricNames(context.Background(), "prom", prometheus.SearchOptions{Limit: 50})
			require.Error(t, err)

			// Flagged experimental so the CLI's route-absent handling
			// applies to the bare-404 case.
			var apiErr *queryerror.APIError
			require.ErrorAs(t, err, &apiErr)
			assert.True(t, apiErr.Experimental)
			assert.Equal(t, tc.status, apiErr.StatusCode)

			if tc.wantHint {
				assert.Contains(t, err.Error(), "search API is not enabled on this server")
				assert.Contains(t, err.Error(), "--enable-feature=search-api")
				assert.Contains(t, err.Error(), "-querier.experimental-search-api-enabled")
			} else {
				assert.NotContains(t, err.Error(), "not enabled on this server")
			}
		})
	}
}

// TestClient_Search_ExpressionQuotesTerms proves the search expression
// quotes every term, so operator words, parentheses and spaces in a term stay
// literal, and escapes the only two characters the expression parser treats
// as special inside quotes.
func TestClient_Search_ExpressionQuotesTerms(t *testing.T) {
	tests := []struct {
		name  string
		terms []string
		want  string
	}{
		{name: "one term", terms: []string{"up"}, want: `"up"`},
		{name: "operator words and parentheses", terms: []string{"NOT", "a AND (b)"}, want: `"NOT" OR "a AND (b)"`},
		{name: "quote and backslash", terms: []string{`say "hi"`, `C:\dir`}, want: `"say \"hi\"" OR "C:\\dir"`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var capturedQuery url.Values
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				capturedQuery = r.URL.Query()
				writeNDJSON(w, `{"status":"success"}`)
			}))
			defer srv.Close()

			_, err := newTestClient(t, srv.URL).SearchMetricNames(context.Background(), "prom", prometheus.SearchOptions{Search: tc.terms})
			require.NoError(t, err)
			assert.Equal(t, []string{tc.want}, capturedQuery["search"])
			assert.Equal(t, tc.terms, capturedQuery["search[]"])
		})
	}
}

// TestClient_Search_ExpressionByteCap proves an expression the servers'
// parser would reject (over 4096 bytes) fails before any request, and one
// at exactly the cap is sent. search[] has no byte cap, so without this check
// the same terms would work on servers from before the parameter rename and
// fail on servers after it.
func TestClient_Search_ExpressionByteCap(t *testing.T) {
	// One quoted term costs len(term)+2 bytes.
	atCap := strings.Repeat("a", 4096-2)
	overCap := atCap + "a"

	tests := []struct {
		name     string
		term     string
		wantSent bool
	}{
		{name: "at the cap", term: atCap, wantSent: true},
		{name: "over the cap", term: overCap},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests++
				writeNDJSON(w, `{"status":"success"}`)
			}))
			defer srv.Close()

			_, err := newTestClient(t, srv.URL).SearchMetricNames(context.Background(), "prom", prometheus.SearchOptions{Search: []string{tc.term}})
			if tc.wantSent {
				require.NoError(t, err)
				assert.Equal(t, 1, requests)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), "4097 bytes")
			assert.Contains(t, err.Error(), "at most 4096")
			assert.Equal(t, 0, requests)
		})
	}
}

// TestClient_Search_CursorRequestCarriesOnlyCursor proves a cursor request
// sends no other parameter, label included: the cursor stands for all of
// them, and servers reject a cursor request with any other search parameter.
// It also proves next_cursor is read from the trailer.
func TestClient_Search_CursorRequestCarriesOnlyCursor(t *testing.T) {
	var capturedQuery url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedQuery = r.URL.Query()
		writeNDJSON(w,
			`{"results":[{"value":"b"}]}`,
			`{"status":"success","has_more":true,"next_cursor":"page3"}`,
		)
	}))
	defer srv.Close()

	resp, err := newTestClient(t, srv.URL).SearchLabelValues(context.Background(), "prom", "job", prometheus.SearchOptions{
		Cursor:        "page2",
		Search:        []string{"up"},
		Match:         []string{`{job="api"}`},
		CaseSensitive: true,
		Algorithm:     "jarowinkler",
		Threshold:     70,
		Limit:         5,
	})
	require.NoError(t, err)

	assert.Equal(t, url.Values{"cursor": []string{"page2"}}, capturedQuery)
	assert.Equal(t, "page3", resp.NextCursor)
	assert.True(t, resp.HasMore)
}

// TestClient_SearchMetadata_SendsNewNamesOnly proves the metadata request
// sends the search expression under the new name only, and no parameter of
// the other search endpoints: the endpoint exists only on releases from
// after the rename, and it rejects or ignores the others.
func TestClient_SearchMetadata_SendsNewNamesOnly(t *testing.T) {
	var capturedPath string
	var capturedQuery url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		capturedQuery = r.URL.Query()
		writeNDJSON(w,
			`{"results":[{"name":"http_requests","type":"counter","help":"Total HTTP requests.","unit":"requests"}]}`,
			`{"status":"success","has_more":true,"next_cursor":"m2"}`,
		)
	}))
	defer srv.Close()

	resp, err := newTestClient(t, srv.URL).SearchMetadata(context.Background(), "prom", prometheus.SearchMetadataOptions{
		Expression: `"http" OR "request"`,
		SortDir:    "dsc",
		Limit:      5,
	})
	require.NoError(t, err)

	assert.Equal(t, "/api/datasources/uid/prom/resources/api/v1/search/metadata", capturedPath)
	assert.Equal(t, url.Values{
		"search":         []string{`"http" OR "request"`},
		"case_sensitive": []string{"false"},
		"sort_dir":       []string{"dsc"},
		"limit":          []string{"5"},
	}, capturedQuery)
	assert.Equal(t, []prometheus.MetricNameResult{{Name: "http_requests", Type: "counter", Help: "Total HTTP requests.", Unit: "requests"}}, resp.Results)
	assert.Equal(t, "m2", resp.NextCursor)
}

func TestClient_SearchMetadata_CursorRequestCarriesOnlyCursor(t *testing.T) {
	var capturedQuery url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedQuery = r.URL.Query()
		writeNDJSON(w, `{"results":[]}`, `{"status":"success"}`)
	}))
	defer srv.Close()

	_, err := newTestClient(t, srv.URL).SearchMetadata(context.Background(), "prom", prometheus.SearchMetadataOptions{
		Cursor: "m2", Expression: "http", Limit: 5,
	})
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"m2"}}, capturedQuery)
}

// TestClient_Search_IgnoredSearchFails proves a request that sends search
// without search[] fails when the server reports search as an unknown
// parameter: the server then searched without any term, so its results do
// not answer the search. A server reports it in the trailer, or in a 400
// error message.
func TestClient_Search_IgnoredSearchFails(t *testing.T) {
	trailer := func(w http.ResponseWriter) {
		writeNDJSON(w, `{"results":[{"name":"up"}]}`, `{"status":"success","warnings":["ignored unknown parameters: \"other\", \"search\""]}`)
	}
	badRequest := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"status":"error","errorType":"bad_data","error":"missing search[]; ignored unknown parameters: \"search\""}`))
	}
	tests := []struct {
		name  string
		reply func(http.ResponseWriter)
		call  func(*prometheus.Client) error
	}{
		{"expression, trailer warning", trailer, func(c *prometheus.Client) error {
			_, err := c.SearchMetricNames(context.Background(), "prom", prometheus.SearchOptions{Expression: "up AND NOT go"})
			return err
		}},
		{"expression, 400", badRequest, func(c *prometheus.Client) error {
			_, err := c.SearchLabelNames(context.Background(), "prom", prometheus.SearchOptions{Expression: "job OR instance"})
			return err
		}},
		{"metadata expression, trailer warning", trailer, func(c *prometheus.Client) error {
			_, err := c.SearchMetadata(context.Background(), "prom", prometheus.SearchMetadataOptions{Expression: "http"})
			return err
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { tc.reply(w) }))
			defer srv.Close()

			err := tc.call(newTestClient(t, srv.URL))
			require.ErrorIs(t, err, prometheus.ErrSearchIgnored)
		})
	}
}

// TestClient_Search_TermsBadRequestIsNotSearchIgnored proves a 400 to a
// request with terms is not reported as an ignored search: gcx also sends
// the terms as search[], so a server release that does not know search still
// reads the terms.
func TestClient_Search_TermsBadRequestIsNotSearchIgnored(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"status":"error","errorType":"bad_data","error":"invalid limit; ignored unknown parameters: \"search\""}`))
	}))
	defer srv.Close()

	_, err := newTestClient(t, srv.URL).SearchLabelNames(context.Background(), "prom", prometheus.SearchOptions{Search: []string{"job"}})
	require.Error(t, err)
	require.NotErrorIs(t, err, prometheus.ErrSearchIgnored)
	assert.Contains(t, err.Error(), "invalid limit")
}

// TestClient_Search_ExpressionWorksWhenOtherParamsAreUnknown proves an
// expression search succeeds when the server reports only other unknown
// parameters. gcx sends the old and new algorithm and threshold names, so a
// server after the rename always reports fuzz_alg and fuzz_threshold.
func TestClient_Search_ExpressionWorksWhenOtherParamsAreUnknown(t *testing.T) {
	opts := prometheus.SearchOptions{Expression: "up AND NOT go", Algorithm: "jarowinkler", Threshold: 70}
	const unknown = `ignored unknown parameters: "fuzz_alg", "fuzz_threshold", "orgId"`

	t.Run("trailer warning", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeNDJSON(w, `{"results":[{"name":"up"}]}`, `{"status":"success","warnings":["`+strings.ReplaceAll(unknown, `"`, `\"`)+`"]}`)
		}))
		defer srv.Close()

		resp, err := newTestClient(t, srv.URL).SearchMetricNames(context.Background(), "prom", opts)
		require.NoError(t, err)
		require.Len(t, resp.Results, 1)
		assert.Equal(t, []string{`ignored unknown parameters: "orgId"`}, resp.Warnings)
	})

	t.Run("400", func(t *testing.T) {
		body, err := json.Marshal(map[string]string{"status": "error", "errorType": "bad_data", "error": "invalid limit; " + unknown})
		require.NoError(t, err)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write(body)
		}))
		defer srv.Close()

		_, err = newTestClient(t, srv.URL).SearchMetricNames(context.Background(), "prom", opts)
		require.Error(t, err)
		require.NotErrorIs(t, err, prometheus.ErrSearchIgnored)
		assert.Contains(t, err.Error(), `invalid limit; ignored unknown parameters: "orgId"`)
		assert.NotContains(t, err.Error(), "fuzz_alg")
	})
}

// TestClient_Search_TermsKeepWorkingWhenSearchIsUnknown proves terms still
// work on a server from before the rename: gcx also sends them as search[],
// so the unknown search parameter is not an error, and its warning is
// dropped.
func TestClient_Search_TermsKeepWorkingWhenSearchIsUnknown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeNDJSON(w, `{"results":[{"name":"up"}]}`, `{"status":"success","warnings":["ignored unknown parameters: \"algorithm\", \"search\", \"threshold\""]}`)
	}))
	defer srv.Close()

	resp, err := newTestClient(t, srv.URL).SearchMetricNames(context.Background(), "prom", prometheus.SearchOptions{Search: []string{"up"}, Algorithm: "subsequence", Threshold: 80})
	require.NoError(t, err)
	assert.Empty(t, resp.Warnings)
}

// TestClient_Search_ExpressionIsSentUnquoted proves an expression goes out
// as search exactly as given, with no search[], and that Search is ignored
// next to it.
func TestClient_Search_ExpressionIsSentUnquoted(t *testing.T) {
	var queries []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.Query())
		writeNDJSON(w, `{"results":[]}`, `{"status":"success"}`)
	}))
	defer srv.Close()
	c := newTestClient(t, srv.URL)

	const expr = `query-scheduler AND NOT ("frontend" OR bucket)`
	_, err := c.SearchMetricNames(context.Background(), "prom", prometheus.SearchOptions{Expression: expr, Search: []string{"ignored"}})
	require.NoError(t, err)
	_, err = c.SearchMetadata(context.Background(), "prom", prometheus.SearchMetadataOptions{Expression: expr})
	require.NoError(t, err)

	for _, q := range queries {
		assert.Equal(t, []string{expr}, q["search"])
		_, sent := q["search[]"]
		assert.False(t, sent, "search[] cannot carry an operator, so it is not sent")
	}
}

func TestClient_Search_RawExpressionByteCap(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		writeNDJSON(w, `{"results":[]}`, `{"status":"success"}`)
	}))
	defer srv.Close()
	c := newTestClient(t, srv.URL)

	_, err := c.SearchMetricNames(context.Background(), "prom", prometheus.SearchOptions{Expression: strings.Repeat("a", 4096)})
	require.NoError(t, err)

	_, err = c.SearchMetricNames(context.Background(), "prom", prometheus.SearchOptions{Expression: strings.Repeat("a", 4097)})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "search expression too long: it takes 4097 bytes, and servers accept at most 4096")
	_, err = c.SearchMetadata(context.Background(), "prom", prometheus.SearchMetadataOptions{Expression: strings.Repeat("a", 4097)})
	require.Error(t, err)
	assert.Equal(t, 1, requests, "an expression over the cap sends no request")
}

func TestSearchMetadataOptions_Validate(t *testing.T) {
	require.NoError(t, prometheus.SearchMetadataOptions{Expression: strings.Repeat("a", 4096)}.Validate())
	require.NoError(t, prometheus.SearchMetadataOptions{}.Validate())

	err := prometheus.SearchMetadataOptions{Expression: strings.Repeat("a", 4097)}.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "search expression too long: it takes 4097 bytes")
}

func TestSearchOptions_Validate(t *testing.T) {
	require.NoError(t, prometheus.SearchOptions{Expression: strings.Repeat("a", 4096)}.Validate())
	require.NoError(t, prometheus.SearchOptions{Search: []string{"up"}}.Validate())

	err := prometheus.SearchOptions{Expression: strings.Repeat("a", 4097)}.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "search expression too long: it takes 4097 bytes")

	err = prometheus.SearchOptions{Search: []string{strings.Repeat("a", 2100), strings.Repeat("b", 2100)}}.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "search terms too long")
}

// TestClient_Search_DatasourcePathRefusedGetsHint proves the 403 that the
// Grafana Prometheus datasource sends for a resource path it does not allow
// says that the request did not reach the server.
func TestClient_Search_DatasourcePathRefusedGetsHint(t *testing.T) {
	tests := []struct {
		name     string
		body     string
		wantHint bool
	}{
		{"datasource refused the path", `{"message":"the requested resource path is not supported by this datasource"}`, true},
		{"other 403", `{"message":"permission denied"}`, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			_, err := newTestClient(t, srv.URL).SearchMetadata(context.Background(), "prom", prometheus.SearchMetadataOptions{Expression: "http"})
			require.Error(t, err)
			if tc.wantHint {
				assert.Contains(t, err.Error(), "does not allow this search API path")
			} else {
				assert.NotContains(t, err.Error(), "does not allow this search API path")
			}
			var qe *queryerror.APIError
			require.ErrorAs(t, err, &qe, "the hint keeps the upstream error as the cause")
			assert.Equal(t, http.StatusForbidden, qe.StatusCode)
		})
	}
}

// TestClient_Search_NoNextCursor proves a trailer without next_cursor, as
// every server release without cursor pagination sends, leaves NextCursor
// empty.
func TestClient_Search_NoNextCursor(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeNDJSON(w, `{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true}`)
	}))
	defer srv.Close()

	resp, err := newTestClient(t, srv.URL).SearchMetricNames(context.Background(), "prom", prometheus.SearchOptions{Search: []string{"up"}})
	require.NoError(t, err)
	assert.Empty(t, resp.NextCursor)
	assert.True(t, resp.HasMore)
}

// TestClient_Search_SubstringOnOldServerGetsHint proves the 400 a server
// release without the substring algorithms sends gets a hint, in the error
// formats of both servers, and that an unrelated 400 gets none.
func TestClient_Search_SubstringOnOldServerGetsHint(t *testing.T) {
	tests := []struct {
		name      string
		algorithm string
		message   string
		wantHint  bool
	}{
		{name: "Mimir", algorithm: "substring", message: `invalid fuzz_alg "substring" (allowed: subsequence, jarowinkler)`, wantHint: true},
		{name: "Prometheus", algorithm: "substring_left", message: `unsupported fuzz_alg "substring_left": must be one of [subsequence jarowinkler]`, wantHint: true},
		{name: "other 400", algorithm: "substring", message: `invalid limit: must be >= 0`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(map[string]string{"status": "error", "errorType": "bad_data", "error": tc.message})
			require.NoError(t, err)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write(body)
			}))
			defer srv.Close()

			_, err = newTestClient(t, srv.URL).SearchMetricNames(context.Background(), "prom", prometheus.SearchOptions{Search: []string{"up"}, Algorithm: tc.algorithm})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.message, "the upstream error must stay in the chain")
			if tc.wantHint {
				assert.Contains(t, err.Error(), "does not support the "+tc.algorithm+" algorithm")
			} else {
				assert.NotContains(t, err.Error(), "does not support")
			}
		})
	}
}

// TestClient_Search_DropsRenamedParamWarnings proves gcx hides the unknown
// parameters warning that its own duplicate names cause, and keeps every
// other name and every other warning. Mimir's format is
// `ignored unknown parameters: "a", "b"`.
func TestClient_Search_DropsRenamedParamWarnings(t *testing.T) {
	withTerm := prometheus.SearchOptions{Search: []string{"up"}, Algorithm: "jarowinkler", Threshold: 70}

	tests := []struct {
		name    string
		opts    prometheus.SearchOptions
		warning string
		want    []string
	}{
		{
			name:    "server before the rename: only new names",
			opts:    withTerm,
			warning: `ignored unknown parameters: "algorithm", "search", "threshold"`,
			want:    []string{"other"},
		},
		{
			name:    "server after the rename: only old names",
			opts:    withTerm,
			warning: `ignored unknown parameters: "fuzz_alg", "fuzz_threshold", "search[]"`,
			want:    []string{"other"},
		},
		{
			name:    "datasource custom parameter stays",
			opts:    withTerm,
			warning: `ignored unknown parameters: "algorithm", "orgId", "search", "threshold"`,
			want:    []string{`ignored unknown parameters: "orgId"`, "other"},
		},
		{
			name:    "a name gcx did not send stays",
			opts:    prometheus.SearchOptions{},
			warning: `ignored unknown parameters: "search"`,
			want:    []string{`ignored unknown parameters: "search"`, "other"},
		},
		{
			name:    "text that does not parse stays",
			opts:    withTerm,
			warning: `ignored unknown parameters: "search", "algo`,
			want:    []string{`ignored unknown parameters: "search", "algo`, "other"},
		},
		{
			name:    "empty name list stays",
			opts:    withTerm,
			warning: `ignored unknown parameters: `,
			want:    []string{`ignored unknown parameters: `, "other"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			trailer, err := json.Marshal(map[string]any{"status": "success", "warnings": []string{tc.warning, "other"}})
			require.NoError(t, err)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				writeNDJSON(w, string(trailer))
			}))
			defer srv.Close()

			resp, err := newTestClient(t, srv.URL).SearchMetricNames(context.Background(), "prom", tc.opts)
			require.NoError(t, err)
			assert.Equal(t, tc.want, resp.Warnings)
		})
	}
}

// TestClient_Search_DropsRenamedParamsFromErrorMessage proves the same
// filter applies to the suffix Mimir appends to a 400 error message.
func TestClient_Search_DropsRenamedParamsFromErrorMessage(t *testing.T) {
	tests := []struct {
		name    string
		message string
		want    string
		notWant string
	}{
		{
			name:    "only gcx names: suffix removed",
			message: `invalid limit: must be >= 0; ignored unknown parameters: "algorithm", "search", "threshold"`,
			want:    "invalid limit: must be >= 0",
			notWant: "ignored unknown parameters",
		},
		{
			name:    "other names stay",
			message: `invalid limit: must be >= 0; ignored unknown parameters: "orgId", "search"`,
			want:    `invalid limit: must be >= 0; ignored unknown parameters: "orgId"`,
			notWant: `"search"`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(map[string]string{"status": "error", "errorType": "bad_data", "error": tc.message})
			require.NoError(t, err)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write(body)
			}))
			defer srv.Close()

			_, err = newTestClient(t, srv.URL).SearchMetricNames(context.Background(), "prom", prometheus.SearchOptions{Search: []string{"up"}, Algorithm: "jarowinkler", Threshold: 70})
			require.Error(t, err)
			assert.True(t, strings.HasSuffix(err.Error(), tc.want), "got %q", err.Error())
			assert.NotContains(t, err.Error(), tc.notWant)
		})
	}
}

// TestClient_Search_Warnings pins where each server puts warnings:
// Prometheus on the first batch (the trailer repeats only a changed set),
// Mimir on the trailer. All are surfaced, each once, in arrival order.
func TestClient_Search_Warnings(t *testing.T) {
	tests := []struct {
		name   string
		frames []string
		want   []string
	}{
		{
			name: "Prometheus: first batch only",
			frames: []string{
				`{"results":[{"name":"up"}],"warnings":["partial result: store unavailable"]}`,
				`{"results":[{"name":"go_goroutines"}]}`,
				`{"status":"success","has_more":false}`,
			},
			want: []string{"partial result: store unavailable"},
		},
		{
			name: "Prometheus: trailer re-sends a grown set",
			frames: []string{
				`{"results":[{"name":"up"}],"warnings":["a"]}`,
				`{"status":"success","has_more":false,"warnings":["a","b"]}`,
			},
			want: []string{"a", "b"},
		},
		{
			name: "Mimir: trailer only",
			frames: []string{
				`{"results":[{"name":"up"}]}`,
				`{"status":"success","has_more":true,"warnings":["limit reached"]}`,
			},
			want: []string{"limit reached"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				writeNDJSON(w, tc.frames...)
			}))
			defer srv.Close()

			resp, err := newTestClient(t, srv.URL).SearchMetricNames(context.Background(), "prom", prometheus.SearchOptions{})
			require.NoError(t, err)
			assert.Equal(t, tc.want, resp.Warnings)
		})
	}
}

// TestDecodeSearchStream_IncompleteStream proves a stream without a trailer
// returns the results read so far — flagged as truncated, with a warning
// explaining why — instead of discarding them as an error. The search API's
// client contract requires tolerating an abrupt EOF without a trailer (e.g.
// transport failures or server shutdown); Grafana's datasource proxy
// forwards an interrupted upstream connection the same way.
func TestDecodeSearchStream_IncompleteStream(t *testing.T) {
	const (
		batch   = `{"results":[{"name":"up"},{"name":"go_goroutines"}]}` + "\n"
		trailer = `{"status":"success","has_more":false}` + "\n"
	)

	tests := []struct {
		name        string
		body        string
		limit       int64
		wantWarning string
		sizeLimited bool
	}{
		{
			name:        "no trailer",
			body:        batch,
			limit:       1 << 20,
			wantWarning: "search stream ended after 2 results without a completion trailer",
		},
		{
			name:        "cut mid-line",
			body:        batch + `{"results":[{"na`,
			limit:       1 << 20,
			wantWarning: "search stream ended after 2 results without a completion trailer",
		},
		{
			name:        "size cap hit",
			body:        batch + batch + trailer,
			limit:       int64(len(batch)) + 10,
			wantWarning: "search response exceeded the",
			sizeLimited: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			n, hasMore, warnings, incomplete, err := prometheus.DecodeSearchStream(context.Background(), strings.NewReader(tc.body), tc.limit)
			require.NoError(t, err)
			assert.Equal(t, 2, n)
			assert.True(t, hasMore, "an incomplete stream must be flagged as truncated, never silently reported as complete")
			assert.True(t, incomplete, "cut short by our own cap or an interrupted connection, not a real has_more=true trailer")
			require.Len(t, warnings, 1)
			assert.Contains(t, warnings[0], tc.wantWarning)

			resp, err := prometheus.DecodeSearchStreamResponse(context.Background(), strings.NewReader(tc.body), tc.limit)
			require.NoError(t, err)
			assert.Equal(t, tc.sizeLimited, resp.SizeLimited)
		})
	}

	t.Run("stream ending exactly at the cap is complete", func(t *testing.T) {
		body := batch + trailer
		n, hasMore, warnings, incomplete, err := prometheus.DecodeSearchStream(context.Background(), strings.NewReader(body), int64(len(body)))
		require.NoError(t, err)
		assert.Equal(t, 2, n)
		assert.False(t, hasMore)
		assert.False(t, incomplete)
		assert.Empty(t, warnings)

		resp, err := prometheus.DecodeSearchStreamResponse(context.Background(), strings.NewReader(body), int64(len(body)))
		require.NoError(t, err)
		assert.False(t, resp.SizeLimited)
	})
}

// TestDecodeSearchStream_ContextCancelled proves a cancelled context is
// reported as a cancellation, not folded into the generic "failed to parse
// response" or "no completion trailer" messages — a caller aborting the
// request is a different situation from the server or proxy ending the
// stream early.
func TestDecodeSearchStream_ContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	n, hasMore, warnings, incomplete, err := prometheus.DecodeSearchStream(ctx, strings.NewReader(`{"results":[{"name":"up"}]}`+"\n"), 1<<20)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cancelled")
	assert.Equal(t, 0, n)
	assert.False(t, hasMore)
	assert.False(t, incomplete)
	assert.Empty(t, warnings)
}

func TestClient_Search_OtherHTTPErrorIsRaw(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"forbidden"}`))
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)

	_, err := client.SearchMetricNames(context.Background(), "prom", prometheus.SearchOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "403")
	assert.NotContains(t, err.Error(), "experimental")
}

// TestClient_Search_NonOKBodyReadFailurePreservesStatusCode proves that when
// reading a non-200 response body itself fails (a truncated response, here:
// the server promises more body than it sends before closing), the real
// HTTP status code is still preserved on the resulting APIError — and with
// it, the auth-suggestion and availability handling that status code
// drives — instead of being lost in a generic wrapped error.
func TestClient_Search_NonOKBodyReadFailurePreservesStatusCode(t *testing.T) {
	// net/http reads the request before the handler sends the truncated response.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"short"`))
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)

	_, err := client.SearchMetricNames(context.Background(), "prom", prometheus.SearchOptions{})
	require.Error(t, err)

	var apiErr *queryerror.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusUnauthorized, apiErr.StatusCode)
}

func TestClient_BuildSearchPathsEscapeUID(t *testing.T) {
	c := &prometheus.Client{}

	assert.Contains(t, c.BuildSearchMetricNamesPath("uid/../admin"), "uid%2F..%2Fadmin")
	assert.Contains(t, c.BuildSearchLabelNamesPath("uid/../admin"), "uid%2F..%2Fadmin")
	assert.Contains(t, c.BuildSearchLabelValuesPath("uid/../admin"), "uid%2F..%2Fadmin")
}

// TestClient_Search_CutStreamWarnsThatExpressionIsUnchecked proves a stream
// without a trailer warns when gcx sent search without search[]: Mimir sends
// the report that it ignored search on the trailer only.
func TestClient_Search_CutStreamWarnsThatExpressionIsUnchecked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeNDJSON(w, `{"results":[{"name":"up"}]}`)
	}))
	defer srv.Close()
	c := newTestClient(t, srv.URL)
	const unchecked = "gcx could not check that the server applied the search expression"

	resp, err := c.SearchMetricNames(context.Background(), "prom", prometheus.SearchOptions{Expression: "up AND NOT go"})
	require.NoError(t, err)
	assert.True(t, resp.Incomplete)
	assert.True(t, slices.ContainsFunc(resp.Warnings, func(w string) bool { return strings.Contains(w, unchecked) }), resp.Warnings)

	resp, err = c.SearchMetricNames(context.Background(), "prom", prometheus.SearchOptions{Search: []string{"up"}})
	require.NoError(t, err)
	assert.False(t, slices.ContainsFunc(resp.Warnings, func(w string) bool { return strings.Contains(w, unchecked) }),
		"search[] carries the terms to a server release that does not know search")
}

// TestClient_Search_ScoreSortWithoutSearchIsSearchIgnored proves the 400 of a
// server release that does not know search, and does not report unknown
// parameters, is reported as an ignored search.
func TestClient_Search_ScoreSortWithoutSearchIsSearchIgnored(t *testing.T) {
	for _, message := range []string{
		"sort_by=score requires search[] to be set",
		"sort_by=score requires search[] or search_expr to be set",
	} {
		body, err := json.Marshal(map[string]string{"status": "error", "errorType": "bad_data", "error": message})
		require.NoError(t, err)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write(body)
		}))
		c := newTestClient(t, srv.URL)

		_, err = c.SearchLabelValues(context.Background(), "prom", "job", prometheus.SearchOptions{Expression: "api", SortBy: "score"})
		require.ErrorIs(t, err, prometheus.ErrSearchIgnored, message)

		_, err = c.SearchLabelValues(context.Background(), "prom", "job", prometheus.SearchOptions{Search: []string{"api"}, SortBy: "score"})
		require.NotErrorIs(t, err, prometheus.ErrSearchIgnored, message)
		srv.Close()
	}
}

// TestClient_Search_IgnoredCursorFails proves a cursor request fails when the
// server reports cursor as an unknown parameter, or sends more results with
// no next_cursor and no reason: its results are not the next page.
func TestClient_Search_IgnoredCursorFails(t *testing.T) {
	tests := []struct {
		name  string
		reply func(http.ResponseWriter)
	}{
		{"trailer warning", func(w http.ResponseWriter) {
			writeNDJSON(w, `{"results":[{"name":"up"}]}`, `{"status":"success","warnings":["ignored unknown parameters: \"cursor\""]}`)
		}},
		{"has_more without next_cursor", func(w http.ResponseWriter) {
			writeNDJSON(w, `{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true}`)
		}},
		{"400", func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"status":"error","errorType":"bad_data","error":"missing label; ignored unknown parameters: \"cursor\""}`))
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { tc.reply(w) }))
			defer srv.Close()

			_, err := newTestClient(t, srv.URL).SearchLabelValues(context.Background(), "prom", "job", prometheus.SearchOptions{Cursor: "c1"})
			require.ErrorIs(t, err, prometheus.ErrCursorIgnored)
		})
	}
}

// TestClient_Search_CursorPageWithoutNextCursor proves the cursor pages that a
// server with cursor pagination can send without next_cursor do not fail, and
// that a cut stream gets a warning that gcx could not check the cursor.
func TestClient_Search_CursorPageWithoutNextCursor(t *testing.T) {
	const unchecked = "gcx could not check that the server applied the cursor"
	tests := []struct {
		name          string
		lines         []string
		wantUnchecked bool
	}{
		{"last page", []string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":false}`}, false},
		{"next_cursor omitted", []string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"warnings":["next_cursor omitted: the last result of this page is an empty string"]}`}, false},
		{"cut stream", []string{`{"results":[{"name":"up"}]}`}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { writeNDJSON(w, tc.lines...) }))
			defer srv.Close()

			resp, err := newTestClient(t, srv.URL).SearchMetricNames(context.Background(), "prom", prometheus.SearchOptions{Cursor: "c1"})
			require.NoError(t, err)
			assert.Equal(t, tc.wantUnchecked, slices.ContainsFunc(resp.Warnings, func(w string) bool { return strings.Contains(w, unchecked) }), resp.Warnings)
		})
	}
}

// TestClient_Search_KeepsWarningWhenServerReadNeitherName proves the warning
// filter keeps a pair that the server reported under both names: the server
// then read neither, so the user must see it.
func TestClient_Search_KeepsWarningWhenServerReadNeitherName(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeNDJSON(w, `{"results":[{"name":"up"}]}`, `{"status":"success","warnings":["ignored unknown parameters: \"algorithm\", \"fuzz_alg\", \"search\""]}`)
	}))
	defer srv.Close()

	resp, err := newTestClient(t, srv.URL).SearchMetricNames(context.Background(), "prom", prometheus.SearchOptions{Search: []string{"up"}, Algorithm: "subsequence"})
	require.NoError(t, err)
	assert.Equal(t, []string{`ignored unknown parameters: "algorithm", "fuzz_alg"`}, resp.Warnings)
}

// TestDecodeSearchStream_ReadErrorIsNotAParseError proves a failed read is
// reported as a read error, and malformed JSON as a parse error.
func TestDecodeSearchStream_ReadErrorIsNotAParseError(t *testing.T) {
	body := io.MultiReader(strings.NewReader(`{"results":[{"name":"up"}]}`+"\n"), iotest.ErrReader(errors.New("connection reset by peer")))
	n, hasMore, _, _, err := prometheus.DecodeSearchStream(context.Background(), body, 1<<20)
	require.Error(t, err)
	assert.Zero(t, n)
	assert.False(t, hasMore)
	assert.Contains(t, err.Error(), "read search stream after 1 results: connection reset by peer")

	n, hasMore, _, _, err = prometheus.DecodeSearchStream(context.Background(), strings.NewReader(`{"results":[}`+"\n"), 1<<20)
	require.Error(t, err)
	assert.Zero(t, n)
	assert.False(t, hasMore)
	assert.Contains(t, err.Error(), "failed to parse response")
}
