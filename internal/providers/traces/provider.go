package traces

import (
	dstempo "github.com/grafana/gcx/internal/datasources/tempo"
	"github.com/grafana/gcx/internal/providers"
	adaptivetraces "github.com/grafana/gcx/internal/providers/traces/adaptive"
	"github.com/grafana/gcx/internal/resources/adapter"
	"github.com/grafana/gcx/internal/signals"
	"github.com/spf13/cobra"
)

func init() { //nolint:gochecknoinits // Self-registration pattern (like database/sql drivers).
	providers.Register(&Provider{})
}

// Provider manages Tempo datasource queries and Adaptive Traces.
type Provider struct{}

func (p *Provider) descriptor() signals.Descriptor {
	return signals.Descriptor{
		Name:  "traces",
		Short: p.ShortDesc(),
		Commands: []signals.CommandSpec{
			{
				Build:     dstempo.QueryCmd,
				TokenCost: "medium",
				LLMHint:   `gcx traces query -d abc123 '{ span.http.status_code >= 500 }' -o json`,
				Example: `
  # Run a TraceQL query
  gcx traces query -d UID '{ span.http.status_code >= 500 }'

  # Print a Grafana Explore share link for the query
  gcx traces query '{ span.http.status_code >= 500 }' --share-link

  # Print a Grafana Traces Drilldown link for the query
  gcx traces query '{ span.http.status_code = 500 }' --drilldown-link

  # Print a Traces Drilldown Exceptions tab link
  gcx traces query '{ resource.service.name = "checkout" }' --since 1h --drilldown-link --drilldown-view exceptions

  # Output as JSON
  gcx traces query -d UID '{ span.http.status_code >= 500 }' -o json`,
			},
			{
				Build:     dstempo.ExceptionsCmd,
				TokenCost: "medium",
				LLMHint:   `gcx traces exceptions -d abc123 '{ resource.service.name = "checkout" }' --since 1h --limit 50 -o json`,
				Example: `
  # Group error-span exceptions for one service over the last hour
  gcx traces exceptions -d UID '{ resource.service.name = "checkout" }' --since 1h

  # Every service
  gcx traces exceptions --since 1h

  # JSON for an agent, with a smaller sample
  gcx traces exceptions -d UID '{ resource.service.name = "checkout" }' --since 1h --limit 50 -o json`,
			},
			{
				Build:     dstempo.GetCmd,
				TokenCost: "medium",
				LLMHint:   "gcx traces get -d abc123 <trace-id> --llm -o json; for a large trace, narrow with --filter '{ status = error }' --keep-hierarchy or shrink fan-outs with --prune",
				Example: `
  # Fetch a trace by ID for agent analysis
  gcx traces get -d UID <trace-id> --llm -o json

  # Print a Grafana Explore share link for the trace
  gcx traces get -d UID <trace-id> --share-link

  # Output raw OTLP-shaped JSON when explicitly needed
  gcx traces get -d UID <trace-id> -o json

  # Narrow a large trace to error spans and their ancestor path
  gcx traces get -d UID <trace-id> --filter '{ status = error }' --keep-hierarchy

  # Collapse repeated sibling spans to shrink a huge trace before analysis
  gcx traces get -d UID <trace-id> --prune --llm -o json`,
			},
			{
				Build:     dstempo.LabelsCmd,
				TokenCost: "small",
				LLMHint:   "gcx traces labels -d abc123 -o json",
				Example: `
  # List all labels
  gcx traces labels -d UID

  # Get LLM-friendly values for a label
  gcx traces tags -d UID -l resource.service.name --llm -o json

  # Get label values for a past incident window
  gcx traces labels -d UID -l service.name --from 2026-01-01T10:00:00Z --to 2026-01-01T12:00:00Z

  # List labels seen in the last 24 hours
  gcx traces labels -d UID --since 24h

  # Output as JSON
  gcx traces labels -d UID -o json`,
			},
			{
				Build:     dstempo.MetricsCmd,
				TokenCost: "medium",
				LLMHint:   `gcx traces metrics -d abc123 '{ } | rate()' --since 1h -o json`,
				Example: `
  # Run a TraceQL metrics query
  gcx traces metrics -d UID '{ } | rate()' --since 1h

  # Print a Grafana Explore share link for the query
  gcx traces metrics '{ } | rate()' --share-link

  # Error percentage among observed server spans (not unsampled traffic)
  gcx traces metrics '100 * ({ kind = server && status = error } | rate()) / ({ kind = server } | rate())' --since 1h -o json

  # Each service's share of observed server-span throughput
  gcx traces metrics '({ kind = server } | rate() by (resource.service.name)) / ({ kind = server } | rate())' --since 1h`,
			},
			{
				Build:     dstempo.DiffCmd,
				TokenCost: "medium",
				LLMHint:   `gcx traces diff --context <context> -d UID <candidate-id> <seed-id> --from "$PAIR_FROM" --to "$PAIR_TO" -o agents`,
			},
			{
				Build:     dstempo.BaselineCmd,
				TokenCost: "medium",
				LLMHint:   "gcx traces baseline --context <context> -d UID <seed-id> --limit 5 -o agents",
			},
		},
		Adaptive: &signals.AdaptiveSpec{
			Build: adaptivetraces.Commands,
			Use:   "adaptive",
			Short: "Manage Adaptive Traces resources",
		},
		ConfigKeys: []providers.ConfigKey{
			{Name: "traces-tenant-id", Secret: false},
			{Name: "traces-tenant-url", Secret: false},
		},
		Registrations: func(loader *providers.ConfigLoader) []adapter.Registration {
			return []adapter.Registration{
				{
					Factory:    adaptivetraces.NewPolicyAdapterFactory(loader),
					Descriptor: adaptivetraces.PolicyDescriptor(),
					GVK:        adaptivetraces.PolicyDescriptor().GroupVersionKind(),
					Schema:     adaptivetraces.PolicySchema,
					Example:    adaptivetraces.PolicyExample(),
				},
			}
		},
	}
}

func (p *Provider) Name() string { return "traces" }

func (p *Provider) ShortDesc() string {
	return "Query Tempo datasources and manage Adaptive Traces"
}

func (p *Provider) Commands() []*cobra.Command {
	return []*cobra.Command{signals.Command(p.descriptor())}
}

// queryCmd and metricsCmd are thin wrappers used by expr_test.go.
func queryCmd(loader *providers.ConfigLoader) *cobra.Command   { return dstempo.QueryCmd(loader) }
func metricsCmd(loader *providers.ConfigLoader) *cobra.Command { return dstempo.MetricsCmd(loader) }

func (p *Provider) Validate(_ map[string]string) error { return nil }

func (p *Provider) ConfigKeys() []providers.ConfigKey {
	return p.descriptor().ConfigKeys
}

func (p *Provider) TypedRegistrations() []adapter.Registration {
	return p.descriptor().TypedRegistrations()
}
