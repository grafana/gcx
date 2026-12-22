// Package pages provides gcx pages: find published Grafana Pages, and write
// a page as a local React project that the stack builds and hosts.
package pages

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/assistant/assistanthttp"
	clientpages "github.com/grafana/gcx/internal/assistant/pages"
	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/style"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

var sections = []string{"discover", "mine", "starred", "unlisted"} //nolint:gochecknoglobals // Closed vocabulary for --section.

// Commands returns the experimental gcx pages tree.
func Commands() *cobra.Command {
	loader := &providers.ConfigLoader{}
	cmd := &cobra.Command{
		Use:   "pages",
		Short: "Write, build and publish Grafana Pages.",
		Long: `A Grafana Page is a live web page on Grafana data, such as a report, a
dashboard-like view or a slideshow: a small React and TypeScript project
that the stack builds in a sandbox and serves in Grafana, where its queries
run as each viewer. The catalog holds the pages people published; a draft is
a page you write in a local directory: create or pull it, edit its files,
push to build it, snapshot to see it, and publish it to share it.

Requires Grafana Pages on the stack and a Grafana Assistant that accepts
gcx's Pages commands. These commands write files and build pages without
running Grafana Assistant.`,
		Example: `  gcx pages catalog list --section mine
  gcx pages drafts create --title "Checkout health" --dir ./checkout-health
  gcx pages drafts push --dir ./checkout-health
  gcx pages drafts snapshot --dir ./checkout-health
  gcx pages drafts publish --dir ./checkout-health --folder ops`,
	}
	agent.MarkExperimental(cmd)
	loader.BindFlags(cmd.PersistentFlags())
	cmd.AddCommand(newCatalogCommand(loader), newDraftsCommand(loader))
	return cmd
}

func newCatalogCommand(loader *providers.ConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "catalog",
		Short: "Find and read published Grafana Pages.",
		Long:  "Find and read the pages published to the page catalog: their details, versions and named queries. To change a page, pull it with gcx pages drafts pull.",
		Example: `  gcx pages catalog list --section mine
  gcx pages catalog get checkout-health-0a1b2c3d4e5f --source -o json
  gcx pages catalog list-versions checkout-health-0a1b2c3d4e5f`,
	}
	agent.MarkExperimental(cmd)
	cmd.AddCommand(newListCommand(loader), newGetCommand(loader), newListVersionsCommand(loader))
	return cmd
}

func newDraftsCommand(loader *providers.ConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "drafts",
		Short: "Write, build and publish Grafana Pages from a local directory.",
		Long: `A draft is a private copy of a page that you write in a local directory
and the stack builds. Create one from the template, or pull a published
page; push to build it, snapshot to see it, and publish it to share it. A slide
deck's presenter notes travel separately, with speaker-notes.`,
		Example: `  gcx pages drafts create --title "Checkout health" --dir ./checkout-health
  gcx pages drafts pull checkout-health-0a1b2c3d4e5f --dir ./checkout-health-copy
  gcx pages drafts push --dir ./checkout-health`,
	}
	agent.MarkExperimental(cmd)
	cmd.AddCommand(newCreateCommand(loader), newPullCommand(loader), newPushCommand(loader), newSnapshotCommand(loader), newPreviewCommand(loader), newPublishCommand(loader), newSpeakerNotesCommand(loader))
	return cmd
}

func newClient(cmd *cobra.Command, loader *providers.ConfigLoader) (*clientpages.Client, error) {
	cfg, err := loader.LoadGrafanaConfig(cmd.Context())
	if err != nil {
		return nil, err
	}
	return clientFor(cfg)
}

// clientFor is the Pages client of a loaded context.
func clientFor(cfg config.NamespacedRESTConfig) (*clientpages.Client, error) {
	base, err := assistanthttp.NewClient(cfg)
	if err != nil {
		return nil, err
	}
	return clientpages.NewClient(base, cfg.GrafanaURL), nil
}

// usageError marks a flag that fails validation as a usage error (exit code
// 2), with the command's usage line.
func usageError(cmd *cobra.Command, err error) error {
	return gcxerrors.NewCommandUsageError(cmd, "", err)
}

// textCodec renders a command's result for people; JSON and YAML encode the
// same value.
type textCodec struct {
	render func(io.Writer, any) error
}

func (c textCodec) Format() format.Format { return "text" }
func (c textCodec) Decode(io.Reader, any) error {
	return errors.New("text codec does not support decoding")
}
func (c textCodec) Encode(w io.Writer, value any) error { return c.render(w, value) }

func bindIO(opts *cmdio.Options, flags *pflag.FlagSet, render func(io.Writer, any) error) {
	opts.RegisterCustomCodec("text", textCodec{render: render})
	opts.DefaultFormat("text")
	opts.BindFlags(flags)
}

// pageKind is the kind the Assistant registers for pages in
// assistant.ext.grafana.app.
const pageKind = "Page"

// mutation is the shared result of a command that changes a page on the
// stack; each command keeps its own fields beside it.
func mutation(action string, target cmdio.MutationTarget, changed bool) cmdio.SingleMutation {
	result := cmdio.NewSingleMutation(action, target)
	result.Changed = new(changed)
	return result
}

type listOpts struct {
	IO      cmdio.Options
	Section string
	Search  string
	Limit   int
}

// maxListed bounds a list without --limit, so --limit 0 cannot page through
// an unbounded catalog.
const maxListed = 1000

func (o *listOpts) setup(flags *pflag.FlagSet) {
	bindIO(&o.IO, flags, renderList)
	flags.StringVar(&o.Section, "section", "", "Which pages: "+strings.Join(sections, ", ")+". Default: discover, the pages in folders you can open; use mine or unlisted for your unlisted pages")
	flags.StringVar(&o.Search, "search", "", "Only pages whose title or description match")
	flags.IntVar(&o.Limit, "limit", 30, fmt.Sprintf("Maximum number of pages to return (0 for up to %d, the most this command lists)", maxListed))
}

func (o *listOpts) Validate() error {
	if o.Section != "" && !slices.Contains(sections, o.Section) {
		return fmt.Errorf("--section must be one of %s", strings.Join(sections, ", "))
	}
	if o.Limit < 0 {
		return errors.New("--limit must not be negative")
	}
	return o.IO.Validate()
}

