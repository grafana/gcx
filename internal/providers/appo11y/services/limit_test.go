package services //nolint:testpackage // Tests cover unexported response types.

import (
	"encoding/json"
	"testing"

	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The list commands trim with TruncateCompleteList and attach the continuation
// from argv; these pin that each response type serializes list_meta, so
// dropping the field at a call site fails here.
func TestResponsesCarryListMeta(t *testing.T) {
	argv := []string{"gcx", "appo11y", "services", "list-operations", "payments/checkout", "--since", "1h", "--limit", "2"}
	items, meta := cmdio.TruncateCompleteList([]Operation{{}, {}, {}, {}}, 2)
	meta = cmdio.AttachListMeta(meta, argv)
	require.NotNil(t, meta)
	assert.Equal(t, "gcx appo11y services list-operations payments/checkout --since 1h --limit 0", meta.Continue)

	for name, v := range map[string]any{
		"operations": &OperationsResponse{Items: items, ListMeta: meta},
		"services":   &ServicesResponse{ListMeta: meta},
	} {
		out, err := json.Marshal(v)
		require.NoError(t, err, name)
		assert.Contains(t, string(out), `"list_meta"`, name)
		assert.Contains(t, string(out), `"total":4`, name)
	}

	for name, v := range map[string]any{"operations": &OperationsResponse{}, "services": &ServicesResponse{}} {
		out, err := json.Marshal(v)
		require.NoError(t, err, name)
		assert.NotContains(t, string(out), "list_meta", name)
	}
}
