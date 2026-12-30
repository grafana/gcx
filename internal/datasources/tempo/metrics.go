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

const defaultTraceMetricsWindow = time.Hour

// MetricsCmd returns the `metrics` subcommand for TraceQL metrics queries.
func MetricsCmd(loader *providers.ConfigLoader) *cobra.Command {
	shared := &dsquery.SharedOpts{}
	share := &dsquery.ExploreLinkOpts{}
	var datasource string
	var instant bool

	cmd := &cobra.Command{
		Use:   "metrics [TRACEQL]",
		Short: "Execute a TraceQL metrics query",
		Long: `Execute a TraceQL metrics query against a Tempo datasource.

TRACEQL is the TraceQL metrics expression to evaluate.
Datasource is resolved from -d flag or datasources.tempo in your context.
Metrics queries support arithmetic (+, -, *, /) with other queries or numeric
scalars on supported Tempo backends. Wrap each metrics subquery in parentheses.

Instant vs range is deduced from time flags: no time flags = instant query,
--since or --from/--to = range query. Use --instant to force an instant query
even when a time range is provided. Use --time T to run an instant query
evaluated at a specific moment instead of the current clock. If no time flags
are set, gcx queries the last hour by default.
Use --share-link to print the equivalent Grafana Explore URL, or --open to
open it in your browser after the query succeeds. There is no
--drilldown-link here: every TraceQL metrics query uses a pipeline stage
like "| rate()", which Traces Drilldown's filter model can never
represent — use 'tempo query' for Drilldown links.`,
		Example: `
  # Instant query over the last hour (default, no time flags)
  gcx datasources tempo metrics '{ } | rate()'

  # Instant query with explicit time range
  gcx datasources tempo metrics '{ } | rate()' --instant --since 1h

  # Instant query evaluated at a specific time
  gcx datasources tempo metrics '{ } | rate()' --time 2026-12-21T20:12:00Z

  # Range query with explicit bounds, step, and an Explore share link
  gcx datasources tempo metrics '{ } | rate()' --from now-1h --to now --step 30s --share-link

  # Error percentage among observed server spans (not unsampled traffic)
  gcx datasources tempo metrics '100 * ({ kind = server && status = error } | rate()) / ({ kind = server } | rate())' --since 1h -o json

  # Each service's share of observed server-span throughput
  gcx datasources tempo metrics '100 * ({ kind = server } | rate() by (resource.service.name)) / ({ kind = server } | rate())' --since 1h`,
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

			datasourceUID, dsType, err := dsquery.ResolveValidateAndSaveDatasource(ctx, loader, datasource, cfgCtx, cfg, "tempo")
			if err != nil {
				return err
			}

			now := time.Now()
			req, err := buildMetricsRequest(expr, shared, instant, now)
			if err != nil {
				return err
			}

			client, err := tempo.NewClient(cfg)
			if err != nil {
				return fmt.Errorf("failed to create client: %w", err)
			}

			var resp *tempo.MetricsResponse
			if req.Instant {
				resp, err = client.MetricsInstant(ctx, datasourceUID, req)
			} else {
				resp, err = client.MetricsRange(ctx, datasourceUID, req)
			}
			if err != nil {
				return fmt.Errorf("metrics query failed: %w", err)
			}
			from := shared.From
			to := shared.To
			if from == "" && !req.Start.IsZero() {
				from = req.Start.Format(time.RFC3339)
			}
			if to == "" && !req.End.IsZero() {
				to = req.End.Format(time.RFC3339)
			}
			exploreURL := MetricsExploreURL(cfg.GrafanaURL, dsquery.ExploreQuery{
				DatasourceUID:  datasourceUID,
				DatasourceType: dsType,
				Expr:           expr,
				From:           from,
				To:             to,
				Instant:        req.Instant,
				OrgID:          dsquery.OrgID(cfgCtx),
			}, 20)
			unavailableMsg, failedOpenMsg := dsquery.ExploreMessages("metrics query")

			if err := dsquery.EncodeAndHandleExplore(cmd, func() error {
				return shared.IO.Encode(cmd.OutOrStdout(), resp)
			}, *share, dsquery.ExploreLink{
				URL:            exploreURL,
				UnavailableMsg: unavailableMsg,
				FailedOpenMsg:  failedOpenMsg,
			}); err != nil {
				return err
			}

			if shared.ErrorOnEmpty {
				return dsquery.ErrorOnEmptyWithContext(resp, dsquery.EmptyResultContext{
					Expr: expr, DatasourceUID: datasourceUID, Start: req.Start, End: req.End,
				})
			}
			return nil
		},
	}

	cmd.Annotations = map[string]string{
		agent.AnnotationTokenCost: "medium",
		agent.AnnotationLLMHint:   `gcx datasources tempo metrics -d UID '{ } | rate()' --since 1h -o json`,
	}

	cmdio.RegisterCSV(&shared.IO)
	shared.Setup(cmd.Flags(), true)
	shared.SetupErrorOnEmptyFlag(cmd.Flags())
	shared.SetupInstantFlag(cmd.Flags())
	cmd.Flags().StringVarP(&datasource, "datasource", "d", "", "Datasource UID (required unless datasources.tempo is configured)")
	cmd.Flags().BoolVar(&instant, "instant", false, "Run an instant query over the selected time range instead of a range query")
	share.Setup(cmd.Flags(), "executed query")

	return cmd
}

func buildMetricsRequest(expr string, shared *dsquery.SharedOpts, instantFlag bool, now time.Time) (tempo.MetricsRequest, error) {
	// Infer instant from time flag absence, consistent with how metrics query (Prometheus) works.
	instant := instantFlag || shared.Time != "" || !shared.IsRange()

	if instant && shared.Step != "" {
		return tempo.MetricsRequest{}, errors.New("--step is not supported with --instant")
	}

	var start, end time.Time
	if shared.Time != "" {
		t, err := dsquery.ParseTime(shared.Time, now)
		if err != nil {
			return tempo.MetricsRequest{}, fmt.Errorf("invalid --time value: %w", err)
		}
		// An instant query at --time covers the same default lookback window,
		// ending at the requested evaluation time.
		start, end = t.Add(-defaultTraceMetricsWindow), t
	} else {
		var err error
		start, end, _, err = shared.ParseTimes(now)
		if err != nil {
			return tempo.MetricsRequest{}, err
		}
		if start.IsZero() && end.IsZero() {
			end = now
			start = now.Add(-defaultTraceMetricsWindow)
		}
	}

	step := shared.Step
	if step == "" && !instant {
		step = "60s"
	}

	return tempo.MetricsRequest{
		Query:   expr,
		Start:   start,
		End:     end,
		Step:    step,
		Instant: instant,
	}, nil
}
