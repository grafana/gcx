package dataframe

import "strconv"

// NonFiniteColumnValues builds a per-row lookup for Inf ("+Inf") and NegInf
// ("-Inf") entries in column colIdx. Returns nil when the column has neither,
// keeping the common path allocation-free.
func (d Data) NonFiniteColumnValues(colIdx int) map[int]string {
	if colIdx < 0 || colIdx >= len(d.Entities) || d.Entities[colIdx] == nil {
		return nil
	}
	ent := d.Entities[colIdx]
	if len(ent.Inf) == 0 && len(ent.NegInf) == 0 {
		return nil
	}
	lookup := make(map[int]string, len(ent.Inf)+len(ent.NegInf))
	for _, idx := range ent.Inf {
		lookup[idx] = "+Inf"
	}
	for _, idx := range ent.NegInf {
		lookup[idx] = "-Inf"
	}
	return lookup
}

// MetricValueWithLookup formats a sample using a precomputed NonFiniteColumnValues
// map when value is nil, falling back to MetricValue otherwise.
func MetricValueWithLookup(value any, nonFinite map[int]string, rowIdx int) string {
	if value == nil && nonFinite != nil {
		if formatted, ok := nonFinite[rowIdx]; ok {
			return formatted
		}
	}
	return MetricValue(value)
}

// MetricValueAt returns the formatted sample at column colIdx, row rowIdx,
// returning "NaN" when either index is out of bounds and resolving JSON null
// entries backed by Grafana data frame Entities.
func (d Data) MetricValueAt(colIdx, rowIdx int) string {
	if colIdx < 0 || colIdx >= len(d.Values) || rowIdx < 0 || rowIdx >= len(d.Values[colIdx]) {
		return "NaN"
	}
	return MetricValueWithLookup(d.Values[colIdx][rowIdx], d.NonFiniteColumnValues(colIdx), rowIdx)
}

// MetricValue preserves missing and non-numeric samples instead of reporting
// a real zero. Strings also keep non-finite values safe for JSON encoding.
func MetricValue(value any) string {
	switch v := value.(type) {
	case nil:
		return "NaN"
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	default:
		return "NaN"
	}
}
