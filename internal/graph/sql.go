package graph

import (
	"errors"
	"maps"
	"slices"
	"strconv"
	"time"

	querysql "github.com/grafana/gcx/internal/query/sql"
)

// Grafana data frame field types that SQL datasource results carry in
// querysql.Column.Type.
const (
	sqlColumnTime   = "time"
	sqlColumnNumber = "number"
	sqlColumnString = "string"
)

var (
	errSQLGraphNoTime   = errors.New("graph output needs a time column; select the time as a TIMESTAMP or DATETIME column, or use -o table/json/yaml")
	errSQLGraphNoNumber = errors.New("graph output needs a numeric column; select at least one numeric value next to the time column, or use -o table/json/yaml")
)

// FromSQLResponse converts a row-oriented SQL datasource result to ChartData.
//
// The first time column is the X axis and each numeric column is a series.
// String columns are labels: rows are grouped by their label values, so a
// long result (GROUP BY time, label) yields one series per numeric column and
// label combination. Series are named like Prometheus series, the column name
// followed by its labels, for example users{country="FR"}. Rows with a null
// time or value are skipped, and points are sorted by time.
func FromSQLResponse(resp *querysql.QueryResponse) (*ChartData, error) {
	if resp == nil || len(resp.Columns) == 0 {
		return &ChartData{}, nil
	}

	timeIdx := -1
	var valueIdxs, labelIdxs []int
	for i, col := range resp.Columns {
		switch col.Type {
		case sqlColumnTime:
			if timeIdx < 0 {
				timeIdx = i
			}
		case sqlColumnNumber:
			valueIdxs = append(valueIdxs, i)
		case sqlColumnString:
			labelIdxs = append(labelIdxs, i)
		}
	}
	if timeIdx < 0 {
		return nil, errSQLGraphNoTime
	}
	if len(valueIdxs) == 0 {
		return nil, errSQLGraphNoNumber
	}

	data := &ChartData{Series: make([]Series, 0)}
	seriesByKey := make(map[string]int)
	for _, row := range resp.Rows {
		if len(row) < len(resp.Columns) {
			continue
		}
		t, ok := sqlTime(row[timeIdx])
		if !ok {
			continue
		}

		labels := make(map[string]string, len(labelIdxs))
		for _, idx := range labelIdxs {
			labels[resp.Columns[idx].Name] = sqlLabel(row[idx])
		}

		for _, idx := range valueIdxs {
			value, ok := sqlNumber(row[idx])
			if !ok {
				continue
			}
			seriesLabels := maps.Clone(labels)
			seriesLabels["__name__"] = resp.Columns[idx].Name
			name := formatMetricName(seriesLabels)

			// Two value columns can share a name, as in a JOIN, so the key
			// also holds the column's index.
			key := strconv.Itoa(idx) + "\x00" + name
			pos, ok := seriesByKey[key]
			if !ok {
				pos = len(data.Series)
				seriesByKey[key] = pos
				delete(seriesLabels, "__name__")
				data.Series = append(data.Series, Series{Name: name, Labels: seriesLabels})
			}
			data.Series[pos].Points = append(data.Series[pos].Points, Point{Time: t, Value: value})
		}
	}

	for i := range data.Series {
		slices.SortStableFunc(data.Series[i].Points, func(a, b Point) int {
			return a.Time.Compare(b.Time)
		})
	}
	return data, nil
}

// sqlTime reads a time cell. querysql.ParseResponse decodes cells as JSON
// values: Grafana encodes a time field as millisecond epochs, and a converter
// that rewrites time cells writes RFC3339 strings.
func sqlTime(v any) (time.Time, bool) {
	switch ts := v.(type) {
	case float64:
		return time.UnixMilli(int64(ts)).UTC(), true
	case string:
		t, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil {
			return time.Time{}, false
		}
		return t.UTC(), true
	default:
		return time.Time{}, false
	}
}

func sqlNumber(v any) (float64, bool) {
	n, ok := v.(float64)
	return n, ok
}

// sqlLabel reads a cell of a string column, which decodes to a string or nil.
func sqlLabel(v any) string {
	s, _ := v.(string)
	return s
}
