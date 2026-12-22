package athena

import (
	"io"

	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/query/athena"
	"github.com/spf13/pflag"
)

// filterAndLimit narrows a fully-fetched discovery listing to the names that
// contain filter (literal, case-insensitive) and then caps it at limit. A limit
// of 0 means unbounded. The result records the observed total (post-filter),
// from which the gcx.list continuation command is derived so --filter survives.
func filterAndLimit(items []string, filter string, limit int) ([]string, cmdio.ListResult) {
	return cmdio.CompleteList(athena.FilterNames(items, filter), limit)
}

// encodeStringList writes the discovery listing to out as a gcx.list envelope
// (json, yaml, agents) or as the header-labelled athena.StringList for the
// human formats, then the standard truncation hint to errw when the listing
// was capped. --filter is the only filter flag; scope flags are not filters.
func encodeStringList(out, errw io.Writer, ioOpts *cmdio.Options, flags *pflag.FlagSet, argv []string, items []string, header string, r cmdio.ListResult) error {
	named := make([]cmdio.NamedItem, len(items))
	for i, n := range items {
		named[i] = cmdio.NamedItem{Name: n}
	}
	listOpt := cmdio.ListOptions{FilterFlags: []string{"filter"}, Argv: argv}
	page := cmdio.NewListPage(named, r, flags, listOpt)
	if err := cmdio.EncodeList(ioOpts, out, page, athena.StringList{Items: items, Header: header}); err != nil {
		return err
	}
	ioOpts.EmitListPageHint(errw, page.Metadata, listOpt)
	return nil
}
