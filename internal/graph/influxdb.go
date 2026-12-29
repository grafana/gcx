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
// creates one series per numeric column. Label columns split each value
// column into series named Prometheus-style, for example mean{host="a"}.
// Points are sorted by time.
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

	// Flux tags arrive as field labels. InfluxQL table results and SQL group
	// columns arrive as plain string fields, so for those string columns are
	// taken as labels.
	var labelIdxs []int
	isLabel := make(map[int]bool)
	for colIdx := range resp.Columns {
		if resp.TimeColumns[colIdx] {
			continue
		}
		if resp.LabelColumns[colIdx] || (len(resp.LabelColumns) == 0 && influxIsLabelColumn(resp.Rows, colIdx)) {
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

			// A null tag is an empty label, as in the SQL graph path, so one
			// series isn't split by null versus "".
			labels := map[string]string{}
			for _, li := range labelIdxs {
				if li < len(row) {
					s, _ := row[li].(string)
					labels[resp.Columns[li]] = s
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
