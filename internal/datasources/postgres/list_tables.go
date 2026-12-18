package postgres

import (
	"errors"
	"fmt"

	"github.com/grafana/gcx/internal/agent"
	dsquery "github.com/grafana/gcx/internal/datasources/query"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/query/postgres"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// listTablesRowCap is the maximum number of tables returned in one call.
const listTablesRowCap = 500

type listTablesOpts struct {
	IO         cmdio.Options
	Datasource string
	Schema     string
	Filter     string
	Limit      int
}

func (opts *listTablesOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterCSV(&opts.IO)
	dsquery.RegisterCodecs(&opts.IO, false)
	opts.IO.BindFlags(flags)
	flags.StringVarP(&opts.Datasource, "datasource", "d", "", "Datasource UID (required unless datasources.postgres is configured)")
	flags.StringVar(&opts.Schema, "schema", "", "Filter tables to this schema (exact match, case-sensitive)")
	flags.StringVar(&opts.Filter, "filter", "", "Only list tables whose name contains this text (case-insensitive)")
	opts.IO.BindListLimit(flags, &opts.Limit, "tables", listTablesRowCap)
}

func (opts *listTablesOpts) Validate() error {
	return opts.IO.Validate()
}

// buildListTablesSQL builds the information_schema query for list-tables,
// optionally filtered to schema. It requests rowCap+1 rows so the caller can
// detect and warn on truncation rather than reporting a capped result as complete.
func buildListTablesSQL(schema, filter string, limit int) string {
	sql := "SELECT table_schema AS schema, table_name AS name, table_type AS type FROM information_schema.tables WHERE table_schema NOT IN ('pg_catalog', 'information_schema')"
	if schema != "" {
		sql += fmt.Sprintf(" AND table_schema = '%s'", postgres.EscapeSQLString(schema))
	}
	if clause := metadataFilterClause("table_name", filter); clause != "" {
		sql += " AND " + clause
	}
	sql += " ORDER BY table_schema, table_name"
	if limit > 0 {
		sql += fmt.Sprintf(" LIMIT %d", limit+1)
	}
	return sql
}

// ListTablesCmd returns the `list-tables` subcommand for a PostgreSQL datasource parent.
func ListTablesCmd(loader *providers.ConfigLoader) *cobra.Command {
	opts := &listTablesOpts{}

	cmd := &cobra.Command{
		Use:   "list-tables",
		Short: "List tables from a PostgreSQL datasource",
		Long: `List tables and views from all non-system schemas, or filter to a specific schema.

Shows schema, name, and type for each table. --schema matches exactly and is
case-sensitive.`,
		Example: `
  # List all tables
  gcx datasources postgres list-tables -d UID

  # Filter to a specific schema
  gcx datasources postgres list-tables --schema public

  # Output as JSON
  gcx datasources postgres list-tables -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}

			if cmd.Flags().Changed("schema") && opts.Schema == "" {
				return errors.New("--schema must not be empty")
			}
			if err := postgres.ValidateIdentifier(opts.Schema, "schema"); err != nil {
				return err
			}

			ctx := cmd.Context()

			cfgCtx, cfg, err := dsquery.LoadContextAndConfig(ctx, loader)
			if err != nil {
				return err
			}

			datasourceUID, _, err := dsquery.ResolveValidateAndSaveDatasource(ctx, loader, opts.Datasource, cfgCtx, cfg, "postgres")
			if err != nil {
				return err
			}

			sql := buildListTablesSQL(opts.Schema, opts.Filter, opts.Limit)

			client, err := postgres.NewClient(cfg)
			if err != nil {
				return fmt.Errorf("failed to create client: %w", err)
			}

			resp, err := client.Query(ctx, datasourceUID, postgres.QueryRequest{RawSQL: sql})
			if err != nil {
				return fmt.Errorf("query failed: %w", err)
			}

			warnIfMetadataTruncated(cmd.ErrOrStderr(), resp, "tables", opts.Limit)

			return opts.IO.Encode(cmd.OutOrStdout(), resp)
		},
	}

	cmd.Annotations = map[string]string{
		agent.AnnotationTokenCost: "small",
		agent.AnnotationLLMHint:   `gcx datasources postgres list-tables --filter SUBSTRING -d UID`,
	}

	opts.setup(cmd.Flags())

	return cmd
}
