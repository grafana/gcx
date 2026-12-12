package athena

import (
	"fmt"
	"time"

	"github.com/grafana/gcx/internal/agent"
	dsquery "github.com/grafana/gcx/internal/datasources/query"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/query/athena"
	"github.com/spf13/cobra"
)

const (
	defaultLimit = 100
	maxLimit     = 1000
)

// QueryCmd returns the `query` subcommand for an Athena datasource parent.
func QueryCmd(loader *providers.ConfigLoader) *cobra.Command {
	shared := &dsquery.SQLQueryOpts{}
	share := &dsquery.ExploreLinkOpts{}
	var datasource string
	var limit int
	var region, catalog, database string
	var resultReuse bool
	var ttlMinutes int

	cmd := &cobra.Command{
		Use:   "query [EXPR]",
		Short: "Execute a SQL query against an Athena datasource",
		Long: `Execute a SQL query against an Amazon Athena datasource.

EXPR is the SQL query to execute, passed as a positional argument, via --expr,
or via --filename. Use --filename - to read SQL from stdin.
File input executes verbatim without the default row limit and cannot be combined
with --limit. Put any row limit in the SQL file itself.
Datasource is resolved from -d flag or datasources.athena in your context.
Server-side macros ($__timeFilter, $__dateFilter, etc.) are supported.
Use --share-link to print the equivalent Grafana Explore URL, or --open to
open it in your browser after the query succeeds.`,
		Example: `
  # Simple query
  gcx datasources athena query 'SELECT count(*) FROM events'

  # With time macro and explicit datasource
  gcx datasources athena query -d UID 'SELECT * FROM logs WHERE $__timeFilter(event_time)' --since 1h

  # With connection overrides
  gcx datasources athena query -d UID 'SELECT 1' --region us-west-2 --database analytics

  # Read a long query from a file
  gcx datasources athena query -d UID --filename ./query.sql -o json

  # Enable result reuse (Athena engine v3)
  gcx datasources athena query -d UID 'SELECT count(*) FROM events' --result-reuse --ttl-minutes 60

  # Disable limit enforcement
  gcx datasources athena query 'SELECT * FROM big_table' --limit 0`,
		Args: cobra.RangeArgs(0, 1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := shared.ValidateInputFlags(cmd); err != nil {
				return err
			}
			if err := shared.Validate(); err != nil {
				return err
			}
			if limit < 0 {
				return fmt.Errorf("--limit must be >= 0, got %d", limit)
			}

			expr, err := shared.ResolveExpr(cmd, args, 0)
			if err != nil {
				return err
			}
			limit = shared.RowLimit(limit)

			ctx := cmd.Context()

			cfgCtx, cfg, err := dsquery.LoadContextAndConfig(ctx, loader)
			if err != nil {
				return err
			}

			// Resolve datasource UID from -d flag, config, or Grafana auto-discovery.
			datasourceUID, dsType, err := dsquery.ResolveValidateAndSaveDatasource(ctx, loader, datasource, cfgCtx, cfg, "athena")
			if err != nil {
				return err
			}

			// Inject LIMIT (eff+1) so we can detect and warn when our own cap hid
			// rows; displaySQL carries the user-facing LIMIT (eff) for the Explore
			// link so it never leaks the +1 sentinel.
			querySQL, eff, capped := athena.EnforceLimitSentinel(expr, limit, maxLimit)
			displaySQL := athena.EnforceLimit(expr, limit, maxLimit)

			now := time.Now()
			start, end, step, err := shared.ParseTimes(now)
			if err != nil {
				return err
			}

			client, err := athena.NewClient(cfg)
			if err != nil {
				return fmt.Errorf("failed to create client: %w", err)
			}

			resp, err := client.Query(ctx, datasourceUID, athena.QueryRequest{
				RawSQL:                     querySQL,
				Start:                      start,
				End:                        end,
				Region:                     region,
				Catalog:                    catalog,
				Database:                   database,
				ResultReuseEnabled:         resultReuse,
				ResultReuseMaxAgeInMinutes: ttlMinutes,
				IntervalMs:                 step.Milliseconds(),
			})
			if err != nil {
				return fmt.Errorf("query failed: %w", err)
			}

			// Drop the sentinel row and warn if our LIMIT cap hid rows; also
			// surface any server-side plugin notices. Must run before Encode so
			// the sentinel never reaches output.
			dsquery.SurfaceRowLimits(cmd.ErrOrStderr(), resp, capped, eff, maxLimit)

			exploreURL := QueryExploreURL(cfg.GrafanaURL, dsquery.ExploreQuery{
				DatasourceUID:  datasourceUID,
				DatasourceType: dsType,
				Expr:           displaySQL,
				From:           shared.From,
				To:             shared.To,
				OrgID:          dsquery.OrgID(cfgCtx),
			})
			unavailableMsg, failedOpenMsg := dsquery.ExploreMessages("query")

			return dsquery.EncodeAndHandleExplore(cmd, func() error {
				return shared.IO.Encode(cmd.OutOrStdout(), resp)
			}, *share, dsquery.ExploreLink{
				URL:            exploreURL,
				UnavailableMsg: unavailableMsg,
				FailedOpenMsg:  failedOpenMsg,
			})
		},
	}

	cmd.Annotations = map[string]string{
		agent.AnnotationTokenCost: "medium",
		agent.AnnotationLLMHint:   `gcx datasources athena query -d UID 'SELECT count(*) FROM events' -o json`,
	}

	cmdio.RegisterCSV(&shared.IO)
	shared.Setup(cmd.Flags(), true)
	cmd.Flags().StringVarP(&datasource, "datasource", "d", "", "Datasource UID (required unless datasources.athena is configured)")
	cmd.Flags().IntVar(&limit, "limit", defaultLimit, "Max rows to return (0 disables enforcement)")
	cmd.Flags().StringVar(&region, "region", "", "AWS region override")
	cmd.Flags().StringVar(&catalog, "catalog", "", "Data catalog override")
	cmd.Flags().StringVar(&database, "database", "", "Database override")
	cmd.Flags().BoolVar(&resultReuse, "result-reuse", false, "Enable Athena query result reuse (engine v3)")
	cmd.Flags().IntVar(&ttlMinutes, "ttl-minutes", 60, "Cache TTL in minutes for result reuse; 0 disables")
	share.Setup(cmd.Flags(), "executed query")

	return cmd
}
