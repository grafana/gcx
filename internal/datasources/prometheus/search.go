package prometheus

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/config"
	dsquery "github.com/grafana/gcx/internal/datasources/query"
	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/query/prometheus"
	"github.com/grafana/gcx/internal/queryerror"
	"github.com/grafana/gcx/internal/style"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// searchAPINotes documents the behavior that the metric-name, label-name and
// label-value search commands share.
const searchAPINotes = `Without --from/--to or --since, gcx searches the last hour. Use --since, for
example --since 7d, to look further back.

` + searchExpressionNotes + `

` + searchPagingNotes + `

This API is experimental and disabled by default on both self-hosted
Prometheus (requires --enable-feature=search-api) and self-hosted Mimir
(requires -querier.experimental-search-api-enabled).`

const searchExpressionNotes = `EXPR is a search expression: terms combined with AND, OR, NOT and
parentheses, for example 'http AND NOT bucket'. Quote the whole EXPR in the
shell. In EXPR, put double quotes around a term that holds a space, a
parenthesis or an operator word. Each term after NOT excludes only the values
that contain it.

Older Prometheus and Mimir releases do not support EXPR. These servers ignore
EXPR. When the server reports this, gcx fails and does not show the unfiltered
results. Some of these releases do not report it: with --sort-by=alpha, gcx
then shows unfiltered results. For these servers, use --search-deprecated
instead. Each --search-deprecated value is a literal term, and repeated values
combine as OR.`

const searchPagingNotes = `When a page has more results and the server gives a cursor, gcx saves the
cursor and shows the command for the next page. --next gets the next page of
the most recent search in this context, datasource and command. A search with
no more results deletes the saved cursor, so --next then fails. The
saved cursor holds the search terms and filters, so --next takes no search
flags, such as --match, --since or --limit. Label value search still needs
LABEL. Server releases without cursor pagination give no cursor: use a larger
--limit.

In agent mode, a new search does not save or delete the saved cursor. --next
can then get a page of an older search that ran outside agent mode. In agent
mode, run the command that each page gives for the next page.

When the stream of a page after the first is cut short, the JSON and YAML
output give retry and no list_meta.continue. retry is the command that
requests the page again, and its results replace the results of the page.`

// searchOpts holds the flags of the search subcommands.
type searchOpts struct {
	dsquery.TimeRangeOpts

	IO         cmdio.Options
	Datasource string
	Match      []string

	// Metric is a short-cut to setting a matcher to expressly filter to a specific
	// metric name. When used, it adds a {__name__="<metric>"} match entry.
	// This is available on the label-names and label-values search commands.
	Metric string

	// MetricRegex is similar to Metric but is handled as a raw regex.
	// When used, it adds a {__name__=~"<metric_regex>"} match entry.
	// Note that Metric and MetricRegex are mutually exclusive.
	MetricRegex string

	CaseSensitive   bool
	Algorithm       string
	Threshold       int
	SortBy          string
	SortDir         string
	Limit           int
	IncludeScore    bool
	IncludeMetadata bool

	Cursor string
	Next   bool

	// Terms are the --search-deprecated values. gcx sends them as search[]
	// and as an OR expression in search, so they work on server releases
	// from before and after the rename. The flag has no deprecation notice,
	// because released servers that do not know search still need it.
	Terms []string

	// listHint is added to the error for a missing EXPR. It names the
	// command that lists the same values without the search API.
	listHint string

	// flags is kept so validation can tell an explicit --limit 0 from the
	// unset default, cursorMode an explicit empty --cursor from no --cursor,
	// and searchArgs whether --search-deprecated was given.
	flags *pflag.FlagSet
}

// searchFlagAliases pairs each search flag with its deprecated alias.
var searchFlagAliases = [][2]string{{"algorithm", "fuzz-alg"}, {"threshold", "fuzz-threshold"}} //nolint:gochecknoglobals // constant-like lookup table

func (opts *searchOpts) setup(cmd *cobra.Command, withMetric bool) {
	flags := cmd.Flags()
	opts.flags = flags
	flags.StringVarP(&opts.Datasource, "datasource", "d", "", "Datasource UID (required unless datasources.prometheus is configured)")
	flags.BoolVar(&opts.CaseSensitive, "case-sensitive", false, "Case-sensitive search expression matching (case-insensitive by default)")
	flags.IntVar(&opts.Limit, "limit", 0, "Maximum results to return; must be 1 or more. Without --limit the server default applies, and the server rejects a value above its configured maximum")
	flags.StringVar(&opts.Cursor, "cursor", "", "Get the next page of a search: give the cursor from the continue command of the previous page. The cursor holds the search terms and filters")
	flags.BoolVar(&opts.Next, "next", false, "Get the next page of the most recent search in this context, datasource and command (and LABEL, for label values). It fails when that search had no more results")
	// Operators use --next. --cursor stays for agents, which can run
	// searches in parallel that would overwrite one saved cursor, and for a
	// state directory that cannot be written. The continue command in the
	// output gives it with the token.
	_ = flags.MarkHidden("cursor")
	opts.SetupTimeFlags(flags)

	flags.StringArrayVar(&opts.Terms, "search-deprecated", nil, "Literal search term to use instead of EXPR, for older server releases that ignore EXPR; repeatable, and repeated terms combine as OR")
	flags.StringArrayVar(&opts.Match, "match", nil, "PromQL series selector(s) restricting candidates; repeatable (repeated selectors combine as a union, per the Prometheus match[] API)")
	if withMetric {
		flags.StringVar(&opts.Metric, "metric", "", "Only results from series of this metric name; mutually exclusive with --metric-regex")
		flags.StringVar(&opts.MetricRegex, "metric-regex", "", `Only results from series whose metric name matches this regex. Used exactly as given. To match all metric names which contain "kube" use ".*kube.*". Mutually exclusive with --metric.`)
	}
	flags.StringVar(&opts.Algorithm, "algorithm", "jarowinkler", "Match algorithm: jarowinkler, subsequence, substring or substring_left. Older server releases reject substring and substring_left")
	flags.IntVar(&opts.Threshold, "threshold", 70, "Minimum fuzzy match score as a percentage, 0-100; scores are reported from 0 to 1. With jarowinkler the threshold applies only to fuzzy matches: substring matches are always kept, and 0 turns fuzzy matching off")
	flags.StringVar(&opts.Algorithm, "fuzz-alg", "jarowinkler", "Deprecated alias of --algorithm")
	flags.IntVar(&opts.Threshold, "fuzz-threshold", 70, "Deprecated alias of --threshold")
	// MarkDeprecated is not used: Cobra writes its notice to the command
	// output, which the gcx root sets to stdout, so it breaks -o json.
	// warnDeprecatedAliases writes the notice to stderr.
	_ = flags.MarkHidden("fuzz-alg")
	_ = flags.MarkHidden("fuzz-threshold")
	flags.StringVar(&opts.SortBy, "sort-by", "score", "Sort by: score (requires EXPR or --search-deprecated) or alpha")
	flags.StringVar(&opts.SortDir, "sort-dir", "", "Sort direction for --sort-by alpha: asc (default) or dsc")
	flags.BoolVar(&opts.IncludeScore, "include-score", false, "Include each result's relevance score (0 to 1; higher is a closer match)")
}