type listResult struct {
	// Section is the --section the list was asked for; it only shapes the
	// text output.
	Section string `json:"-" yaml:"-"`
	// Type and SchemaVersion mark a partial result, as Error does.
	Type          string              `json:"type,omitempty" yaml:"type,omitempty"`
	SchemaVersion string              `json:"schema_version,omitempty" yaml:"schema_version,omitempty"`
	Items         []clientpages.Entry `json:"items"`
	ListMeta      *cmdio.ListMeta     `json:"list_meta,omitempty" yaml:"list_meta,omitempty"`
	// Degraded reports that the Grafana Page API failed, so the pages shared
	// in folders are missing.
	Degraded bool       `json:"degraded,omitempty" yaml:"degraded,omitempty"`
	Error    *listError `json:"error,omitempty" yaml:"error,omitempty"`
}

type listError struct {
	Summary     string   `json:"summary"`
	ExitCode    int      `json:"exitCode"`
	Suggestions []string `json:"suggestions,omitempty"`
}

// ListItemsKey keeps list_meta when --json selects item fields.
func (listResult) ListItemsKey() string { return "items" }

func newListCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &listOpts{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List published Grafana Pages.",
		Long:  "List the published pages in the page catalog that you can open, newest first. Use --section mine for your own pages. Draft pages that live only in a conversation are not listed.",
		Args:  cobra.NoArgs,
		Example: `  gcx pages catalog list --section mine
  gcx pages catalog list --search checkout -o json`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return usageError(cmd, err)
			}
			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			result, err := listPages(cmd.Context(), client, opts, os.Args)
			if err != nil {
				return err
			}
			if err := opts.IO.Encode(cmd.OutOrStdout(), result); err != nil {
				return err
			}
			cmdio.EmitListTruncationHint(cmd.ErrOrStderr(), result.ListMeta)
			if result.Error != nil {
				cmdio.Warning(cmd.ErrOrStderr(), "%s.", result.Error.Summary)
				return gcxerrors.NewEmittedError(gcxerrors.ExitPartialFailure, errors.New(result.Error.Summary))
			}
			return nil
		},
	}
	agent.MarkExperimental(cmd)
	opts.setup(cmd.Flags())
	return cmd
}

// pageLister reads the page catalog.
type pageLister interface {
	List(ctx context.Context, opts clientpages.ListOptions) (*clientpages.ListBatch, error)
}

// listPages reads catalog batches up to opts.Limit. A batch the Grafana Page
// API could not complete makes the result partial.
func listPages(ctx context.Context, client pageLister, opts *listOpts, argv []string) (listResult, error) {
	limit := opts.Limit
	if limit == 0 || limit > maxListed {
		limit = maxListed
	}
	result := listResult{Section: opts.Section, Items: []clientpages.Entry{}}
	cursor := ""
	var more bool
	for {
		batch, err := client.List(ctx, clientpages.ListOptions{Section: opts.Section, Search: opts.Search, Limit: min(100, limit-len(result.Items)), Cursor: cursor})
		if err != nil {
			return listResult{}, err
		}
		result.Items = append(result.Items, batch.Pages...)
		result.Degraded = result.Degraded || batch.Degraded
		more = batch.NextCursor != ""
		if !more || len(result.Items) >= limit {
			break
		}
		cursor = batch.NextCursor
	}
	if len(result.Items) > limit {
		result.Items, more = result.Items[:limit], true
	}
	result.ListMeta = cmdio.AttachListMeta(cmdio.PagedListMeta(len(result.Items), opts.Limit, more, maxListed), argv)
	if result.Degraded {
		result.Type, result.SchemaVersion = "gcx.partial_result", "1"
		result.Error = &listError{
			Summary:     "Grafana could not list the pages shared in folders, so they are missing",
			ExitCode:    gcxerrors.ExitPartialFailure,
			Suggestions: []string{"Retry gcx pages catalog list; the other pages are complete"},
		}
	}
	return result, nil
}

func renderList(w io.Writer, value any) error {
	result, ok := value.(listResult)
	if !ok {
		return errors.New("invalid data type for pages list")
	}
	if len(result.Items) == 0 {
		_, err := fmt.Fprintln(w, "No pages found.")
		if err == nil && result.Section == "" {
			_, err = fmt.Fprintln(w, "The default lists the pages in folders you can open; try --section mine for your own pages.")
		}
		return err
	}
	tb := style.NewTable("ID", "TITLE", "CATEGORY", "VERSION", "UPDATED", "URL")
	for _, p := range result.Items {
		tb.Row(p.ID, p.Title, p.Category, strconv.Itoa(p.Version), assistanthttp.FormatTime(p.UpdatedAt), p.URL)
	}
	return tb.Render(w)
}

type getOpts struct {
	IO           cmdio.Options
	Source       bool
	SpeakerNotes bool
}

func (o *getOpts) setup(flags *pflag.FlagSet) {
	bindIO(&o.IO, flags, renderContent)
	flags.BoolVar(&o.Source, "source", false, "Include the page's source text (bindings and src/, without the SDK)")
	flags.BoolVar(&o.SpeakerNotes, "speaker-notes", false, "Include the page's presenter notes, by slide ID")
}

func (o *getOpts) Validate() error { return o.IO.Validate() }

func newGetCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &getOpts{}
	cmd := &cobra.Command{
		Use:   "get PAGE",
		Short: "Get a published Grafana Page and its queries.",
		Long:  "Read a published page by ID or link: its details, its named queries (the bindings it runs as each viewer) and, with --source, its source text and, with --speaker-notes, its presenter notes by slide. To change the page, pull it into a directory instead.",
		Args:  cobra.ExactArgs(1),
		Example: `  gcx pages catalog get checkout-health-0a1b2c3d4e5f
  gcx pages catalog get https://example.grafana.net/a/grafana-assistant-app/pages/checkout-health-0a1b2c3d4e5f --source -o json
  gcx pages catalog get q3-review-0a1b2c3d4e5f --speaker-notes`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return usageError(cmd, err)
			}
			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			content, err := client.Content(cmd.Context(), args[0], clientpages.ContentOptions{Source: opts.Source, SpeakerNotes: opts.SpeakerNotes})
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), content)
		},
	}
	agent.MarkExperimental(cmd)
	opts.setup(cmd.Flags())
	return cmd
}

