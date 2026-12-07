package athena

import (
	"bytes"
	"encoding/json"
	"io"
	"testing"

	"github.com/grafana/gcx/internal/agent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFilterAndLimit(t *testing.T) {
	items := []string{"a1", "a2", "a3", "b1"}
	argv := []string{"gcx", "datasources", "athena", "list-tables", "-d", "uid", "--filter", "a", "--limit", "2"}

	t.Run("limit 0 is unbounded with no list_meta", func(t *testing.T) {
		got, meta := filterAndLimit(items, "", 0, argv)
		assert.Equal(t, items, got)
		assert.Nil(t, meta)
	})

	t.Run("under the limit has no list_meta", func(t *testing.T) {
		got, meta := filterAndLimit(items, "", 4, argv)
		assert.Equal(t, items, got)
		assert.Nil(t, meta)
	})

	t.Run("filter applies before the limit", func(t *testing.T) {
		got, meta := filterAndLimit(items, "A", 3, argv)
		assert.Equal(t, []string{"a1", "a2", "a3"}, got)
		assert.Nil(t, meta, "exactly limit matches is not truncation")
	})

	t.Run("truncation returns list_meta with total and runnable continue", func(t *testing.T) {
		got, meta := filterAndLimit(items, "a", 2, argv)
		assert.Equal(t, []string{"a1", "a2"}, got)
		require.NotNil(t, meta)
		assert.True(t, meta.Truncated)
		assert.Equal(t, 2, meta.Returned)
		require.NotNil(t, meta.Total)
		assert.Equal(t, 3, *meta.Total, "total counts filtered matches, not the raw listing")
		assert.Contains(t, meta.Continue, "--filter a")
		assert.Contains(t, meta.Continue, "--limit 0")
		assert.NotContains(t, meta.Continue, "SUBSTRING")
	})
}

func TestEncodeStringList(t *testing.T) {
	argv := []string{"gcx", "datasources", "athena", "list-tables", "--limit", "1"}
	items, meta := filterAndLimit([]string{"a", "b", "c"}, "", 1, argv)
	require.NotNil(t, meta)

	encode := func(w io.Writer, v any) error { return json.NewEncoder(w).Encode(v) }

	t.Run("truncated envelope carries list_meta and hint", func(t *testing.T) {
		var out, errw bytes.Buffer
		require.NoError(t, encodeStringList(&out, &errw, encode, items, "TABLE", meta))

		var got struct {
			Items    []string `json:"items"`
			ListMeta struct {
				Truncated bool   `json:"truncated"`
				Returned  int    `json:"returned"`
				Total     int    `json:"total"`
				Continue  string `json:"continue"`
			} `json:"list_meta"`
		}
		require.NoError(t, json.Unmarshal(out.Bytes(), &got))
		assert.Equal(t, []string{"a"}, got.Items)
		assert.True(t, got.ListMeta.Truncated)
		assert.Equal(t, 1, got.ListMeta.Returned)
		assert.Equal(t, 3, got.ListMeta.Total)
		assert.Equal(t, "gcx datasources athena list-tables --limit 0", got.ListMeta.Continue)
		assert.Contains(t, errw.String(), "gcx datasources athena list-tables --limit 0")
		assert.NotContains(t, errw.String(), "SUBSTRING")
	})

	t.Run("complete listing omits list_meta and hint", func(t *testing.T) {
		var out, errw bytes.Buffer
		require.NoError(t, encodeStringList(&out, &errw, encode, []string{"a"}, "TABLE", nil))
		assert.NotContains(t, out.String(), "list_meta")
		assert.Empty(t, errw.String())
	})

	t.Run("agent mode hint command is runnable", func(t *testing.T) {
		prev := agent.IsAgentMode()
		agent.SetFlag(true)
		t.Cleanup(func() { agent.SetFlag(prev) })
		var out, errw bytes.Buffer
		require.NoError(t, encodeStringList(&out, &errw, encode, items, "TABLE", meta))
		assert.Contains(t, errw.String(), `"class":"hint"`)
		assert.Contains(t, errw.String(), `"command":"gcx datasources athena list-tables --limit 0"`)
		assert.NotContains(t, errw.String(), "SUBSTRING")
	})
}
