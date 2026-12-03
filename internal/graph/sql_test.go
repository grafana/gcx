package graph_test

import (
	"testing"
	"time"

	"github.com/grafana/gcx/internal/graph"
	querysql "github.com/grafana/gcx/internal/query/sql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	sqlT0 = 1747000000000
	sqlT1 = 1747003600000
	sqlT2 = 1747007200000
)

func sqlPoints(pairs ...float64) []graph.Point {
	points := make([]graph.Point, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		points = append(points, graph.Point{Time: time.UnixMilli(int64(pairs[i])).UTC(), Value: pairs[i+1]})
	}
	return points
}

func TestFromSQLResponse(t *testing.T) {
	tests := []struct {
		name    string
		resp    *querysql.QueryResponse
		want    []graph.Series
		wantErr string
	}{
		{
			name: "wide result makes one series per numeric column",
			resp: &querysql.QueryResponse{
				Columns: []querysql.Column{{Name: "hour", Type: "time"}, {Name: "users", Type: "number"}, {Name: "sessions", Type: "number"}},
				Rows: [][]any{
					{float64(sqlT0), float64(3), float64(5)},
					{float64(sqlT1), float64(4), float64(7)},
				},
			},
			want: []graph.Series{
				{Name: "users", Labels: map[string]string{}, Points: sqlPoints(sqlT0, 3, sqlT1, 4)},
				{Name: "sessions", Labels: map[string]string{}, Points: sqlPoints(sqlT0, 5, sqlT1, 7)},
			},
		},
		{
			name: "long result splits series by string column values",
			resp: &querysql.QueryResponse{
				Columns: []querysql.Column{{Name: "hour", Type: "time"}, {Name: "country", Type: "string"}, {Name: "users", Type: "number"}},
				Rows: [][]any{
					{float64(sqlT0), "FR", float64(3)},
					{float64(sqlT0), "US", float64(9)},
					{float64(sqlT1), "FR", float64(4)},
					{float64(sqlT1), "US", float64(8)},
				},
			},
			want: []graph.Series{
				{Name: `users{country="FR"}`, Labels: map[string]string{"country": "FR"}, Points: sqlPoints(sqlT0, 3, sqlT1, 4)},
				{Name: `users{country="US"}`, Labels: map[string]string{"country": "US"}, Points: sqlPoints(sqlT0, 9, sqlT1, 8)},
			},
		},
		{
			name: "unsorted rows give points sorted by time",
			resp: &querysql.QueryResponse{
				Columns: []querysql.Column{{Name: "hour", Type: "time"}, {Name: "users", Type: "number"}},
				Rows: [][]any{
					{float64(sqlT2), float64(6)},
					{float64(sqlT0), float64(3)},
					{float64(sqlT1), float64(4)},
				},
			},
			want: []graph.Series{
				{Name: "users", Labels: map[string]string{}, Points: sqlPoints(sqlT0, 3, sqlT1, 4, sqlT2, 6)},
			},
		},
		{
			name: "null times and values are skipped and null labels group as empty",
			resp: &querysql.QueryResponse{
				Columns: []querysql.Column{{Name: "hour", Type: "time"}, {Name: "region", Type: "string"}, {Name: "users", Type: "number"}},
				Rows: [][]any{
					{nil, "eu", float64(1)},
					{float64(sqlT0), "eu", nil},
					{float64(sqlT1), "eu", float64(2)},
					{float64(sqlT1), nil, float64(5)},
				},
			},
			want: []graph.Series{
				{Name: `users{region="eu"}`, Labels: map[string]string{"region": "eu"}, Points: sqlPoints(sqlT1, 2)},
				{Name: `users{region=""}`, Labels: map[string]string{"region": ""}, Points: sqlPoints(sqlT1, 5)},
			},
		},
		{
			name: "only the first time column is the x axis and RFC3339 times parse",
			resp: &querysql.QueryResponse{
				Columns: []querysql.Column{{Name: "hour", Type: "time"}, {Name: "updated", Type: "time"}, {Name: "users", Type: "number"}},
				Rows: [][]any{
					{"2025-05-11T21:46:40Z", float64(sqlT2), float64(3)},
					{"not a time", float64(sqlT2), float64(4)},
				},
			},
			want: []graph.Series{
				{Name: "users", Labels: map[string]string{}, Points: sqlPoints(sqlT0, 3)},
			},
		},
		{
			name: "value columns that share a name stay apart",
			resp: &querysql.QueryResponse{
				Columns: []querysql.Column{{Name: "hour", Type: "time"}, {Name: "count", Type: "number"}, {Name: "count", Type: "number"}},
				Rows: [][]any{
					{float64(sqlT0), float64(1), float64(10)},
					{float64(sqlT1), float64(2), float64(20)},
				},
			},
			want: []graph.Series{
				{Name: "count", Labels: map[string]string{}, Points: sqlPoints(sqlT0, 1, sqlT1, 2)},
				{Name: "count", Labels: map[string]string{}, Points: sqlPoints(sqlT0, 10, sqlT1, 20)},
			},
		},
		{
			name: "columns with no rows give no series",
			resp: &querysql.QueryResponse{
				Columns: []querysql.Column{{Name: "hour", Type: "time"}, {Name: "users", Type: "number"}},
			},
			want: []graph.Series{},
		},
		{
			name:    "no time column",
			resp:    &querysql.QueryResponse{Columns: []querysql.Column{{Name: "country", Type: "string"}, {Name: "users", Type: "number"}}, Rows: [][]any{{"FR", float64(3)}}},
			wantErr: "graph output needs a time column",
		},
		{
			name:    "no numeric column",
			resp:    &querysql.QueryResponse{Columns: []querysql.Column{{Name: "hour", Type: "time"}, {Name: "country", Type: "string"}}, Rows: [][]any{{float64(sqlT0), "FR"}}},
			wantErr: "graph output needs a numeric column",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := graph.FromSQLResponse(tt.resp)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				assert.Contains(t, err.Error(), "-o table/json/yaml")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, data.Series)
		})
	}
}

func TestFromSQLResponse_EmptyResponse(t *testing.T) {
	for _, resp := range []*querysql.QueryResponse{nil, {}} {
		data, err := graph.FromSQLResponse(resp)
		require.NoError(t, err)
		assert.Empty(t, data.Series)
	}
}
