package postgres

import (
	"errors"
	"fmt"
	"strings"

	"github.com/grafana/gcx/internal/agent"
	dsquery "github.com/grafana/gcx/internal/datasources/query"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/query/postgres"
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

// splitTableArg resolves a possibly schema-qualified TABLE argument
// (schema.table, the Postgres idiom) against the --schema flag, returning
// the effective schema and bare table name.
func splitTableArg(arg, schemaFlag string) (string, string, error) {
	parts := strings.Split(arg, ".")
	switch {
	case len(parts) == 1:
		return schemaFlag, arg, nil
	case len(parts) == 2 && parts[0] != "" && parts[1] != "":
		if schemaFlag != "" && schemaFlag != parts[0] {
			return "", "", fmt.Errorf("schema %q from the table argument conflicts with --schema %q", parts[0], schemaFlag)
		}
		return parts[0], parts[1], nil
	default:
		return "", "", fmt.Errorf("invalid table %q: use TABLE or SCHEMA.TABLE", arg)
	}
}

func (opts *describeTableOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterCSV(&opts.IO)
	dsquery.RegisterCodecs(&opts.IO, false)
	opts.IO.BindFlags(flags)
	flags.StringVarP(&opts.Datasource, "datasource", "d", "", "Datasource UID (required unless datasources.postgres is configured)")
	flags.StringVar(&opts.Schema, "schema", "", "Schema of the table (exact match, case-sensitive; defaults to all schemas)")
	flags.StringVar(&opts.Filter, "filter", "", "Only show columns whose name contains this text (case-insensitive)")
	opts.IO.BindListLimit(flags, &opts.Limit, "columns", 0)
}

func (opts *describeTableOpts) Validate() error {
	return opts.IO.Validate()
}

// DescribeTableCmd returns the `describe-table` subcommand for a PostgreSQL datasource parent.
func DescribeTableCmd(loader *providers.ConfigLoader) *cobra.Command {
	opts := &describeTableOpts{}

	cmd := &cobra.Command{
		Use:   "describe-table TABLE",
		Short: "Show the columns of a PostgreSQL table",
		Long: `Show the columns of a PostgreSQL table: name, data type, nullability, and default.

The table can be schema-qualified (schema.table); otherwise use --schema to
disambiguate when the same table name exists in multiple schemas.`,
		Example: `
  # Describe a table
  gcx datasources postgres describe-table orders --filter SUBSTRING -d UID

  # Disambiguate by schema
  gcx datasources postgres describe-table public.orders
  gcx datasources postgres describe-table orders --schema public

  # Output as JSON
  gcx datasources postgres describe-table orders -o json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}

			if cmd.Flags().Changed("schema") && opts.Schema == "" {
				return errors.New("--schema must not be empty")
			}

			schema, table, err := splitTableArg(args[0], opts.Schema)
			if err != nil {
				return err
			}
			if err := postgres.ValidateIdentifier(table, "table"); err != nil {
				return err
			}
			if err := postgres.ValidateIdentifier(schema, "schema"); err != nil {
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

			sql := fmt.Sprintf(
				"SELECT table_schema AS schema, column_name AS name, data_type AS type, is_nullable AS nullable, column_default AS default FROM information_schema.columns WHERE table_name = '%s'",
				postgres.EscapeSQLString(table),
			)
			if schema != "" {
				sql += fmt.Sprintf(" AND table_schema = '%s'", postgres.EscapeSQLString(schema))
			} else {
				// Same system-schema exclusion as list-tables, so an unscoped
				// describe never returns pg_catalog/information_schema columns.
				sql += " AND table_schema NOT IN ('pg_catalog', 'information_schema')"
			}
			if clause := metadataFilterClause("column_name", opts.Filter); clause != "" {
				sql += " AND " + clause
			}
			sql += " ORDER BY table_schema, ordinal_position"
			if opts.Limit > 0 {
				sql += fmt.Sprintf(" LIMIT %d", opts.Limit+1)
			}

			client, err := postgres.NewClient(cfg)
			if err != nil {
				return fmt.Errorf("failed to create client: %w", err)
			}

			resp, err := client.Query(ctx, datasourceUID, postgres.QueryRequest{RawSQL: sql})
			if err != nil {
				return fmt.Errorf("query failed: %w", err)
			}

			warnIfMetadataTruncated(cmd.ErrOrStderr(), resp, "columns", opts.Limit)

			if len(resp.Rows) == 0 {
				if schema != "" {
					return fmt.Errorf("table %q not found in schema %q", table, schema)
				}
				return fmt.Errorf("table %q not found", table)
			}

			return opts.IO.Encode(cmd.OutOrStdout(), resp)
		},
	}

	cmd.Annotations = map[string]string{
		agent.AnnotationTokenCost: "small",
		agent.AnnotationLLMHint:   `gcx datasources postgres describe-table orders --filter SUBSTRING -d UID`,
	}

	opts.setup(cmd.Flags())

	return cmd
}
