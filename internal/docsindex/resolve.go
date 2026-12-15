package docsindex

import (
	"fmt"
	"strings"

	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/mcp-doc-server/pkg/grafanadocs"
)

// Alternatives is how many runner-up matches ResolveShorthand returns after
// the top hit, so callers can offer them when the top hit is the wrong page.
const Alternatives = 2

// ResolveShorthand resolves a short input to a full grafana.com docs URL via
// index search. It also returns up to Alternatives runner-up entries, best
// first. The input must not contain a URL scheme; callers treat any
// argument containing "://" as a literal URL before invoking this function.
//
// The returned URL comes from the index (which only contains
// https://grafana.com/ entries per I11) and is re-validated by FetchDoc's
// allowlist (I3/I21) before any network call.
func ResolveShorthand(idx *grafanadocs.Index, input string, product string) (string, []grafanadocs.Entry, error) {
	// Ask for a few spare hits so duplicate URLs can be dropped without
	// returning fewer runner-ups than Alternatives.
	hits := grafanadocs.Search(idx, input, grafanadocs.SearchOpts{
		Product: product,
		Limit:   1 + 2*Alternatives,
	})
	if len(hits) == 0 {
		argv := []string{"gcx", "docs", "search"}
		if product != "" {
			argv = append(argv, "--product", product)
		}
		argv = append(argv, input)
		msg := fmt.Sprintf("no matching page found; try `%s` to browse results", cmdio.ShellCommand(argv))
		if product != "" {
			msg += "; run `gcx docs list-products` to see available products"
		}
		return "", nil, &gcxerrors.DetailedError{
			Summary: gcxerrors.SummaryResourceNotFound,
			Details: msg,
		}
	}
	return hits[0].URL, distinctRunnerUps(hits), nil
}

// distinctRunnerUps returns up to Alternatives entries after the top hit,
// skipping any whose URL repeats the top hit or an earlier runner-up. The
// index can list one page under more than one section.
func distinctRunnerUps(hits []grafanadocs.Entry) []grafanadocs.Entry {
	seen := map[string]bool{pageKey(hits[0].URL): true}
	var out []grafanadocs.Entry
	for _, h := range hits[1:] {
		if len(out) == Alternatives {
			break
		}
		if key := pageKey(h.URL); !seen[key] {
			seen[key] = true
			out = append(out, h)
		}
	}
	return out
}

// pageKey normalizes a docs URL so "/x/", "/x" and "/x.md" compare equal.
func pageKey(u string) string {
	return strings.TrimSuffix(strings.TrimRight(u, "/"), ".md")
}
