package postgres

import (
	"fmt"
	"time"

	"github.com/grafana/gcx/internal/agent"
	dsquery "github.com/grafana/gcx/internal/datasources/query"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/query/postgres"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const (
	defaultLimit = 100
	maxLimit     = 1000
)

type queryOpts struct {
	dsquery.SQLQueryOpts

	Share dsquery.ExploreLinkOpts

	Datasource string
	Limit      int
}

func (opts *queryOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterCSV(&opts.IO)
	opts.Setup(flags, true)
	flags.StringVarP(&opts.Datasource, "datasource", "d", "", "Datasource UID (required unless datasources.postgres is configured)")
	opts.Share.Setup(flags, "executed query")
	flags.IntVar(&opts.Limit, "limit", defaultLimit, fmt.Sprintf("Max rows to return; requests above %d are capped, with a warning (0 disables enforcement)", maxLimit))
}

func (opts *queryOpts) Validate() error {
	if opts.Limit < 0 {
		return fmt.Errorf("--limit must be >= 0, got %d", opts.Limit)
	}
	return opts.SQLQueryOpts.Validate()
}

// QueryCmd returns the `query` subcommand for a PostgreSQL datasource parent.
func QueryCmd(loader *providers.ConfigLoader) *cobra.Command {
	opts := &queryOpts{}

	cmd := &cobra.Command{
		Use:   "query [EXPR]",
		Short: "Execute a SQL query against a PostgreSQL datasource",
		Long: `Execute a SQL query against a PostgreSQL datasource.

EXPR is the SQL query to execute, passed as a positional argument, via --expr,
or via --filename. Use --filename - to read SQL from stdin.
File input executes verbatim without the default row limit and cannot be combined
with --limit. Put any row limit in the SQL file itself.
Datasource is resolved from -d flag or datasources.postgres in your context.
Server-side macros ($__timeFilter, $__timeGroup, etc.) are supported.

Use --share-link to print the equivalent Grafana Explore URL, or --open to open
it in your browser after the query succeeds.`,
		Example: `
  # Simple query
  gcx datasources postgres query 'SELECT count(*) FROM orders'

  # With time macro and explicit datasource
  gcx datasources postgres query -d UID 'SELECT * FROM events WHERE $__timeFilter(created_at)' --since 1h

  # Output as JSON
  gcx datasources postgres query -d UID 'SELECT 1' -o json

  # Read a long query from a file
  gcx datasources postgres query -d UID --filename ./query.sql -o json

  # Disable limit enforcement
  gcx datasources postgres query 'SELECT * FROM big_table' --limit 0

  # Print the equivalent Grafana Explore URL on stderr
  gcx datasources postgres query -d UID 'SELECT 1' --share-link`,
		Args: cobra.RangeArgs(0, 1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.ValidateInputFlags(cmd); err != nil {
				return err
			}
			if err := opts.Validate(); err != nil {
				return err
			}

			expr, err := opts.ResolveExpr(cmd, args, 0)
			if err != nil {
				return err
			}
			opts.Limit = opts.RowLimit(opts.Limit)

			ctx := cmd.Context()

			cfgCtx, cfg, err := dsquery.LoadContextAndConfig(ctx, loader)
			if err != nil {
				return err
			}

			datasourceUID, dsType, err := dsquery.ResolveValidateAndSaveDatasource(ctx, loader, opts.Datasource, cfgCtx, cfg, "postgres")
			if err != nil {
				return err
			}

			sql, capped := postgres.EnforceLimit(expr, opts.Limit, maxLimit)
			if capped {
				cmdio.Warning(cmd.ErrOrStderr(), "LIMIT in query exceeds the maximum of %d and was capped; use --limit 0 to disable enforcement", maxLimit)
			}

			now := time.Now()
			start, end, step, err := opts.ParseTimes(now)
			if err != nil {
				return err
			}

			var intervalMs int64
			if step > 0 {
				intervalMs = step.Milliseconds()
			}

			client, err := postgres.NewClient(cfg)
			if err != nil {
				return fmt.Errorf("failed to create client: %w", err)
			}

			resp, err := client.Query(ctx, datasourceUID, postgres.QueryRequest{
				RawSQL:     sql,
				Start:      start,
				End:        end,
				IntervalMs: intervalMs,
			})
			if err != nil {
				return fmt.Errorf("query failed: %w", err)
			}

			exploreURL := QueryExploreURL(cfg.GrafanaURL, dsquery.ExploreQuery{
				DatasourceUID:  datasourceUID,
				DatasourceType: dsType,
				Expr:           sql,
				From:           opts.From,
				To:             opts.To,
				OrgID:          dsquery.OrgID(cfgCtx),
			})
			unavailableMsg, failedOpenMsg := dsquery.ExploreMessages("query")

			return dsquery.EncodeAndHandleExplore(cmd, func() error {
				return opts.IO.Encode(cmd.OutOrStdout(), resp)
			}, opts.Share, dsquery.ExploreLink{
				URL:            exploreURL,
				UnavailableMsg: unavailableMsg,
				FailedOpenMsg:  failedOpenMsg,
			})
		},
	}

	cmd.Annotations = map[string]string{
		agent.AnnotationTokenCost: "medium",
		agent.AnnotationLLMHint:   `gcx datasources postgres query -d UID 'SELECT count(*) FROM orders'`,
	}

	opts.setup(cmd.Flags())

	return cmd
}
