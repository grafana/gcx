package query_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	dsquery "github.com/grafana/gcx/internal/datasources/query"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/query/azuremonitor"
	"github.com/grafana/gcx/internal/query/cloudmonitoring"
	"github.com/grafana/gcx/internal/query/elasticsearch"
	"github.com/grafana/gcx/internal/query/infinity"
	"github.com/grafana/gcx/internal/query/influxdb"
	"github.com/grafana/gcx/internal/query/loki"
	"github.com/grafana/gcx/internal/query/opensearch"
	"github.com/grafana/gcx/internal/query/prometheus"
	querysql "github.com/grafana/gcx/internal/query/sql"
	"github.com/grafana/gcx/internal/query/tempo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGraphCodecRejectsUnsupportedResponseTypes(t *testing.T) {
	newGraphIO := func() *cmdio.Options {
		t.Helper()
		ioOpts := &cmdio.Options{OutputFormat: "graph"}
		dsquery.RegisterCodecs(ioOpts, true)
		return ioOpts
	}

	t.Run("rejects tempo trace search responses", func(t *testing.T) {
		var out bytes.Buffer
		err := newGraphIO().Encode(&out, &tempo.SearchResponse{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "graph output is not supported for trace search results")
	})

	t.Run("rejects infinity query responses", func(t *testing.T) {
		var out bytes.Buffer
		err := newGraphIO().Encode(&out, &infinity.QueryResponse{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "Infinity")
	})
}

func TestGraphCodecRendersLokiLogVolume(t *testing.T) {
	ioOpts := &cmdio.Options{OutputFormat: "graph"}
	dsquery.RegisterCodecs(ioOpts, true)

	resp := &loki.QueryResponse{
		Data: loki.QueryResultData{
			Result: []loki.StreamEntry{
				{
					Stream: map[string]string{"app": "foo"},
					Values: []loki.LogEntry{
						{Timestamp: "1700000000000000000", Line: "something happened", StructuredMetadata: map[string]string{"detected_level": "info"}},
						{Timestamp: "1700000030000000000", Line: "ERROR something broke"},
					},
				},
			},
		},
	}

	var out bytes.Buffer
	require.NoError(t, ioOpts.Encode(&out, resp))
	assert.NotEmpty(t, out.String())
}

func TestQueryCodecsAcceptAzureMonitorResponses(t *testing.T) {
	newIO := func(format string) *cmdio.Options {
		t.Helper()
		ioOpts := &cmdio.Options{OutputFormat: format}
		dsquery.RegisterCodecs(ioOpts, false)
		return ioOpts
	}

	t.Run("table codec renders azuremonitor responses", func(t *testing.T) {
		var out bytes.Buffer
		require.NoError(t, newIO("table").Encode(&out, &azuremonitor.QueryResponse{}))
		assert.Contains(t, out.String(), "No data")
	})

	t.Run("wide codec renders azuremonitor responses", func(t *testing.T) {
		var out bytes.Buffer
		require.NoError(t, newIO("wide").Encode(&out, &azuremonitor.QueryResponse{}))
		assert.Contains(t, out.String(), "No data")
	})

	t.Run("table codec renders azuremonitor KQL table responses", func(t *testing.T) {
		var out bytes.Buffer
		resp := &azuremonitor.TableResponse{
			Columns: []azuremonitor.Column{{Name: "name", Type: "string"}},
			Rows:    [][]any{{"vm-a"}},
		}
		require.NoError(t, newIO("table").Encode(&out, resp))
		assert.Contains(t, out.String(), "vm-a")
	})

	t.Run("wide codec renders azuremonitor KQL table responses", func(t *testing.T) {
		var out bytes.Buffer
		require.NoError(t, newIO("wide").Encode(&out, &azuremonitor.TableResponse{}))
		assert.Contains(t, out.String(), "No data")
	})

	t.Run("graph codec rejects azuremonitor KQL table responses", func(t *testing.T) {
		ioOpts := &cmdio.Options{OutputFormat: "graph"}
		dsquery.RegisterCodecs(ioOpts, true)
		var out bytes.Buffer
		err := ioOpts.Encode(&out, &azuremonitor.TableResponse{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "KQL table results")
	})
}

func TestQueryCodecsElasticsearchMetrics(t *testing.T) {
	newIO := func(format string) *cmdio.Options {
		t.Helper()
		ioOpts := &cmdio.Options{OutputFormat: format}
		dsquery.RegisterCodecs(ioOpts, true)
		return ioOpts
	}

	resp := &elasticsearch.MetricsResponse{
		Series: []elasticsearch.MetricSeries{{
			Name:       "tempo",
			Timestamps: []time.Time{time.Date(2026, 7, 14, 0, 0, 0, 0, time.UTC)},
			Values:     []*float64{ptrFloat(8)},
		}},
	}

	t.Run("table codec renders series rows", func(t *testing.T) {
		var out bytes.Buffer
		require.NoError(t, newIO("table").Encode(&out, resp))
		assert.Contains(t, out.String(), "tempo")
		assert.Contains(t, out.String(), "8")
	})

	t.Run("graph codec renders a chart", func(t *testing.T) {
		var out bytes.Buffer
		require.NoError(t, newIO("graph").Encode(&out, resp))
		assert.Contains(t, out.String(), "tempo")
	})
}

func TestQueryCodecsOpenSearchMetrics(t *testing.T) {
	newIO := func(format string) *cmdio.Options {
		t.Helper()
		ioOpts := &cmdio.Options{OutputFormat: format}
		dsquery.RegisterCodecs(ioOpts, true)
		return ioOpts
	}

	resp := &opensearch.MetricsResponse{
		Series: []opensearch.MetricSeries{{
			Name:       "tempo",
			Timestamps: []time.Time{time.Date(2026, 7, 14, 0, 0, 0, 0, time.UTC)},
			Values:     []*float64{ptrFloat(8)},
		}},
	}

	t.Run("table codec renders series rows", func(t *testing.T) {
		var out bytes.Buffer
		require.NoError(t, newIO("table").Encode(&out, resp))
		assert.Contains(t, out.String(), "tempo")
		assert.Contains(t, out.String(), "8")
	})

	t.Run("wide codec renders series rows", func(t *testing.T) {
		var out bytes.Buffer
		require.NoError(t, newIO("wide").Encode(&out, resp))
		assert.Contains(t, out.String(), "tempo")
		assert.Contains(t, out.String(), "8")
	})

	t.Run("graph codec renders a chart", func(t *testing.T) {
		var out bytes.Buffer
		require.NoError(t, newIO("graph").Encode(&out, resp))
		assert.Contains(t, out.String(), "tempo")
	})
}

func ptrFloat(f float64) *float64 {
	v := f
	return &v
}

func TestQueryJSONCodecInfluxDBTimestamps(t *testing.T) {
	newJSONIO := func() *cmdio.Options {
		t.Helper()
		ioOpts := &cmdio.Options{OutputFormat: "json"}
		dsquery.RegisterCodecs(ioOpts, false)
		return ioOpts
	}

	t.Run("influxdb timestamps rendered as RFC3339 in JSON", func(t *testing.T) {
		resp := &influxdb.QueryResponse{
			Columns:     []string{"time", "value"},
			Rows:        [][]any{{float64(1719849600000), float64(42.5)}},
			TimeColumns: map[int]bool{0: true},
		}

		var out bytes.Buffer
		err := newJSONIO().Encode(&out, resp)
		require.NoError(t, err)

		output := out.String()
		assert.Contains(t, output, "2024-07-01T16:00:00Z", "expected RFC3339 timestamp in JSON output")
		assert.NotContains(t, output, "1719849600000", "raw ms integer should not appear in JSON output")
	})

	t.Run("non-influxdb type passes through unchanged", func(t *testing.T) {
		resp := &prometheus.QueryResponse{}

		var out bytes.Buffer
		err := newJSONIO().Encode(&out, resp)
		require.NoError(t, err)

		// Just verify it encoded without error -- the exact content depends
		// on the Prometheus response type's JSON serialization.
		assert.NotEmpty(t, out.String())
	})

	t.Run("raw ms integers absent from influxdb JSON output", func(t *testing.T) {
		resp := &influxdb.QueryResponse{
			Columns: []string{"time", "cpu", "host"},
			Rows: [][]any{
				{float64(1719849600000), float64(55.2), "server-a"},
				{float64(1719936000000), float64(63.8), "server-b"},
			},
			TimeColumns: map[int]bool{0: true},
		}

		var out bytes.Buffer
		err := newJSONIO().Encode(&out, resp)
		require.NoError(t, err)

		output := out.String()
		assert.NotContains(t, output, "1719849600000")
		assert.NotContains(t, output, "1719936000000")
		assert.Contains(t, output, "2024-07-01T16:00:00Z")
		assert.Contains(t, output, "2024-07-02T16:00:00Z")
	})

	t.Run("influxdb JSON output is valid JSON", func(t *testing.T) {
		resp := &influxdb.QueryResponse{
			Columns:     []string{"time", "value"},
			Rows:        [][]any{{float64(1719849600000), float64(42.5)}},
			TimeColumns: map[int]bool{0: true},
		}

		var out bytes.Buffer
		err := newJSONIO().Encode(&out, resp)
		require.NoError(t, err)

		assert.True(t, json.Valid(out.Bytes()), "output should be valid JSON")
	})
}

func TestQueryYAMLCodecInfluxDBTimestamps(t *testing.T) {
	newYAMLIO := func() *cmdio.Options {
		t.Helper()
		ioOpts := &cmdio.Options{OutputFormat: "yaml"}
		dsquery.RegisterCodecs(ioOpts, false)
		return ioOpts
	}

	t.Run("influxdb timestamps rendered as RFC3339 in YAML", func(t *testing.T) {
		resp := &influxdb.QueryResponse{
			Columns:     []string{"time", "value"},
			Rows:        [][]any{{float64(1719849600000), float64(42.5)}},
			TimeColumns: map[int]bool{0: true},
		}

		var out bytes.Buffer
		err := newYAMLIO().Encode(&out, resp)
		require.NoError(t, err)

		output := out.String()
		assert.Contains(t, output, "2024-07-01T16:00:00Z", "expected RFC3339 timestamp in YAML output")
		assert.NotContains(t, output, "1719849600000", "raw ms integer should not appear in YAML output")
	})

	t.Run("multiple rows with timestamps in YAML", func(t *testing.T) {
		resp := &influxdb.QueryResponse{
			Columns: []string{"time", "host"},
			Rows: [][]any{
				{float64(1719849600000), "server-a"},
				{float64(1719936000000), "server-b"},
			},
			TimeColumns: map[int]bool{0: true},
		}

		var out bytes.Buffer
		err := newYAMLIO().Encode(&out, resp)
		require.NoError(t, err)

		output := out.String()
		assert.Contains(t, output, "2024-07-01T16:00:00Z")
		assert.Contains(t, output, "2024-07-02T16:00:00Z")
		assert.Contains(t, output, "server-a")
		assert.Contains(t, output, "server-b")

		// Non-time string values must survive unchanged.
		lines := strings.Split(output, "\n")
		found := false
		for _, line := range lines {
			if strings.Contains(line, "server-a") {
				found = true
				break
			}
		}
		assert.True(t, found, "expected server-a in YAML output")
	})
}

// TestRegisterStructuredCodecs verifies that only JSON/YAML (plus the built-in
// agents codec) are offered and that table/wide are rejected rather than
// reaching a codec that cannot encode a free-form map.
func TestRegisterStructuredCodecs(t *testing.T) {
	newIO := func(format string) *cmdio.Options {
		t.Helper()
		ioOpts := &cmdio.Options{OutputFormat: format}
		dsquery.RegisterStructuredCodecs(ioOpts)
		return ioOpts
	}

	payload := map[string]any{"summary": map[string]any{"verdict": "regression"}}

	t.Run("json encodes a free-form map", func(t *testing.T) {
		var out bytes.Buffer
		err := newIO("json").Encode(&out, payload)
		require.NoError(t, err)
		assert.True(t, json.Valid(out.Bytes()))
		assert.Contains(t, out.String(), "regression")
	})

	t.Run("yaml encodes a free-form map", func(t *testing.T) {
		var out bytes.Buffer
		err := newIO("yaml").Encode(&out, payload)
		require.NoError(t, err)
		assert.Contains(t, out.String(), "regression")
	})

	for _, format := range []string{"table", "wide", "graph"} {
		t.Run(format+" is not an allowed format", func(t *testing.T) {
			var out bytes.Buffer
			err := newIO(format).Encode(&out, payload)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "unknown output format")
			// The advertised menu must list only structured formats.
			assert.Contains(t, err.Error(), "Valid formats are: agents, json, yaml")
		})
	}
}

// TestTraceGetCodecDispatch verifies that table and wide codecs route a
// *tempo.GetTraceResponse to the corresponding tempo formatter.
func TestTraceGetCodecDispatch(t *testing.T) {
	newIO := func(format string) *cmdio.Options {
		t.Helper()
		ioOpts := &cmdio.Options{OutputFormat: format}
		dsquery.RegisterCodecs(ioOpts, true)
		return ioOpts
	}

	// An empty *GetTraceResponse renders only the header line.
	// We verify dispatch by asserting the formatter's signature output.
	resp := &tempo.GetTraceResponse{}

	t.Run("table dispatches to FormatTraceTable", func(t *testing.T) {
		var out bytes.Buffer
		err := newIO("table").Encode(&out, resp)
		require.NoError(t, err)
		assert.Contains(t, out.String(), "spans: 0")
		assert.Contains(t, out.String(), "services: 0")
	})

	t.Run("wide dispatches to FormatTraceWide", func(t *testing.T) {
		var out bytes.Buffer
		err := newIO("wide").Encode(&out, resp)
		require.NoError(t, err)
		assert.Contains(t, out.String(), "spans: 0")
		assert.Contains(t, out.String(), "services: 0")
	})
}

func TestQueryCodecsCloudMonitoring(t *testing.T) {
	newIO := func(format string) *cmdio.Options {
		t.Helper()
		ioOpts := &cmdio.Options{OutputFormat: format}
		dsquery.RegisterCodecs(ioOpts, true)
		return ioOpts
	}

	v := 0.42
	resp := &cloudmonitoring.QueryResponse{
		Frames: []cloudmonitoring.Frame{{
			Name:       "cpu/utilization",
			Timestamps: []time.Time{time.Date(2026, 7, 14, 0, 0, 0, 0, time.UTC)},
			Values:     []*float64{&v},
		}},
	}

	t.Run("table codec renders frames", func(t *testing.T) {
		var out bytes.Buffer
		require.NoError(t, newIO("table").Encode(&out, resp))
		assert.Contains(t, out.String(), "cpu/utilization")
	})

	t.Run("graph codec renders a chart", func(t *testing.T) {
		var out bytes.Buffer
		require.NoError(t, newIO("graph").Encode(&out, resp))
		assert.Contains(t, out.String(), "cpu/utilization")
	})
}

func TestGraphCodecSQL(t *testing.T) {
	newGraphIO := func() *cmdio.Options {
		t.Helper()
		ioOpts := &cmdio.Options{OutputFormat: "graph"}
		dsquery.RegisterCodecs(ioOpts, true)
		return ioOpts
	}

	t.Run("renders a time series result", func(t *testing.T) {
		resp := &querysql.QueryResponse{
			Columns: []querysql.Column{{Name: "hour", Type: "time"}, {Name: "users", Type: "number"}},
			Rows: [][]any{
				{float64(1747000000000), float64(3)},
				{float64(1747003600000), float64(4)},
			},
		}
		var out bytes.Buffer
		require.NoError(t, newGraphIO().Encode(&out, resp))
		assert.Contains(t, out.String(), "users")
	})

	t.Run("rejects a result without a time column", func(t *testing.T) {
		resp := &querysql.QueryResponse{
			Columns: []querysql.Column{{Name: "users", Type: "number"}},
			Rows:    [][]any{{float64(3)}},
		}
		var out bytes.Buffer
		err := newGraphIO().Encode(&out, resp)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "graph output needs a time column")
	})
}
