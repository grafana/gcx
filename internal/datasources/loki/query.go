package loki

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/config"
	dsquery "github.com/grafana/gcx/internal/datasources/query"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/query/loki"
	"github.com/spf13/cobra"
)

// graphLimitHint explains when a -o graph chart may not cover the whole queried
// range: --limit 0 only omits maxLines (the backend default still applies),
// and a result that reached --limit was truncated.
func graphLimitHint(limit, returned int) (string, bool) {
	switch {
	case limit == 0:
		return fmt.Sprintf("-o graph charts the %d line(s) returned; --limit 0 omits the limit, so Loki's own default line limit may apply and the chart may not cover the whole range", returned), true
	case returned >= limit:
		return fmt.Sprintf("-o graph only charts the %d line(s) returned (capped by --limit); raise --limit to include more, though the backend may enforce its own maximum", returned), true
	}
	return "", false
}

func countEntries(resp *loki.QueryResponse) int {
	n := 0
	for _, stream := range resp.Data.Result {
		n += len(stream.Values)
	}
	return n
}

const queryLong = `Execute a LogQL query against a Loki datasource.

EXPR is the LogQL expression to evaluate.
Datasource is resolved from -d flag or datasources.loki in your context.

Use --trace-id TRACE_ID to find the logs of a trace without knowing how they
are labeled. EXPR is then optional and, when given, must be a bare stream
selector such as '{service_name="app"}'. Candidate queries (structured trace id
fields such as traceID, trace_id, traceId, TraceID, TraceId and otel_trace_id,
then a plain line filter) are tried in order until one returns lines, mirroring
the trace-to-logs discovery in Grafana Explore.

Queries run one after another, 7 per stream selector, and stop at the first one
that returns lines. A stream selector in EXPR means 7 queries at most;
--trace-service or label discovery means 14 (discovery derives up to two
catch-all selectors from the labels seen in the queried time range). Add
--span-id SPAN_ID to also match a span (falling back to the trace alone), which
doubles every figure: 28 at most. The number of queries about to run and the
matched query are reported on stderr. If no query returns lines and at least
one failed (for example a timeout), the search is incomplete and the command
fails with exit code 4 instead of reporting an empty result. --trace-service and a stream selector are
mutually exclusive. The time range defaults to the last hour; a narrower
selector or time range makes each query cheaper. The cost guardrail below runs
once per stream selector; label discovery uses broad catch-all selectors, so on
a guarded Grafana Cloud tenant prefer --trace-service or a selector.

CSV preserves original cell values. Spreadsheet apps may interpret values as
formulas; import untrusted CSV columns as text.

Default table output is optimized for humans. Use -o raw for original line
bodies, -o csv for original lines and separate label columns, or -o json for the full structured response.

Default --limit is 50. --limit 0 omits the limit, so Loki's own default
applies (100 lines in Loki's range-query API), not unlimited results. For
counts, use 'gcx datasources loki metrics' with no time flags: an instant
query returns one value per series.
Use --share-link to print the equivalent Grafana Explore URL, or --open to
open it in your browser after the query succeeds. Use --drilldown-link or
--open-drilldown for the equivalent Grafana Logs Drilldown URL (falls back to
the Explore URL for expressions Drilldown's simple filter model can't
represent, e.g. parser stages or aggregations).
Use -o graph for a log-volume-over-time chart of the lines the query
returned, counted per level. It does not cover lines beyond --limit or the
backend's own line limits, so it can undercount a busy time range.

On Grafana Cloud targets, a query cost guardrail runs first: the query is
estimated with Loki index-stats and refused, with guidance on how to narrow it,
when it exceeds the tenant's byte budget or time-range cap, or when its stream
selector matches too broadly, whatever its estimated size. Pass --force to run
a query you know is wide. In agent mode a query whose cost estimate fails is
also refused; a query gcx cannot parse is passed to Loki, which reports its own
syntax error. Self-hosted Grafana targets are not guarded.

When Adaptive Logs sampling dropped some matching lines, a stderr hint gives
the --dropped-logs command that queries the Adaptive Logs time machine for the
same window. A missing hint does not prove nothing was dropped: rules that
drop every line of a kind leave no surviving line to report it.

--dropped-logs (experimental) returns only the dropped lines, never the lines
a normal query returns; each carries __time_machine__ structured metadata.
Merge them with a normal query's results yourself, matching on stream labels
and timestamp. It accepts log queries only (no metric queries or --step),
returns at most 10000 lines (--limit 0 uses the time machine's default of
100), and cannot be combined with Explore or Drilldown links or with
--trace-id, --span-id or --trace-service. After a --trace-id query, the hint
gives the --dropped-logs command for the query that matched. Lines older
than the time machine's retention are not available; stderr notes when the
window was cut short. It reads the time machine, not Loki, so the cost
guardrail does not apply. It needs a Grafana Cloud Logs datasource on a stack
with the time machine enabled.`

