package onboard

import (
	"github.com/grafana/gcx/internal/providers"
	"github.com/spf13/cobra"
)

// confirmApply is the gate between a printed plan and the first change. It
// follows the shared destructive-operation rules: --force or GCX_AUTO_APPROVE
// proceed, agent mode without them is refused with an error naming --force,
// closed input is an error, and otherwise a person is asked [y/N].
func confirmApply(cmd *cobra.Command, force bool) (bool, error) {
	return providers.ConfirmDestructive(cmd.InOrStdin(), cmd.ErrOrStderr(), force, "Apply this plan?")
}
