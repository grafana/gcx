package docs

import (
	"errors"
	"fmt"
	goio "io"
	"net/url"
	"strconv"
	"strings"

	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/style"
	"github.com/grafana/mcp-doc-server/pkg/grafanadocs"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type outlineOpts struct {
	IO      cmdio.Options
	url     string
	product string
}

func (o *outlineOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("text")
	o.IO.RegisterCustomCodec("text", &outlineTextCodec{})
	o.IO.BindFlags(flags)
	flags.StringVar(&o.product, "product", "", "Scope shorthand resolution to a product (case-insensitive; matches exact, then prefix, then substring; empty = all products; ignored when the argument is a full URL)")
}

func (o *outlineOpts) Validate() error {
	if strings.TrimSpace(o.url) == "" {
		return &gcxerrors.UsageError{Message: "url or query is required"}
	}
	return o.IO.Validate()
}

func (o *outlineOpts) validateExplicitFlags(cmd *cobra.Command) error {
	if cmd.Flags().Changed("product") && strings.TrimSpace(o.product) == "" && !isLiteralURL(o.url) {
		return &gcxerrors.UsageError{Message: "--product must not be empty"}
	}
	return nil
}

// outlineHeading is the JSON-serializable form of a heading.
type outlineHeading struct {
	Level int    `json:"level"`
	Text  string `json:"text"`
	Line  int    `json:"line"`
}

// childPage is a page nested under the outlined directory page.
type childPage struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

// outlineResult wraps the heading list with the source URL and any child pages.
type outlineResult struct {
	URL        string           `json:"url"`
	Headings   []outlineHeading `json:"headings"`
	ChildPages []childPage      `json:"child_pages"`
}

func toOutlineHeadings(headings []grafanadocs.Heading) []outlineHeading {
	out := make([]outlineHeading, len(headings))
	for i, h := range headings {
		out[i] = outlineHeading{Level: h.Level, Text: h.Text, Line: h.Line}
	}
	return out
}

func outlineCommand(loader *indexLoader, fetch docFetcher) *cobra.Command {
	opts := &outlineOpts{}
	cmd := &cobra.Command{
		Use:   "outline <url-or-query>",
		Short: "Show the heading outline of a documentation page.",
		Long: "List the headings of a documentation page so you can target a " +
			"section with 'gcx docs get --section'. The argument can be a full URL " +
			"or a shorthand query resolved via the docs index. For directory pages, " +
			"direct child pages from the index are included in the output. Outlining downloads the docs index (up to ~10 MiB) on first use.",
		Example: `  # Outline by full URL
  gcx docs outline https://grafana.com/docs/tempo/latest/traceql/construct-traceql-queries/

  # Outline by shorthand query
  gcx docs outline traceql`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.url = args[0]
			if err := opts.Validate(); err != nil {
				return err
			}
			if err := opts.validateExplicitFlags(cmd); err != nil {
				return err
			}
			rawInput := opts.url
			resolved, alternatives, err := resolveIfShorthand(cmd.Context(), loader, opts.url, opts.product)
			if err != nil {
				return err
			}
			emitShorthandResolutionHint(cmd.ErrOrStderr(), cmd, rawInput, resolved, alternatives)
			opts.url = resolved
			doc, err := fetch(cmd.Context(), opts.url)
			if err != nil {
				return cleanFetchErr(opts.url, err)
			}
			// Child pages come from the docs index. If it can't be loaded,
			// still return the headings of the page that was fetched.
			children := []childPage{}
			if idx, err := loader.get(cmd.Context()); err != nil {
				cmdio.EmitWarn(cmd.ErrOrStderr(), "child pages unavailable: "+err.Error())
			} else {
				var inIndex bool
				children, inIndex = findChildPages(idx, doc.URL)
				if !inIndex && len(children) == 0 {
					emitNotInIndexHint(cmd.ErrOrStderr(), doc.URL)
				}
			}
			result := outlineResult{
				URL:        doc.URL,
				Headings:   toOutlineHeadings(grafanadocs.Outline(doc)),
				ChildPages: children,
			}
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// findChildPages returns index entries that are direct children of the given
// page URL, and whether the page itself is in the index. Query strings,
// fragments, a ".md" suffix, and extra trailing slashes on pageURL are
// ignored, matching what FetchDoc accepts.
func findChildPages(idx *grafanadocs.Index, pageURL string) ([]childPage, bool) {
	base := pageURL
	if u, err := url.Parse(pageURL); err == nil {
		u.RawQuery = ""
		u.Fragment = ""
		base = u.String()
	}
	base = strings.TrimRight(base, "/")
	base = strings.TrimSuffix(base, ".md")
	prefix := strings.TrimRight(base, "/") + "/"

	children := []childPage{}
	inIndex := false
	for _, e := range idx.Entries {
		trimmed := strings.TrimSuffix(strings.TrimRight(e.URL, "/"), ".md")
		if trimmed == base {
			inIndex = true
			continue
		}
		rest, ok := strings.CutPrefix(trimmed, prefix)
		if ok && rest != "" && !strings.Contains(rest, "/") {
			children = append(children, childPage{Title: e.Title, URL: e.URL})
		}
	}
	return children, inIndex
}

// emitNotInIndexHint explains an empty child page list for a page the docs
// index doesn't hold. The index lists latest docs only (mcp-doc-server
// invariant I6), so for a non-latest page, such as a "next" page, the hint
// gives that as the reason.
func emitNotInIndexHint(w goio.Writer, pageURL string) {
	if strings.Contains(pageURL, "/latest/") || strings.HasSuffix(pageURL, "/latest") {
		cmdio.EmitHint(w, "page is not in the docs index, so child pages can't be listed", "")
		return
	}
	cmdio.EmitHint(w, "page is not in the docs index, which lists latest docs only, so child pages can't be listed", "")
}

// outlineTextCodec renders headings as a styled LVL/HEADING/LINE table,
// followed by a CHILD PAGES table when child pages are present.
type outlineTextCodec struct{}

func (c *outlineTextCodec) Format() format.Format { return "text" }

func (c *outlineTextCodec) Encode(w goio.Writer, v any) error {
	res, ok := v.(outlineResult)
	if !ok {
		return fmt.Errorf("outlineTextCodec: expected outlineResult, got %T", v)
	}
	t := style.NewTable("LVL", "HEADING", "LINE")
	for _, h := range res.Headings {
		t.Row(strconv.Itoa(h.Level), h.Text, strconv.Itoa(h.Line))
	}
	if err := t.Render(w); err != nil {
		return err
	}
	if len(res.ChildPages) > 0 {
		if _, err := fmt.Fprintln(w); err != nil {
			return err
		}
		ct := style.NewTable("TITLE", "URL")
		for _, c := range res.ChildPages {
			ct.Row(c.Title, c.URL)
		}
		return ct.Render(w)
	}
	return nil
}

func (c *outlineTextCodec) Decode(_ goio.Reader, _ any) error {
	return errors.New("outline text codec does not support decoding")
}