// searchDefiningFlags are the flags whose values a cursor holds. Servers
// reject a cursor request that sends any of them.
var searchDefiningFlags = []string{ //nolint:gochecknoglobals // constant-like lookup table
	"match", "metric", "metric-regex", "from", "to", "since",
	"case-sensitive", "algorithm", "threshold", "fuzz-alg", "fuzz-threshold",
	"sort-by", "sort-dir", "limit", "search-deprecated",
}

// cursorMode reports whether the command continues a search with --cursor
// or --next. It reads Changed so that an explicit empty --cursor is
// rejected by validateCursorMode instead of starting a new search.
func (opts *searchOpts) cursorMode() bool {
	return opts.Next || (opts.flags != nil && opts.flags.Changed("cursor"))
}

func (opts *searchOpts) validateCursorMode(cmd *cobra.Command) error {
	// Cobra's MarkFlagsMutuallyExclusive error is not a usage error, so it
	// would exit 1. This check runs first, so that an empty --cursor with
	// --next names the conflict.
	if opts.Next && cmd.Flags().Changed("cursor") {
		return errors.New("--cursor cannot be used with --next: pass one of them")
	}
	if err := rejectExplicitlyEmptyFlags(cmd, "cursor"); err != nil {
		return err
	}
	for _, name := range searchDefiningFlags {
		if cmd.Flags().Changed(name) {
			return fmt.Errorf("--%s cannot be used with --cursor or --next: the cursor holds the search terms and filters of the first page", name)
		}
	}
	return nil
}

// searchArgs returns the positional argument rule for a search command.
// fixedArgs is the number of arguments before EXPR: 1 for LABEL, else 0.
// required is true when the command needs EXPR or --search-deprecated.
func (opts *searchOpts) searchArgs(fixedArgs int, required bool) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := cobra.MinimumNArgs(fixedArgs)(cmd, args); err != nil {
			return err
		}
		withTerms := opts.flags != nil && opts.flags.Changed("search-deprecated")
		switch exprs := len(args) - fixedArgs; {
		case exprs > 1:
			return fmt.Errorf("accepts at most one EXPR, received %d: quote the whole expression, for example 'http OR grpc'", exprs)
		case exprs == 1 && opts.cursorMode():
			return errors.New("EXPR cannot be used with --cursor or --next: the cursor holds the search of the first page")
		case exprs == 1 && withTerms:
			return errors.New("EXPR cannot be used with --search-deprecated: pass one of them")
		case exprs == 0 && required && !withTerms && !opts.cursorMode():
			if opts.listHint != "" {
				return errors.New("requires EXPR or --search-deprecated; " + opts.listHint)
			}
			return errors.New("requires EXPR or --search-deprecated")
		}
		return nil
	}
}

// warnDeprecatedAliases writes a notice to w for each deprecated alias given.
func (opts *searchOpts) warnDeprecatedAliases(w io.Writer) {
	for _, names := range searchFlagAliases {
		if opts.flags != nil && opts.flags.Changed(names[1]) {
			cmdio.EmitWarn(w, fmt.Sprintf("--%s is deprecated: use --%s instead", names[1], names[0]))
		}
	}
}

// searchExpressionArg returns EXPR, the positional argument after the
// fixedArgs arguments, or "" when there is none. It rejects an EXPR that is
// empty or blank: an empty value would send no search, and the server
// rejects a blank one.
func searchExpressionArg(args []string, fixedArgs int) (string, error) {
	if len(args) <= fixedArgs {
		return "", nil
	}
	expr := args[fixedArgs]
	if strings.TrimSpace(expr) == "" {
		return "", fmt.Errorf("invalid EXPR %q: value is empty or blank (unset shell variable?)", expr)
	}
	return expr, nil
}

func (opts *searchOpts) Validate() error {
	if err := opts.IO.Validate(); err != nil {
		return err
	}
	// Each alias writes the same field as its new name, so the value given
	// last would win without an error. Cobra's MarkFlagsMutuallyExclusive
	// error is not a usage error, so it would exit 1. This check runs before
	// the value checks, which would name the wrong flag for the alias value.
	for _, names := range searchFlagAliases {
		if opts.flags != nil && opts.flags.Changed(names[0]) && opts.flags.Changed(names[1]) {
			return fmt.Errorf("--%s cannot be used with --%s, its deprecated alias: pass --%s only", names[0], names[1], names[0])
		}
	}
	switch opts.SortDir {
	case "", "asc", "dsc":
	default:
		return fmt.Errorf(`invalid --sort-dir %q: must be "asc" or "dsc"`, opts.SortDir)
	}
	if opts.Limit < 0 || (opts.Limit == 0 && opts.flags != nil && opts.flags.Changed("limit")) {
		return fmt.Errorf("invalid --limit %d: must be 1 or more; omit --limit to use the server default", opts.Limit)
	}

	switch opts.SortBy {
	case "score", "alpha":
	default:
		return fmt.Errorf(`invalid --sort-by %q: must be "score" or "alpha"`, opts.SortBy)
	}
	// The --sort-dir/--sort-by=score incompatibility is checked in toOptions,
	// not here: toOptions may downgrade SortBy to "alpha" when no term is
	// given, and that resolved value — not the raw flag default — is what
	// determines compatibility.
	switch opts.Algorithm {
	case "jarowinkler", "subsequence", "substring", "substring_left":
	default:
		return fmt.Errorf(`invalid --algorithm %q: must be "jarowinkler", "subsequence", "substring" or "substring_left"`, opts.Algorithm)
	}
	if opts.Threshold < 0 || opts.Threshold > 100 {
		return fmt.Errorf("invalid --threshold %d: must be between 0 and 100", opts.Threshold)
	}

	return opts.ValidateTimeRange()
}