func renderContent(w io.Writer, value any) error {
	c, ok := value.(*clientpages.Content)
	if !ok {
		return errors.New("invalid data type for page content")
	}
	audience := "folder " + c.Page.FolderUID
	if c.Page.Unlisted {
		audience = "unlisted"
	}
	fmt.Fprintf(w, "%s (version %d, %s, %s)\n%s\n", c.Page.Title, c.Page.Version, c.Page.Category, audience, c.Page.URL)
	if c.Page.LinkExpiresAt != nil {
		fmt.Fprintf(w, "Shared link expires: %s\n", assistanthttp.FormatTime(*c.Page.LinkExpiresAt))
	}
	if c.Page.Description != "" {
		fmt.Fprintf(w, "\n%s\n", c.Page.Description)
	}
	fmt.Fprintf(w, "\nQueries (%d):\n", len(c.Queries))
	for _, q := range c.Queries {
		fmt.Fprintf(w, "  %s: %s (datasource %s)\n", q.Name, q.Title, q.DatasourceUID)
	}
	if len(c.Files) > 0 {
		names := make([]string, 0, len(c.Files))
		for name := range c.Files {
			names = append(names, name)
		}
		slices.Sort(names)
		fmt.Fprintf(w, "\nSource files (%d): %s\n", len(names), strings.Join(names, ", "))
	}
	if len(c.SpeakerNotes) > 0 {
		fmt.Fprintf(w, "\nSpeaker notes (%d slides):\n", len(c.SpeakerNotes))
		writeNotes(w, c.SpeakerNotes)
	}
	return nil
}

type listVersionsOpts struct {
	IO    cmdio.Options
	Limit int
	Page  string
}

func (o *listVersionsOpts) setup(flags *pflag.FlagSet) {
	bindIO(&o.IO, flags, renderVersions)
	flags.IntVar(&o.Limit, "limit", 20, fmt.Sprintf("Maximum number of versions to return (0 for up to %d, the most this command lists)", maxListed))
}

func (o *listVersionsOpts) Validate() error {
	if strings.TrimSpace(o.Page) == "" {
		return errors.New("PAGE must be a published page's ID or link; try gcx pages catalog list-versions checkout-health-0a1b2c3d4e5f")
	}
	if o.Limit < 0 {
		return errors.New("--limit must not be negative")
	}
	return o.IO.Validate()
}

// versionsResult is a page's history, newest first. It is the display value
// of the text codec; JSON and YAML get the gcx.list envelope instead, with the
// page ID in metadata.context.
type versionsResult struct {
	PageID string
	Items  []clientpages.Version
}

func newListVersionsCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &listVersionsOpts{}
	cmd := &cobra.Command{
		Use:   "list-versions PAGE",
		Short: "List a published Grafana Page's versions.",
		Long: `List the versions of a published page by ID or link, newest first: each
publish, republish and restore, with who published it, when, its title then,
and a summary of what changed. A draft's pushes are not versions; only
publishing makes one.

JSON and YAML output is a gcx.list envelope: the versions are under .items,
.metadata reports whether --limit cut the history, and .metadata.context.pageId
is the page's resolved ID.`,
		Args: cobra.ExactArgs(1),
		Example: `  gcx pages catalog list-versions checkout-health-0a1b2c3d4e5f
  gcx pages catalog list-versions checkout-health-0a1b2c3d4e5f --limit 0 -o json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.Page = args[0]
			if err := opts.Validate(); err != nil {
				return usageError(cmd, err)
			}
			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			id, err := client.PageID(cmd.Context(), opts.Page)
			if err != nil {
				return err
			}
			items, result, err := listVersions(cmd.Context(), client, id, opts.Limit)
			if err != nil {
				return err
			}
			return emitVersions(cmd.OutOrStdout(), cmd.ErrOrStderr(), &opts.IO, cmd.Flags(), id, items, result, os.Args)
		},
	}
	agent.MarkExperimental(cmd)
	opts.setup(cmd.Flags())
	return cmd
}

// historyReader reads a page's history.
type historyReader interface {
	History(ctx context.Context, id string, before int) (*clientpages.HistoryBatch, error)
}

// emitVersions writes the versions page and its stderr hint. The page ID is
// request data the command echoes back, so it goes to metadata.context.
func emitVersions(w, errW io.Writer, o *cmdio.Options, flags *pflag.FlagSet, id string, items []clientpages.Version, result cmdio.ListResult, argv []string) error {
	listOpt := cmdio.ListOptions{Argv: argv, Context: map[string]any{"pageId": id}}
	page := cmdio.NewListPage(items, result, flags, listOpt)
	if err := cmdio.EncodeList(o, w, page, versionsResult{PageID: id, Items: page.Items}); err != nil {
		return err
	}
	o.EmitListPageHint(errW, page.Metadata, listOpt)
	return nil
}

// listVersions reads history batches up to limit versions, or up to maxListed
// for 0.
func listVersions(ctx context.Context, client historyReader, id string, limit int) ([]clientpages.Version, cmdio.ListResult, error) {
	requested := limit
	if limit == 0 || limit > maxListed {
		limit = maxListed
	}
	items := []clientpages.Version{}
	before := 0
	var more bool
	for {
		batch, err := client.History(ctx, id, before)
		if err != nil {
			return nil, cmdio.ListResult{}, err
		}
		items = append(items, batch.Versions...)
		more = batch.NextBefore > 0
		if !more || len(items) >= limit {
			break
		}
		// The cursor is the version to read before, so it only goes down.
		if len(batch.Versions) == 0 || (before > 0 && batch.NextBefore >= before) {
			return nil, cmdio.ListResult{}, fmt.Errorf("the server's history of page %s did not advance past version %d; try again later", id, batch.NextBefore)
		}
		before = batch.NextBefore
	}
	if len(items) > limit {
		items, more = items[:limit], true
	}
	return items, cmdio.PagedList(len(items), requested, more, maxListed), nil
}

func renderVersions(w io.Writer, value any) error {
	result, ok := value.(versionsResult)
	if !ok {
		return errors.New("invalid data type for page versions")
	}
	if len(result.Items) == 0 {
		_, err := fmt.Fprintln(w, "No versions found.")
		return err
	}
	tb := style.NewTable("VERSION", "PUBLISHED", "BY", "TITLE", "SUMMARY")
	for _, v := range result.Items {
		summary := v.Summary
		switch {
		case summary == "" && v.SummaryPending:
			summary = "(summary pending)"
		case summary == "":
			summary = "-"
		}
		by := v.PublishedBy
		if by == "" {
			by = "-"
		}
		tb.Row(strconv.Itoa(v.Version), assistanthttp.FormatTime(v.PublishedAt), by, v.Title, summary)
	}
	return tb.Render(w)
}

type createOpts struct {
	IO      cmdio.Options
	Title   string
	Dir     string
	Style   string
	Runtime string
}

func (o *createOpts) setup(flags *pflag.FlagSet) {
	bindIO(&o.IO, flags, renderCreated)
	flags.StringVar(&o.Title, "title", "", "The page's title (required)")
	flags.StringVar(&o.Dir, "dir", "", "Directory to write the page's project into; must be new or empty. Default: a folder named after the title")
	flags.StringVar(&o.Style, "style", "", "A style pack, such as keynote, newsroom or grafana-native; an HTML Page declares it in pages.design.json")
	flags.StringVar(&o.Runtime, "runtime", clientpages.RuntimeReact, "react for a React and TypeScript project the stack builds, or html for an HTML Page: plain HTML, CSS and JavaScript in index.html, saved without a sandbox or a build")
}

func (o *createOpts) Validate() error {
	o.Title = strings.TrimSpace(o.Title)
	if o.Title == "" || len([]rune(o.Title)) > 256 {
		return errors.New("--title is required and must be at most 256 characters; try --title \"Checkout health\"")
	}
	if o.Runtime != clientpages.RuntimeReact && o.Runtime != clientpages.RuntimeHTML {
		return fmt.Errorf("--runtime must be react or html, got %q", o.Runtime)
	}
	if o.Style != "" && !clientpages.IsStylePackID(o.Style) {
		return fmt.Errorf("--style %q is no style pack id; use one such as keynote or newsroom", o.Style)
	}
	return o.IO.Validate()
}

func newCreateCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &createOpts{}
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Start a Grafana Page as a local project.",
		Long: `Start a draft page from the Pages template in a new conversation on the
stack, build the starter, and write its whole project (page.json,
pages.bindings.json, src/, and the Pages SDK with its docs under
packages/pages-sdk/) into a local directory. Edit the files, then push.
When the draft can't start, gcx archives its new conversation.

With --runtime html, the draft is an HTML Page instead: plain HTML, CSS and
JavaScript in index.html and the files it loads, which the stack saves
without a sandbox or a build. gcx writes index.html and page.json, and
with --style pages.design.json, which applies the style pack's fonts,
palettes and element kit; push saves the page in a second.

The draft is private to you until you publish it. No Assistant turn runs.`,
		Args: cobra.NoArgs,
		Example: `  gcx pages drafts create --title "Checkout health"
  gcx pages drafts create --title "Q3 review" --dir ./q3-review --style keynote
  gcx pages drafts create --title "Incident summary" --runtime html
  gcx pages drafts create --title "Launch review" --runtime html --style keynote`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return usageError(cmd, err)
			}
			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			dir := opts.Dir
			if dir == "" {
				dir = clientpages.Slug(opts.Title)
			}
			var draft *clientpages.LocalPage
			if opts.Runtime == clientpages.RuntimeHTML {
				draft, err = client.CreateHTML(cmd.Context(), dir, opts.Title, opts.Style)
				if errors.Is(err, clientpages.ErrNoHTMLPages) {
					return fmt.Errorf("%w. Use --runtime react to create a React page", err)
				}
			} else {
				draft, err = client.Create(cmd.Context(), dir, opts.Title, opts.Style)
			}
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), newCreateResult(draft))
		},
	}
	agent.MarkExperimental(cmd)
	opts.setup(cmd.Flags())
	return cmd
}

// createResult is the draft that create started, in the shared mutation
// shape.
type createResult struct {
	cmdio.SingleMutation
	*clientpages.LocalPage
}

func newCreateResult(draft *clientpages.LocalPage) createResult {
	return createResult{
		SingleMutation: mutation("created", cmdio.MutationTarget{Kind: pageKind, ID: draft.PageID}, true),
		LocalPage:      draft,
	}
}

func renderCreated(w io.Writer, value any) error {
	r, ok := value.(createResult)
	if !ok {
		return errors.New("invalid data type for created page")
	}
	return renderLocalPage(w, r.LocalPage)
}

func renderLocalPage(w io.Writer, value any) error {
	d, ok := value.(*clientpages.LocalPage)
	if !ok {
		return errors.New("invalid data type for local page")
	}
	fmt.Fprintf(w, "%s: %d files in %s\n", d.Title, d.Files, d.Dir)
	if d.ChatID != "" {
		fmt.Fprintf(w, "Draft: %s\n", d.URL)
	}
	if d.Publication != nil {
		fmt.Fprintf(w, "Publishing updates %s (version %d when downloaded).\n", d.PublishedURL, d.Publication.Version)
	}
	if len(d.Omitted) > 0 {
		fmt.Fprintf(w, "Left out %d file(s): %s\n", len(d.Omitted), strings.Join(d.Omitted, ", "))
	}
	if d.TextOnly {
		fmt.Fprintln(w, "Wrote the page's text source only: its stylesheets and the SDK under packages/ stay on the stack, and push keeps them. The whole project needs permission to create pages, on a Grafana Assistant that offers its download.")
	}
	if d.ChatID == "" {
		fmt.Fprintf(w, "\nNo draft yet: the first gcx pages drafts push --dir %s builds one from this page.\n", d.Dir)
		return nil
	}
	fmt.Fprintf(w, "\nRead %s, edit src/App.tsx and pages.bindings.json, then: gcx pages drafts push --dir %s\n", filepath.Join(d.Dir, "packages/pages-sdk/README.md"), d.Dir)
	return nil
}

type pullOpts struct {
	IO    cmdio.Options
	Dir   string
	Force bool
}

func (o *pullOpts) setup(flags *pflag.FlagSet) {
	bindIO(&o.IO, flags, renderLocalPage)
	flags.StringVar(&o.Dir, "dir", "", "Directory to write the project into. With PAGE, it must be new or empty (default: a folder named after the page); without PAGE, the project to refresh (default: .)")
	flags.BoolVar(&o.Force, "force", false, "Without PAGE, discard unpushed local changes")
}

func (o *pullOpts) Validate(hasPage bool) error {
	if hasPage && o.Force {
		return errors.New("--force applies only when refreshing a directory without PAGE")
	}
	return o.IO.Validate()
}

func newPullCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &pullOpts{}
	cmd := &cobra.Command{
		Use:   "pull [PAGE]",
		Short: "Pull a Grafana Page's source, or a draft's, into a local directory.",
		Long: `With PAGE (an ID or link), write a published page's whole project into a
new directory: page.json, pages.bindings.json, src/ with its styles, the SDK
under packages/ and the page's assets. Saved agent guidance stays on the
stack. It only reads. The whole project needs permission to create pages;
without it, or with a service account token, pull writes the page's source
text as a reader sees it and lists what it left out. The first push from the
directory builds a draft from the page, and publishing that draft makes your
changes the page's next version.

With the link of a draft started in Grafana (its conversation's
.../workspace/ID, or the draft's .../pages/new/ID?page=PAGE_ID), write that
draft into a new directory instead, so push and publish continue it. A
conversation with several pages needs ?page= in its link.

Without PAGE, download the directory's page into it again, for changes made
in Grafana, such as by Grafana Assistant: its draft's current version, or the
published version while it has no draft. It downloads from the page's own
stack only, not from copies a push made on other stacks.`,
		Args: cobra.MaximumNArgs(1),
		Example: `  gcx pages drafts pull checkout-health-0a1b2c3d4e5f --dir ./checkout-health
  gcx pages drafts pull https://example.grafana.net/a/grafana-assistant-app/workspace/0a1b2c3d-0000-4000-8000-000000000000 --dir ./checkout-health-draft
  gcx pages drafts pull --dir ./checkout-health`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(len(args) == 1); err != nil {
				return usageError(cmd, err)
			}
			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			var local *clientpages.LocalPage
			if len(args) == 0 {
				local, err = refresh(cmd, client, opts)
			} else {
				local, err = client.Pull(cmd.Context(), opts.Dir, args[0])
			}
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), local)
		},
	}
	agent.MarkExperimental(cmd)
	opts.setup(cmd.Flags())
	return cmd
}

func refresh(cmd *cobra.Command, client *clientpages.Client, opts *pullOpts) (*clientpages.LocalPage, error) {
	dir := opts.Dir
	if dir == "" {
		dir = "."
	}
	link, err := clientpages.ReadLink(dir)
	if err != nil {
		return nil, err
	}
	return client.Refresh(cmd.Context(), dir, link, opts.Force)
}

type dirOpts struct {
	IO  cmdio.Options
	Dir string
}

func (o *dirOpts) setup(flags *pflag.FlagSet, render func(io.Writer, any) error) {
	bindIO(&o.IO, flags, render)
	flags.StringVar(&o.Dir, "dir", ".", "The page's project directory")
}

func (o *dirOpts) Validate() error { return o.IO.Validate() }

func newPushCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &dirOpts{}
	cmd := &cobra.Command{
		Use:   "push",
		Short: "Build a Grafana Page from its local project.",
		Long: `Write the files that changed in a page's project directory into its
sandbox on the stack, which type-checks and builds the page. The first push
from a pulled directory builds a draft from its page; when the copy fails,
gcx archives the draft's new conversation. A build that
compiles becomes the draft's version, which Grafana shows and snapshot
captures; a failed build returns the compiler's errors and keeps the
previous version.

Push changes only your draft. Publish shares it.

With the --context of another stack, the first push copies the page there:
it makes a draft on that stack and writes the directory's files into it.
Later pushes with that context keep the copy in step with the directory, and
publish with that context publishes it on that stack. A copy keeps its
stack's SDK and agent guidance. Datasource UIDs are copied as they are, so
check that each UID in pages.bindings.json names the intended datasource on
that stack.

gcx writes UTF-8 text files and PNG, JPEG, GIF, WebP and AVIF images of at
most 1400 KiB. Other binary files can't be pushed.`,
		Args: cobra.NoArgs,
		Example: `  gcx pages drafts push --dir ./checkout-health
  gcx pages drafts push -o json
  gcx pages drafts push --dir ./checkout-health --context staging`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return usageError(cmd, err)
			}
			link, err := clientpages.ReadLink(opts.Dir)
			if err != nil {
				return err
			}
			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			pushed, err := client.Push(cmd.Context(), opts.Dir, link)
			if err != nil {
				return err
			}
			if pushed.Status == clientpages.StatusFailed {
				return gcxerrors.DetailedError{
					Summary: "The page did not build",
					Details: pushed.Errors,
					Suggestions: []string{
						"Fix the files and lines the errors name, then run gcx pages drafts push --dir " + opts.Dir + " again; only the changed files are sent",
						"The draft keeps showing its previous version until a build compiles",
					},
				}
			}
			// The page this push built: the directory's own, or its copy on
			// this context's stack, which the push may just have made.
			target, err := client.Stack(link)
			if err != nil {
				return err
			}
			result := newPushResult(pushed, target.PageID, opts.Dir)
			result.context = config.ContextNameFromCtx(cmd.Context())
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	agent.MarkExperimental(cmd)
	opts.setup(cmd.Flags(), renderPush)
	return cmd
}

