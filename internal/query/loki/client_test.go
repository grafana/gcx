package loki_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/query/loki"
	"github.com/grafana/gcx/internal/queryerror"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

func TestBuildPathsEscapeDatasourceUID(t *testing.T) {
	c := &loki.Client{}
	uid := "uid/../admin"
	escapedUID := url.PathEscape(uid)

	tests := []struct {
		name string
		path string
	}{
		{"labels", c.BuildLabelsPath(uid)},
		{"patterns", c.BuildPatternsPath(uid)},
		{"labelValues", c.BuildLabelValuesPath(uid, "job")},
		{"series", c.BuildSeriesPath(uid)},
		{"droppedLogs", c.BuildDroppedLogsPath(uid)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if strings.Contains(tt.path, uid) && !strings.Contains(tt.path, escapedUID) {
				t.Errorf("path contains unescaped UID: %s", tt.path)
			}
			if !strings.Contains(tt.path, escapedUID) {
				t.Errorf("path missing escaped UID %q: %s", escapedUID, tt.path)
			}
		})
	}
}

func TestClient_Labels_Query(t *testing.T) {
	var capturedPath string
	var capturedQuery url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		capturedQuery = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":["app","job"]}`))
	}))
	defer server.Close()

	cfg := config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}, Namespace: "default"}
	client, err := loki.NewClient(cfg)
	require.NoError(t, err)

	resp, err := client.Labels(context.Background(), "loki-uid", `{app="backstage"}`)
	require.NoError(t, err)

	assert.Equal(t, "/api/datasources/uid/loki-uid/resources/labels", capturedPath)
	assert.Equal(t, `{app="backstage"}`, capturedQuery.Get("query"))
	assert.Equal(t, []string{"app", "job"}, resp.Data)
}

func TestClient_Labels_NoQuery(t *testing.T) {
	var capturedRawQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedRawQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":["app","job"]}`))
	}))
	defer server.Close()

	cfg := config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}, Namespace: "default"}
	client, err := loki.NewClient(cfg)
	require.NoError(t, err)

	_, err = client.Labels(context.Background(), "loki-uid", "")
	require.NoError(t, err)

	assert.Empty(t, capturedRawQuery)
}

func TestClient_LabelsInRange(t *testing.T) {
	var capturedQuery url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedQuery = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":["app"]}`))
	}))
	defer server.Close()

	client, err := loki.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}, Namespace: "default"})
	require.NoError(t, err)

	start, end := time.Unix(1700000000, 0), time.Unix(1700003600, 0)
	_, err = client.LabelsInRange(context.Background(), "loki-uid", "", start, end)
	require.NoError(t, err)
	assert.Equal(t, "1700000000000000000", capturedQuery.Get("start"))
	assert.Equal(t, "1700003600000000000", capturedQuery.Get("end"))
	assert.False(t, capturedQuery.Has("query"))

	// Zero bounds are omitted so the backend default applies.
	_, err = client.LabelsInRange(context.Background(), "loki-uid", "", time.Time{}, time.Time{})
	require.NoError(t, err)
	assert.False(t, capturedQuery.Has("start"))
	assert.False(t, capturedQuery.Has("end"))
}

// Loki reads an integer timestamp of ten digits or fewer as seconds, so a
// nanosecond value that short must go out as RFC3339 instead.
func TestClient_LabelsInRange_ShortNanosecondBounds(t *testing.T) {
	var capturedQuery url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedQuery = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":["app"]}`))
	}))
	defer server.Close()

	client, err := loki.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}, Namespace: "default"})
	require.NoError(t, err)

	start, end := time.Unix(1, 0), time.Unix(5, 500_000_000)
	_, err = client.LabelsInRange(context.Background(), "loki-uid", "", start, end)
	require.NoError(t, err)
	assert.Equal(t, "1970-01-01T00:00:01Z", capturedQuery.Get("start"))
	assert.Equal(t, "1970-01-01T00:00:05.5Z", capturedQuery.Get("end"))

	// The epoch itself reads the same in seconds and nanoseconds.
	_, err = client.LabelsInRange(context.Background(), "loki-uid", "", time.Unix(0, 0), time.Unix(1700000000, 0))
	require.NoError(t, err)
	assert.Equal(t, "0", capturedQuery.Get("start"))
	assert.Equal(t, "1700000000000000000", capturedQuery.Get("end"))
}