// toOptions resolves the parsed flags and EXPR into a
// prometheus.SearchOptions, rejecting before any I/O the inputs both servers
// reject. SortBy falls back to alpha when no search is given and --sort-by
// was not passed explicitly.
func (opts *searchOpts) toOptions(expr string, sortByExplicit bool) (prometheus.SearchOptions, error) {
	if err := checkTerms(opts.Terms); err != nil {
		return prometheus.SearchOptions{}, err
	}

	now := time.Now()
	start, end, err := opts.ParseTimeRange(now)
	if err != nil {
		return prometheus.SearchOptions{}, err
	}
	// The default range of a server can be configured, so gcx always sends
	// one: the same command then searches the same range on every server.
	if start.IsZero() && end.IsZero() {
		end = now
		start = now.Add(-time.Hour)
	}

	nameMatcher, flagName, err := resolveNameMatcher(opts.Metric, opts.MetricRegex)
	if err != nil {
		return prometheus.SearchOptions{}, err
	}

	match, err := foldNameMatcherSelector(flagName, nameMatcher, opts.Match)
	if err != nil {
		return prometheus.SearchOptions{}, err
	}

	sortBy := opts.SortBy
	if len(opts.Terms) == 0 && expr == "" && sortBy == "score" {
		if sortByExplicit {
			return prometheus.SearchOptions{}, errors.New("--sort-by=score requires EXPR or --search-deprecated; pass one or use --sort-by=alpha")
		}
		sortBy = "alpha"
	}
	if opts.SortDir != "" && sortBy == "score" {
		return prometheus.SearchOptions{}, errors.New("--sort-dir is incompatible with --sort-by=score; sort direction only applies to --sort-by=alpha")
	}

	searchOptions := prometheus.SearchOptions{
		Search:          opts.Terms,
		Expression:      expr,
		Match:           match,
		Start:           start,
		End:             end,
		CaseSensitive:   opts.CaseSensitive,
		Algorithm:       opts.Algorithm,
		Threshold:       opts.Threshold,
		SortBy:          sortBy,
		SortDir:         opts.SortDir,
		Limit:           opts.Limit,
		IncludeScore:    opts.IncludeScore,
		IncludeMetadata: opts.IncludeMetadata,
	}
	// The client makes the same check, but only after the datasource is
	// resolved, which can discover and save a datasource.
	if err := searchOptions.Validate(); err != nil {
		return prometheus.SearchOptions{}, err
	}
	return searchOptions, nil
}

func checkTerms(terms []string) error {
	for _, term := range terms {
		// An empty term, typically an unset shell variable, makes Prometheus
		// drop the filter and return every name instead of failing.
		if strings.TrimSpace(term) == "" {
			return fmt.Errorf("invalid --search-deprecated %q: value is empty or blank (unset shell variable?)", term)
		}
	}
	return nil
}

// resolveClient loads the config/context, resolves the datasource UID, and
// builds a query client. Shared by the search subcommands. The returned key
// has no Endpoint or Label. The returned name is the context for --context in
// the continuation commands, or "" when the config files do not hold it.
func resolveClient(cmd *cobra.Command, loader *providers.ConfigLoader, datasource string) (searchCursorKey, string, *prometheus.Client, error) {
	ctx := cmd.Context()

	stored := &storedContextLoader{ConfigLoader: loader}
	cfgCtx, cfg, err := dsquery.LoadContextAndConfig(ctx, stored)
	if err != nil {
		return searchCursorKey{}, "", nil, err
	}

	datasourceUID, err := dsquery.ResolveAndSaveDatasource(ctx, loader, datasource, cfgCtx, cfg, "prometheus")
	if err != nil {
		return searchCursorKey{}, "", nil, err
	}

	client, err := prometheus.NewClient(cfg)
	if err != nil {
		return searchCursorKey{}, "", nil, fmt.Errorf("failed to create client: %w", err)
	}

	key := searchCursorKey{Server: withoutUserinfo(cfg.GrafanaURL), Host: withoutUserinfo(cfg.Host), OrgID: cfg.OrgID, Datasource: datasourceUID}
	var continuationContext string
	if cfgCtx != nil {
		key.Context = cfgCtx.Name
		if stored.stored {
			continuationContext = cfgCtx.Name
		}
	}
	return key, continuationContext, client, nil
}

// storedContextLoader records whether the config files hold the selected
// context, while dsquery.LoadContextAndConfig loads the config.
type storedContextLoader struct {
	*providers.ConfigLoader

	stored bool
}

func (l *storedContextLoader) LoadFullConfig(ctx context.Context) (*config.Config, error) {
	cfg, stored, err := l.LoadFullConfigWithStoredContext(ctx)
	l.stored = stored
	return cfg, err
}

// searchTarget names the search API endpoint a command calls and, for label
// values, the label. Together with the context, Grafana server, request host,
// organization and datasource it is the key of the cursor that --next reads.
type searchTarget struct {
	endpoint string
	label    string
}

// searchCall sends the search of a command: the new search when cursor is
// empty, else the page of cursor.
type searchCall[T any] func(ctx context.Context, client *prometheus.Client, datasourceUID, cursor string) (*prometheus.SearchResponse[T], error)

