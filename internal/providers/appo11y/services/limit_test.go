package services //nolint:testpackage // Tests cover the unexported applyLimit helper.

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestApplyLimit_ReportsTruncationInListMeta(t *testing.T) {
	argv := []string{"gcx", "appo11y", "services", "list-operations", "payments/checkout", "--since", "1h", "--limit", "2"}
	items := []string{"a", "b", "c", "d"}

	var stderr bytes.Buffer
	got, meta := applyLimit(&stderr, items, 2, argv)

	assert.Equal(t, []string{"a", "b"}, got)
	require.NotNil(t, meta)
	assert.True(t, meta.Truncated)
	assert.Equal(t, 2, meta.Returned)
	require.NotNil(t, meta.Total)
	assert.Equal(t, 4, *meta.Total)
	// The continuation keeps the service and window the user passed; the old
	// hint printed the literal "<service>" placeholder and dropped --since.
	assert.Equal(t, "gcx appo11y services list-operations payments/checkout --since 1h --limit 0", meta.Continue)
	assert.Contains(t, stderr.String(), meta.Continue)
	assert.NotContains(t, stderr.String(), "<service>")

	out, err := json.Marshal(&ServicesResponse{Items: nil, ListMeta: meta})
	require.NoError(t, err)
	assert.Contains(t, string(out), `"list_meta"`)
}

func TestApplyLimit_CompleteListHasNoMeta(t *testing.T) {
	for _, limit := range []int{0, 4, 10} {
		var stderr bytes.Buffer
		got, meta := applyLimit(&stderr, []string{"a", "b", "c", "d"}, limit, []string{"gcx"})
		assert.Len(t, got, 4, "limit %d", limit)
		assert.Nil(t, meta, "limit %d", limit)
		assert.Empty(t, stderr.String(), "limit %d", limit)
	}

	out, err := json.Marshal(&ServicesResponse{})
	require.NoError(t, err)
	assert.NotContains(t, string(out), "list_meta")
}
