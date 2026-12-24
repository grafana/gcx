package loki

import (
	"fmt"
	"time"

	"github.com/grafana/gcx/internal/agent"
	dsquery "github.com/grafana/gcx/internal/datasources/query"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/query/loki"
	"github.com/spf13/cobra"
)

// MetricsCmd returns the `metrics` subcommand for metric LogQL queries.
func MetricsCmd(loader *providers.ConfigLoader) *cobra.Command {
	shared := &dsquery.SharedOpts{}
	share := &dsquery.ExploreLinkOpts{}
	var datasource string
	var force bool

	cmd := &cobra.Command{
		Use:   "metrics [EXPR]",
		Short: "Execute a metric LogQL query against a Loki datasource",
		Long: `Execute a metric LogQL query and return time-series results.

EXPR is a metric LogQL expression (e.g., rate, count_over_time, sum).
Datasource is resolved from -d flag or datasources.loki in your context.

CSV preserves original cell values. Spreadsheet apps may interpret values as
formulas; import untrusted CSV columns as text.

Unlike 'logs query' which returns log lines, 'logs metrics' returns
time-series data with table, graph, JSON, and CSV formatters.

Instant vs range is deduced from time flags: no time flags = instant query,
--since or --from/--to = range query. Use --time T to run an instant query
evaluated at a specific moment instead of the current clock.
Use --share-link to print the equivalent Grafana Explore URL, or --open to
open it in your browser after the query succeeds. There is no
--drilldown-link here: every metric LogQL expression is wrapped in an
aggregation function (rate, count_over_time, ...), which Logs Drilldown's
filter model can never represent — use 'loki query' for Drilldown links.

On Grafana Cloud targets, a query cost guardrail runs first: the query is
estimated with Loki index-stats and refused, with guidance on how to narrow it,
when it exceeds the tenant's byte budget or time-range cap, or when its stream
selector matches too broadly, whatever its estimated size. Pass --force to run
a query you know is wide. In agent mode a query whose cost estimate fails is
also refused; a query gcx cannot parse is passed to Loki, which reports its own
syntax error. Self-hosted Grafana targets are not guarded.`,
		Example: `
  # Rate of log lines over 5 minutes
  gcx datasources loki metrics 'rate({job="varlogs"}[5m])' --since 1h -o table

  # Count of error logs
  gcx datasources loki metrics 'count_over_time({job="varlogs"} |= "error" [5m])' --since 1h

  # Instant query evaluated at a specific time
  gcx datasources loki metrics 'sum(count_over_time({job="varlogs"}[1h]))' --time 2026-12-21T20:12:00Z

  # Print a Grafana Explore share link for the query
  gcx datasources loki metrics 'rate({job="varlogs"}[5m])' --share-link

  # Line chart output
  gcx datasources loki metrics -d loki-001 'rate({job="varlogs"}[5m])' --since 1h -o graph

  # Output as JSON
  gcx datasources loki metrics 'rate({job="varlogs"}[5m])' --since 1h -o json`,
		Args: cobra.RangeArgs(0, 1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := shared.Validate(); err != nil {
				return err
			}

			expr, err := shared.ResolveExpr(args, 0)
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

			// --time evaluates an instant query at a specific moment, over the
			// same one-minute window the no-flag instant query sends for [now-1m, now].
			instant := shared.Time != ""
			if instant {
				t, err := dsquery.ParseTime(shared.Time, now)
				if err != nil {
					return fmt.Errorf("invalid --time value: %w", err)
				}
				start, end = t.Add(-time.Minute), t
			}

			client, err := loki.NewClient(cfg)
			if err != nil {
				return fmt.Errorf("failed to create client: %w", err)
			}

			req := loki.QueryRequest{
				Query:   expr,
				Start:   start,
				End:     end,
				Step:    step,
				Instant: instant,
			}

			if err := guardQuery(ctx, cfgCtx, cfg, client, cmd.ErrOrStderr(), force, datasourceUID, expr, req.IsRange(), start, end, now); err != nil {
				return err
			}

			resp, err := client.MetricQuery(ctx, datasourceUID, req)
			if err != nil {
				return fmt.Errorf("metric query failed: %w", err)
			}
			exploreFrom, exploreTo := shared.From, shared.To
			if instant {
				exploreFrom = start.Format(time.RFC3339)
				exploreTo = end.Format(time.RFC3339)
			}
			exploreURL := MetricsExploreURL(cfg.GrafanaURL, dsquery.ExploreQuery{
				DatasourceUID:  datasourceUID,
				DatasourceType: dsType,
				Expr:           expr,
				From:           exploreFrom,
				To:             exploreTo,
				Instant:        !req.IsRange(),
				Step:           step,
				OrgID:          dsquery.OrgID(cfgCtx),
			})
			unavailableMsg, failedOpenMsg := dsquery.ExploreMessages("metric query")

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
		agent.AnnotationLLMHint:   `gcx datasources loki metrics -d UID 'rate({job="grafana"}[5m])' --since 1h -o json`,
	}

	cmdio.RegisterCSV(&shared.IO)
	shared.Setup(cmd.Flags(), true)
	shared.SetupErrorOnEmptyFlag(cmd.Flags())
	shared.SetupInstantFlag(cmd.Flags())
	cmd.Flags().StringVarP(&datasource, "datasource", "d", "", "Datasource UID (required unless datasources.loki is configured)")
	cmd.Flags().BoolVar(&force, "force", false, "Run the query even if the Grafana Cloud cost guardrail would refuse it")
	share.Setup(cmd.Flags(), "executed query")

	return cmd
}
