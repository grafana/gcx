package bigquery

import (
	"io"

	cmdio "github.com/grafana/gcx/internal/output"
	querysql "github.com/grafana/gcx/internal/query/sql"
)

// warnIfMetadataTruncated drops rows beyond limit (the caller must request
// limit+1 rows, which bigquery.MetadataQuery does) and reports on warnw that
// more rows matched, so a capped metadata listing never reads as the complete
// inventory. A limit of 0 means unbounded: nothing is dropped and nothing is
// reported. Shared by list-datasets, list-tables, and describe-table, which all
// cap the same INFORMATION_SCHEMA shape the same way.
//
// The notice goes out as the shared list truncation hint, so agent-mode stderr
// stays JSONL and the continuation is a runnable command built from argv. The
// returned metadata is nil for a complete listing; commands whose output is an
// envelope embed it as list_meta.
func warnIfMetadataTruncated(warnw io.Writer, resp *querysql.QueryResponse, limit int, argv []string) *cmdio.ListMeta {
	if limit <= 0 || len(resp.Rows) <= limit {
		return nil
	}
	resp.Rows = resp.Rows[:limit]
	meta := cmdio.AttachListMeta(cmdio.PagedListMeta(limit, limit, true, 0), argv)
	cmdio.EmitListTruncationHint(warnw, meta)
	return meta
}