// QueryCmd returns the `query` subcommand for a Loki datasource parent.
func QueryCmd(loader *providers.ConfigLoader) *cobra.Command {
	shared := &dsquery.SharedOpts{}
	share := &dsquery.ExploreLinkOpts{}
	drilldown := &dsquery.DrilldownLinkOpts{}
	trace := &traceOpts{}
	var limit int
	var datasource string
	var droppedLogs bool
	var force bool

	cmd := &cobra.Command{
		Use:   "query [EXPR]",
		Short: "Execute a LogQL query against a Loki datasource",
		Long:  queryLong,
		Example: `
  # Query logs using configured default datasource
  gcx datasources loki query '{job="varlogs"}'

  # Query with explicit datasource UID
  gcx datasources loki query -d UID '{job="varlogs"} |= "error"'

  # Print a Grafana Explore share link for the query
  gcx datasources loki query '{job="varlogs"}' --share-link

  # Log volume over time, colored by level
  gcx datasources loki query -d UID '{job="varlogs"}' -o graph

  # Print a Grafana Logs Drilldown link for the query
  gcx datasources loki query '{job="varlogs"}' --drilldown-link

  # Logs for a trace (candidate queries are discovered automatically)
  gcx datasources loki query -d UID --trace-id 0000000000000000237857c3f3e35e37

  # Logs for a trace, narrowed to a service and a span
  gcx datasources loki query -d UID --trace-id 0000000000000000237857c3f3e35e37 --trace-service app --span-id 46be9af5ba3e6a15 --since 6h

  # Raw line bodies only
  gcx datasources loki query -d UID '{job="varlogs"}' -o raw

  # Output as JSON
  gcx datasources loki query -d UID '{job="varlogs"}' -o json

  # Lines Adaptive Logs dropped in a window (experimental)
  gcx datasources loki query -d UID '{job="varlogs"}' --from 2026-01-02T15:00:00Z --to 2026-01-02T15:15:00Z --dropped-logs -o json`,
		Args: cobra.RangeArgs(0, 1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := dsquery.ValidateLimit(limit); err != nil {
				return err
			}
			if droppedLogs {
				if err := rejectDroppedLogsWithTrace(cmd, os.Args, *trace, shared, limit, args); err != nil {
					return err
				}
				if err := validateDroppedLogs(shared.Step, limit, *share, *drilldown); err != nil {
					return gcxerrors.NewCommandUsageError(cmd, "", err)
				}
			}

			expr, err := prepareQuery(cmd, shared, trace, args)
			if err != nil {
				return err
			}

			ctx := cmd.Context()

			// Resolve datasource UID from -d flag, config, or Grafana auto-discovery.
			cfgCtx, cfg, err := dsquery.LoadContextAndConfig(ctx, loader)
			if err != nil {
				return err
			}

			datasourceUID, dsType, err := dsquery.ResolveValidateAndSaveDatasource(ctx, loader, datasource, cfgCtx, cfg, "loki")
			if err != nil {
				return err
			}

			now := time.Now()
			start, end, step, err := shared.ParseTimes(now)
			if err != nil {
				return err
			}

			client, err := loki.NewClient(cfg)
			if err != nil {
				return fmt.Errorf("failed to create client: %w", err)
			}

			req := loki.QueryRequest{Query: expr, Start: start, End: end, Step: step, Limit: limit}
			resp, expr, err := executeQuery(ctx, cmd.ErrOrStderr(), queryExec{
				cfgCtx: cfgCtx, cfg: cfg, client: client, datasourceUID: datasourceUID,
				force: force, trace: *trace, droppedLogs: droppedLogs, now: now, req: req,
			})
			if err != nil {
				return err
			}
			if droppedLogs {
				return encodeDroppedLogs(cmd, shared, resp, limit, dsquery.EmptyResultContext{
					Expr: expr, DatasourceUID: datasourceUID, Start: start, End: end,
				})
			}
			done := time.Now()

			graphHinted := false
			if shared.IO.OutputFormat == "graph" {
				if summary, ok := graphLimitHint(limit, countEntries(resp)); ok {
					cmdio.EmitHint(cmd.ErrOrStderr(), summary, "")
					graphHinted = true
				}
			}
			// The graph hint already covers --limit; a second hint would repeat it.
			if !graphHinted {
				dsquery.SurfaceLogLimit(cmd.ErrOrStderr(), resp, limit)
			}

			windowStart, windowEnd := req.CoveredRange(now, done)
			followUp := DroppedLogsCommand(os.Args, windowStart, windowEnd, limit)
			if trace.enabled() {
				followUp = TraceDroppedLogsCommand(os.Args, positionalExpr(args), expr, windowStart, windowEnd, limit)
			}
			dsquery.SurfaceDroppedLogs(cmd.ErrOrStderr(), resp, followUp)
			exploreURL := LogsExploreURL(cfg.GrafanaURL, dsquery.ExploreQuery{
				DatasourceUID:  datasourceUID,
				DatasourceType: dsType,
				Expr:           expr,
				From:           shared.From,
				To:             shared.To,
				OrgID:          dsquery.OrgID(cfgCtx),
			})
			unavailableMsg, failedOpenMsg := dsquery.ExploreMessages("query")

			resultErr := dsquery.EncodeAndHandleExplore(cmd, func() error {
				return shared.IO.Encode(cmd.OutOrStdout(), resp)
			}, *share, dsquery.ExploreLink{
				URL:            exploreURL,
				UnavailableMsg: unavailableMsg,
				FailedOpenMsg:  failedOpenMsg,
			})
			if resultErr != nil {
				return resultErr
			}

			var drilldownURL string
			if drilldown.Enabled() {
				drilldownURL, _ = LogsDrilldownURL(cfg.GrafanaURL, datasourceUID, expr, start, end)
			}
			drilldownUnavailableMsg, drilldownFailedOpenMsg := dsquery.DrilldownMessages("query", "Logs Drilldown")
			if err := dsquery.HandleDrilldownLinkWithExploreFallback(cmd, *drilldown, drilldownURL, drilldownUnavailableMsg, drilldownFailedOpenMsg,
				*share, exploreURL, unavailableMsg, failedOpenMsg); err != nil {
				return err
			}

			if shared.ErrorOnEmpty {
				return dsquery.ErrorOnEmptyWithContext(resp, dsquery.EmptyResultContext{
					Expr: expr, DatasourceUID: datasourceUID, Start: start, End: end,
				})
			}
			return nil
		},
	}

	cmd.Annotations = map[string]string{
		agent.AnnotationTokenCost: "medium",
		agent.AnnotationLLMHint:   `gcx datasources loki query -d UID '{job="grafana"}' -o json`,
	}

	cmdio.RegisterCSV(&shared.IO)
	dsquery.RegisterCodecs(&shared.IO, true)
	shared.IO.RegisterCustomCodec("raw", loki.NewRawQueryCodec())
	shared.IO.BindFlags(cmd.Flags())
	shared.SetupTimeFlags(cmd.Flags())
	shared.SetupErrorOnEmptyFlag(cmd.Flags())
	cmd.Flags().StringVar(&shared.Step, "step", "", "Query step (e.g., '15s', '1m')")
	shared.SetupExprFlag(cmd.Flags())
	cmd.Flags().StringVarP(&datasource, "datasource", "d", "", "Datasource UID (required unless datasources.loki is configured)")
	cmd.Flags().IntVar(&limit, "limit", dsquery.DefaultLokiLimit, "Maximum number of log lines to return (0 omits the limit, so Loki's default applies)")
	cmd.Flags().BoolVar(&force, "force", false, "Run the query even if the Grafana Cloud cost guardrail would refuse it")
	cmd.Flags().StringVar(&trace.TraceID, "trace-id", "", "Find logs for this hex trace id by trying candidate queries one by one; makes EXPR optional (a bare stream selector). At most 7 queries with EXPR, 14 with --trace-service or label discovery, doubled by --span-id (28 max)")
	cmd.Flags().StringVar(&trace.SpanID, "span-id", "", "With --trace-id, also match this hex span id (falls back to the trace alone)")
	cmd.Flags().StringVar(&trace.Service, "trace-service", "", "With --trace-id, restrict the search to this service name (service_name or job label); mutually exclusive with EXPR")
	share.Setup(cmd.Flags(), "executed query")
	drilldown.Setup(cmd.Flags(), "executed query", "Logs Drilldown")
	cmd.Flags().BoolVar(&droppedLogs, "dropped-logs", false, "[experimental] Query the Adaptive Logs time machine for lines dropped by sampling instead of Loki. Returns only dropped lines, each tagged with __time_machine__ structured metadata; merge them with a normal query's results yourself. Cannot be combined with --trace-id, --span-id or --trace-service")

	return cmd
}

