package opensearch

import (
	"fmt"

	"github.com/grafana/gcx/internal/agent"
	dsquery "github.com/grafana/gcx/internal/datasources/query"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/query/opensearch"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const (
	defaultGroupSize = 10
	// maxGroupSize keeps --group-size well under OpenSearch's default
	// search.max_buckets (65536): past that, a terms aggregation fails with
	// too_many_buckets_exception instead of just being expensive. Capping
	// here also gives the truncation warning below a ceiling to name, the
	// same way --limit's maxLimit does for query.
	maxGroupSize = 1000
)

type metricsOpts struct {
	dsquery.SharedOpts

	Datasource string
	Agg        string
	Field      string
	GroupBy    string
	GroupSize  int
	TimeField  string
}

func (opts *metricsOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterCSV(&opts.IO)
	opts.Setup(flags, true)
	opts.SetupStepFlag(flags)
	flags.StringVarP(&opts.Datasource, "datasource", "d", "", "Datasource UID (required unless datasources.opensearch is configured)")
	flags.StringVar(&opts.Agg, "agg", "count", "Metric aggregation: count, avg, sum, min, max, or cardinality")
	flags.StringVar(&opts.Field, "field", "", "Field to aggregate (required unless --agg count)")
	flags.StringVar(&opts.GroupBy, "group-by", "", "Split series by this field's terms (use .keyword for text fields)")
	flags.IntVar(&opts.GroupSize, "group-size", defaultGroupSize, fmt.Sprintf("Max number of series when using --group-by (%d-%d)", 1, maxGroupSize))
	flags.StringVar(&opts.TimeField, "time-field", "", "Time field for the date histogram bucket (defaults to the datasource's configured time field if omitted)")
}

func (opts *metricsOpts) Validate() error {
	if err := opts.SharedOpts.Validate(); err != nil {
		return err
	}
	if opts.GroupSize < 1 || opts.GroupSize > maxGroupSize {
		return fmt.Errorf("--group-size must be between 1 and %d, got %d", maxGroupSize, opts.GroupSize)
	}
	return opensearch.ValidateAgg(opts.Agg, opts.Field)
}

// MetricsCmd returns the `metrics` subcommand for an OpenSearch datasource parent.
func MetricsCmd(loader *providers.ConfigLoader) *cobra.Command {
	opts := &metricsOpts{}
	share := &dsquery.ExploreLinkOpts{}

	cmd := &cobra.Command{
		Use:   "metrics [EXPR]",
		Short: "Aggregate documents over time from an OpenSearch datasource",
		Long: `Run a metric aggregation bucketed by a time histogram, optionally split
into series by a terms field.

EXPR is a Lucene query string scoping the documents; omit it to aggregate all.
Returns (time, value, series) rows. Use --step to control bucket size.
Datasource is resolved from -d flag or datasources.opensearch in your context.
Use --share-link to print the equivalent Grafana Explore URL, or --open to
open it in your browser after the query succeeds.`,
		Example: `
  # Document count over time
  gcx datasources opensearch metrics --since 6h

  # Error count per app
  gcx datasources opensearch metrics 'level:error' --group-by app.keyword --since 6h

  # Average value of a numeric field
  gcx datasources opensearch metrics --agg avg --field duration_ms --since 1h -o json

  # Print a Grafana Explore share link for the executed query
  gcx datasources opensearch metrics 'level:error' --since 6h --share-link

  # Continue the same aggregation in Grafana Explore
  gcx datasources opensearch metrics 'level:error' --since 6h --open`,
		Args: cobra.RangeArgs(0, 1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}

			resolved, err := prepareQuery(cmd, args, loader, &opts.SharedOpts, opts.Datasource)
			if err != nil {
				return err
			}
			return executeMetrics(cmd, opts, resolved, *share)
		},
	}

	cmd.Annotations = map[string]string{
		agent.AnnotationTokenCost: "medium",
		agent.AnnotationLLMHint:   `gcx datasources opensearch metrics 'level:error' --group-by app.keyword --since 6h`,
	}

	opts.setup(cmd.Flags())
	share.Setup(cmd.Flags(), "executed query")

	return cmd
}

// executeMetrics runs the sentinel-wrapped aggregation against an
// already-resolved query and handles output/Explore linking. Split out from
// MetricsCmd's RunE so the sentinel-vs-Explore wiring — which request carries
// the +1, which carries the user-facing group size — can be pinned by a test
// that builds a resolvedQuery directly against a fake HTTP server, without
// needing to fake config loading and datasource resolution just to reach this
// code (mirrors query.go's runQuery/executeQuery split for the same reason).
func executeMetrics(cmd *cobra.Command, opts *metricsOpts, resolved *resolvedQuery, share dsquery.ExploreLinkOpts) error {
	// req carries the user-facing group size — used for the Explore
	// link, so the URL never leaks the sentinel below. sentinelReq is
	// what actually goes on the wire: group-size+1, so a full page of
	// groups back means more groups matched. The sentinel only
	// applies when grouping is active; an ungrouped aggregation is a
	// single continuous series with no "groups" cap to disclose.
	req := opensearch.AggsRequest{
		Query:     resolved.Expr,
		Agg:       opts.Agg,
		Field:     opts.Field,
		GroupBy:   opts.GroupBy,
		GroupSize: opts.GroupSize,
		TimeField: opts.TimeField,
		Start:     resolved.Start,
		End:       resolved.End,
		StepMs:    resolved.StepMs,
	}
	sentinelReq := req
	if opts.GroupBy != "" {
		sentinelReq.GroupSize = opts.GroupSize + 1
	}

	resp, err := resolved.Client.Aggregations(cmd.Context(), resolved.DatasourceUID, sentinelReq)
	if err != nil {
		return fmt.Errorf("query failed: %w", err)
	}
	if opts.GroupBy != "" && opensearch.TruncateSeries(resp, opts.GroupSize) {
		// No ceiling named here (unlike --limit's warning): --group-size's cap
		// is a sanity bound against OpenSearch's default search.max_buckets,
		// not a promise that the max is always reachable. The real bucket
		// count is terms-groups x histogram-buckets-per-group, so a busy,
		// high-cardinality --group-by can still hit too_many_buckets_exception
		// well before --group-size's own ceiling, and telling someone to
		// "raise to 1000" would be misleading in that case.
		cmdio.Warning(cmd.ErrOrStderr(), "showing the top %d groups by count; more groups match — raise --group-size to see more", opts.GroupSize)
	}

	exploreURL := MetricsExploreURL(resolved.Cfg.GrafanaURL, resolved.ExploreBase(&opts.SharedOpts), req)
	unavailableMsg, failedOpenMsg := dsquery.ExploreMessages("metric query")

	return dsquery.EncodeAndHandleExplore(cmd, func() error {
		return opts.IO.Encode(cmd.OutOrStdout(), resp)
	}, share, dsquery.ExploreLink{
		URL:            exploreURL,
		UnavailableMsg: unavailableMsg,
		FailedOpenMsg:  failedOpenMsg,
	})
}