// runSearch sends one search request, writes the page, saves or deletes the
// cursor for --next unless --cursor is given, and writes the diagnostics.
func runSearch[T any](cmd *cobra.Command, loader *providers.ConfigLoader, opts *searchOpts, target searchTarget, call searchCall[T], failure string) error {
	ctx := cmd.Context()

	key, continuationContext, client, err := resolveClient(cmd, loader, opts.Datasource)
	if err != nil {
		return err
	}
	key.Endpoint, key.Label = target.endpoint, target.label
	datasourceUID := key.Datasource
	continuation := func(tail ...string) string {
		return searchContinuation(cmd, opts, target.label, datasourceUID, continuationContext, tail...)
	}

	var (
		cursor string
		// saved is the saved cursor that --next continues.
		saved *savedSearchCursor
	)
	switch {
	case opts.Next:
		loaded, ok, err := loadSearchCursor(key)
		if corrupt, isCorrupt := errors.AsType[*corruptSearchCursorsError](err); isCorrupt {
			return noSavedCursorError(cmd, corrupt.Error())
		}
		if err != nil {
			return err
		}
		if !ok {
			return noSavedCursorError(cmd, "the most recent search in this context, datasource and command had no more results, or no search ran")
		}
		if err := checkSavedIncludeFlags(cmd, loaded); err != nil {
			return gcxerrors.NewCommandUsageError(cmd, "", err)
		}
		saved = &loaded
		cursor = loaded.Cursor
		opts.IncludeScore = loaded.IncludeScore
		opts.IncludeMetadata = loaded.IncludeMetadata
	case opts.cursorMode():
		cursor = opts.Cursor
	}

	resp, err := call(ctx, client, datasourceUID, cursor)
	if err != nil {
		return searchCallError(cmd, opts, failure, err)
	}

	result, meta := buildSearchResult(resp.Results, resp.HasMore, resp.Incomplete, resp.Warnings, opts.Limit)
	cursorPageCutShort := resp.Incomplete && cursor != ""
	retryable := cursorPageCutShort && !resp.SizeLimited
	if retryable {
		// The same cursor requests the interrupted page again. Continue
		// stays empty, so a caller that adds the results of each page does
		// not add this page twice.
		result.Retry = continuation("--cursor", cursor)
	}
	if meta != nil {
		switch {
		case resp.NextCursor != "":
			meta.Continue = continuation("--cursor", resp.NextCursor)
		case retryable:
			// No safety cap bounds the page: the same cursor gets all of it.
			meta.Cap = 0
		case opts.cursorMode():
			// The argv continuation adds --limit, which a cursor request
			// cannot send.
			meta.Continue = ""
		}
	}

	if err := opts.IO.Encode(cmd.OutOrStdout(), result); err != nil {
		return err
	}
	// --json list prints the field names and not the page, so the cursor
	// must not move past the page.
	if opts.IO.JSONDiscovery {
		return nil
	}

	savesCursor := opts.savesCursor()
	var saveErr error
	if savesCursor {
		// The cursor changes only after the page is written, so a failed
		// write does not make --next skip the page.
		saveErr = updateSavedCursor(cmd, opts, key, resp, saved)
	}

	w := cmd.ErrOrStderr()
	retryForm := func(c string) string {
		if saveErr == nil && savesCursor && !agent.IsAgentMode() {
			return continuation("--next")
		}
		return continuation("--cursor", c)
	}
	switch {
	case meta != nil && resp.NextCursor != "":
		hintMeta := *meta
		hintMeta.Continue = retryForm(resp.NextCursor)
		emitSearchDiagnostics(w, resp.Warnings, &hintMeta)
	case cursorPageCutShort && resp.SizeLimited:
		// A cursor keeps the limit of its search, so the same cursor reaches
		// the size limit again. A cursor request cannot refine filters.
		emitSearchDiagnostics(w, resp.Warnings, nil)
		if agent.IsAgentMode() {
			cmdio.EmitHint(w, "the page reached the response size limit; run the search again without --next or --cursor, with a smaller --limit", cmd.UseLine())
		} else {
			cmdio.EmitHint(w, "the page reached the response size limit. Run the search again without --next or --cursor, with a smaller --limit", cmd.UseLine())
		}
	case cursorPageCutShort:
		// The safety cap hint says to refine filters, which a cursor request
		// cannot do. The same cursor requests the page again.
		emitSearchDiagnostics(w, resp.Warnings, nil)
		if agent.IsAgentMode() {
			cmdio.EmitHint(w, "the page was cut short; request it again", retryForm(cursor))
		} else {
			cmdio.EmitHint(w, "the page was cut short. Request it again with", retryForm(cursor))
		}
	default:
		emitSearchDiagnostics(w, resp.Warnings, meta)
	}
	return nil
}

// savesCursor reports whether the page saves or deletes the saved cursor for
// --next.
func (opts *searchOpts) savesCursor() bool {
	switch {
	case opts.Next:
		return true
	case opts.cursorMode():
		// --cursor does not read or change the saved cursors: the cursor can
		// hold another LABEL or other include flags than the ones given, and
		// agents run --cursor searches in parallel.
		return false
	default:
		// In agent mode the output gives --cursor and never --next. A new
		// search would only replace or delete the cursor of an operator, and
		// warn when the state directory cannot be written.
		return !agent.IsAgentMode()
	}
}

// updateSavedCursor saves or deletes the saved cursor of key for --next
// after a page, and warns when that fails. saved is the saved cursor that
// the page continued, or nil for a new search. It returns the error of the
// save or delete.
func updateSavedCursor[T any](cmd *cobra.Command, opts *searchOpts, key searchCursorKey, resp *prometheus.SearchResponse[T], saved *savedSearchCursor) error {
	ctx := cmd.Context()
	var (
		replaced bool
		saveErr  error
	)
	saveFailure := "could not save the search cursor for --next: "
	include := savedSearchCursor{IncludeScore: opts.IncludeScore, IncludeMetadata: opts.IncludeMetadata}
	switch {
	case resp.NextCursor != "":
		include.Cursor = resp.NextCursor
		if saved != nil {
			include.Generation = saved.Generation
		} else {
			include.Generation = rand.Text()
		}
		replaced, saveErr = saveSearchCursor(ctx, key, include, saved)
	case resp.Incomplete && saved != nil:
		// Keep the cursor of the page that was cut short, so --next requests
		// that page again. A page that reached the size limit keeps it too:
		// without it --next would report that the search had no more results.
		include.Cursor, include.Generation = saved.Cursor, saved.Generation
		replaced, saveErr = saveSearchCursor(ctx, key, include, saved)
	default:
		// A new search deletes the saved cursor. --next deletes only the
		// cursor it continued: another search can have saved a newer one.
		saveFailure = "could not delete the saved search cursor, so --next can still use it: "
		replaced, saveErr = deleteSearchCursor(ctx, key, saved)
	}
	if saveErr != nil {
		cmdio.EmitWarn(cmd.ErrOrStderr(), saveFailure+saveErr.Error())
	}
	if replaced {
		// replaced is true only after a write, so the path is known.
		path, _ := searchCursorsPath()
		cmdio.EmitWarn(cmd.ErrOrStderr(), "the search cursors file "+path+" did not parse, so gcx replaced it; the saved cursors of other searches are lost")
	}
	return saveErr
}

