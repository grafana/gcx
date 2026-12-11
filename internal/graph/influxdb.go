package graph

import (
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/grafana/gcx/internal/query/influxdb"
)

// FromInfluxDBResponse converts an InfluxDB query response to ChartData.
// It looks for the first time column (millisecond-epoch) as the X axis and
// creates one series per numeric column. String columns are labels: series
// are keyed by column name plus label values and named Prometheus-style, for
// example mean{host="a"}. Points are sorted by time.
func FromInfluxDBResponse(resp *influxdb.QueryResponse) (*ChartData, error) {
	if resp == nil || len(resp.Rows) == 0 {
		return &ChartData{}, nil
	}

	// Find the first time column.
	timeColIdx := -1
	for idx := range resp.TimeColumns {
		if timeColIdx < 0 || idx < timeColIdx {
			timeColIdx = idx
		}
	}
	if timeColIdx < 0 {
		return nil, errors.New("graph output requires a time column; use -o table for tabular results")
	}

	// String columns are labels (InfluxQL GROUP BY tag, Flux tags, SQL group
	// columns); every other non-time column is a value column.
	var labelIdxs []int
	isLabel := make(map[int]bool)
	for colIdx := range resp.Columns {
		if resp.TimeColumns[colIdx] {
			continue
		}
		if influxIsLabelColumn(resp.Rows, colIdx) {
			labelIdxs = append(labelIdxs, colIdx)
			isLabel[colIdx] = true
		}
	}

	data := &ChartData{
		Series: make([]Series, 0),
	}

	// One series per value column and label-value combination, named like a
	// Prometheus series (mean{host="a"}); without labels the name is the column.
	for colIdx, colName := range resp.Columns {
		if resp.TimeColumns[colIdx] || isLabel[colIdx] {
			continue
		}

		var colSeries []Series
		seriesByKey := make(map[string]int)

		for _, row := range resp.Rows {
			if timeColIdx >= len(row) || colIdx >= len(row) {
				continue
			}

			var t time.Time
			switch v := row[timeColIdx].(type) {
			case float64:
				t = time.UnixMilli(int64(v)).UTC()
			case int64:
				t = time.UnixMilli(v).UTC()
			default:
				continue
			}

			var value float64
			switch v := row[colIdx].(type) {
			case float64:
				value = v
			case int64:
				value = float64(v)
			default:
				continue
			}

			labels := map[string]string{}
			for _, li := range labelIdxs {
				if li < len(row) {
					if s, ok := row[li].(string); ok {
						labels[resp.Columns[li]] = s
					}
				}
			}
			name := colName
			if len(labels) > 0 {
				withName := map[string]string{"__name__": colName}
				maps.Copy(withName, labels)
				name = formatMetricName(withName)
			}

			pos, ok := seriesByKey[name]
			if !ok {
				pos = len(colSeries)
				seriesByKey[name] = pos
				s := Series{Name: name}
				if len(labels) > 0 {
					s.Labels = labels
				}
				colSeries = append(colSeries, s)
			}
			colSeries[pos].Points = append(colSeries[pos].Points, Point{Time: t, Value: value})
		}

		for _, s := range colSeries {
			slices.SortStableFunc(s.Points, func(a, b Point) int { return a.Time.Compare(b.Time) })
			data.Series = append(data.Series, s)
		}
	}

	return data, nil
}

// influxIsLabelColumn reports whether the column holds strings (ignoring nulls).
func influxIsLabelColumn(rows [][]any, colIdx int) bool {
	found := false
	for _, row := range rows {
		if colIdx >= len(row) || row[colIdx] == nil {
			continue
		}
		if _, ok := row[colIdx].(string); !ok {
			return false
		}
		found = true
	}
	return found
}
