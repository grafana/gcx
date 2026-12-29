package faro

import (
	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/resources/adapter"
	"github.com/spf13/cobra"
)

var _ providers.Provider = &FaroProvider{}

func init() { //nolint:gochecknoinits // Self-registration pattern (like database/sql drivers).
	providers.Register(&FaroProvider{})
}

// FaroProvider manages Grafana Frontend Observability (Faro) resources.
type FaroProvider struct{}

// Name returns the unique identifier for this provider.
func (p *FaroProvider) Name() string { return "faro" }

// ShortDesc returns a one-line description of the provider.
func (p *FaroProvider) ShortDesc() string {
	return "Manage Grafana Frontend Observability resources"
}

// ConfigKeys returns the configuration keys used by this provider.
// Faro uses Grafana's built-in authentication and does not require
// additional provider-specific keys.
func (p *FaroProvider) ConfigKeys() []providers.ConfigKey {
	return []providers.ConfigKey{
		{Name: "faro-api-url", Secret: false},
	}
}

// Validate checks that the given provider configuration is valid.
func (p *FaroProvider) Validate(_ map[string]string) error { return nil }

// Commands returns the Cobra commands contributed by this provider.
func (p *FaroProvider) Commands() []*cobra.Command {
	loader := &providers.ConfigLoader{}

	faroCmd := &cobra.Command{
		Use:   "frontend",
		Short: p.ShortDesc(),
	}
	loader.BindFlags(faroCmd.PersistentFlags())

	appsCmd := &cobra.Command{
		Use:     "apps",
		Short:   "Manage Frontend Observability apps.",
		Aliases: []string{"app"},
	}

	appsCmd.AddCommand(
		newListCommand(loader),
		newGetCommand(loader),
		newCreateCommand(loader),
		newUpdateCommand(loader),
		newDeleteCommand(loader),
		newListSourcemapsCommand(loader),
		newApplySourcemapCommand(loader),
		newDeleteSourcemapCommand(loader),
	)

	faroCmd.AddCommand(appsCmd)

	journeysCmd := &cobra.Command{
		Use:   "journeys",
		Short: "Manage and query Frontend Observability critical user journeys.",
		Long: `Manage and query critical user journey (CUJ) definitions for a Frontend
Observability app.

Every journey belongs to one app; pass --app on every command to select the
target Frontend Observability app.`,
		Aliases: []string{"journey"},
	}
	journeysCmd.AddCommand(
		newListJourneysCommand(loader),
		newGetJourneyCommand(loader),
		newCreateJourneyCommand(loader),
		newUpdateJourneyCommand(loader),
		newQueryJourneyCommand(loader),
	)
	agent.MarkExperimental(journeysCmd)
	faroCmd.AddCommand(journeysCmd)

	sessionsCmd := &cobra.Command{
		Use:     "sessions",
		Short:   "Inspect Frontend Observability sessions.",
		Aliases: []string{"session"},
	}
	sessionsCmd.AddCommand(
		newSessionsGetCommand(loader),
		newSessionReplayListRecordingsCommand(loader),
		newSessionReplayGetCommand(loader),
	)
	faroCmd.AddCommand(sessionsCmd)

	return []*cobra.Command{faroCmd}
}

// TypedRegistrations returns adapter registrations for FaroApp resource types.
func (p *FaroProvider) TypedRegistrations() []adapter.Registration {
	loader := &providers.ConfigLoader{}
	return []adapter.Registration{
		{
			Factory:     NewAdapterFactory(loader),
			Descriptor:  staticDescriptor,
			GVK:         staticDescriptor.GroupVersionKind(),
			Schema:      FaroAppSchema,
			Example:     FaroAppExample(),
			URLTemplate: "/a/grafana-faro-app/apps/{name}",
		},
	}
}
