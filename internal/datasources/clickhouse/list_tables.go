package clickhouse

import (
	"fmt"

	"github.com/grafana/gcx/internal/agent"
	dsquery "github.com/grafana/gcx/internal/datasources/query"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/query/clickhouse"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type listTablesOpts struct {
	IO         cmdio.Options
	Datasource string
	Database   string
	Filter     string
	Limit      int
}

func (opts *listTablesOpts) setup(flags *pflag.FlagSet) {
	opts.IO.RegisterCustomCodec("csv", cmdio.CSV[[]clickhouse.TableInfo]{Records: clickhouse.TableInfoCSVRecords})
	dsquery.RegisterCodecs(&opts.IO, false)
	opts.IO.BindFlags(flags)
	flags.StringVarP(&opts.Datasource, "datasource", "d", "", "Datasource UID (required unless datasources.clickhouse is configured)")
	flags.StringVar(&opts.Database, "database", "", "Filter tables to this database")
	flags.StringVar(&opts.Filter, "filter", "", "Only list tables whose name contains this text (case-insensitive)")
	opts.IO.BindListLimit(flags, &opts.Limit, "tables", listTablesRowCap)
}

func (opts *listTablesOpts) Validate() error {
	return opts.IO.Validate()
}

// buildListTablesSQL builds the system.tables query, requesting limit+1 rows
// when limit is positive so truncation can be detected; limit 0 emits no cap.
func buildListTablesSQL(database, filter string, limit int) string {
	sql := "SELECT database, name, engine, total_rows, total_bytes FROM system.tables WHERE database NOT IN ('system', 'INFORMATION_SCHEMA', 'information_schema')"
	if database != "" {
		sql += fmt.Sprintf(" AND database = '%s'", clickhouse.EscapeSQLString(database))
	}
	if clause := metadataFilterClause("name", filter); clause != "" {
		sql += " AND " + clause
	}
	sql += " ORDER BY database, name"
	if limit > 0 {
		sql += fmt.Sprintf(" LIMIT %d", limit+1)
	}
	return sql
}

// listTablesRowCap is the default maximum number of tables returned.
const listTablesRowCap = 500

// ListTablesCmd returns the `list-tables` subcommand for a ClickHouse datasource parent.
func ListTablesCmd(loader *providers.ConfigLoader) *cobra.Command {
	opts := &listTablesOpts{}

	cmd := &cobra.Command{
		Use:   "list-tables",
		Short: "List tables from a ClickHouse datasource",
		Long: `List tables from all non-system databases, or filter to a specific database.

Shows database, name, engine, total_rows, and total_bytes for each table.`,
		Example: `
  # List all tables
  gcx datasources clickhouse list-tables

  # Filter to a specific database
  gcx datasources clickhouse list-tables --database otel

  # Output as JSON
  gcx datasources clickhouse list-tables -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}

			ctx := cmd.Context()

			// Resolve datasource UID from -d flag, config, or Grafana auto-discovery.
			cfgCtx, cfg, err := dsquery.LoadContextAndConfig(ctx, loader)
			if err != nil {
				return err
			}

			datasourceUID, _, err := dsquery.ResolveValidateAndSaveDatasource(ctx, loader, opts.Datasource, cfgCtx, cfg, "clickhouse")
			if err != nil {
				return err
			}

			if err := clickhouse.ValidateIdentifier(opts.Database, "database"); err != nil {
				return err
			}

			sql := buildListTablesSQL(opts.Database, opts.Filter, opts.Limit)

			client, err := clickhouse.NewClient(cfg)
			if err != nil {
				return fmt.Errorf("failed to create client: %w", err)
			}

			resp, err := client.Query(ctx, datasourceUID, clickhouse.QueryRequest{RawSQL: sql})
			if err != nil {
				return fmt.Errorf("query failed: %w", err)
			}

			warnIfMetadataTruncated(cmd.ErrOrStderr(), resp, "tables", opts.Limit)
			tables := clickhouse.ParseTableInfoRows(resp)
			return opts.IO.Encode(cmd.OutOrStdout(), tables)
		},
	}

	cmd.Annotations = map[string]string{
		agent.AnnotationTokenCost: "small",
		agent.AnnotationLLMHint:   `gcx datasources clickhouse list-tables --filter SUBSTRING -d UID -o json`,
	}

	opts.setup(cmd.Flags())

	return cmd
}