// searchCallError adds to err the next step for the failures that have one.
// A refused path and a disabled search API keep the HTTP status of the
// response, so without a DetailedError a 403 would read as an authorization
// failure and a 404 as a missing resource.
func searchCallError(cmd *cobra.Command, opts *searchOpts, failure string, err error) error {
	var apiErr *queryerror.APIError
	switch {
	case errors.Is(err, prometheus.ErrCursorIgnored):
		return &gcxerrors.DetailedError{
			Summary: gcxerrors.SummaryEndpointNotAvailable,
			Parent:  fmt.Errorf("%s: %w", failure, err),
			Suggestions: []string{
				"Run the search again without --next or --cursor, with a larger --limit: " + cmd.UseLine(),
			},
		}
	// A bad_data error inside a 200 stream also maps to 400, and does not
	// mean that the server refused the cursor.
	case opts.Next && errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusBadRequest && apiErr.TransportStatus != http.StatusOK:
		return fmt.Errorf("%s: the server refused the saved cursor; run the search without --next to start a new one: %w", failure, err)
	case errors.Is(err, prometheus.ErrSearchIgnored):
		return &gcxerrors.DetailedError{
			Summary: gcxerrors.SummaryInvalidQuery,
			Parent:  fmt.Errorf("%s: %w", failure, err),
			Suggestions: []string{
				"Pass the terms with --search-deprecated in place of EXPR. Each value is a literal term, and repeated values combine as OR: " +
					strings.Replace(cmd.UseLine(), "[EXPR]", "--search-deprecated TERM", 1),
			},
		}
	case errors.Is(err, prometheus.ErrSearchPathRefused), errors.Is(err, prometheus.ErrSearchNotEnabled):
		return &gcxerrors.DetailedError{
			Summary: gcxerrors.SummaryEndpointNotAvailable,
			Parent:  fmt.Errorf("%s: %w", failure, err),
			Suggestions: []string{
				"Use 'gcx metrics list-names' or 'gcx metrics labels', which do not need the search API",
			},
		}
	default:
		return fmt.Errorf("%s: %w", failure, err)
	}
}

// noSavedCursorError is the usage error for --next without a saved cursor.
// reason says why there is none.
func noSavedCursorError(cmd *cobra.Command, reason string) error {
	err := gcxerrors.NewCommandUsageError(cmd, "no saved search cursor for --next: "+reason, nil)
	err.Suggestions = append([]string{"Run the search without --next first: " + cmd.UseLine()}, err.Suggestions...)
	if agent.IsAgentMode() {
		err.Suggestions = append([]string{"In agent mode a new search saves no cursor: run the continue command of the page, which gives --cursor"}, err.Suggestions...)
	}
	return err
}

// checkSavedIncludeFlags rejects an include flag that differs from the saved
// search. The server reads the include flags from the cursor, so a changed
// flag would only change the table columns: a SCORE column with no scores,
// for example.
func checkSavedIncludeFlags(cmd *cobra.Command, saved savedSearchCursor) error {
	for name, want := range map[string]bool{"include-score": saved.IncludeScore, "include-metadata": saved.IncludeMetadata} {
		f := cmd.Flags().Lookup(name)
		if f == nil || !f.Changed || f.Value.String() == strconv.FormatBool(want) {
			continue
		}
		return fmt.Errorf("--%s=%s does not match the search that --next continues; run the search again with --%s=%s", name, f.Value.String(), name, f.Value.String())
	}
	return nil
}

// searchContinuation builds the command that gets the next page. It keeps
// the flags that do not define the search, such as --context and -o, and
// always names the resolved datasource. It names contextName, the resolved
// context, when it is not empty and --context is not given. The include
// flags are written from their values, because --next restores them from
// the saved cursor.
func searchContinuation(cmd *cobra.Command, opts *searchOpts, label, datasourceUID, contextName string, tail ...string) string {
	args := strings.Fields(cmd.CommandPath())
	// The command path starts with the base name of the executable. The
	// invoked path runs the same executable when gcx is not on PATH.
	if len(os.Args) > 0 && os.Args[0] != "" {
		args[0] = os.Args[0]
	}
	args = append(args, "-d", datasourceUID)
	if contextName != "" && !cmd.Flags().Changed("context") {
		// The current context can change before the command runs, and the
		// Grafana of another context can have a datasource with this UID.
		args = append(args, "--context="+contextName)
	}
	cmd.Flags().Visit(func(f *pflag.Flag) {
		switch f.Name {
		case "datasource", "cursor", "next", "include-score", "include-metadata":
			return
		}
		if slices.Contains(searchDefiningFlags, f.Name) {
			return
		}
		if sv, ok := f.Value.(pflag.SliceValue); ok {
			for _, v := range sv.GetSlice() {
				args = append(args, "--"+f.Name+"="+v)
			}
			return
		}
		args = append(args, "--"+f.Name+"="+f.Value.String())
	})
	if opts.IncludeScore {
		args = append(args, "--include-score")
	}
	if opts.IncludeMetadata {
		args = append(args, "--include-metadata")
	}
	args = append(args, tail...)
	if label != "" {
		// A label name can start with "-", and without "--" the command
		// would read it as a flag.
		args = append(args, "--", label)
	}
	return cmdio.ShellCommand(args)
}

type searchResult[T any] struct {
	Results  []T             `json:"results" yaml:"results"`
	Warnings []string        `json:"warnings,omitempty" yaml:"warnings,omitempty"`
	ListMeta *cmdio.ListMeta `json:"list_meta,omitempty" yaml:"list_meta,omitempty"`
	// Retry is the command that requests a page that was cut short again.
	// Its results replace the results of this page. list_meta.continue
	// gives the next page, so a caller adds its results.
	Retry string `json:"retry,omitempty" yaml:"retry,omitempty"`
}