// pushResult is a push in the shared mutation shape: its action is the
// push's status.
type pushResult struct {
	cmdio.SingleMutation

	*clientpages.PushResult

	dir string
	// context is the --context the push ran with, if any, which a command
	// it suggests needs too.
	context string
}

func newPushResult(pushed *clientpages.PushResult, pageID, dir string) pushResult {
	return pushResult{
		dir:            dir,
		SingleMutation: mutation(pushed.Status, cmdio.MutationTarget{Kind: pageKind, ID: pageID}, pushed.Status != clientpages.StatusUnchanged),
		PushResult:     pushed,
	}
}

func renderPush(w io.Writer, value any) error {
	r, ok := value.(pushResult)
	if !ok {
		return errors.New("invalid data type for push result")
	}
	switch {
	case r.Copied:
		args := []string{"gcx", "pages", "drafts", "speaker-notes", "update", "--dir", r.dir, "--from-context", "SOURCE_CONTEXT"}
		if r.context != "" {
			args = append(args, "--context", r.context)
		}
		fmt.Fprintf(w, "Copied the page to this stack as a new draft; publishing it makes a page here. Its speaker notes stay on the other stack: copy them with %s, naming that stack's context as SOURCE_CONTEXT.\n", cmdio.ShellCommand(args))
	case r.DraftCreated:
		fmt.Fprintf(w, "Started a draft from the published page; publishing it makes these changes the page's next version.\n")
	}
	if r.NoDraft {
		fmt.Fprintf(w, "Nothing to push: the directory matches the published page, so there is no draft to publish. Change a file, then push.\n")
		if len(r.Ignored) > 0 {
			fmt.Fprintf(w, "Not saved with the page (outside its saved paths): %s\n", strings.Join(r.Ignored, ", "))
		}
		fmt.Fprintf(w, "Published page: %s\n", r.URL)
		return nil
	}
	switch r.Status {
	case clientpages.StatusUnchanged:
		fmt.Fprintf(w, "Nothing to build: no files changed since the last push.\n")
	case clientpages.StatusSaved:
		fmt.Fprintf(w, "Saved: %d file(s) written, %d deleted. None of them changes the page's build, so its version stays.\n", len(r.Written), len(r.Deleted))
	default:
		fmt.Fprintf(w, "Built: %d file(s) written, %d deleted.\n", len(r.Written), len(r.Deleted))
	}
	if len(r.Ignored) > 0 {
		fmt.Fprintf(w, "Not saved with the page (outside its saved paths): %s\n", strings.Join(r.Ignored, ", "))
	}
	writeNotesHint(w, r.dir, r.Ignored)
	if len(r.DesignNotes) > 0 {
		fmt.Fprintf(w, "Design notes on the CSS this push wrote; fix them, push again and check a snapshot:\n")
		for _, note := range r.DesignNotes {
			fmt.Fprintf(w, "- %s\n", note)
		}
	}
	fmt.Fprintf(w, "Draft: %s\n", r.URL)
	return nil
}

