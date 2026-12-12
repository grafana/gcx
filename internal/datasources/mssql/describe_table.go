package mssql

import (
	"errors"
	"fmt"

	"github.com/grafana/gcx/internal/agent"
	dsquery "github.com/grafana/gcx/internal/datasources/query"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/query/mssql"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type describeTableOpts struct {
	IO         cmdio.Options
	Datasource string
	Schema     string
	Filter     string
	Limit      int
}

func (opts *describeTableOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterCSV(&opts.IO)
	dsquery.RegisterCodecs(&opts.IO, false)
	opts.IO.BindFlags(flags)
	flags.StringVarP(&opts.Datasource, "datasource", "d", "", "Datasource UID (required unless datasources.mssql is configured)")
	flags.StringVar(&opts.Schema, "schema", "", "Schema the table belongs to (e.g. dbo)")
	flags.StringVar(&opts.Filter, "filter", "", "Only show columns whose name contains this text (case-insensitive)")
	opts.IO.BindListLimit(flags, &opts.Limit, "columns", 0)
}

func (opts *describeTableOpts) Validate() error {
	return opts.IO.Validate()
}

// DescribeTableCmd returns the `describe-table` subcommand for an MSSQL datasource parent.
func DescribeTableCmd(loader *providers.ConfigLoader) *cobra.Command {
	opts := &describeTableOpts{}

	cmd := &cobra.Command{
		Use:   "describe-table TABLE",
		Short: "Describe a MSSQL table",
		Long: `List the columns of the specified table from INFORMATION_SCHEMA.COLUMNS,
reporting name, data type, nullability, max length, and default. Disambiguate a
table that exists in multiple schemas with a schema-qualified name
(SCHEMA.TABLE) or the --schema flag.

INFORMATION_SCHEMA is per-database, so this only sees tables in the
datasource's configured database — it cannot describe a table in another
database on the same server.`,
		Example: `
  # Describe a table
  gcx datasources mssql describe-table WORLD_DATA

  # Restrict to a schema (equivalent forms)
  gcx datasources mssql describe-table dbo.WORLD_DATA
  gcx datasources mssql describe-table WORLD_DATA --schema dbo

  # Output as JSON
  gcx datasources mssql describe-table WORLD_DATA -o json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}
			if cmd.Flags().Changed("schema") && opts.Schema == "" {
				return errors.New("--schema must not be empty")
			}

			// Accept a schema-qualified table (e.g. "dbo.WORLD_DATA"); the
			// schema segment is equivalent to passing --schema.
			schemaFromName, table, err := mssql.SplitSchemaQualifiedTable(args[0])
			if err != nil {
				return err
			}
			if table == "" {
				return errors.New("table name is required")
			}
			schema := opts.Schema
			if schemaFromName != "" {
				// Only a genuine conflict is an error — an agent that habitually
				// passes --schema and also copies a qualified name out of
				// list-tables output should not hit an error when both agree.
				if schema != "" && schema != schemaFromName {
					return errors.New("specify the schema in the table name (SCHEMA.TABLE) or via --schema, not both")
				}
				schema = schemaFromName
			}

			if err := mssql.ValidateIdentifier(table, "table"); err != nil {
				return err
			}
			if err := mssql.ValidateIdentifier(schema, "schema"); err != nil {
				return err
			}

			ctx := cmd.Context()
			cfgCtx, cfg, err := dsquery.LoadContextAndConfig(ctx, loader)
			if err != nil {
				return err
			}

			// Resolve datasource UID from -d flag, config, or Grafana auto-discovery.
			datasourceUID, _, err := dsquery.ResolveValidateAndSaveDatasource(ctx, loader, opts.Datasource, cfgCtx, cfg, "mssql")
			if err != nil {
				return err
			}

			top := ""
			if opts.Limit > 0 {
				top = fmt.Sprintf("TOP (%d) ", opts.Limit+1)
			}
			sql := fmt.Sprintf(
				"SELECT "+top+"COLUMN_NAME, DATA_TYPE, IS_NULLABLE, CHARACTER_MAXIMUM_LENGTH, COLUMN_DEFAULT FROM INFORMATION_SCHEMA.COLUMNS WHERE TABLE_NAME = '%s'",
				mssql.EscapeSQLString(table),
			)
			if schema != "" {
				sql += fmt.Sprintf(" AND TABLE_SCHEMA = '%s'", mssql.EscapeSQLString(schema))
			}
			if clause := metadataFilterClause("COLUMN_NAME", opts.Filter); clause != "" {
				sql += " AND " + clause
			}
			sql += " ORDER BY ORDINAL_POSITION"

			client, err := mssql.NewClient(cfg)
			if err != nil {
				return fmt.Errorf("failed to create client: %w", err)
			}

			resp, err := client.Query(ctx, datasourceUID, mssql.QueryRequest{RawSQL: sql})
			if err != nil {
				return fmt.Errorf("query failed: %w", err)
			}

			// Surface any server-side plugin notices (e.g. "Results have been
			// limited to N ..."); this command injects no cap of its own, so
			// capped/eff/maxLimit are all zero.
			dsquery.SurfaceRowLimits(cmd.ErrOrStderr(), resp, false, 0, 0)
			warnIfMetadataTruncated(cmd.ErrOrStderr(), resp, "columns", opts.Limit)

			return opts.IO.Encode(cmd.OutOrStdout(), resp)
		},
	}

	cmd.Annotations = map[string]string{
		agent.AnnotationTokenCost: "small",
		agent.AnnotationLLMHint:   `gcx datasources mssql describe-table WORLD_DATA --schema dbo --filter SUBSTRING -o json`,
	}

	opts.setup(cmd.Flags())
	return cmd
}