// ListItemsKey makes --json select fields from each result. Without it, a
// page with warnings has two keys besides list_meta, and --json selects from
// the page object instead.
func (searchResult[T]) ListItemsKey() string { return "results" }

func buildSearchResult[T any](results []T, hasMore bool, incomplete bool, warnings []string, limit int) (*searchResult[T], *cmdio.ListMeta) {
	var safetyCap int
	if incomplete {
		// The stream itself was cut short (decodeSearchStream's own size
		// cap, or an interrupted connection) rather than stopping because a
		// real trailer reported has_more=true. This is a bound gcx did not
		// request and a larger --limit cannot fix: a stream cut after 2 of a
		// requested 5 must not suggest "--limit 4", which is both smaller
		// than what was already asked for and contradicts the
		// incomplete-stream warning's own "request a smaller limit" advice.
		// So this is the cap case, not the "ask for more" case: no
		// continuation, refine filters instead (see PagedListMeta). A limit
		// of 0 means --limit was not set and the server default applied, so
		// a real has_more=true page with it is still continuable.
		safetyCap = len(results)
	}
	meta := cmdio.AttachListMeta(cmdio.PagedListMeta(len(results), limit, hasMore, safetyCap), os.Args)
	return &searchResult[T]{Results: results, Warnings: warnings, ListMeta: meta}, meta
}

// emitSearchDiagnostics writes each server warning and the standard
// truncation hint to stderr, after the main payload has been written to
// stdout. No-op for warnings when empty.
func emitSearchDiagnostics(w io.Writer, warnings []string, meta *cmdio.ListMeta) {
	for _, warning := range warnings {
		cmdio.EmitWarn(w, warning)
	}
	cmdio.EmitListTruncationHint(w, meta)
}

