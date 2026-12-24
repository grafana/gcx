package tempo

import (
	"errors"
	"fmt"
	"time"

	"github.com/grafana/gcx/internal/agent"
	dsquery "github.com/grafana/gcx/internal/datasources/query"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/query/tempo"
	"github.com/spf13/cobra"
)

// QueryCmd returns the `query` subcommand for a Tempo datasource parent.
// It also registers `search` as a non-deprecated alias.
func QueryCmd(loader *providers.ConfigLoader) *cobra.Command {
	shared := &dsquery.SharedOpts{}
	share := &dsquery.ExploreLinkOpts{}
	drilldown := &dsquery.DrilldownLinkOpts{}
	var drilldownView string
	var limit int
	var datasource string
	var padTraceIDs bool

	cmd := &cobra.Command{
		Use:     "query [TRACEQL]",
		Aliases: []string{"search"},
		Short:   "Search for traces using a TraceQL query",
		Long: `Search for traces using a TraceQL query against a Tempo datasource.

TRACEQL is the TraceQL expression to evaluate.
Datasource is resolved from -d flag or datasources.tempo in your context.
Use --share-link to print the equivalent Grafana Explore URL, or --open to
open it in your browser after the query succeeds. Share links require an
explicit time range via --since or --from/--to. Use --drilldown-link or
--open-drilldown for the equivalent Grafana Traces Drilldown URL (only
available for a flat, &&-joined spanset of scope.tag comparisons; anything
else falls back to the Explore URL). Add --drilldown-view exceptions to open
the Exceptions tab instead of the trace list. The view requires
--drilldown-link or --open-drilldown.`,
		Example: `
  # Search traces using configured default datasource
  gcx datasources tempo query '{ span.http.status_code >= 500 }'

  # Search with explicit datasource UID and time range
  gcx datasources tempo query -d UID '{ span.http.status_code >= 500 }' --since 1h

  # Print a Grafana Explore share link for the query
  gcx datasources tempo query '{ span.http.status_code >= 500 }' --share-link

  # Print a Grafana Traces Drilldown link for the query
  gcx datasources tempo query '{ span.http.status_code = 500 }' --drilldown-link

  # Print a Traces Drilldown Exceptions tab link
  gcx datasources tempo query '{ resource.service.name = "checkout" }' --since 1h --drilldown-link --drilldown-view exceptions

  # With custom limit
  gcx datasources tempo query -d UID '{ span.http.status_code >= 500 }' --since 1h --limit 50

  # Output as JSON
  gcx datasources tempo query -d UID '{ span.http.status_code >= 500 }' -o json

  # Pad trace IDs to 32 characters (Tempo tenants without left_pad_trace_ids)
  gcx datasources tempo query -d UID '{ span.http.status_code >= 500 }' --pad-trace-ids`,
		Args: cobra.RangeArgs(0, 1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := shared.Validate(); err != nil {
				return err
			}

			expr, err := shared.ResolveExpr(args, 0)
			if err != nil {
				return err
			}
			switch drilldownView {
			case "", "traceList", "exceptions":
			default:
				return fmt.Errorf("invalid --drilldown-view %q: must be traceList or exceptions", drilldownView)
			}
			if drilldownView != "" && !drilldown.Enabled() {
				return errors.New("--drilldown-view requires --drilldown-link or --open-drilldown")
			}

			ctx := cmd.Context()

			// Resolve datasource UID from -d flag, config, or Grafana auto-discovery.
			cfgCtx, cfg, err := dsquery.LoadContextAndConfig(ctx, loader)
			if err != nil {
				return err
			}

			datasourceUID, err := dsquery.ResolveAndSaveDatasource(ctx, loader, datasource, cfgCtx, cfg, "tempo")
			if err != nil {
				return err
			}

			now := time.Now()
			start, end, _, err := shared.ParseTimes(now)
			if err != nil {
				return err
			}

			client, err := tempo.NewClient(cfg)
			if err != nil {
				return fmt.Errorf("failed to create client: %w", err)
			}

			req := tempo.SearchRequest{
				Query:       expr,
				Start:       start,
				End:         end,
				Limit:       limit,
				PadTraceIDs: padTraceIDs,
			}

			resp, err := client.Search(ctx, datasourceUID, req)
			if err != nil {
				return fmt.Errorf("search failed: %w", err)
			}
			exploreURL := ""
			unavailableMsg, failedOpenMsg := dsquery.ExploreMessages("search")
			drilldownUnavailableMsg, drilldownFailedOpenMsg := dsquery.DrilldownMessages("search", "Traces Drilldown")
			// Unbounded searches send no start/end, so no link can name the window they covered.
			switch {
			case !shared.IsRange():
				unavailableMsg = "search succeeded, but Grafana Explore links require --since or --from/--to for Tempo trace searches"
				drilldownUnavailableMsg = "search succeeded, but Traces Drilldown links require --since or --from/--to for Tempo trace searches"
			case limit == 0:
				unavailableMsg = "search succeeded, but Grafana Explore links do not support --limit 0 for Tempo trace searches"
			default:
				exploreURL = SearchExploreURL(cfg.GrafanaURL, dsquery.ExploreQuery{
					DatasourceUID:  datasourceUID,
					DatasourceType: "tempo",
					Expr:           expr,
					From:           shared.From,
					To:             shared.To,
					OrgID:          dsquery.OrgID(cfgCtx),
				}, limit)
			}

			if err := dsquery.EncodeAndHandleExplore(cmd, func() error {
				return shared.IO.Encode(cmd.OutOrStdout(), resp)
			}, *share, dsquery.ExploreLink{
				URL:            exploreURL,
				UnavailableMsg: unavailableMsg,
				FailedOpenMsg:  failedOpenMsg,
			}); err != nil {
				return err
			}

			var drilldownURL string
			if drilldown.Enabled() && shared.IsRange() {
				if drilldownView == "exceptions" {
					drilldownURL, _ = TracesExceptionsURL(cfg.GrafanaURL, dsquery.OrgID(cfgCtx), datasourceUID, expr, start, end)
				} else {
					drilldownURL, _ = TracesDrilldownURL(cfg.GrafanaURL, dsquery.OrgID(cfgCtx), datasourceUID, expr, start, end)
				}
			}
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
		agent.AnnotationLLMHint:   `gcx datasources tempo query -d UID '{ span.http.status_code >= 500 }' -o json`,
	}

	cmdio.RegisterCSV(&shared.IO)
	shared.Setup(cmd.Flags(), false)
	shared.SetupErrorOnEmptyFlag(cmd.Flags())
	cmd.Flags().StringVarP(&datasource, "datasource", "d", "", "Datasource UID (required unless datasources.tempo is configured)")
	cmd.Flags().IntVar(&limit, "limit", 20, "Maximum number of traces to return (0 means no limit)")
	cmd.Flags().BoolVar(&padTraceIDs, "pad-trace-ids", false, "Pad trace IDs to 32 characters with leading zeros (for Tempo tenants without read.left_pad_trace_ids)")
	share.Setup(cmd.Flags(), "executed query")
	drilldown.Setup(cmd.Flags(), "executed query", "Traces Drilldown")
	cmd.Flags().StringVar(&drilldownView, "drilldown-view", "", "Traces Drilldown tab for --drilldown-link and --open-drilldown: traceList (default) or exceptions")

	return cmd
}
