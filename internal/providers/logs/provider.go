package logs

import (
	dsloki "github.com/grafana/gcx/internal/datasources/loki"
	"github.com/grafana/gcx/internal/providers"
	adaptivelogs "github.com/grafana/gcx/internal/providers/logs/adaptive"
	logsarchive "github.com/grafana/gcx/internal/providers/logs/archive"
	"github.com/grafana/gcx/internal/resources/adapter"
	"github.com/grafana/gcx/internal/signals"
	"github.com/spf13/cobra"
)

func init() { //nolint:gochecknoinits // Self-registration pattern (like database/sql drivers).
	providers.Register(&Provider{})
}

// Provider manages Loki datasource queries and Adaptive Logs.
type Provider struct{}

func (p *Provider) descriptor() signals.Descriptor {
	return signals.Descriptor{
		Name:  "logs",
		Short: p.ShortDesc(),
		Commands: []signals.CommandSpec{
			{
				Build:     dsloki.QueryCmd,
				TokenCost: "medium",
				LLMHint:   `gcx logs query -d abc123 '{job="grafana"}' -o json`,
				Example: `
  # Query logs using configured default datasource
  gcx logs query '{job="varlogs"}'

  # Query with explicit datasource UID
  gcx logs query -d abc123 '{job="varlogs"} |= "error"'

  # Print a Grafana Explore share link for the query
  gcx logs query '{job="varlogs"}' --share-link

  # Log volume over time, colored by level
  gcx logs query -d abc123 '{job="varlogs"}' -o graph

  # Logs for a trace (candidate queries are discovered automatically)
  gcx logs query -d abc123 --trace-id 0000000000000000237857c3f3e35e37

  # Logs for a trace, narrowed to a service and a span
  gcx logs query -d abc123 --trace-id 0000000000000000237857c3f3e35e37 --trace-service app --span-id 46be9af5ba3e6a15 --since 6h

  # Raw line bodies only
  gcx logs query -d abc123 '{job="varlogs"}' -o raw

  # Output as JSON
  gcx logs query -d abc123 '{job="varlogs"}' -o json`,
			},
			{
				Build:     dsloki.MetricsCmd,
				TokenCost: "medium",
				LLMHint:   `gcx logs metrics -d abc123 'rate({job="grafana"}[5m])' --since 1h -o json`,
				Example: `
  # Run a metric query over logs
  gcx logs metrics -d UID 'rate({job="grafana"}[5m])' --since 1h

  # Print a Grafana Explore share link for the query
  gcx logs metrics 'rate({job="grafana"}[5m])' --share-link

  # Output as JSON
  gcx logs metrics -d UID 'rate({job="grafana"}[5m])' --since 1h -o json`,
			},
			{
				Build:     dsloki.LabelsCmd,
				TokenCost: "small",
				LLMHint:   "gcx logs labels -d abc123 -o json",
				Example: `
  # List all labels (use datasource UID, not name)
  gcx logs labels -d UID

  # Get values for a specific label
  gcx logs labels -d UID --label job

  # Filter labels with a query
  gcx logs labels -d UID --query '{app="foo"}'

  # Filter label values with a query
  gcx logs labels -d UID --label job --query '{app="foo"}'

  # List labels seen in the last 7 days
  gcx logs labels -d UID --since 7d

  # Get label values for a past incident window
  gcx logs labels -d UID --label job --from 2026-01-01T10:00:00Z --to 2026-01-01T12:00:00Z

  # Output as JSON
  gcx logs labels -d UID -o json`,
			},
			{
				Build:     dsloki.SeriesCmd,
				TokenCost: "small",
				LLMHint:   `gcx logs series -d abc123 --match '{job="varlogs"}' -o json`,
				Example: `
  # List series matching a selector (use datasource UID, not name)
  gcx logs series -d UID --match '{job="varlogs"}'

  # Multiple matchers (OR logic)
  gcx logs series -d UID --match '{job="varlogs"}' --match '{namespace="default"}'

  # Streams seen in the last 24 hours
  gcx logs series -d UID --match '{job="varlogs"}' --since 24h

  # Output as JSON
  gcx logs series -d UID --match '{job="varlogs"}' -o json`,
			},
			{
				Build:     dsloki.QueryPatternsCmd,
				TokenCost: "medium",
				LLMHint:   `gcx logs query-patterns -d abc123 '{job="varlogs"}' --since 1h -o json`,
				Example: `
  # Detect patterns using configured default datasource
  gcx logs query-patterns '{job="varlogs"}'

  # Detect patterns over a specific window
  gcx logs query-patterns -d UID '{job="varlogs"}' --since 3h

  # Only error and warning patterns
  gcx logs query-patterns -d UID '{job="varlogs"}' --level error,warn

  # Output as JSON
  gcx logs query-patterns -d UID '{job="varlogs"}' -o json`,
			},
		},
		ExtraCommands: []signals.CommandBuilder{logsarchive.Commands},
		Adaptive: &signals.AdaptiveSpec{
			Build: adaptivelogs.Commands,
			Use:   "adaptive",
			Short: "Manage Adaptive Logs resources",
		},
		ConfigKeys: []providers.ConfigKey{
			{Name: "logs-tenant-id", Secret: false},
			{Name: "logs-tenant-url", Secret: false},
		},
		Registrations: func(loader *providers.ConfigLoader) []adapter.Registration {
			return []adapter.Registration{
				{
					Factory:    adaptivelogs.NewExemptionAdapterFactory(loader),
					Descriptor: adaptivelogs.ExemptionDescriptor(),
					GVK:        adaptivelogs.ExemptionDescriptor().GroupVersionKind(),
					Schema:     adaptivelogs.ExemptionSchema,
					Example:    adaptivelogs.ExemptionExample(),
				},
				{
					Factory:    adaptivelogs.NewSegmentAdapterFactory(loader),
					Descriptor: adaptivelogs.SegmentDescriptor(),
					GVK:        adaptivelogs.SegmentDescriptor().GroupVersionKind(),
					Schema:     adaptivelogs.SegmentSchema,
					Example:    adaptivelogs.SegmentExample(),
				},
				{
					Factory:    adaptivelogs.NewDropRuleAdapterFactory(loader),
					Descriptor: adaptivelogs.DropRuleDescriptor(),
					GVK:        adaptivelogs.DropRuleDescriptor().GroupVersionKind(),
					Schema:     adaptivelogs.DropRuleSchema,
					Example:    adaptivelogs.DropRuleExample(),
				},
			}
		},
	}
}

func (p *Provider) Name() string { return "logs" }

func (p *Provider) ShortDesc() string {
	return "Query Loki datasources and manage Adaptive Logs"
}

func (p *Provider) Commands() []*cobra.Command {
	return []*cobra.Command{signals.Command(p.descriptor())}
}

// queryCmd and metricsCmd are thin wrappers used by expr_test.go.
func queryCmd(loader *providers.ConfigLoader) *cobra.Command   { return dsloki.QueryCmd(loader) }
func metricsCmd(loader *providers.ConfigLoader) *cobra.Command { return dsloki.MetricsCmd(loader) }

func (p *Provider) Validate(_ map[string]string) error { return nil }

func (p *Provider) ConfigKeys() []providers.ConfigKey {
	return p.descriptor().ConfigKeys
}

func (p *Provider) TypedRegistrations() []adapter.Registration {
	return p.descriptor().TypedRegistrations()
}