// SearchMetricNamesCmd returns the `search-metric-names` leaf command.
//
// This is one of three sibling leaf commands (see also SearchLabelNamesCmd
// and SearchLabelValuesCmd). Each is a flat `<operation>-<subject>` leaf
// rather than children of a `search` subgroup, per the compound-verb rule in
// docs/design/command-naming.md — a `search` group with `metric-names`/
// `label-names`/`label-values` children would not pass the canonical-verb
// naming gate.
func SearchMetricNamesCmd(loader *providers.ConfigLoader) *cobra.Command {
	opts := &searchOpts{listHint: "to list metric names without a search, use 'gcx metrics list-names'"}

	cmd := &cobra.Command{
		Use:   "search-metric-names [EXPR]",
		Short: "[experimental] Search metric names",
		Long: `This command is experimental. It may be removed, or its subcommands, flags and
responses may change without following the normal semantic versioning conventions.

Search metric names from a Prometheus/Mimir datasource. EXPR or
--search-deprecated is required, except with --next.

To list every metric name, use 'gcx metrics list-names'. That command is not
experimental and works on servers without the search endpoint.

Use --match to search only the series that match a PromQL selector.

` + searchAPINotes + `

See also the sibling label-name search and label-value search commands.`,
		Args: opts.searchArgs(0, true),
		Example: `
  # Search metric names (use datasource UID, not name)
  gcx datasources prometheus search-metric-names 'query AND inflight' -d UID

  # Search metric names seen in the last 7 days (default: the last hour)
  gcx datasources prometheus search-metric-names 'query AND inflight' -d UID --since 7d

  # Refine search algorithm
  gcx datasources prometheus search-metric-names 'query AND inflight' -d UID --algorithm=subsequence --threshold=85

  # Limit result sets and control ordering
  gcx datasources prometheus search-metric-names '(query OR ingest) AND inflight' -d UID --limit=10 --sort-by=alpha --sort-dir=dsc

  # Include relevance score and metric metadata
  gcx datasources prometheus search-metric-names http -d UID --include-score --include-metadata

  # Get the next page of the most recent metric name search
  gcx datasources prometheus search-metric-names -d UID --next

  # Match either term on older servers that ignore EXPR
  gcx datasources prometheus search-metric-names -d UID --search-deprecated http --search-deprecated grpc

  # Output as JSON
  gcx datasources prometheus search-metric-names http -d UID -o json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.warnDeprecatedAliases(cmd.ErrOrStderr())
			if err := opts.Validate(); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}

			var searchOptions prometheus.SearchOptions
			if opts.cursorMode() {
				if err := opts.validateCursorMode(cmd); err != nil {
					return gcxerrors.NewCommandUsageError(cmd, "", err)
				}
			} else {
				expr, err := searchExpressionArg(args, 0)
				if err != nil {
					return gcxerrors.NewCommandUsageError(cmd, "", err)
				}
				searchOptions, err = opts.toOptions(expr, cmd.Flags().Changed("sort-by"))
				if err != nil {
					return gcxerrors.NewCommandUsageError(cmd, "", err)
				}
			}

			call := func(ctx context.Context, client *prometheus.Client, datasourceUID, cursor string) (*prometheus.SearchResponse[prometheus.MetricNameResult], error) {
				so := searchOptions
				so.Cursor = cursor
				return client.SearchMetricNames(ctx, datasourceUID, so)
			}
			return runSearch(cmd, loader, opts, searchTarget{endpoint: "metric_names"}, call, "failed to search metric names")
		},
	}

	cmd.Annotations = map[string]string{
		agent.AnnotationTokenCost: "small",
		agent.AnnotationLLMHint:   "gcx datasources prometheus search-metric-names EXPR -d UID --algorithm=substring_left -o json",
		agent.AnnotationStability: agent.StabilityExperimental,
	}

	opts.IO.RegisterCustomCodec("table", &searchMetricNamesTableCodec{includeScore: &opts.IncludeScore, includeMetadata: &opts.IncludeMetadata})
	opts.IO.DefaultFormat("table")
	opts.IO.BindFlags(cmd.Flags())
	opts.setup(cmd, false)
	cmd.Flags().BoolVar(&opts.IncludeMetadata, "include-metadata", false, "Include each result's metric type, help text, and unit (when available)")

	return cmd
}

// SearchLabelNamesLong returns the Long help of the label names search
// command. labelsCmd is the labels command on the same command path.
func SearchLabelNamesLong(labelsCmd string) string {
	return `This command is experimental. It may be removed, or its subcommands, flags and
responses may change without following the normal semantic versioning conventions.

Search label names from a Prometheus/Mimir datasource. EXPR or
--search-deprecated is required, except with --next.

Use --metric, --metric-regex or --match to search only the series that match.

To list every label name, use '` + labelsCmd + `'. That command is not
experimental and works on servers without the search endpoint. Add --metric to
list the label names on one metric.

--metric-regex is used exactly as given. PromQL anchors =~ at ^...$, so
"kube" matches only a metric literally named "kube", not one containing
it. Write ".*kube.*" for a contains search.

` + searchAPINotes + `

See also the sibling metric-name search and label-value search commands.`
}

// SearchLabelNamesCmd returns the `search-label-names` leaf command. See
// SearchMetricNamesCmd for why this is a flat leaf, not a `search` subgroup.
func SearchLabelNamesCmd(loader *providers.ConfigLoader) *cobra.Command {
	return SearchLabelNamesCmdFor(loader, "gcx datasources prometheus labels")
}

// SearchLabelNamesCmdFor returns SearchLabelNamesCmd for another command
// path. labelsCmd is the labels command on that path.
func SearchLabelNamesCmdFor(loader *providers.ConfigLoader, labelsCmd string) *cobra.Command {
	opts := &searchOpts{listHint: "to list label names without a search, use '" + labelsCmd + "'"}

	cmd := &cobra.Command{
		Use:   "search-label-names [EXPR]",
		Short: "[experimental] Search label names",
		Long:  SearchLabelNamesLong(labelsCmd),
		Args:  opts.searchArgs(0, true),
		Example: `
  # Search for label names (use datasource UID, not name)
  gcx datasources prometheus search-label-names 'name OR job' -d UID

  # Search for label names available on a specific metric
  gcx datasources prometheus search-label-names 'name or job' -d UID --metric http_requests_total

  # Search for label names available on a range of metrics
  gcx datasources prometheus search-label-names 'name or job' -d UID --metric-regex '.*http_requests.+'

  # Search for label names on series matching a selector
  gcx datasources prometheus search-label-names 'name or job' -d UID --match '{job="api"}'

  # Search label names seen in the last 7 days (default: the last hour)
  gcx datasources prometheus search-label-names 'name or job' -d UID --since 7d

  # Change search algorithm, ordering and limit
  gcx datasources prometheus search-label-names 'name or job' -d UID --algorithm=subsequence --threshold=85 --limit 5 --sort-by=alpha --sort-dir=dsc

  # Get next page of results
  gcx datasources prometheus search-label-names -d UID --next

  # Output as JSON
  gcx datasources prometheus search-label-names job -d UID -o json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.warnDeprecatedAliases(cmd.ErrOrStderr())
			if err := opts.Validate(); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}

			if err := rejectExplicitlyEmptyFlags(cmd, "metric", "metric-regex"); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}

			// In cursor mode the argument rule has rejected EXPR, so expr is "".
			expr, err := searchExpressionArg(args, 0)
			if err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}

			var searchOptions prometheus.SearchOptions
			if opts.cursorMode() {
				if err := opts.validateCursorMode(cmd); err != nil {
					return gcxerrors.NewCommandUsageError(cmd, "", err)
				}
			} else {
				searchOptions, err = opts.toOptions(expr, cmd.Flags().Changed("sort-by"))
				if err != nil {
					return gcxerrors.NewCommandUsageError(cmd, "", err)
				}
			}

			call := func(ctx context.Context, client *prometheus.Client, datasourceUID, cursor string) (*prometheus.SearchResponse[prometheus.LabelNameResult], error) {
				so := searchOptions
				so.Cursor = cursor
				return client.SearchLabelNames(ctx, datasourceUID, so)
			}
			return runSearch(cmd, loader, opts, searchTarget{endpoint: "label_names"}, call, "failed to search label names")
		},
	}

	cmd.Annotations = map[string]string{
		agent.AnnotationTokenCost: "small",
		agent.AnnotationLLMHint:   "gcx datasources prometheus search-label-names EXPR -d UID --algorithm=substring_left -o json",
		agent.AnnotationStability: agent.StabilityExperimental,
	}

	opts.IO.RegisterCustomCodec("table", &searchValueTableCodec[prometheus.LabelNameResult]{
		header:       "NAME",
		row:          func(r prometheus.LabelNameResult) (string, float64) { return r.Name, r.Score },
		includeScore: &opts.IncludeScore,
	})
	opts.IO.DefaultFormat("table")
	opts.IO.BindFlags(cmd.Flags())
	opts.setup(cmd, true)

	return cmd
}

// SearchLabelValuesLong returns the Long help of the label values search
// command. labelsCmd is the labels command on the same command path.
func SearchLabelValuesLong(labelsCmd string) string {
	return `This command is experimental. It may be removed, or its subcommands, flags and
responses may change without following the normal semantic versioning conventions.

Search the values of a single label from a Prometheus/Mimir datasource. LABEL
is required. EXPR is optional: LABEL alone lists the values of that label. Use
EXPR or --search-deprecated, not both. Use --metric or --metric-regex, not
both.

To list every value of a label, use '` + labelsCmd + ` --label LABEL'. That
command is not experimental and works on servers without the search endpoint.

--sort-by=score, the default, requires EXPR or --search-deprecated. Without
them gcx sorts by alpha. An explicit --sort-by=score is then rejected.

--metric-regex is used exactly as given. PromQL anchors =~ at ^...$, so
"kube" matches only a metric literally named "kube", not one containing
it. Write ".*kube.*" for a contains search.

` + searchAPINotes + `

See also the sibling metric-name search and label-name search commands.`
}

