package athena

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/grafana/gcx/internal/agent"
	dsquery "github.com/grafana/gcx/internal/datasources/query"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/query/athena"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type listDatabasesOpts struct {
	IO         cmdio.Options
	Datasource string
	Region     string
	Catalog    string
	Filter     string
	Limit      int
}

func (opts *listDatabasesOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterCSV(&opts.IO)
	dsquery.RegisterCodecs(&opts.IO, false)
	opts.IO.BindFlags(flags)
	flags.StringVarP(&opts.Datasource, "datasource", "d", "", "Datasource UID (required unless datasources.athena is configured)")
	flags.StringVar(&opts.Region, "region", "", "AWS region override")
	flags.StringVar(&opts.Catalog, "catalog", "", "Data catalog to query")
	flags.StringVar(&opts.Filter, "filter", "", "Only show databases whose name contains this text (case-insensitive)")
	opts.IO.BindListLimit(flags, &opts.Limit, "databases", athena.DiscoveryRowLimit)
}

func (opts *listDatabasesOpts) Validate() error {
	return opts.IO.Validate()
}

// ListDatabasesCmd returns the `list-databases` subcommand for an Athena datasource parent.
func ListDatabasesCmd(loader *providers.ConfigLoader) *cobra.Command {
	opts := &listDatabasesOpts{}

	cmd := &cobra.Command{
		Use:   "list-databases",
		Short: "List databases in an Athena data catalog",
		Long: `List the databases in an Athena data catalog.

--filter keeps only databases whose name contains the given text, matched literally
and case-insensitively. The Athena resource API has no name filter, so the
filter and --limit are applied by gcx after the full list is fetched. By
default every match is returned; with --limit N at most N are, and
.metadata (and a stderr hint) says when more matched. JSON and YAML output is a
gcx.list envelope whose .items are objects with a "name" field.`,
		Example: `
  # List databases in the default catalog
  gcx datasources athena list-databases -d UID --catalog AwsDataCatalog

  # Find databases by name, at most 20
  gcx datasources athena list-databases -d UID --catalog AwsDataCatalog --filter prod --limit 20

  # With region override
  gcx datasources athena list-databases -d UID --catalog AwsDataCatalog --region us-east-1`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}

			ctx := cmd.Context()
			cfgCtx, cfg, err := dsquery.LoadContextAndConfig(ctx, loader)
			if err != nil {
				return err
			}

			// Resolve datasource UID from -d flag, config, or Grafana auto-discovery.
			datasourceUID, _, err := dsquery.ResolveValidateAndSaveDatasource(ctx, loader, opts.Datasource, cfgCtx, cfg, "athena")
			if err != nil {
				return err
			}

			client, err := athena.NewClient(cfg)
			if err != nil {
				return fmt.Errorf("failed to create client: %w", err)
			}

			body := map[string]string{}
			if opts.Region != "" {
				body["region"] = opts.Region
			}
			if opts.Catalog != "" {
				body["catalog"] = opts.Catalog
			}

			data, err := client.Resource(ctx, datasourceUID, "/databases", body)
			if err != nil {
				return err
			}

			var databases []string
			if err := json.Unmarshal(data, &databases); err != nil {
				return fmt.Errorf("failed to parse response: %w", err)
			}

			databases, result := filterAndLimit(databases, opts.Filter, opts.Limit)

			return encodeStringList(cmd.OutOrStdout(), cmd.ErrOrStderr(), &opts.IO, cmd.Flags(), os.Args, databases, "DATABASE", result)
		},
	}

	cmd.Annotations = map[string]string{
		agent.AnnotationTokenCost: "small",
		agent.AnnotationLLMHint:   `gcx datasources athena list-databases --filter SUBSTRING -d UID --catalog AwsDataCatalog -o json`,
	}

	opts.setup(cmd.Flags())
	return cmd
}