// writeNotesHint points from a speaker-notes file that push ignored to the
// command that does send presenter notes.
func writeNotesHint(w io.Writer, dir string, ignored []string) {
	for _, name := range ignored {
		if base := path.Base(name); strings.Contains(base, "speaker-notes") && strings.HasSuffix(base, ".json") {
			command := cmdio.ShellCommand([]string{"gcx", "pages", "drafts", "speaker-notes", "update", "--dir", dir, "--file", path.Join(filepath.ToSlash(dir), name)})
			fmt.Fprintf(w, "Presenter notes aren't pushed; run %s\n", command)
			return
		}
	}
}

type snapshotOpts struct {
	dirOpts

	OutputDir string
	Name      string
	Width     int
	Theme     string
	Clicks    []string
	ScrollTo  string
}

type snapshotReceipt struct {
	File string `json:"file"`
	// URL is the draft the image shows.
	URL       string `json:"url"`
	ReleaseID string `json:"releaseId"`
	Candidate bool   `json:"candidate"`
	Failed    bool   `json:"failed"`
}

func (o *snapshotOpts) setup(flags *pflag.FlagSet) {
	o.dirOpts.setup(flags, renderSnapshot)
	flags.StringVar(&o.OutputDir, "output-dir", ".", "Directory to write the image into")
	flags.StringVar(&o.Name, "name", "", "File name of the image, without its extension, so captures of different views don't replace each other. Default: the page's directory name")
	flags.IntVar(&o.Width, "width", 1200, "Page width in CSS pixels, 320 to 2400")
	flags.StringVar(&o.Theme, "theme", "", "light or dark. Default: the renderer's default (dark)")
	flags.StringArrayVar(&o.Clicks, "click", nil, "CSS selector to click before the capture, such as a tab; repeat for several, in order. The capture is then the 1080-pixel viewport at that point")
	flags.StringVar(&o.ScrollTo, "scroll-to", "", "CSS selector to scroll to before the capture, to see a section below the first 2,400 pixels. The capture is then the 1080-pixel viewport there")
}

func (o *snapshotOpts) Validate() error {
	if o.Width < 320 || o.Width > 2400 {
		return errors.New("--width must be between 320 and 2400")
	}
	if o.Theme != "" && o.Theme != "light" && o.Theme != "dark" {
		return errors.New("--theme must be light or dark")
	}
	if len(o.Clicks) > 16 {
		return errors.New("--click can be repeated at most 16 times")
	}
	for _, selector := range append(slices.Clone(o.Clicks), o.ScrollTo) {
		if len(selector) > maxSelectorLength {
			return fmt.Errorf("a --click or --scroll-to selector can have at most %d characters", maxSelectorLength)
		}
	}
	if o.Name != "" && (o.Name != filepath.Base(o.Name) || o.Name == "." || o.Name == ".." || strings.ContainsAny(o.Name, `/\`)) {
		return errors.New("--name must be a file name without a directory; use --output-dir for the directory")
	}
	return o.dirOpts.Validate()
}

// maxSelectorLength is the Assistant's limit on a capture's selectors.
const maxSelectorLength = 300

func newSnapshotCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &snapshotOpts{}
	cmd := &cobra.Command{
		Use:   "snapshot",
		Short: "Render a Grafana Page's latest build as an image.",
		Long: `Render the draft's latest build on the stack's server, with live data, and
write the image (PNG or JPEG, at most 1568 pixels on its longer side) into
--output-dir. A capture covers the first 2,400 pixels of the page; with
--click or --scroll-to it covers the 1080-pixel viewport after them instead,
which is how to see a section further down. Look at the image after each
meaningful push: a build that compiles can still render wrongly. A page that
failed to render shows why in the image and fails the command. A capture the
stack can't make, such as of a failed build or a page whose code keeps the
browser busy, fails with the stack's reason.`,
		Args: cobra.NoArgs,
		Example: `  gcx pages drafts snapshot --dir ./checkout-health
  gcx pages drafts snapshot --dir ./checkout-health --theme light --width 800
  gcx pages drafts snapshot --dir ./q3-review --click '[aria-label="Next slide"]' --name slide-2
  gcx pages drafts snapshot --dir ./checkout-health --scroll-to '#errors' --name errors`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return usageError(cmd, err)
			}
			link, err := clientpages.ReadLink(opts.Dir)
			if err != nil {
				return err
			}
			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			target, err := client.Stack(link)
			if err != nil {
				return err
			}
			shot, data, ext, err := client.Snapshot(cmd.Context(), link, clientpages.ScreenshotOptions{Width: opts.Width, ColorMode: opts.Theme, Clicks: opts.Clicks, ScrollTo: opts.ScrollTo})
			if err != nil {
				return snapshotFailure(err)
			}
			if err := os.MkdirAll(opts.OutputDir, 0o755); err != nil {
				return fmt.Errorf("create output directory: %w", err)
			}
			name := opts.Name
			if name == "" {
				name = clientpages.Slug(target.Project)
			}
			file := filepath.Join(opts.OutputDir, name+"."+ext)
			if err := os.WriteFile(file, data, 0o600); err != nil {
				return err
			}
			receipt := snapshotReceipt{File: file, URL: client.DraftURL(target.ChatID, target.PageID), ReleaseID: shot.ReleaseID, Candidate: shot.Candidate, Failed: shot.Failed}
			if shot.Failed {
				return gcxerrors.DetailedError{
					Summary:     "The page failed to render",
					Details:     "The image shows the reason: " + file,
					Suggestions: []string{"Read the image, fix the cause, push and snapshot again"},
				}
			}
			return opts.IO.Encode(cmd.OutOrStdout(), receipt)
		},
	}
	agent.MarkExperimental(cmd)
	opts.setup(cmd.Flags())
	return cmd
}

