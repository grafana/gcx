package docsindex

import (
	"fmt"
	"strings"

	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/mcp-doc-server/pkg/grafanadocs"
)

// ResolveShorthand resolves a short input to a full grafana.com docs URL via
// index search. The input must not contain a URL scheme; callers treat any
// argument containing "://" as a literal URL before invoking this function.
//
// The returned URL comes from the index (which only contains
// https://grafana.com/ entries per I11) and is re-validated by FetchDoc's
// allowlist (I3/I21) before any network call.
func ResolveShorthand(idx *grafanadocs.Index, input string, product string) (string, error) {
	hits := grafanadocs.Search(idx, input, grafanadocs.SearchOpts{
		Product: product,
		Limit:   1,
	})
	if len(hits) == 0 {
		return "", noMatchError(idx, input, product)
	}
	return hits[0].URL, nil
}

// noMatchError explains a query with no match. Search keeps a page that
// matches any one word, so without a product filter no word matched any page:
// fewer words or a product filter can't help. A search for the same words
// would also come back empty, so it is suggested only when dropping the
// product filter finds a page.
func noMatchError(idx *grafanadocs.Index, input, product string) error {
	if product == "" {
		return &gcxerrors.DetailedError{
			Summary:     gcxerrors.SummaryResourceNotFound,
			Details:     fmt.Sprintf("no page in the docs index matches any word in %q", input),
			Suggestions: []string{"Try different words, or list common documentation pages: gcx docs list-links"},
		}
	}
	err := &gcxerrors.DetailedError{
		Summary:     gcxerrors.SummaryResourceNotFound,
		Details:     fmt.Sprintf("no %q page in the docs index matches %q", product, input),
		Suggestions: []string{"Check the --product value against the product list: gcx docs list-products"},
	}
	if len(grafanadocs.Search(idx, input, grafanadocs.SearchOpts{Limit: 1})) > 0 {
		argv := []string{"gcx", "docs", "search"}
		if strings.HasPrefix(input, "-") {
			// Without "--", the search command would parse the query as a flag.
			argv = append(argv, "--")
		}
		argv = append(argv, input)
		err.Suggestions = append(err.Suggestions, "Search all products: "+cmdio.ShellCommand(argv))
	}
	return err
}
