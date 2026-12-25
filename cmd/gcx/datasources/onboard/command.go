// Package onboard provides the `gcx datasources onboard <cloud>` command
// family, which discovers cloud resources via the native cloud CLI and
// provisions matching Grafana datasources.
package onboard

import (
	azurecmd "github.com/grafana/gcx/cmd/gcx/datasources/onboard/azure"
	"github.com/spf13/cobra"
)

// Command returns the `gcx datasources onboard` command group.
func Command() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "onboard",
		Short: "Onboard cloud provider datasources",
		Long: "Discover cloud resources using your local cloud CLI session and " +
			"provision the matching Grafana datasources, minting dedicated, " +
			"gcx-owned credentials per datasource.\n\n" +
			"Azure is supported today (Azure Monitor, Azure Data Explorer, and Azure CosmosDB). " +
			"AWS and GCP are planned.",
	}

	cmd.AddCommand(azurecmd.Command())

	return cmd
}
