package postgres

import (
	"fmt"
	"io"
	"strings"

	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/query/postgres"
	querysql "github.com/grafana/gcx/internal/query/sql"
)

// metadataFilterClause builds a case-insensitive literal substring predicate
// against column, or "" when filter is empty. POSITION is used rather than LIKE so %, _ and backslash in the filter match literally.
func metadataFilterClause(column, filter string) string {
	if filter == "" {
		return ""
	}
	return fmt.Sprintf("POSITION(LOWER('%s') IN LOWER(%s)) > 0", postgres.EscapeSQLString(strings.ToLower(filter)), column)
}

// warnIfMetadataTruncated drops rows beyond limit (callers request limit+1
// rows) and warns that more rows matched. A limit of 0 means unbounded:
// nothing is dropped and nothing is reported.
func warnIfMetadataTruncated(warnw io.Writer, resp *querysql.QueryResponse, noun string, limit int) {
	if limit <= 0 || len(resp.Rows) <= limit {
		return
	}
	resp.Rows = resp.Rows[:limit]
	cmdio.EmitWarn(warnw, fmt.Sprintf("showing the first %d %s; more %s match", limit, noun, noun))
	cmdio.EmitHint(warnw, "narrow the listing, or remove the cap", "--filter SUBSTRING / --limit 0")
}