func TestClient_LabelValues_Query(t *testing.T) {
	var capturedPath string
	var capturedQuery url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		capturedQuery = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":["backstage"]}`))
	}))
	defer server.Close()

	cfg := config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}, Namespace: "default"}
	client, err := loki.NewClient(cfg)
	require.NoError(t, err)

	resp, err := client.LabelValues(context.Background(), "loki-uid", "app", `{app="backstage"}`, time.Time{}, time.Time{})
	require.NoError(t, err)

	assert.Equal(t, "/api/datasources/uid/loki-uid/resources/label/app/values", capturedPath)
	assert.Equal(t, `{app="backstage"}`, capturedQuery.Get("query"))
	assert.Equal(t, []string{"backstage"}, resp.Data)
}

func TestClient_LabelValues_NoQuery(t *testing.T) {
	var capturedRawQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedRawQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":["backstage"]}`))
	}))
	defer server.Close()

	cfg := config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}, Namespace: "default"}
	client, err := loki.NewClient(cfg)
	require.NoError(t, err)

	_, err = client.LabelValues(context.Background(), "loki-uid", "app", "", time.Time{}, time.Time{})
	require.NoError(t, err)

	assert.Empty(t, capturedRawQuery)
}

func TestQuery_FallsBackOn403(t *testing.T) {
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path != "/api/ds/query" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"forbidden"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":{"A":{"frames":[]}}}`))
	}))
	defer server.Close()

	cfg := config.NamespacedRESTConfig{
		Config:    rest.Config{Host: server.URL},
		Namespace: "default",
	}
	client, err := loki.NewClient(cfg)
	require.NoError(t, err)

	_, err = client.Query(context.Background(), "loki-uid", loki.QueryRequest{Query: `{job="grafana"}`})
	require.NoError(t, err)

	require.Len(t, paths, 2)
	assert.Contains(t, paths[0], "/apis/query.grafana.app/v0alpha1/namespaces/default/query")
	assert.Equal(t, "/api/ds/query", paths[1])
}

func TestQuery_ReturnsTypedAPIErrorForGrafanaEnvelope(t *testing.T) {
	// A 400 from the k8s query API now triggers the fallback, so both endpoints
	// return the same envelope; the typed error from the final response surfaces.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"results":{"A":{"error":"parse error at line 1, col 12: syntax error: unexpected IDENTIFIER, expecting STRING","errorSource":"downstream","status":400}}}`))
	}))
	defer server.Close()

	cfg := config.NamespacedRESTConfig{
		Config:    rest.Config{Host: server.URL},
		Namespace: "default",
	}
	client, err := loki.NewClient(cfg)
	require.NoError(t, err)

	_, err = client.Query(context.Background(), "loki-uid", loki.QueryRequest{Query: `{namespace=tempoprod10}`})
	require.Error(t, err)

	var apiErr *queryerror.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, "loki", apiErr.Datasource)
	assert.Equal(t, "query", apiErr.Operation)
	assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
	assert.Equal(t, "parse error at line 1, col 12: syntax error: unexpected IDENTIFIER, expecting STRING", apiErr.Message)
	assert.Equal(t, "downstream", apiErr.ErrorSource)
}

