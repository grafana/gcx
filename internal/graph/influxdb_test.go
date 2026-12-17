package graph_test

import (
	"testing"
	"time"

	"github.com/grafana/gcx/internal/graph"
	"github.com/grafana/gcx/internal/query/influxdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFromInfluxDBResponse(t *testing.T) {
	t0 := int64(1_700_000_000_000)
	t1 := t0 + 60_000
	t2 := t1 + 60_000
	pt := func(ms int64, v float64) graph.Point {
		return graph.Point{Time: time.UnixMilli(ms).UTC(), Value: v}
	}

	tests := []struct {
		name string
		resp *influxdb.QueryResponse
		want []graph.Series
	}{
		{
			name: "single series unchanged",
			resp: &influxdb.QueryResponse{
				Columns:     []string{"Time", "mean"},
				TimeColumns: map[int]bool{0: true},
				Rows:        [][]any{{float64(t0), 1.0}, {float64(t1), 2.0}},
			},
			want: []graph.Series{{Name: "mean", Points: []graph.Point{pt(t0, 1), pt(t1, 2)}}},
		},
		{
			name: "multiple numeric columns without labels",
			resp: &influxdb.QueryResponse{
				Columns:     []string{"Time", "a", "b"},
				TimeColumns: map[int]bool{0: true},
				Rows:        [][]any{{float64(t0), 1.0, int64(5)}},
			},
			want: []graph.Series{
				{Name: "a", Points: []graph.Point{pt(t0, 1)}},
				{Name: "b", Points: []graph.Point{pt(t0, 5)}},
			},
		},
		{
			name: "multi-frame InfluxQL GROUP BY tag splits series and sorts points",
			resp: &influxdb.QueryResponse{
				Columns:     []string{"Time", "mean", "host"},
				TimeColumns: map[int]bool{0: true},
				Rows: [][]any{
					{float64(t1), 80.0, "a"}, {float64(t0), 70.0, "a"},
					{float64(t0), 20.0, "b"}, {float64(t1), 10.0, "b"},
				},
			},
			want: []graph.Series{
				{Name: `mean{host="a"}`, Labels: map[string]string{"host": "a"}, Points: []graph.Point{pt(t0, 70), pt(t1, 80)}},
				{Name: `mean{host="b"}`, Labels: map[string]string{"host": "b"}, Points: []graph.Point{pt(t0, 20), pt(t1, 10)}},
			},
		},
		{
			name: "Flux multi-label with several fields",
			resp: &influxdb.QueryResponse{
				Columns:      []string{"Time", "user", "sys", "host", "region"},
				TimeColumns:  map[int]bool{0: true},
				LabelColumns: map[int]bool{3: true, 4: true},
				Rows: [][]any{
					{float64(t0), 1.0, 2.0, "a", "eu"},
					{float64(t0), 3.0, 4.0, "b", "eu"},
					{float64(t2), 5.0, nil, "a", "eu"},
				},
			},
			want: []graph.Series{
				{Name: `user{host="a", region="eu"}`, Labels: map[string]string{"host": "a", "region": "eu"}, Points: []graph.Point{pt(t0, 1), pt(t2, 5)}},
				{Name: `user{host="b", region="eu"}`, Labels: map[string]string{"host": "b", "region": "eu"}, Points: []graph.Point{pt(t0, 3)}},
				{Name: `sys{host="a", region="eu"}`, Labels: map[string]string{"host": "a", "region": "eu"}, Points: []graph.Point{pt(t0, 2)}},
				{Name: `sys{host="b", region="eu"}`, Labels: map[string]string{"host": "b", "region": "eu"}, Points: []graph.Point{pt(t0, 4)}},
			},
		},
		{
			name: "Flux string field is not a label",
			resp: &influxdb.QueryResponse{
				Columns:      []string{"Time", "cpu", "state", "host"},
				TimeColumns:  map[int]bool{0: true},
				LabelColumns: map[int]bool{3: true},
				Rows: [][]any{
					{float64(t0), 1.0, "ok", "a"},
					{float64(t1), 2.0, "warn", "a"},
				},
			},
			want: []graph.Series{
				{Name: `cpu{host="a"}`, Labels: map[string]string{"host": "a"}, Points: []graph.Point{pt(t0, 1), pt(t1, 2)}},
			},
		},
		{
			name: "null and empty tag are the same series",
			resp: &influxdb.QueryResponse{
				Columns:     []string{"Time", "mean", "host"},
				TimeColumns: map[int]bool{0: true},
				Rows: [][]any{
					{float64(t0), 1.0, nil},
					{float64(t1), 2.0, ""},
					{float64(t0), 3.0, "a"},
				},
			},
			want: []graph.Series{
				{Name: `mean{host=""}`, Labels: map[string]string{"host": ""}, Points: []graph.Point{pt(t0, 1), pt(t1, 2)}},
				{Name: `mean{host="a"}`, Labels: map[string]string{"host": "a"}, Points: []graph.Point{pt(t0, 3)}},
			},
		},
		{
			name: "SQL-mode long result with label column before value",
			resp: &influxdb.QueryResponse{
				Columns:     []string{"time", "host", "cpu"},
				TimeColumns: map[int]bool{0: true},
				Rows: [][]any{
					{float64(t0), "a", 1.0}, {float64(t0), "b", 2.0},
					{float64(t1), "a", 3.0}, {float64(t1), "b", 4.0},
				},
			},
			want: []graph.Series{
				{Name: `cpu{host="a"}`, Labels: map[string]string{"host": "a"}, Points: []graph.Point{pt(t0, 1), pt(t1, 3)}},
				{Name: `cpu{host="b"}`, Labels: map[string]string{"host": "b"}, Points: []graph.Point{pt(t0, 2), pt(t1, 4)}},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := graph.FromInfluxDBResponse(tt.resp)
			require.NoError(t, err)
			require.Len(t, got.Series, len(tt.want))
			for i, w := range tt.want {
				assert.Equal(t, w.Name, got.Series[i].Name)
				assert.Equal(t, w.Labels, got.Series[i].Labels)
				assert.Equal(t, w.Points, got.Series[i].Points)
			}
		})
	}
}

func TestFromInfluxDBResponse_NoTimeColumn(t *testing.T) {
	_, err := graph.FromInfluxDBResponse(&influxdb.QueryResponse{
		Columns: []string{"a"}, TimeColumns: map[int]bool{}, Rows: [][]any{{1.0}},
	})
	require.Error(t, err)
}
