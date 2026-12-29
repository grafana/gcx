// Package onboard holds the `gcx datasources onboard` commands, which discover
// a cloud account's services and create datasources for them.
package onboard

import (
	"github.com/spf13/cobra"
)

// Command returns the `gcx datasources onboard` command group.
func Command() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "onboard",
		Short: "Discover cloud services and create datasources for them",
	}
	cmd.AddCommand(gcpCmd())
	cmd.AddCommand(azureCmd())
	return cmd
}
