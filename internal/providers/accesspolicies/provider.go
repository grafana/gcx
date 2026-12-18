// Package accesspolicies manages Grafana Cloud access policies through the
// Grafana Cloud API.
package accesspolicies

import (
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/resources/adapter"
	"github.com/spf13/cobra"
)

var _ providers.Provider = &Provider{}

func init() { //nolint:gochecknoinits // Self-registration pattern (like database/sql drivers).
	providers.Register(&Provider{})
}

// Provider manages Grafana Cloud access policies.
type Provider struct{}

func (p *Provider) Name() string { return "access-policies" }

func (p *Provider) ShortDesc() string {
	return "Manage Grafana Cloud access policies"
}

// Commands returns nil because the command tree is mounted by cmd/gcx/cloud
// as "gcx cloud access-policies". The provider is still registered so it
// appears in "gcx providers list".
func (p *Provider) Commands() []*cobra.Command { return nil }

func (p *Provider) Validate(_ map[string]string) error { return nil }

func (p *Provider) ConfigKeys() []providers.ConfigKey { return nil }

func (p *Provider) TypedRegistrations() []adapter.Registration { return nil }

// NewCommand returns the "access-policies" command group. Called by
// cmd/gcx/cloud to mount it under the cloud command group.
func NewCommand() *cobra.Command {
	loader := &providers.ConfigLoader{}
	cmd := &cobra.Command{
		Use:   "access-policies",
		Short: "Manage Grafana Cloud access policies",
		Long: `Manage Grafana Cloud access policies.

An access policy grants scopes (such as metrics:read or stacks:write) on one or
more realms: a whole organisation or individual stacks. Tokens issued for the
policy authenticate with those scopes.

Every command needs --region, the region the policy lives in. List regions with
gcx cloud stacks list-regions; a stack's region is the regionSlug field of
gcx cloud stacks get <stack-slug>.

When signed in with gcx cloud login, every command also needs --org, the slug
of the organisation the policies belong to; list slugs with gcx cloud orgs
list. An access policy token belongs to one organisation, so omit --org with
one.`,
	}
	loader.BindFlags(cmd.PersistentFlags())
	cmd.AddCommand(
		newListCommand(loader),
		newGetCommand(loader),
		newCreateCommand(loader),
		newUpdateCommand(loader),
		newDeleteCommand(loader),
	)
	return cmd
}
