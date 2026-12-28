package prometheus

import (
	"fmt"
	"time"

	"github.com/grafana/gcx/internal/agent"
	dsquery "github.com/grafana/gcx/internal/datasources/query"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/query/prometheus"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type labelsOpts struct {
	dsquery.TimeRangeOpts

	IO          cmdio.Options
	Datasource  string
	Label       string
	Metric      string
	MetricRegex string
	Match       []string
}

func (opts *labelsOpts) setup(flags *pflag.FlagSet) {
	opts.IO.RegisterCustomCodec("table", &prometheus.SingleColumnTableCodec{
		Header: "LABEL",
		Rows: func(data any) ([]string, bool) {
			resp, ok := data.(*prometheus.LabelsResponse)
			if !ok {
				return nil, false
			}
			return resp.Data, true
		},
	})
	opts.IO.DefaultFormat("table")
	opts.IO.BindFlags(flags)

	flags.StringVarP(&opts.Datasource, "datasource", "d", "", "Datasource UID (required unless datasources.prometheus is configured)")
	flags.StringVarP(&opts.Label, "label", "l", "", "Get values for this label (omit to list all labels)")
	flags.StringVar(&opts.Metric, "metric", "", "Only results from series of this metric (narrows every --match selector); mutually exclusive with --metric-regex")
	flags.StringVar(&opts.MetricRegex, "metric-regex", "", `Only results from series whose metric name matches this regex (narrows every --match selector). Used exactly as given. To match all metric names which contain "kube" use ".*kube.*". Mutually exclusive with --metric`)
	flags.StringArrayVar(&opts.Match, "match", nil, "Series selector(s) to scope results; repeatable (repeated selectors combine as a union, per the Prometheus match[] API)")
	opts.SetupTimeFlags(flags)
}

// selectors returns the match[] selectors to send. When --metric or
// --metric-regex is set it is folded into every --match selector as a __name__
// matcher, so it always narrows. Repeated --match selectors remain a union: the
// Prometheus API returns results from series matching any match[] parameter.
func (opts *labelsOpts) selectors() ([]string, error) {
	nameMatcher, flagName, err := resolveNameMatcher(opts.Metric, opts.MetricRegex)
	if err != nil {
		return nil, err
	}
	return foldNameMatcherSelector(flagName, nameMatcher, opts.Match)
}

// validationError returns err as a usage error, exit 2, when --metric-regex
// is given. Without --metric-regex, err stays a plain error, exit 1, as in
// the releases before --metric-regex, so scripts that check the exit code
// keep working.
func (opts *labelsOpts) validationError(cmd *cobra.Command, err error) error {
	if cmd.Flags().Changed("metric-regex") {
		return gcxerrors.NewCommandUsageError(cmd, "", err)
	}
	return err
}

func (opts *labelsOpts) Validate() error {
	if err := opts.IO.Validate(); err != nil {
		return err
	}
	return opts.ValidateTimeRange()
}

const labelsDescription = `List all labels or get values for a specific label from a Prometheus datasource.

Without --from/--to or --since, no time range is sent and the backend uses its
default window. On Prometheus that is all stored data, which can include
series that stopped long ago.`

// LabelsLong returns the Long help of the labels command.
// labelNamesSearchCmd and labelValuesSearchCmd are the search commands on the
// same command path.
func LabelsLong(labelNamesSearchCmd, labelValuesSearchCmd string) string {
	return labelsDescription + `

When you know part of a label name or label value, use
'` + labelNamesSearchCmd + `' or '` + labelValuesSearchCmd + `' instead.
Those commands accept search expressions: terms combined with AND, OR, NOT and
parentheses. The server returns only the matching results, ordered by
relevance with the closest match first.
Those commands are experimental and only available on servers which have
enabled the search endpoint.`
}

