package tempo

import (
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/grafana/gcx/internal/agent"
	dsquery "github.com/grafana/gcx/internal/datasources/query"
	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/query/tempo"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type labelsOpts struct {
	dsquery.TimeRangeOpts

	IO         cmdio.Options
	Datasource string
	Label      string
	Scope      string
	Query      string
	LLM        bool
}

func (opts *labelsOpts) setup(flags *pflag.FlagSet) {
	opts.IO.RegisterCustomCodec("table", &tempoLabelsTableCodec{})
	opts.IO.DefaultFormat("table")
	opts.IO.BindFlags(flags)

	flags.StringVarP(&opts.Datasource, "datasource", "d", "", "Datasource UID (required unless datasources.tempo is configured)")
	flags.StringVarP(&opts.Label, "label", "l", "", "Get values for this label (omit to list all labels)")
	flags.StringVar(&opts.Scope, "scope", "", "Tag scope filter (resource, span, event, link, instrumentation)")
	flags.StringVarP(&opts.Query, "query", "q", "", "TraceQL query to filter labels")
	flags.BoolVar(&opts.LLM, "llm", false, "[experimental] Request LLM-friendly label values format by sending the 'Accept: application/vnd.grafana.llm' header. Falls back to default JSON (requires --label)")
	opts.SetupTimeFlags(flags)
}

func (opts *labelsOpts) Validate() error {
	if err := opts.IO.Validate(); err != nil {
		return err
	}
	if opts.LLM && opts.Label == "" {
		return errors.New("--llm requires --label")
	}
	return tempo.ValidateTagScope(opts.Scope)
}

// LabelsCmd returns the `labels` subcommand for Tempo tag/label discovery.
// It also registers `tags` as a non-deprecated alias.
func LabelsCmd(loader *providers.ConfigLoader) *cobra.Command {
	opts := &labelsOpts{}

	cmd := &cobra.Command{
		Use:     "labels",
		Aliases: []string{"tags"},
		Short:   "List trace labels or label values",
		Long: `List all trace labels or get values for a specific label from a Tempo datasource.

When -l/--label is provided, returns values for that label.
When -l is omitted, returns all label names.

Datasource is resolved from -d flag or datasources.tempo in your context.

Without --from/--to or --since, no time range is sent and Tempo searches
only recent data. Set a range to find labels from older traces.

Experimental: --llm requests label values in a new LLM-friendly JSON format by
sending the "Accept: application/vnd.grafana.llm" header. Datasources that do
not support this format return the standard response.`,
		Example: `
  # List all labels
  gcx datasources tempo labels -d UID

  # Get values for a specific label
  gcx datasources tempo labels -d UID -l service.name

  # Get LLM-friendly values for a specific label
  gcx datasources tempo labels -d UID -l service.name --llm -o json

  # Using the tags alias
  gcx datasources tempo tags -d UID -l service.name

  # Filter by scope
  gcx datasources tempo labels -d UID -l service.name --scope span

  # Filter with a TraceQL query
  gcx datasources tempo labels -d UID -q '{ span.http.status_code >= 500 }'

  # Get label values for a past incident window
  gcx datasources tempo labels -d UID -l service.name --from 2026-01-01T10:00:00Z --to 2026-01-01T12:00:00Z

  # List labels seen in the last 24 hours
  gcx datasources tempo labels -d UID --since 24h

  # Output as JSON
  gcx datasources tempo labels -d UID -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}
			start, end, err := opts.ResolveTimeRange(cmd, time.Now())
			if err != nil {
				return err
			}
			// Tempo reads Unix 0 as "not set", so it cannot search a range
			// that ends at or before the epoch.
			if !end.IsZero() && !end.After(time.Unix(0, 0)) {
				return gcxerrors.NewCommandUsageError(cmd, "", errors.New("invalid --to time: Tempo cannot search a range that ends at or before 1970-01-01T00:00:00Z"))
			}

			ctx := cmd.Context()

			// Resolve datasource UID from -d flag, config, or Grafana auto-discovery.
			cfgCtx, cfg, err := dsquery.LoadContextAndConfig(ctx, loader)
			if err != nil {
				return err
			}

			datasourceUID, err := dsquery.ResolveAndSaveDatasource(ctx, loader, opts.Datasource, cfgCtx, cfg, "tempo")
			if err != nil {
				return err
			}

			client, err := tempo.NewClient(cfg)
			if err != nil {
				return fmt.Errorf("failed to create client: %w", err)
			}

			// When -l is set, get values for that label; otherwise list all labels.
			if opts.Label != "" {
				resp, err := client.TagValues(ctx, datasourceUID, tempo.TagValuesRequest{
					Tag:       opts.Label,
					Scope:     opts.Scope,
					Query:     opts.Query,
					LLMFormat: opts.LLM,
					Start:     start,
					End:       end,
				})
				if err != nil {
					return fmt.Errorf("failed to get label values: %w", err)
				}

				if opts.IO.OutputFormat == "table" {
					return tempo.FormatTagValuesTable(cmd.OutOrStdout(), resp)
				}

				return opts.IO.Encode(cmd.OutOrStdout(), resp)
			}

			resp, err := client.Tags(ctx, datasourceUID, tempo.TagsRequest{
				Scope: opts.Scope,
				Query: opts.Query,
				Start: start,
				End:   end,
			})
			if err != nil {
				return fmt.Errorf("failed to get labels: %w", err)
			}

			if opts.IO.OutputFormat == "table" {
				return tempo.FormatTagsTable(cmd.OutOrStdout(), resp)
			}

			return opts.IO.Encode(cmd.OutOrStdout(), resp)
		},
	}

	cmd.Annotations = map[string]string{
		agent.AnnotationTokenCost: "small",
		agent.AnnotationLLMHint:   "gcx datasources tempo labels -d UID -o json",
	}

	opts.setup(cmd.Flags())

	return cmd
}

// tempoLabelsTableCodec renders either TagsResponse or TagValuesResponse as a table.
type tempoLabelsTableCodec struct{}

func (c *tempoLabelsTableCodec) Format() format.Format {
	return "table"
}

func (c *tempoLabelsTableCodec) Encode(w io.Writer, data any) error {
	switch resp := data.(type) {
	case *tempo.TagsResponse:
		return tempo.FormatTagsTable(w, resp)
	case *tempo.TagValuesResponse:
		return tempo.FormatTagValuesTable(w, resp)
	default:
		return errors.New("invalid data type for tempo labels table codec")
	}
}

func (c *tempoLabelsTableCodec) Decode(io.Reader, any) error {
	return errors.New("tempo labels table codec does not support decoding")
}
