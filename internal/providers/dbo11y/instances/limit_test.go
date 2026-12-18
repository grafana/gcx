package instances //nolint:testpackage // Tests cover unexported response types.

import (
	"encoding/json"
	"testing"

	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInstancesResponseCarriesListMeta(t *testing.T) {
	argv := []string{"gcx", "dbo11y", "instances", "list", "--filter", "env=prod", "--limit", "2"}
	items, meta := cmdio.TruncateCompleteList([]Instance{{Name: "a"}, {Name: "b"}, {Name: "c"}}, 2)
	meta = cmdio.AttachListMeta(meta, argv)
	require.NotNil(t, meta)
	assert.Equal(t, "gcx dbo11y instances list --filter env=prod --limit 0", meta.Continue)

	out, err := json.Marshal(&InstancesResponse{Items: items, ListMeta: meta})
	require.NoError(t, err)
	assert.Contains(t, string(out), `"list_meta"`)

	out, err = json.Marshal(&InstancesResponse{})
	require.NoError(t, err)
	assert.NotContains(t, string(out), "list_meta")
}
