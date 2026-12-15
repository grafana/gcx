package docs

import (
	"context"
	"fmt"
	goio "io"
	"os"
	"strings"
	"sync"

	"github.com/grafana/gcx/internal/docsindex"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/mcp-doc-server/pkg/grafanadocs"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// docFetcher fetches a documentation page as bounded Markdown. It is
// grafanadocs.FetchDoc in production and is replaced in tests so the
// get/outline success paths can be exercised without a live fetch.
// Dependency injection keeps it off the package scope.
type docFetcher func(ctx context.Context, url string) (*grafanadocs.Doc, error)

// cleanFetchErr rewrites a grafanadocs fetch error into product-facing
// language: it adds the URL for context and strips the internal
// "grafanadocs:" package prefix so users and agents see a clean message
// (for example, `rejected host "evil.com" (only grafana.com allowed)`) rather
// than a leaked implementation detail. The library exposes no sentinel errors
// to match on, so the descriptive message text is preserved as-is.
func cleanFetchErr(rawURL string, err error) error {
	msg := strings.ReplaceAll(err.Error(), "grafanadocs: ", "")
	return fmt.Errorf("fetching %s: %s", rawURL, msg)
}

// indexLoader provides lazy, once-only loading of the documentation index.
// The index is fetched on the first subcommand that needs it and cached for
// the lifetime of the process. Commands that always use the index: search,
// list-products, outline (for child page links). get uses it conditionally: it
// loads the index only when the argument is a shorthand query (not a full URL).
//
// Lazy loading avoids a network fetch on unrelated commands or --help.
type indexLoader struct {
	once sync.Once
	idx  *grafanadocs.Index
	err  error
}

func (l *indexLoader) get(ctx context.Context) (*grafanadocs.Index, error) {
	l.once.Do(func() {
		// DOCS_INDEX_URL is an unadvertised override for pointing at a mirror
		// or a fixture during testing; it is intentionally not a user-facing
		// flag. Any value must still be an https URL (enforced by LoadIndex).
		url := grafanadocs.DefaultIndexURL
		if override := os.Getenv("DOCS_INDEX_URL"); override != "" {
			url = override
		}
		l.idx, l.err = grafanadocs.LoadIndex(ctx, url)
		if l.err != nil {
			l.err = fmt.Errorf("loading docs index: %w", l.err)
		}
	})
	return l.idx, l.err
}

// Command returns the "docs" command group. Mount it on the root command
// with rootCmd.AddCommand(docs.Command()).
func Command() *cobra.Command {
	return newDocsCommand(&indexLoader{}, grafanadocs.FetchDoc)
}

// isLiteralURL reports whether input is passed to FetchDoc as a URL rather
// than resolved as a shorthand query.
func isLiteralURL(input string) bool {
	return strings.Contains(input, "://")
}

// schemelessDocsURL returns the https URL that input most likely meant when
// input is a grafana.com docs URL or path typed without a scheme, such as
// "grafana.com/docs/tempo/latest/" or "/docs/tempo/latest/". It returns ""
// for anything else.
func schemelessDocsURL(input string) string {
	s := strings.TrimSpace(input)
	hasPrefix := func(prefix string) bool {
		return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
	}
	for _, host := range []string{"grafana.com/", "www.grafana.com/"} {
		if hasPrefix(host) {
			return "https://grafana.com/" + s[len(host):]
		}
	}
	if hasPrefix("/docs/") {
		return "https://grafana.com" + s
	}
	return ""
}

// resolveIfShorthand resolves a URL-or-query argument to a full documentation
// URL. If the input contains a URL scheme ("://"), it is returned as-is so
// FetchDoc can validate or reject the scheme. A grafana.com URL or docs path
// without a scheme is a usage error, so it is never searched as keywords.
// Otherwise the docs index is loaded and the shorthand query is resolved via
// search, optionally scoped to a product.
func resolveIfShorthand(ctx context.Context, loader *indexLoader, input, product string) (string, []grafanadocs.Entry, error) {
	if isLiteralURL(input) {
		return input, nil, nil
	}
	if want := schemelessDocsURL(input); want != "" {
		return "", nil, &gcxerrors.UsageError{
			Message:     fmt.Sprintf("%q looks like a documentation URL without a scheme", input),
			Suggestions: []string{"pass the full URL: " + cmdio.ShellCommand([]string{want})},
		}
	}
	idx, err := loader.get(ctx)
	if err != nil {
		return "", nil, err
	}
	return docsindex.ResolveShorthand(idx, input, product)
}

// emitShorthandResolutionHint tells the caller which URL a shorthand query
// resolved to, then lists the runner-up matches so the caller can switch
// pages without a separate search. Each suggested command repeats the flags
// the caller set, so running it gives the same kind of output.
func emitShorthandResolutionHint(w goio.Writer, cmd *cobra.Command, original, resolved string, alternatives []grafanadocs.Entry) {
	if original == resolved {
		return
	}
	cmdio.EmitHint(w, fmt.Sprintf("resolved %q to documentation URL", original), rerunCommand(cmd, resolved))
	for _, alt := range alternatives {
		cmdio.EmitHint(w, fmt.Sprintf("other match %q", alt.Title), rerunCommand(cmd, alt.URL))
	}
}

// rerunCommand builds a "gcx docs <subcommand> <url>" command that repeats
// the command's own flags the caller set. Global flags such as --agent or -v
// don't change which page or format is returned, so they are left out, and
// so is --product, which is ignored for a full URL. Each flag is written as
// --name=value, which parses the same for every flag type, and the command is
// quoted for the user's shell by cmdio.ShellCommand.
func rerunCommand(cmd *cobra.Command, pageURL string) string {
	argv := []string{"gcx", "docs", cmd.Name(), pageURL}
	// LocalFlags() returns a fresh set that doesn't record which flags were
	// set, so walk the set flags and keep the command's own.
	local := cmd.LocalFlags()
	cmd.Flags().Visit(func(f *pflag.Flag) {
		if f.Name == "product" || local.Lookup(f.Name) == nil {
			return
		}
		argv = append(argv, "--"+f.Name+"="+f.Value.String())
	})
	return cmdio.ShellCommand(argv)
}

func newDocsCommand(loader *indexLoader, fetch docFetcher) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "docs",
		Short: "Search and read Grafana documentation.",
		Long: "Search, fetch, and outline Grafana Labs product documentation, " +
			"backed by an in-memory index of grafana.com docs.",
	}

	cmd.AddCommand(
		searchCommand(loader),
		getCommand(loader, fetch),
		outlineCommand(loader, fetch),
		productsCommand(loader),
		linksCommand(),
	)

	return cmd
}