// snapshotFailure leads with the stack's own reason when it refuses or can't
// make a capture: its message says what to fix, while the raw response
// would print as a generic API error.
func snapshotFailure(err error) error {
	var status *gcxerrors.HTTPStatusError
	if !errors.As(err, &status) || (status.Status != http.StatusBadRequest && status.Status != http.StatusConflict) {
		return err
	}
	var body struct {
		Message string `json:"message"`
		TraceID string `json:"traceId"`
	}
	if json.Unmarshal([]byte(status.ServerMessage), &body) != nil || body.Message == "" {
		return err
	}
	// Written for the Assistant, which can open a page in its canvas.
	message := strings.TrimSpace(strings.TrimSuffix(body.Message, " Opening the canvas is not required."))
	metadata := fmt.Sprintf("HTTP %d", status.Status)
	if traceID := cmp.Or(body.TraceID, status.TraceID); traceID != "" {
		metadata += ", trace ID " + traceID
	}
	// No parent: it would print the raw response again.
	failure := gcxerrors.DetailedError{Summary: "The page could not be captured", Details: message + " (" + metadata + ")"}
	switch {
	case strings.HasPrefix(message, "The latest page build failed"):
		failure.Summary = "The draft's latest build failed"
		failure.Suggestions = []string{"Fix the errors the message names, push, then snapshot again"}
	case strings.Contains(message, "no built version"):
		failure.Summary = "The draft has no build yet"
		failure.Suggestions = []string{"Push the page, then snapshot it"}
	case strings.Contains(message, "changed during capture"):
		failure.Summary = "The page changed during the capture"
		failure.Suggestions = []string{"Snapshot again"}
	case strings.Contains(message, "the renderer stopped"):
		failure.Suggestions = []string{
			"Stop loops that keep changing the page, such as a MutationObserver or a requestAnimationFrame loop, once it has drawn; push and snapshot again",
			"If this build captured before, snapshot again once",
		}
	case strings.HasPrefix(message, "Server page capture failed"):
		failure.Suggestions = []string{"Check the page's startup, its queries and the --click and --scroll-to selectors; push and snapshot again"}
	}
	return failure
}

func renderSnapshot(w io.Writer, value any) error {
	r, ok := value.(snapshotReceipt)
	if !ok {
		return errors.New("invalid data type for snapshot receipt")
	}
	_, err := fmt.Fprintf(w, "Wrote %s\nDraft: %s\n", r.File, r.URL)
	return err
}

type previewOpts struct {
	dirOpts

	Port  int
	Theme string
}

func (o *previewOpts) setup(flags *pflag.FlagSet) {
	o.dirOpts.setup(flags, renderPreview)
	flags.IntVar(&o.Port, "port", 0, "Port on 127.0.0.1 to serve the preview on. Default: a free one")
	flags.StringVar(&o.Theme, "theme", "dark", "light or dark")
}

func (o *previewOpts) Validate() error {
	if o.Port < 0 || o.Port > 65535 {
		return errors.New("--port must be between 0 and 65535")
	}
	if o.Theme != "light" && o.Theme != "dark" {
		return errors.New("--theme must be light or dark")
	}
	return o.dirOpts.Validate()
}

type previewReceipt struct {
	URL       string `json:"url"`
	ReleaseID string `json:"releaseId"`
	// Draft is the draft in Grafana, which shows the page with data.
	Draft string `json:"draft"`
}

func newPreviewCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &previewOpts{}
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Serve the latest build of a Grafana Page to a local browser.",
		Long: `Download the draft's latest build and serve it on 127.0.0.1 until you stop
the command, so you can open the page in any browser, click through it and
use its developer tools, or drive it with a browser automation tool. The page
runs in a sandboxed frame, as in Grafana.

The preview has no Grafana: queries, native panels and Grafana actions fail
with a message saying so, and nothing is sent to the stack after the build is
downloaded. The command prints what the page reports, such as when it is
ready, its errors and the queries it asked for. Use snapshot to see the page
with live data. After a push, run serve again to see the new build.`,
		Args: cobra.NoArgs,
		Example: `  gcx pages drafts serve --dir ./checkout-health
  gcx pages drafts serve --dir ./checkout-health --port 8123 --theme light`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return usageError(cmd, err)
			}
			link, err := clientpages.ReadLink(opts.Dir)
			if err != nil {
				return err
			}
			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			target, err := client.Draft(link)
			if err != nil {
				return err
			}
			if target.ReleaseID == "" {
				return errors.New("the draft has no build yet; push it first")
			}
			if target.PendingCandidate != "" {
				// The draft's version is the build before it; serve only the latest.
				return fmt.Errorf("the last push built a version that isn't the draft's version yet; run gcx pages drafts push --dir %s to finish it, then serve", opts.Dir)
			}
			bundle, err := client.Bundle(cmd.Context(), target.ChatID, target.PageID, target.ReleaseID)
			if err != nil {
				return err
			}
			var mu sync.Mutex
			out := cmd.ErrOrStderr()
			handler, err := clientpages.NewPreview(bundle, clientpages.PreviewOptions{
				Title: target.Title, ReleaseID: target.ReleaseID, ColorMode: opts.Theme,
				Events: func(event clientpages.PreviewEvent) {
					mu.Lock()
					defer mu.Unlock()
					fmt.Fprintln(out, previewEventLine(event))
				},
			})
			if err != nil {
				return err
			}
			listener, err := (&net.ListenConfig{}).Listen(cmd.Context(), "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(opts.Port)))
			if err != nil {
				return fmt.Errorf("serve the preview: %w", err)
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
			served := make(chan error, 1)
			go func() { served <- server.Serve(listener) }()
			receipt := previewReceipt{URL: "http://" + listener.Addr().String() + "/", ReleaseID: target.ReleaseID, Draft: client.DraftURL(target.ChatID, target.PageID)}
			if err := opts.IO.Encode(cmd.OutOrStdout(), receipt); err != nil {
				_ = server.Close()
				return err
			}
			select {
			case <-ctx.Done():
			case err := <-served:
				return fmt.Errorf("serve the preview: %w", err)
			}
			shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			return server.Shutdown(shutdown)
		},
	}
	agent.MarkExperimental(cmd)
	opts.setup(cmd.Flags())
	return cmd
}

