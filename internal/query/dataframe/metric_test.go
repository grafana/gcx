package dataframe_test

import (
	"encoding/json"
	"testing"

	"github.com/grafana/gcx/internal/query/dataframe"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDataMetricValueAtEntities(t *testing.T) {
	t.Parallel()

	raw := `{
		"values": [
			[1700000000000, 1700000060000, 1700000120000, 1700000180000, 1700000240000],
			[42.5, null, 1.0, null, null]
		],
		"entities": [
			null,
			{"Inf": [1], "NegInf": [3], "NaN": [4]}
		]
	}`
	var data dataframe.Data
	require.NoError(t, json.Unmarshal([]byte(raw), &data))

	assert.Nil(t, data.NonFiniteColumnValues(0))
	assert.Equal(t, "42.5", data.MetricValueAt(1, 0))
	assert.Equal(t, "+Inf", data.MetricValueAt(1, 1))
	assert.Equal(t, "1", data.MetricValueAt(1, 2))
	assert.Equal(t, "-Inf", data.MetricValueAt(1, 3))
	assert.Equal(t, "NaN", data.MetricValueAt(1, 4))
	assert.Equal(t, "NaN", data.MetricValueAt(-1, 0))
	assert.Equal(t, "NaN", data.MetricValueAt(1, 99))
}