func LabelsCmd(loader *providers.ConfigLoader) *cobra.Command {
	cmd := LabelsCmdWithDefault(loader, "")
	cmd.Long = LabelsLong("gcx datasources prometheus search-label-names", "gcx datasources prometheus search-label-values")
	return cmd
}

// LabelsCmdWithDefault returns the labels command with a fallback datasource
// UID used when --datasource is not provided. Pass "" for no default.
func LabelsCmdWithDefault(loader *providers.ConfigLoader, defaultDS string) *cobra.Command {
	opts := &labelsOpts{}

	cmd := &cobra.Command{
		Use:   "labels",
		Short: "List labels or label values",
		Args:  cobra.NoArgs,
		Long:  labelsDescription,
		Example: `
	# List all labels (use datasource UID, not name)
	gcx datasources prometheus labels -d UID

	# Get values for a specific label
	gcx datasources prometheus labels -d UID --label job

	# List labels present on a metric
	gcx datasources prometheus labels -d UID --metric http_requests_total

	# Get values a label takes on a metric
	gcx datasources prometheus labels -d UID --metric http_requests_total --label job

	# List labels present on metrics whose name matches a regex
	gcx datasources prometheus labels -d UID --metric-regex '.*http_requests.*'

	# Scope with an arbitrary series selector
	gcx datasources prometheus labels -d UID --match '{job="api"}'

	# Only labels on series seen in the last hour
	gcx datasources prometheus labels -d UID --since 1h

	# Get label values for a past incident window
	gcx datasources prometheus labels -d UID --label job --from 2026-01-01T10:00:00Z --to 2026-01-01T12:00:00Z

	# Output as JSON
	gcx datasources prometheus labels -d UID -o json`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.RejectEmptyTimeFlags(cmd.Flags()); err != nil {
				return err
			}
			if err := opts.Validate(); err != nil {
				return err
			}

			// An explicitly empty --metric, --metric-regex or --label
			// (typically an unset shell variable, as in --metric "$METRIC")
			// would silently answer a different question than the one asked:
			// --metric "" and --metric-regex "" drop scoping, --label ""
			// returns label names instead of label values, in the same
			// response shape. Error instead.
			if err := rejectExplicitlyEmptyFlags(cmd, "metric", "metric-regex", "label"); err != nil {
				return opts.validationError(cmd, err)
			}

			selectors, err := opts.selectors()
			if err != nil {
				return opts.validationError(cmd, err)
			}

			start, end, err := opts.ParseTimeRange(time.Now())
			if err != nil {
				return err
			}

			ctx := cmd.Context()

			cfgCtx, cfg, err := dsquery.LoadContextAndConfig(ctx, loader)
			if err != nil {
				return err
			}

			effectiveDS := opts.Datasource
			if effectiveDS == "" {
				effectiveDS = defaultDS
			}

			datasourceUID, err := dsquery.ResolveAndSaveDatasource(ctx, loader, effectiveDS, cfgCtx, cfg, "prometheus")
			if err != nil {
				return err
			}

			client, err := prometheus.NewClient(cfg)
			if err != nil {
				return fmt.Errorf("failed to create client: %w", err)
			}

			if opts.Label != "" {
				resp, err := client.LabelValues(ctx, datasourceUID, opts.Label, selectors, start, end)
				if err != nil {
					return fmt.Errorf("failed to get label values: %w", err)
				}

				return opts.IO.Encode(cmd.OutOrStdout(), resp)
			}

			resp, err := client.Labels(ctx, datasourceUID, selectors, start, end)
			if err != nil {
				return fmt.Errorf("failed to get labels: %w", err)
			}

			return opts.IO.Encode(cmd.OutOrStdout(), resp)
		},
	}

	cmd.Annotations = map[string]string{
		agent.AnnotationTokenCost: "small",
		agent.AnnotationLLMHint:   "gcx datasources prometheus labels -d UID -o json",
	}

	opts.setup(cmd.Flags())

	return cmd
}