// previewEventLine is how the terminal shows what a previewed page reported.
func previewEventLine(event clientpages.PreviewEvent) string {
	switch event.Kind {
	case "ready":
		return "page: ready"
	case "error":
		return "page error: " + event.Message
	case "query":
		return "page: query " + event.Message + " needs Grafana; snapshot the draft to see its data"
	case "unavailable":
		return "page: " + event.Message + " needs Grafana"
	case "link":
		return "page: link to " + event.Message
	}
	return "page: " + event.Kind + " " + event.Message
}

func renderPreview(w io.Writer, value any) error {
	r, ok := value.(previewReceipt)
	if !ok {
		return errors.New("invalid data type for preview receipt")
	}
	_, err := fmt.Fprintf(w, "Previewing build %s at %s\nThe page has no live data here; the draft in Grafana: %s\nPress Ctrl-C to stop.\n", r.ReleaseID, r.URL, r.Draft)
	return err
}

type publishOpts struct {
	dirOpts

	Title       string
	Description string
	Category    string
	Tags        []string
	Folder      string
	Unlisted    bool
	LinkSharing bool
}

func (o *publishOpts) setup(flags *pflag.FlagSet) {
	o.dirOpts.setup(flags, renderPublished)
	flags.StringVar(&o.Title, "title", "", "Title in the catalog. Default: the page's title, or the publication's")
	flags.StringVar(&o.Description, "description", "", "What the page shows, at most 2000 characters")
	flags.StringVar(&o.Category, "category", "", "One of "+strings.Join(clientpages.Categories, ", ")+". Default for a new page: other")
	flags.StringSliceVar(&o.Tags, "tag", nil, "Tag the page; repeat or separate with commas, at most 12")
	flags.StringVar(&o.Folder, "folder", "", "First publish only: the folder UID that shares the page with everyone who can view the folder")
	flags.BoolVar(&o.Unlisted, "unlisted", false, "First publish only: share with no folder; only you, and with --link-sharing anyone with the link, can open it")
	flags.BoolVar(&o.LinkSharing, "link-sharing", false, "With --unlisted: anyone in the organization who has the link can open the page")
}

func (o *publishOpts) Validate() error {
	if o.Category != "" && !slices.Contains(clientpages.Categories, o.Category) {
		return fmt.Errorf("--category must be one of %s", strings.Join(clientpages.Categories, ", "))
	}
	if len([]rune(o.Description)) > 2000 {
		return errors.New("--description must be at most 2000 characters")
	}
	if len(o.Tags) > 12 {
		return errors.New("--tag can name at most 12 tags")
	}
	if o.Folder != "" && o.Unlisted {
		return errors.New("--folder and --unlisted are mutually exclusive")
	}
	if o.LinkSharing && !o.Unlisted {
		return errors.New("--link-sharing requires --unlisted")
	}
	return o.dirOpts.Validate()
}

// publication is what to publish: for a new page, its details and audience
// from the flags; for a published page, only the details the flags change.
func (o *publishOpts) publication(link *clientpages.Link) (clientpages.Metadata, *clientpages.Sharing, error) {
	meta := clientpages.Metadata{Title: o.Title, Description: o.Description, Category: o.Category, Tags: o.Tags}
	if link.Publication != nil {
		if o.Folder != "" || o.Unlisted || o.LinkSharing {
			return meta, nil, errors.New("this page is already published; change its folder or sharing in Grafana, then publish without --folder, --unlisted or --link-sharing")
		}
		return meta, nil, nil
	}
	if o.Folder == "" && !o.Unlisted {
		return meta, nil, errors.New("a new page needs --folder FOLDER_UID, or --unlisted (with --link-sharing to share its link)")
	}
	if meta.Title == "" {
		meta.Title = link.Title
	}
	if meta.Category == "" {
		meta.Category = "other"
	}
	meta.FolderUID, meta.Unlisted = o.Folder, o.Unlisted
	if !o.Unlisted {
		return meta, nil, nil
	}
	return meta, &clientpages.Sharing{Users: []clientpages.Share{}, LinkSharing: o.LinkSharing}, nil
}

func newPublishCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &publishOpts{}
	cmd := &cobra.Command{
		Use:   "publish",
		Short: "Publish a Grafana Page's draft to the page catalog.",
		Long: `Publish the draft's current version, the last push that built. A page
pulled from the catalog, or published before, becomes that publication's
next version, keeping its folder and sharing; earlier versions stay in its
history. A new page needs --folder, or --unlisted.

Publishing shares the page with other people. Publish only when the user
asked for that. It needs a user identity (gcx login), not a service account.`,
		Args: cobra.NoArgs,
		Example: `  gcx pages drafts publish --dir ./checkout-health --folder ops-reports --category report
  gcx pages drafts publish --dir ./q3-review --unlisted --link-sharing
  gcx pages drafts publish --dir ./checkout-health`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return usageError(cmd, err)
			}
			link, err := clientpages.ReadLink(opts.Dir)
			if err != nil {
				return err
			}
			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			// The draft to publish: the directory's own, or its copy on this
			// context's stack, which publishes as that stack's page.
			target, err := client.Stack(link)
			if err != nil {
				return err
			}
			diff, err := clientpages.Changes(opts.Dir, target)
			if err != nil {
				return err
			}
			if !diff.Empty() {
				cmdio.Warning(cmd.ErrOrStderr(), "%d local change(s) are not pushed; publishing the last version that built. Run gcx pages drafts push first to include them.", len(diff.Changed)+len(diff.Deleted))
			}
			meta, sharing, err := opts.publication(target)
			if err != nil {
				return usageError(cmd, err)
			}
			entry, err := client.PublishDraft(cmd.Context(), opts.Dir, link, meta, sharing)
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), newPublishResult(entry))
		},
	}
	agent.MarkExperimental(cmd)
	opts.setup(cmd.Flags())
	return cmd
}

// publishResult is the published page in the shared mutation shape; its
// target is the Page object the publication is.
type publishResult struct {
	cmdio.SingleMutation
	*clientpages.Entry
}

func newPublishResult(entry *clientpages.Entry) publishResult {
	return publishResult{
		SingleMutation: mutation("published", cmdio.MutationTarget{Kind: pageKind, Name: entry.ID}, true),
		Entry:          entry,
	}
}

func renderPublished(w io.Writer, value any) error {
	e, ok := value.(publishResult)
	if !ok {
		return errors.New("invalid data type for published page")
	}
	_, err := fmt.Fprintf(w, "Published %s as version %d.\n%s\n", e.Title, e.Version, e.URL)
	return err
}
