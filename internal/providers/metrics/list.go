package metrics

import (
	"fmt"
	"strings"

	dsquery "github.com/grafana/gcx/internal/datasources/query"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/query/prometheus"
	promparser "github.com/prometheus/prometheus/promql/parser"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type listOpts struct {
	IO         cmdio.Options
	Datasource string
	Match      []string
	Prefix     string
	Suffix     string
	Contains   string
	Limit      int
}

func (opts *listOpts) setup(flags *pflag.FlagSet) {
	opts.IO.RegisterCustomCodec("table", &prometheus.SingleColumnTableCodec{
		Header: "METRIC",
		Rows: func(data any) ([]string, bool) {
			result, ok := data.(*metricNamesListResult)
			if !ok {
				return nil, false
			}
			return result.Data, true
		},
	})
	opts.IO.DefaultFormat("table")
	opts.IO.BindFlags(flags)

	flags.StringVarP(&opts.Datasource, "datasource", "d", "", "Datasource UID (required unless datasources.prometheus is configured)")
	flags.StringArrayVar(&opts.Match, "match", nil, "Series selector(s) to scope results; repeatable (repeated selectors combine as a union, per the Prometheus match[] API)")
	flags.StringVar(&opts.Prefix, "prefix", "", "Only include names starting with this string (case-sensitive)")
	flags.StringVar(&opts.Suffix, "suffix", "", "Only include names ending with this string (case-sensitive)")
	flags.StringVar(&opts.Contains, "contains", "", "Only include names containing this string (case-sensitive)")
	// Cheaply complete source (the fetch always returns the full name set),
	// so the limit is purely a display trim; the default cap keeps the
	// command's advertised small token cost honest.
	opts.IO.BindListLimit(flags, &opts.Limit, "metric names", 100)
}

func (opts *listOpts) Validate() error {
	return opts.IO.Validate()
}

// filterMetricNames returns the names passing every configured name filter.
// Filters combine with AND. The result is always a non-nil slice so the
// envelope's data field serializes as [] rather than null regardless of
// which filter flags were passed.
func filterMetricNames(names []string, prefix, suffix, contains string) []string {
	if prefix == "" && suffix == "" && contains == "" {
		if names == nil {
			return []string{}
		}
		return names
	}

	filtered := make([]string, 0, len(names))
	for _, name := range names {
		if prefix != "" && !strings.HasPrefix(name, prefix) {
			continue
		}
		if suffix != "" && !strings.HasSuffix(name, suffix) {
			continue
		}
		if contains != "" && !strings.Contains(name, contains) {
			continue
		}
		filtered = append(filtered, name)
	}
	return filtered
}

func listCmd(loader *providers.ConfigLoader) *cobra.Command {
	opts := &listOpts{}

	cmd := &cobra.Command{
		Use:   "list-names",
		Short: "List metric names",
		Long: "List metric names from a Prometheus datasource via the label values endpoint for `__name__`.\n" +
			"Scope the server-side lookup with --match selectors; filter names client-side\n" +
			"with --prefix, --suffix, and --contains, which combine with AND.\n" +
			"Output is capped at 100 names by default; pass --limit 0 for the full list.\n" +
			"JSON and YAML output is a gcx.list envelope: the names are under .items[].name and\n" +
			".metadata reports whether --limit cut the list (counts.total is the number of names\n" +
			"left after the filters).",
		Args: cobra.NoArgs,
		Example: `
  # List metric names (first 100 by default; use datasource UID, not name)
  gcx metrics list-names -d UID

  # Find cart-related metrics
  gcx metrics list-names -d UID --contains cart

  # Counters only
  gcx metrics list-names -d UID --suffix _total

  # Metrics present on a job
  gcx metrics list-names -d UID --match '{job="api"}'

  # Output as JSON
  gcx metrics list-names -d UID -o json`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}

			// An explicitly empty name filter (typically an unset shell
			// variable, as in --contains "$SVC") would silently read as no
			// filter and answer with unfiltered names; error instead, like
			// the labels command's --metric guard.
			for _, name := range []string{"prefix", "suffix", "contains"} {
				if cmd.Flags().Changed(name) && cmd.Flags().Lookup(name).Value.String() == "" {
					return fmt.Errorf("invalid --%s: value is empty (unset shell variable?)", name)
				}
			}

			// Validate selectors client-side, matching the labels command:
			// a typo fails here with the selector named instead of an opaque
			// proxied 400. Valid selectors are sent exactly as written.
			parser := promparser.NewParser(promparser.Options{})
			for _, sel := range opts.Match {
				if _, err := parser.ParseMetricSelector(sel); err != nil {
					return fmt.Errorf("invalid --match selector %q: %w", sel, err)
				}
			}

			ctx := cmd.Context()

			cfgCtx, cfg, err := dsquery.LoadContextAndConfig(ctx, loader)
			if err != nil {
				return err
			}

			datasourceUID, err := dsquery.ResolveAndSaveDatasource(ctx, loader, opts.Datasource, cfgCtx, cfg, "prometheus")
			if err != nil {
				return err
			}

			client, err := prometheus.NewClient(cfg)
			if err != nil {
				return fmt.Errorf("failed to create client: %w", err)
			}

			resp, err := client.LabelValues(ctx, datasourceUID, "__name__", opts.Match)
			if err != nil {
				return fmt.Errorf("failed to list metric names: %w", err)
			}

			filtered := filterMetricNames(resp.Data, opts.Prefix, opts.Suffix, opts.Contains)

			// Fully-fetched source, so the observed total is exact. Truncation
			// is machine-legible (metadata in the gcx.list envelope) and
			// human-legible (stderr hint), per the list truncation contract.
			names, result := cmdio.CompleteList(filtered, opts.Limit)
			items := make([]cmdio.NamedItem, len(names))
			for i, n := range names {
				items[i] = cmdio.NamedItem{Name: n}
			}
			listOpt := cmdio.ListOptions{FilterFlags: []string{"match", "prefix", "suffix", "contains"}}
			page := cmdio.NewListPage(items, result, cmd.Flags(), listOpt)

			// JSON/YAML get the envelope; the table codec extracts .Data from
			// the display value.
			if err := cmdio.EncodeList(&opts.IO, cmd.OutOrStdout(), page, &metricNamesListResult{Data: names}); err != nil {
				return err
			}
			opts.IO.EmitListPageHint(cmd.ErrOrStderr(), page.Metadata, listOpt)
			return nil
		},
	}

	opts.setup(cmd.Flags())

	return cmd
}

// metricNamesListResult is the display value `gcx metrics list-names` passes
// to the table codec, which extracts .Data to render rows. JSON/YAML never see
// it: they get the gcx.list envelope (see cmdio.EncodeList).
type metricNamesListResult struct {
	Data []string `json:"data" yaml:"data"`
}
