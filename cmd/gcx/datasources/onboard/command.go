// Package onboard holds the `gcx datasources onboard` commands, which discover
// a cloud account's resources and create datasources for them.
package onboard

import (
	"github.com/grafana/gcx/internal/agent"
	"github.com/spf13/cobra"
)

const experimentalPreamble = "This command is experimental. It may be removed, or its subcommands, flags and responses may change without following the normal semantic versioning conventions."

// Command returns the `gcx datasources onboard` command group.
func Command() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "onboard",
		Short: "[experimental] Discover cloud resources and create datasources for them",
		Long:  experimentalPreamble + "\n\nDiscover the resources your cloud sign-in can see and create Grafana datasources for them.",
		Annotations: map[string]string{
			agent.AnnotationStability: agent.StabilityExperimental,
		},
	}
	cmd.AddCommand(gcpCmd())
	cmd.AddCommand(azureCmd())
	return cmd
}