// SearchLabelValuesCmd returns the `search-label-values` leaf command. See
// SearchMetricNamesCmd for why this is a flat leaf, not a `search` subgroup.
func SearchLabelValuesCmd(loader *providers.ConfigLoader) *cobra.Command {
	opts := &searchOpts{}

	cmd := &cobra.Command{
		Use:   "search-label-values LABEL [EXPR]",
		Short: "[experimental] Search the values of a label",
		Long:  SearchLabelValuesLong("gcx datasources prometheus labels"),
		Args:  opts.searchArgs(1, false),
		Example: `
  # List values of the "job" label (use datasource UID, not name)
  gcx datasources prometheus search-label-values job -d UID

  # Search values of the "job" label
  gcx datasources prometheus search-label-values job 'ingest OR query' -d UID

  # List "job" label values present on a specific metric
  gcx datasources prometheus search-label-values job -d UID --metric http_requests_total

  # List "job" label values present on a range of metrics
  gcx datasources prometheus search-label-values job -d UID --metric-regex '.*kube.*'

  # Search "pod" label values on series matching a selector
  gcx datasources prometheus search-label-values pod ingester -d UID --match '{namespace="mimir"}'

  # List "job" label values seen in the last 7 days (default: the last hour)
  gcx datasources prometheus search-label-values job -d UID --since 7d

  # Refine search algorithm
  gcx datasources prometheus search-label-values job 'ingest OR query' -d UID --algorithm=subsequence --threshold=85

  # Limit result sets and control ordering
  gcx datasources prometheus search-label-values job 'ingest OR query' -d UID --limit=10 --sort-by=alpha --sort-dir=dsc

  # Include relevance score
  gcx datasources prometheus search-label-values job 'ingest OR query' -d UID --include-score

  # Get the next page of the most recent "job" label value search
  gcx datasources prometheus search-label-values job -d UID --next

  # Match either term on older servers that ignore EXPR
  gcx datasources prometheus search-label-values job -d UID --search-deprecated ingest --search-deprecated query

  # Output as JSON
  gcx datasources prometheus search-label-values job ingest -d UID -o json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.warnDeprecatedAliases(cmd.ErrOrStderr())
			if err := opts.Validate(); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}

			label := args[0]
			if strings.TrimSpace(label) == "" {
				return gcxerrors.NewCommandUsageError(cmd, "", errors.New("invalid LABEL: value is empty or blank (unset shell variable?)"))
			}

			if err := rejectExplicitlyEmptyFlags(cmd, "metric", "metric-regex"); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}

			var searchOptions prometheus.SearchOptions
			if opts.cursorMode() {
				if err := opts.validateCursorMode(cmd); err != nil {
					return gcxerrors.NewCommandUsageError(cmd, "", err)
				}
			} else {
				expr, err := searchExpressionArg(args, 1)
				if err != nil {
					return gcxerrors.NewCommandUsageError(cmd, "", err)
				}
				searchOptions, err = opts.toOptions(expr, cmd.Flags().Changed("sort-by"))
				if err != nil {
					return gcxerrors.NewCommandUsageError(cmd, "", err)
				}
			}

			// In cursor mode LABEL selects the saved cursor and goes into the
			// continuation. The request does not send it: the cursor holds it.
			call := func(ctx context.Context, client *prometheus.Client, datasourceUID, cursor string) (*prometheus.SearchResponse[prometheus.LabelValueResult], error) {
				so := searchOptions
				so.Cursor = cursor
				return client.SearchLabelValues(ctx, datasourceUID, label, so)
			}
			return runSearch(cmd, loader, opts, searchTarget{endpoint: "label_values", label: label}, call, "failed to search label values")
		},
	}

	cmd.Annotations = map[string]string{
		agent.AnnotationTokenCost: "small",
		agent.AnnotationLLMHint:   "gcx datasources prometheus search-label-values LABEL EXPR -d UID --algorithm=substring_left -o json",
		agent.AnnotationStability: agent.StabilityExperimental,
	}

	opts.IO.RegisterCustomCodec("table", &searchValueTableCodec[prometheus.LabelValueResult]{
		header:       "VALUE",
		row:          func(r prometheus.LabelValueResult) (string, float64) { return r.Value, r.Score },
		includeScore: &opts.IncludeScore,
	})
	opts.IO.DefaultFormat("table")
	opts.IO.BindFlags(cmd.Flags())
	opts.setup(cmd, true)

	return cmd
}

type searchMetricNamesTableCodec struct {
	includeScore    *bool
	includeMetadata *bool
}

func (c *searchMetricNamesTableCodec) Format() format.Format { return "table" }

func (c *searchMetricNamesTableCodec) Encode(w io.Writer, data any) error {
	resp, ok := data.(*searchResult[prometheus.MetricNameResult])
	if !ok {
		return errors.New("invalid data type for search metric-names table codec")
	}

	headers := []string{"NAME"}
	if *c.includeScore {
		headers = append(headers, "SCORE")
	}
	if *c.includeMetadata {
		headers = append(headers, "TYPE", "HELP", "UNIT")
	}

	t := style.NewTable(headers...)
	for _, r := range resp.Results {
		row := []string{r.Name}
		if *c.includeScore {
			row = append(row, strconv.FormatFloat(r.Score, 'f', 4, 64))
		}
		if *c.includeMetadata {
			row = append(row, r.Type, r.Help, r.Unit)
		}
		t.Row(row...)
	}
	return t.Render(w)
}

func (c *searchMetricNamesTableCodec) Decode(io.Reader, any) error {
	return errors.New("search metric-names table codec does not support decoding")
}

// searchValueTableCodec renders a label-name or label-value search result as
// a single-column table, plus a SCORE column when scores were requested.
type searchValueTableCodec[T any] struct {
	header       string
	row          func(T) (value string, score float64)
	includeScore *bool
}

func (c *searchValueTableCodec[T]) Format() format.Format { return "table" }

func (c *searchValueTableCodec[T]) Encode(w io.Writer, data any) error {
	resp, ok := data.(*searchResult[T])
	if !ok {
		return errors.New("invalid data type for search table codec")
	}

	headers := []string{c.header}
	if *c.includeScore {
		headers = append(headers, "SCORE")
	}

	t := style.NewTable(headers...)
	for _, r := range resp.Results {
		value, score := c.row(r)
		row := []string{value}
		if *c.includeScore {
			row = append(row, strconv.FormatFloat(score, 'f', 4, 64))
		}
		t.Row(row...)
	}
	return t.Render(w)
}

func (c *searchValueTableCodec[T]) Decode(io.Reader, any) error {
	return errors.New("search table codec does not support decoding")
}
