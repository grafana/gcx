package services

import (
	"io"

	cmdio "github.com/grafana/gcx/internal/output"
)

// applyLimit trims a fully-fetched, already sorted list to limit rows. When
// rows were dropped it returns list_meta (with a continuation built from argv,
// so the caller's filters survive) and writes the shared truncation hint to
// stderr. A limit of 0 means unlimited and returns the items untouched.
func applyLimit[T any](stderr io.Writer, items []T, limit int, argv []string) ([]T, *cmdio.ListMeta) {
	items, meta := cmdio.TruncateCompleteList(items, limit)
	meta = cmdio.AttachListMeta(meta, argv)
	cmdio.EmitListTruncationHint(stderr, meta)
	return items, meta
}
