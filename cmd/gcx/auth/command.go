// Package auth holds commands that use an existing gcx login.
package auth

import (
	"github.com/grafana/gcx/internal/agent"
	"github.com/spf13/cobra"
)

// Command returns the auth command group.
func Command() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "auth",
		Short: "Use the gcx login of a context in other tools",
		Long:  "Use the gcx login of a context in other tools. To log in, run gcx login.",
	}
	cmd.AddCommand(tokenCommand())
	agent.MarkExperimental(cmd)
	return cmd
}