// queryExec carries what one `query` invocation needs to guard and run its
// expression, or the candidate queries of trace mode.
type queryExec struct {
	cfgCtx        *config.Context
	cfg           config.NamespacedRESTConfig
	client        *loki.Client
	datasourceUID string
	force         bool
	trace         traceOpts
	droppedLogs   bool
	now           time.Time
	req           loki.QueryRequest
}

// executeQuery runs req.Query behind the cost guardrail, or, in trace mode,
// probes the trace candidates (each guarded per stream selector). It returns the
// response and the expression that produced it, which in trace mode is the
// matched candidate rather than the optional selector that was passed in.
// With droppedLogs it queries the time machine instead, which callers never
// combine with trace mode.
func executeQuery(ctx context.Context, stderr io.Writer, x queryExec) (*loki.QueryResponse, string, error) {
	if x.droppedLogs {
		// The time machine enforces its own cost limit; the Loki guardrail does not apply.
		resp, err := x.client.QueryDroppedLogs(ctx, x.datasourceUID, x.req)
		if err != nil {
			return nil, "", fmt.Errorf("query failed: %w", err)
		}
		return resp, x.req.Query, nil
	}

	run := func(ctx context.Context, e string) (*loki.QueryResponse, error) {
		r := x.req
		r.Query = e
		return x.client.Query(ctx, x.datasourceUID, r)
	}
	guard := func(ctx context.Context, e string) error {
		return guardQuery(ctx, x.cfgCtx, x.cfg, x.client, stderr, x.force, x.datasourceUID, e, x.req.IsRange(), x.req.Start, x.req.End, x.now)
	}

	if x.trace.enabled() {
		match, err := runTraceQuery(ctx, stderr, x.client, x.datasourceUID, x.trace, x.req.Query, x.req.Start, x.req.End, guard, run)
		if err != nil {
			return nil, "", err
		}
		return match.Resp, match.Expr, nil
	}

	if err := guard(ctx, x.req.Query); err != nil {
		return nil, "", err
	}
	resp, err := run(ctx, x.req.Query)
	if err != nil {
		return nil, "", fmt.Errorf("query failed: %w", err)
	}
	return resp, x.req.Query, nil
}

// encodeDroppedLogs writes a --dropped-logs result. It has no Explore or
// Drilldown link: neither can show dropped lines.
func encodeDroppedLogs(cmd *cobra.Command, shared *dsquery.SharedOpts, resp *loki.QueryResponse, limit int, empty dsquery.EmptyResultContext) error {
	surfaceDroppedLogsLimit(cmd.ErrOrStderr(), resp, limit)
	dsquery.SurfaceNotices(cmd.ErrOrStderr(), resp)
	if err := shared.IO.Encode(cmd.OutOrStdout(), resp); err != nil {
		return err
	}
	if shared.ErrorOnEmpty {
		return dsquery.ErrorOnEmptyWithContext(resp, empty)
	}
	return nil
}
