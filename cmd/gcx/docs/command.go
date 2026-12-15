package docs

import (
	"context"
	"fmt"
	goio "io"
	"net/url"
	"os"
	"strings"
	"sync"

	"github.com/grafana/gcx/internal/docsindex"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/mcp-doc-server/pkg/grafanadocs"
	"github.com/spf13/cobra"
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

// urlKind says what URL-shaped input names, so each kind gets its own usage
// error.
type urlKind int

const (
	notURL    urlKind = iota // not a URL: a shorthand query
	docsPage                 // a page under https://grafana.com/docs/
	docsRoot                 // the docs home page, which FetchDoc rejects as /docs.md
	notDocs                  // a grafana.com page outside /docs/
	otherHost                // a host other than grafana.com
)

// schemelessURL classifies input typed without a complete "https://" prefix,
// such as "grafana.com/docs/tempo/latest/", "https:/grafana.com/docs/tempo/",
// "/docs/tempo/latest/" or "docs/tempo/latest/". For a docsPage it also
// returns the https URL that was most likely meant. Input that isn't a URL
// is notURL, and is searched as a shorthand query.
func schemelessURL(input string) (string, urlKind) {
	s := strings.TrimSpace(input)
	s, mistyped := trimBrokenScheme(s)
	var path string
	onHost := false
	switch {
	case trimGrafanaHost(&s):
		path, onHost = s, true
	case mistyped:
		return "", otherHost
	case strings.HasPrefix(s, "/"):
		path = s
	case hasPrefixFold(s, "docs/"):
		// Without a leading slash, only "docs/..." is a path. A bare "docs"
		// is more likely a search word.
		path = "/" + s
	default:
		return "", notURL
	}
	page, isDocs := docsPagePath(path)
	switch {
	case isDocs && page != "":
		return "https://grafana.com/docs/" + page, docsPage
	case isDocs:
		return "", docsRoot
	case onHost:
		return "", notDocs
	default:
		// A path outside /docs/, such as "/tempo/latest/", is searched.
		return "", notURL
	}
}

// trimBrokenScheme removes a scheme typed without "://", such as "https:/"
// or "http:", or the "//" of a scheme-relative URL, and reports whether it
// did. What follows is then a host, never a search query. A full "https://"
// never gets here: isLiteralURL takes any input with "://" first.
func trimBrokenScheme(s string) (string, bool) {
	for _, scheme := range []string{"https:", "http:", "//"} {
		if hasPrefixFold(s, scheme) {
			return strings.TrimLeft(s[len(scheme):], "/"), true
		}
	}
	return s, false
}

// trimGrafanaHost removes a leading "grafana.com" or "www.grafana.com" from
// *s, ignoring case, with any port, and reports whether it did. The host must
// end the input or be followed by "/", "?" or "#", so "grafana.com.example"
// is not matched.
func trimGrafanaHost(s *string) bool {
	for _, host := range []string{"www.grafana.com", "grafana.com"} {
		if !hasPrefixFold(*s, host) {
			continue
		}
		rest := (*s)[len(host):]
		if strings.HasPrefix(rest, ":") {
			rest = strings.TrimLeft(rest[1:], "0123456789")
		}
		if endsSegment(rest) {
			*s = rest
			return true
		}
	}
	return false
}

// docsPagePath reports whether path is under /docs. It returns the part after
// "/docs/", or "" for the docs root itself.
func docsPagePath(path string) (string, bool) {
	rest := strings.TrimPrefix(path, "/")
	if !hasPrefixFold(rest, "docs") || !endsSegment(rest[len("docs"):]) {
		return "", false
	}
	page := strings.TrimLeft(rest[len("docs"):], "/")
	if page == "" || strings.ContainsAny(page[:1], "?#") {
		// Nothing after /docs/ but slashes, a query string or a fragment.
		// FetchDoc reads that as /docs.md and rejects it.
		return "", true
	}
	return page, true
}

// endsSegment reports whether rest, the text after a host or path segment,
// starts a new part of the URL rather than continuing the segment.
func endsSegment(rest string) bool {
	return rest == "" || strings.ContainsAny(rest[:1], "/?#")
}

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

// isURLInput reports whether input is meant as a URL, with or without a
// scheme, rather than as a shorthand query.
func isURLInput(input string) bool {
	if isLiteralURL(input) {
		return true
	}
	_, kind := schemelessURL(input)
	return kind != notURL
}

// resolveIfShorthand resolves the URL-or-query argument of cmd to a full
// documentation URL. If the input contains a URL scheme ("://"), it is
// checked with checkLiteralURL and returned as-is. A grafana.com URL or docs
// path without a complete scheme is a usage error, so it is never searched as
// keywords. Otherwise the docs index is loaded and the shorthand query is
// resolved via search, optionally scoped to a product.
func resolveIfShorthand(cmd *cobra.Command, loader *indexLoader, input, product string) (string, error) {
	if isLiteralURL(input) {
		if err := checkLiteralURL(cmd, input); err != nil {
			return "", err
		}
		return input, nil
	}
	if docsURL, kind := schemelessURL(input); kind != notURL {
		if kind == docsPage {
			return "", &gcxerrors.UsageError{
				Message:     fmt.Sprintf("%q isn't a full URL", input),
				Suggestions: []string{"Use the full URL: " + cmdio.ShellCommand([]string{"gcx", "docs", cmd.Name(), docsURL})},
			}
		}
		return "", unreadableURLError(input, kind)
	}
	idx, err := loader.get(cmd.Context())
	if err != nil {
		return "", err
	}
	return docsindex.ResolveShorthand(idx, input, product)
}

// checkLiteralURL rejects a full URL that FetchDoc would refuse, before any
// network call, so a bad argument is a usage error (exit 2) whether or not
// the caller typed a scheme. It applies FetchDoc's allowlist: https, the host
// grafana.com, and a page under /docs/. FetchDoc still checks the URL itself.
func checkLiteralURL(cmd *cobra.Command, input string) error {
	u, err := url.Parse(input)
	if err != nil {
		return &gcxerrors.UsageError{Message: fmt.Sprintf("%q isn't a valid URL", input), Cause: err}
	}
	if host := strings.ToLower(u.Hostname()); host != "grafana.com" && host != "www.grafana.com" {
		return unreadableURLError(input, otherHost)
	}
	page, isDocs := docsPagePath(u.Path)
	switch {
	case !isDocs:
		return unreadableURLError(input, notDocs)
	case page == "":
		return unreadableURLError(input, docsRoot)
	case u.Scheme == "https" && u.Host == "grafana.com" && strings.HasPrefix(u.Path, "/docs/"):
		return nil
	}
	// A docs page with another scheme, a www. or upper-case host, a port,
	// user info, or /DOCS/: suggest the URL FetchDoc accepts.
	u.Scheme, u.Host, u.User = "https", "grafana.com", nil
	u.Path = "/docs/" + page
	u.RawPath = ""
	return &gcxerrors.UsageError{
		Message:     fmt.Sprintf("%q isn't an https://grafana.com URL", input),
		Suggestions: []string{"Use the https://grafana.com URL: " + cmdio.ShellCommand([]string{"gcx", "docs", cmd.Name(), u.String()})},
	}
}

// unreadableURLError is the usage error for a URL that names no page gcx docs
// can read: the docs home page, a grafana.com page outside /docs/, or another
// host.
func unreadableURLError(input string, kind urlKind) error {
	const listLinks = "List common documentation pages: gcx docs list-links"
	switch kind {
	case docsRoot:
		return &gcxerrors.UsageError{
			Message:     fmt.Sprintf("%q is the documentation home page, not a page gcx docs can read", input),
			Suggestions: []string{"List the documented products: gcx docs list-products"},
		}
	case notDocs:
		return &gcxerrors.UsageError{
			Message:     fmt.Sprintf("%q isn't a documentation page; gcx docs reads only pages under https://grafana.com/docs/", input),
			Suggestions: []string{listLinks},
		}
	default:
		return &gcxerrors.UsageError{
			Message:     fmt.Sprintf("%q isn't a grafana.com documentation page; gcx docs reads only pages under https://grafana.com/docs/", input),
			Suggestions: []string{listLinks},
		}
	}
}

// emitShorthandResolutionHint tells the caller which URL a shorthand query
// resolved to, with the command that fetches that URL directly.
func emitShorthandResolutionHint(w goio.Writer, subcommand, original, resolved string) {
	if original == resolved {
		return
	}
	cmdio.EmitHint(w,
		fmt.Sprintf("resolved %q to documentation URL", original),
		cmdio.ShellCommand([]string{"gcx", "docs", subcommand, resolved}),
	)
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
