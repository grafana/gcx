package metrics

import (
	"github.com/grafana/gcx/internal/agent"
	dsprometheus "github.com/grafana/gcx/internal/datasources/prometheus"
	"github.com/grafana/gcx/internal/providers"
	"github.com/spf13/cobra"
)

// SearchCommands returns the `search` subcommand group exposing the
// experimental Prometheus/Mimir search API under the cross-signal `gcx
// metrics` family: metric-names, label-names, label-values, metadata.
//
// metric-names, label-names and label-values don't pass the canonical-verb
// naming gate as children of a group (only "search-*" flat leaves would);
// these three full paths are grandfathered in
// cmd/gcx/root/testdata/non_canonical_command_operations.json as a
// deliberate, maintainer-requested exception, not an oversight. metadata is
// a canonical operation.
func SearchCommands(loader *providers.ConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "search",
		Short: "[experimental] Search for metric names, label names, label values or metric metadata",
		Long: `This command is experimental. It may be removed, or its subcommands, flags and
responses may change without following the normal semantic versioning conventions.

Search for metric names, label names, label values or metric metadata via the experimental search API.

This API is experimental and disabled by default on both self-hosted
Prometheus (requires --enable-feature=search-api) and self-hosted Mimir
(requires -querier.experimental-search-api-enabled).`,
		Annotations: map[string]string{
			agent.AnnotationStability: agent.StabilityExperimental,
		},
	}

	cmd.AddCommand(searchMetricNamesCmd(loader), searchLabelNamesCmd(loader), searchLabelValuesCmd(loader), searchMetadataCmd(loader))

	return cmd
}

// The leaves reuse the datasources/prometheus constructors, keeping their
// flags, validation and annotations, and only rewrite the name, Long help,
// examples and LLM hint to the metrics path.

func searchMetricNamesCmd(loader *providers.ConfigLoader) *cobra.Command {
	c := dsprometheus.SearchMetricNamesCmd(loader)
	c.Use = "metric-names [EXPR]"
	c.Example = `
  # Search metric names (configured default datasource)
  gcx metrics search metric-names 'query AND inflight'

  # Search metric names seen in the last 7 days (default: the last hour)
  gcx metrics search metric-names 'query AND inflight' --since 7d

  # Refine search algorithm
  gcx metrics search metric-names 'query AND inflight' --algorithm=subsequence --threshold=85

  # Limit result sets and control ordering
  gcx metrics search metric-names '(query OR ingest) AND inflight' --limit=10 --sort-by=alpha --sort-dir=dsc

  # Include relevance score and metric metadata
  gcx metrics search metric-names http --include-score --include-metadata

  # Get the next page with the next_cursor of the previous page
  gcx metrics search metric-names --cursor CURSOR

  # Match either term on older servers that ignore EXPR
  gcx metrics search metric-names --search-deprecated http --search-deprecated grpc

  # Output as JSON
  gcx metrics search metric-names http -o json`
	c.Annotations[agent.AnnotationLLMHint] = "gcx metrics search metric-names EXPR --algorithm=substring_left -o json"
	return c
}

func searchLabelNamesCmd(loader *providers.ConfigLoader) *cobra.Command {
	c := dsprometheus.SearchLabelNamesCmdFor(loader, "gcx metrics labels")
	c.Use = "label-names [EXPR]"
	c.Example = `
  # Search label names (configured default datasource)
  gcx metrics search label-names job

  # Search for label names on series matching a selector
  gcx metrics search label-names job --match '{job="api"}'

  # Search for label names on a given metric
  gcx metrics search label-names namespace --metric http_requests_total

  # Search for label names across a range of metrics
  gcx metrics search label-names namespace --metric-regex '.*kube.*'

  # Search label names seen in the last 7 days (default: the last hour)
  gcx metrics search label-names job --since 7d

  # Output as JSON
  gcx metrics search label-names job -o json`
	c.Annotations[agent.AnnotationLLMHint] = "gcx metrics search label-names EXPR --algorithm=substring_left -o json"
	return c
}

func searchLabelValuesCmd(loader *providers.ConfigLoader) *cobra.Command {
	c := dsprometheus.SearchLabelValuesCmd(loader)
	c.Use = "label-values LABEL [EXPR]"
	c.Long = dsprometheus.SearchLabelValuesLong("gcx metrics labels")
	c.Example = `
  # List values of the "job" label (configured default datasource)
  gcx metrics search label-values job

  # Search values of the "job" label
  gcx metrics search label-values job 'ingest OR query'

  # List "job" label values present on a specific metric
  gcx metrics search label-values job --metric http_requests_total

  # List "job" label values present on a range of metrics
  gcx metrics search label-values job --metric-regex '.*kube.*'

  # Search "pod" label values on series matching a selector
  gcx metrics search label-values pod ingester --match '{namespace="mimir"}'

  # List "job" label values seen in the last 7 days (default: the last hour)
  gcx metrics search label-values job --since 7d

  # Refine search algorithm
  gcx metrics search label-values job 'ingest OR query' --algorithm=subsequence --threshold=85

  # Limit result sets and control ordering
  gcx metrics search label-values job 'ingest OR query' --limit=10 --sort-by=alpha --sort-dir=dsc

  # Include relevance score
  gcx metrics search label-values job 'ingest OR query' --include-score

  # Get the next page of a "job" label value search, with the next_cursor of the previous page
  gcx metrics search label-values job --cursor CURSOR

  # Match either term on older servers that ignore EXPR
  gcx metrics search label-values job --search-deprecated ingest --search-deprecated query

  # Output as JSON
  gcx metrics search label-values job ingest -o json`
	c.Annotations[agent.AnnotationLLMHint] = "gcx metrics search label-values LABEL EXPR --algorithm=substring_left -o json"
	return c
}

func searchMetadataCmd(loader *providers.ConfigLoader) *cobra.Command {
	c := dsprometheus.SearchMetadataCmd(loader)
	c.Use = "metadata [EXPR]"
	c.Long = dsprometheus.SearchMetadataLong("gcx metrics metadata")
	c.Example = `
  # Match both terms in an expression (configured default datasource)
  gcx metrics search metadata 'query_scheduler AND queue'

  # Match either term in an expression, case-sensitive, at most 20 results
  gcx metrics search metadata 'query_scheduler OR reservations' --case-sensitive --limit 20

  # Exclude a term that has a space
  gcx metrics search metadata 'query_scheduler AND NOT "query component"'

  # Group terms with parentheses
  gcx metrics search metadata 'query_scheduler AND (cancelled OR enqueue)'

  # Get the next page with the next_cursor of the previous page
  gcx metrics search metadata --cursor CURSOR

  # Output as JSON
  gcx metrics search metadata query_scheduler -o json`
	c.Annotations[agent.AnnotationLLMHint] = "gcx metrics search metadata EXPR -o json"
	return c
}
