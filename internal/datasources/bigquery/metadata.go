package bigquery

import (
	cmdio "github.com/grafana/gcx/internal/output"
	querysql "github.com/grafana/gcx/internal/query/sql"
)

// truncateMetadata drops rows beyond limit (the caller must request limit+1
// rows, which bigquery.MetadataQuery does), so a capped metadata listing never
// reads as the complete inventory. A limit of 0 means unbounded: nothing is
// dropped. Shared by list-datasets, list-tables, and describe-table, which all
// cap the same INFORMATION_SCHEMA shape the same way.
//
// The returned metadata is nil for a complete listing; its continuation is a
// runnable command built from argv. Callers embed it as list_meta (when the
// output is an envelope) and emit the hint with cmdio.EmitListTruncationHint
// once the output has been encoded.
func truncateMetadata(resp *querysql.QueryResponse, limit int, argv []string) *cmdio.ListMeta {
	rows, meta := cmdio.TruncatePagedList(resp.Rows, limit)
	resp.Rows = rows
	return cmdio.AttachListMeta(meta, argv)
}
