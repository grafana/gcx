package bigquery

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/grafana/gcx/internal/query/bigquery"
	querysql "github.com/grafana/gcx/internal/query/sql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func rowsOfLen(n int) [][]any {
	rows := make([][]any, n)
	for i := range rows {
		rows[i] = []any{"x"}
	}
	return rows
}

func testArgv() []string {
	return []string{"gcx", "datasources", "bigquery", "list-datasets", "-d", "uid", "--filter", "prod"}
}

// TestWarnIfMetadataTruncated pins the exact boundary: exactly at the limit
// must not warn or trim (an off-by-one here — <= flipped to < — would trim a
// complete result), and one row past it must trim back to the cap, warn, and
// return list_meta (dropping the trim would leave the extra sentinel row in
// the response). A limit of 0 means unbounded and must do neither, however
// many rows arrive.
func TestWarnIfMetadataTruncated(t *testing.T) {
	t.Run("exactly at cap: no truncation, no warning", func(t *testing.T) {
		resp := &querysql.QueryResponse{Rows: rowsOfLen(bigquery.MetadataRowLimit)}
		var stderr bytes.Buffer
		meta := warnIfMetadataTruncated(&stderr, resp, bigquery.MetadataRowLimit, testArgv())
		assert.Nil(t, meta)
		assert.Len(t, resp.Rows, bigquery.MetadataRowLimit)
		assert.Empty(t, stderr.String())
	})

	t.Run("one over cap: rows dropped, hint emitted and list_meta returned", func(t *testing.T) {
		resp := &querysql.QueryResponse{Rows: rowsOfLen(bigquery.MetadataRowLimit + 1)}
		var stderr bytes.Buffer
		meta := warnIfMetadataTruncated(&stderr, resp, bigquery.MetadataRowLimit, testArgv())
		assert.Len(t, resp.Rows, bigquery.MetadataRowLimit)
		require.NotNil(t, meta)
		assert.True(t, meta.Truncated)
		assert.Equal(t, bigquery.MetadataRowLimit, meta.Returned)
		assert.Equal(t, "gcx datasources bigquery list-datasets -d uid --filter prod --limit 2000", meta.Continue)
		assert.Contains(t, stderr.String(), "showing first 1000")
		assert.Contains(t, stderr.String(), meta.Continue)
		assert.NotContains(t, stderr.String(), "SUBSTRING")
	})

	t.Run("under cap: unaffected", func(t *testing.T) {
		resp := &querysql.QueryResponse{Rows: rowsOfLen(3)}
		var stderr bytes.Buffer
		assert.Nil(t, warnIfMetadataTruncated(&stderr, resp, bigquery.MetadataRowLimit, testArgv()))
		assert.Len(t, resp.Rows, 3)
		assert.Empty(t, stderr.String())
	})

	t.Run("a lower --limit caps at that value", func(t *testing.T) {
		resp := &querysql.QueryResponse{Rows: rowsOfLen(11)}
		var stderr bytes.Buffer
		meta := warnIfMetadataTruncated(&stderr, resp, 10, testArgv())
		assert.Len(t, resp.Rows, 10)
		require.NotNil(t, meta)
		assert.Equal(t, 10, meta.Returned)
		assert.Contains(t, stderr.String(), "showing first 10")
	})

	t.Run("limit 0 is unbounded: no trim, no warning", func(t *testing.T) {
		resp := &querysql.QueryResponse{Rows: rowsOfLen(bigquery.MetadataRowLimit + 500)}
		var stderr bytes.Buffer
		assert.Nil(t, warnIfMetadataTruncated(&stderr, resp, 0, testArgv()))
		assert.Len(t, resp.Rows, bigquery.MetadataRowLimit+500)
		assert.Empty(t, stderr.String())
	})
}

// TestStringListEnvelopeCarriesListMeta pins the payload: a truncated dataset
// listing must say so on stdout, because a missing list_meta means complete.
func TestStringListEnvelopeCarriesListMeta(t *testing.T) {
	resp := &querysql.QueryResponse{Rows: rowsOfLen(4)}
	meta := warnIfMetadataTruncated(&bytes.Buffer{}, resp, 3, testArgv())

	out, err := json.Marshal(bigquery.StringList{Items: []string{"a", "b", "c"}, Header: "DATASET", ListMeta: meta})
	require.NoError(t, err)
	assert.JSONEq(t, `{"items":["a","b","c"],"list_meta":{"truncated":true,"returned":3,"continue":"gcx datasources bigquery list-datasets -d uid --filter prod --limit 6"}}`, string(out))

	out, err = json.Marshal(bigquery.StringList{Items: []string{"a"}, Header: "DATASET"})
	require.NoError(t, err)
	assert.JSONEq(t, `{"items":["a"]}`, string(out))
}