func TestQuery_SendsMaxLines(t *testing.T) {
	var gotBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":{"A":{"frames":[]}}}`))
	}))
	defer server.Close()

	cfg := config.NamespacedRESTConfig{
		Config:    rest.Config{Host: server.URL},
		Namespace: "default",
	}
	client, err := loki.NewClient(cfg)
	require.NoError(t, err)

	start := time.Unix(1, 0)
	end := time.Unix(2, 0)
	_, err = client.Query(context.Background(), "loki-uid", loki.QueryRequest{
		Query: `{job="grafana"}`,
		Start: start,
		End:   end,
		Limit: 1000,
	})
	require.NoError(t, err)
	require.NotEmpty(t, gotBody)

	var payload struct {
		Queries []map[string]any `json:"queries"`
	}
	require.NoError(t, json.Unmarshal(gotBody, &payload))
	require.Len(t, payload.Queries, 1)
	assert.InDelta(t, float64(1000), payload.Queries[0]["maxLines"], 0)
}

func TestQueryRequestBody(t *testing.T) {
	logQuery := func(c *loki.Client, req loki.QueryRequest) error {
		_, err := c.Query(context.Background(), "loki-uid", req)
		return err
	}
	metricQuery := func(c *loki.Client, req loki.QueryRequest) error {
		_, err := c.MetricQuery(context.Background(), "loki-uid", req)
		return err
	}
	const logExpr, metricExpr = `{job="grafana"}`, `count_over_time({job="grafana"}[1h])`
	start, end := time.UnixMilli(1000), time.UnixMilli(2000)

	for _, tt := range []struct {
		name          string
		run           func(*loki.Client, loki.QueryRequest) error
		req           loki.QueryRequest
		wantQueryType string
		wantFrom      string
		wantTo        string
		wantInterval  float64
		wantMaxLines  any // nil means the field is absent
	}{
		{
			name: "metric query without a range is instant over the last minute", run: metricQuery,
			req:           loki.QueryRequest{Query: metricExpr, Limit: 10},
			wantQueryType: "instant", wantFrom: "now-1m", wantTo: "now", wantInterval: 60000,
		},
		{
			name: "metric instant query ignores step", run: metricQuery,
			req:           loki.QueryRequest{Query: metricExpr, Step: 5 * time.Minute},
			wantQueryType: "instant", wantFrom: "now-1m", wantTo: "now", wantInterval: 60000,
		},
		{
			name: "metric range query sends bounds and step", run: metricQuery,
			req:           loki.QueryRequest{Query: metricExpr, Start: start, End: end, Step: 5 * time.Minute, Limit: 10},
			wantQueryType: "range", wantFrom: "1000", wantTo: "2000", wantInterval: 300000,
		},
		{
			// Loki rejects instant log queries.
			name: "log query without a range stays range over the last minute", run: logQuery,
			req:           loki.QueryRequest{Query: logExpr, Limit: 10},
			wantQueryType: "range", wantFrom: "now-1m", wantTo: "now", wantInterval: 60000, wantMaxLines: float64(10),
		},
		{
			name: "log range query sends bounds and step", run: logQuery,
			req:           loki.QueryRequest{Query: logExpr, Start: start, End: end, Step: 5 * time.Minute},
			wantQueryType: "range", wantFrom: "1000", wantTo: "2000", wantInterval: 300000,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var gotBody []byte
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotBody, _ = io.ReadAll(r.Body)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"results":{"A":{"frames":[]}}}`))
			}))
			defer server.Close()

			client, err := loki.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}, Namespace: "default"})
			require.NoError(t, err)
			require.NoError(t, tt.run(client, tt.req))

			var payload struct {
				Queries []map[string]any `json:"queries"`
				From    string           `json:"from"`
				To      string           `json:"to"`
			}
			require.NoError(t, json.Unmarshal(gotBody, &payload))
			require.Len(t, payload.Queries, 1)
			q := payload.Queries[0]

			assert.Equal(t, tt.wantQueryType, q["queryType"])
			assert.Equal(t, "gcx", q["supportingQueryType"])
			assert.Equal(t, tt.wantFrom, payload.From)
			assert.Equal(t, tt.wantTo, payload.To)
			assert.InDelta(t, tt.wantInterval, q["intervalMs"], 0)
			assert.Equal(t, tt.wantMaxLines, q["maxLines"])
			// Grafana ignores the legacy field, so sending it only misleads.
			assert.NotContains(t, q, "instant")
		})
	}
}

func TestClient_Patterns(t *testing.T) {
	var capturedPath string
	var capturedQuery url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		capturedQuery = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":[
{"pattern":"<_> started <_>","samples":[[1711839260,3]]},
{"pattern":"<_> level=error <_>","level":"error","samples":[[1711839260,1],[1711839270,2]]},
{"pattern":"frequent <_>","samples":[[1711839260,5]]}
]}`))
	}))
	defer server.Close()

	cfg := config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}, Namespace: "default"}
	client, err := loki.NewClient(cfg)
	require.NoError(t, err)

	start := time.Unix(1711839260, 0)
	end := time.Unix(1711839280, 0)
	resp, err := client.Patterns(context.Background(), "loki-uid", `{job="varlogs"}`, start, end, "10s")
	require.NoError(t, err)

	assert.Equal(t, "/api/datasources/uid/loki-uid/resources/patterns", capturedPath)
	assert.Equal(t, `{job="varlogs"}`, capturedQuery.Get("query"))
	assert.Equal(t, strconv.FormatInt(start.UnixNano(), 10), capturedQuery.Get("start"))
	assert.Equal(t, strconv.FormatInt(end.UnixNano(), 10), capturedQuery.Get("end"))
	assert.Equal(t, "10s", capturedQuery.Get("step"))

	assert.Equal(t, "success", resp.Status)
	assert.Equal(t, []loki.Pattern{
		{Pattern: "frequent <_>", Samples: [][]int64{{1711839260, 5}}, TotalCount: 5},
		{Pattern: "<_> level=error <_>", Level: "error", Samples: [][]int64{{1711839260, 1}, {1711839270, 2}}, TotalCount: 3},
		{Pattern: "<_> started <_>", Samples: [][]int64{{1711839260, 3}}, TotalCount: 3},
	}, resp.Data)
}

