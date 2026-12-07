package athena

import (
	"io"

	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/query/athena"
)

// filterAndLimit narrows a fully-fetched discovery listing to the names that
// contain filter (literal, case-insensitive) and then caps it at limit. A limit
// of 0 means unbounded. When the cap drops matches it returns list_meta
// (observed total, continuation command derived from argv so --filter
// survives) for the JSON/YAML envelope; nil means the listing is complete.
func filterAndLimit(items []string, filter string, limit int, argv []string) ([]string, *cmdio.ListMeta) {
	items, meta := cmdio.TruncateCompleteList(athena.FilterNames(items, filter), limit)
	return items, cmdio.AttachListMeta(meta, argv)
}

// encodeStringList writes the discovery listing to out, then the standard
// truncation hint to errw when the listing was capped.
func encodeStringList(out, errw io.Writer, encode func(io.Writer, any) error, items []string, header string, meta *cmdio.ListMeta) error {
	if err := encode(out, athena.StringList{Items: items, Header: header, ListMeta: meta}); err != nil {
		return err
	}
	cmdio.EmitListTruncationHint(errw, meta)
	return nil
}
