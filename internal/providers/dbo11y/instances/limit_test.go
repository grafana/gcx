package instances //nolint:testpackage // Tests cover the unexported applyLimit helper.

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestApplyLimit_ReportsTruncationInListMeta(t *testing.T) {
	argv := []string{"gcx", "dbo11y", "instances", "list", "--filter", "env=prod", "--limit", "2"}

	var stderr bytes.Buffer
	got, meta := applyLimit(&stderr, []Instance{{Name: "a"}, {Name: "b"}, {Name: "c"}}, 2, argv)

	assert.Len(t, got, 2)
	require.NotNil(t, meta)
	assert.True(t, meta.Truncated)
	assert.Equal(t, 2, meta.Returned)
	require.NotNil(t, meta.Total)
	assert.Equal(t, 3, *meta.Total)
	// The continuation keeps the user's filter; the old hint rebuilt the
	// command from scratch and dropped it.
	assert.Equal(t, "gcx dbo11y instances list --filter env=prod --limit 0", meta.Continue)
	assert.Contains(t, stderr.String(), meta.Continue)

	out, err := json.Marshal(&InstancesResponse{Items: got, ListMeta: meta})
	require.NoError(t, err)
	assert.Contains(t, string(out), `"list_meta"`)
}

func TestApplyLimit_CompleteListHasNoMeta(t *testing.T) {
	for _, limit := range []int{0, 3, 10} {
		var stderr bytes.Buffer
		got, meta := applyLimit(&stderr, []Instance{{Name: "a"}, {Name: "b"}, {Name: "c"}}, limit, []string{"gcx"})
		assert.Len(t, got, 3, "limit %d", limit)
		assert.Nil(t, meta, "limit %d", limit)
		assert.Empty(t, stderr.String(), "limit %d", limit)
	}

	out, err := json.Marshal(&InstancesResponse{})
	require.NoError(t, err)
	assert.NotContains(t, string(out), "list_meta")
}