func TestClient_Patterns_OmitsStepWhenEmpty(t *testing.T) {
	var capturedRawQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedRawQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":[]}`))
	}))
	defer server.Close()

	cfg := config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}, Namespace: "default"}
	client, err := loki.NewClient(cfg)
	require.NoError(t, err)

	resp, err := client.Patterns(context.Background(), "loki-uid", `{job="varlogs"}`, time.Unix(1, 0), time.Unix(2, 0), "")
	require.NoError(t, err)

	assert.NotContains(t, capturedRawQuery, "step=")
	assert.Equal(t, []loki.Pattern{}, resp.Data, "an empty data array must not become null")
}

func TestClient_Patterns_RejectsReversedTimeRange(t *testing.T) {
	var requested bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested = true
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":[]}`))
	}))
	defer server.Close()

	cfg := config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}, Namespace: "default"}
	client, err := loki.NewClient(cfg)
	require.NoError(t, err)

	start := time.Unix(1711839280, 0)
	end := time.Unix(1711839260, 0) // before start
	_, err = client.Patterns(context.Background(), "loki-uid", `{job="varlogs"}`, start, end, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must be before end")
	assert.False(t, requested, "no request should be sent for an invalid time range")
}

func TestClient_Patterns_RejectsEqualStartAndEnd(t *testing.T) {
	cfg := config.NamespacedRESTConfig{Config: rest.Config{Host: "https://example.invalid"}, Namespace: "default"}
	client, err := loki.NewClient(cfg)
	require.NoError(t, err)

	same := time.Unix(1711839260, 0)
	_, err = client.Patterns(context.Background(), "loki-uid", `{job="varlogs"}`, same, same, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must be before end")
}

func TestClient_Patterns_UnavailableEndpointIsAnErrorNotEmptySuccess(t *testing.T) {
	for _, body := range []string{"404 page not found", `{"message":"pattern querier is disabled"}`} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, body, http.StatusNotFound)
		}))
		client, err := loki.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}, Namespace: "default"})
		require.NoError(t, err)

		resp, err := client.Patterns(context.Background(), "loki-uid", `{job="varlogs"}`, time.Unix(1, 0), time.Unix(2, 0), "")
		server.Close()

		require.Error(t, err, body)
		assert.Nil(t, resp, body)
		assert.Contains(t, err.Error(), "HTTP 404 can mean the patterns endpoint is unavailable", body)

		var apiErr *queryerror.APIError
		require.ErrorAs(t, err, &apiErr, body)
		assert.Equal(t, http.StatusNotFound, apiErr.StatusCode, body)
		assert.True(t, apiErr.Experimental, "must be flagged so the CLI can explain a route-absent response")
	}
}

