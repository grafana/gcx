package resources

import (
	cmdconfig "github.com/grafana/gcx/cmd/gcx/config"
	"github.com/grafana/gcx/internal/config"
	"github.com/spf13/cobra"
)

func Command() *cobra.Command {
	configOpts := &cmdconfig.Options{}

	cmd := &cobra.Command{
		Use:   "resources",
		Short: "Manipulate Grafana resources",
		Long:  "Manipulate Grafana resources.",
		// Inject --context and --config into the Go context for all subcommands
		// so lazy provider adapter factories (SLO, Synth, etc.) use the same
		// selected config snapshot as the resource command's Grafana client.
		// The root hook has already run (cobra.EnableTraverseRunHooks).
		PersistentPreRun: func(cmd *cobra.Command, _ []string) {
			ctx := config.ContextWithName(cmd.Context(), configOpts.EffectiveContext())
			ctx = config.ContextWithConfigFile(ctx, configOpts.ConfigFile)
			cmd.SetContext(ctx)
		},
	}

	configOpts.BindFlags(cmd.PersistentFlags())

	cmd.AddCommand(deleteCmd(configOpts))
	cmd.AddCommand(editCmd(configOpts))
	cmd.AddCommand(listExamplesCmd(configOpts))
	cmd.AddCommand(getCmd(configOpts))
	cmd.AddCommand(listTypesCmd(configOpts))
	cmd.AddCommand(pullCmd(configOpts))
	cmd.AddCommand(pushCmd(configOpts))
	cmd.AddCommand(searchCmd(configOpts))
	cmd.AddCommand(validateCmd(configOpts))

	return cmd
}