func TestClient_Patterns_NonNotFoundErrorsAreNotLabelledUnavailable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"parse error"}`, http.StatusBadRequest)
	}))
	defer server.Close()
	client, err := loki.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}, Namespace: "default"})
	require.NoError(t, err)

	_, err = client.Patterns(context.Background(), "loki-uid", `{job="varlogs"}`, time.Unix(1, 0), time.Unix(2, 0), "")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "HTTP 404")
}

func TestMetricQueryPreservesSampleValues(t *testing.T) {
	for _, count := range []int{1, 2} {
		for _, tc := range []struct{ name, value, want string }{
			{"null", "null", "NaN"}, {"nan", `"NaN"`, "NaN"}, {"invalid", `"invalid"`, "invalid"},
			{"zero", "0", "0"}, {"infinity", `"+Inf"`, "+Inf"}, {"negative", "-3.5", "-3.5"},
		} {
			t.Run(fmt.Sprintf("%s/points=%d", tc.name, count), func(t *testing.T) {
				timestamps, values := "1250", tc.value
				if count == 2 {
					timestamps += ",2500"
					values += "," + tc.value
				}
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					fmt.Fprintf(w, `{"results":{"A":{"frames":[{"schema":{"fields":[{"name":"Time","type":"time"},{"name":"Value","type":"number"}]},"data":{"values":[[%s],[%s]]}}]}}}`, timestamps, values)
				}))
				defer server.Close()
				client, err := loki.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}})
				require.NoError(t, err)
				req := loki.QueryRequest{Query: "count_over_time({app=\"api\"}[5m])"}
				if count == 2 {
					req.Start, req.End, req.Step = time.Unix(0, 0), time.Unix(3600, 0), time.Minute
				}
				resp, err := client.MetricQuery(context.Background(), "uid", req)
				require.NoError(t, err)
				_, rows, err := resp.CSVRecords()
				require.NoError(t, err)
				require.Len(t, rows, count)
				assert.Equal(t, []string{"1.25", tc.want}, rows[0])
				if count == 2 {
					assert.Equal(t, []string{"2.5", tc.want}, rows[1])
				}
				encoded, err := json.Marshal(resp)
				require.NoError(t, err)
				assert.Contains(t, string(encoded), strconv.Quote(tc.want))
			})
		}
	}

	for _, count := range []int{1, 2} {
		for _, tc := range []struct{ name, entityKey, want string }{
			{"entity/+Inf", "Inf", "+Inf"},
			{"entity/-Inf", "NegInf", "-Inf"},
		} {
			t.Run(fmt.Sprintf("%s/points=%d", tc.name, count), func(t *testing.T) {
				timestamps, values, entityIdx := "1250", "null", "0"
				if count == 2 {
					timestamps += ",2500"
					values += ",null"
					entityIdx += ",1"
				}
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					fmt.Fprintf(w, `{"results":{"A":{"frames":[{"schema":{"fields":[{"name":"Time","type":"time"},{"name":"Value","type":"number"}]},"data":{"values":[[%s],[%s]],"entities":[null,{%q:[%s]}]}}]}}}`, timestamps, values, tc.entityKey, entityIdx)
				}))
				defer server.Close()
				client, err := loki.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}})
				require.NoError(t, err)
				req := loki.QueryRequest{Query: "count_over_time({app=\"api\"}[5m])"}
				if count == 2 {
					req.Start, req.End, req.Step = time.Unix(0, 0), time.Unix(3600, 0), time.Minute
				}
				resp, err := client.MetricQuery(context.Background(), "uid", req)
				require.NoError(t, err)
				_, rows, err := resp.CSVRecords()
				require.NoError(t, err)
				require.Len(t, rows, count)
				assert.Equal(t, []string{"1.25", tc.want}, rows[0])
				if count == 2 {
					assert.Equal(t, []string{"2.5", tc.want}, rows[1])
				}
			})
		}
	}
}

func TestClientTagsRequestsAsGCX(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("X-Query-Tags")
		_, _ = w.Write([]byte(`{"streams":0,"chunks":0,"bytes":0,"entries":0}`))
	}))
	defer srv.Close()

	client, err := loki.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: srv.URL}, Namespace: "default"})
	require.NoError(t, err)

	_, err = client.IndexStats(context.Background(), "uid", `{app="x"}`, time.Now().Add(-time.Hour), time.Now())
	require.NoError(t, err)
	assert.Equal(t, "Source=gcx", got)
}

func TestClientIndexStats(t *testing.T) {
	var gotPath, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.Query().Get("query")
		_, _ = w.Write([]byte(`{"streams":2,"chunks":3,"bytes":4096,"entries":5}`))
	}))
	defer srv.Close()

	client, err := loki.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: srv.URL}, Namespace: "default"})
	require.NoError(t, err)

	now := time.Now()
	stats, err := client.IndexStats(context.Background(), "uid", `{app="x"}`, now.Add(-time.Hour), now)
	require.NoError(t, err)
	assert.Equal(t, "/api/datasources/uid/uid/resources/index/stats", gotPath)
	assert.Equal(t, `{app="x"}`, gotQuery)
	assert.Equal(t, uint64(4096), stats.Bytes)

	_, err = client.IndexStats(context.Background(), "uid", `{app="x"}`, now, now.Add(-time.Hour))
	require.Error(t, err)
}

func TestMetricQueryResultTypeFollowsRequest(t *testing.T) {
	twoFrames := `{"results":{"A":{"frames":[` +
		`{"schema":{"fields":[{"name":"Time","type":"time"},{"name":"Value","type":"number","labels":{"app":"a"}}]},"data":{"values":[[1000,2000],[1,2]]}},` +
		`{"schema":{"fields":[{"name":"Time","type":"time"},{"name":"Value","type":"number","labels":{"app":"b"}}]},"data":{"values":[[1000],[3]]}}]}}}`
	empty := `{"results":{"A":{"frames":[]}}}`
	end := time.Unix(3600, 0)
	rangeReq := loki.QueryRequest{Query: "rate({app=~\".+\"}[1m])", Start: end.Add(-time.Hour), End: end, Step: time.Minute}
	instantReq := loki.QueryRequest{Query: "rate({app=~\".+\"}[1m])"}

	tests := []struct {
		name       string
		body       string
		req        loki.QueryRequest
		wantType   string
		wantSeries int
	}{
		{"range with mixed point counts", twoFrames, rangeReq, "matrix", 2},
		{"range with no data", empty, rangeReq, "matrix", 0},
		{"instant with no data", empty, instantReq, "vector", 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			client, err := loki.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}})
			require.NoError(t, err)

			resp, err := client.MetricQuery(context.Background(), "uid", tc.req)
			require.NoError(t, err)
			assert.Equal(t, tc.wantType, resp.Data.ResultType)
			require.Len(t, resp.Data.Result, tc.wantSeries)
			for _, sample := range resp.Data.Result {
				if tc.wantType == "matrix" {
					assert.NotEmpty(t, sample.Values, "range samples carry Values")
					assert.Empty(t, sample.Value)
				}
			}
		})
	}
}
