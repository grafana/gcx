package onboard

import (
	"os"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/datasources/onboard/flow"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// newGate returns the confirmation gate between a printed plan and the first
// change. It applies only with --yes or an interactive "y": never in agent
// mode, and never without a terminal.
func newGate(cmd *cobra.Command, yes bool) func() (bool, error) {
	interactive := func() bool { return !agent.IsAgentMode() && term.IsTerminal(int(os.Stdin.Fd())) }
	return flow.NewConfirm(yes, interactive, cmd.InOrStdin(), cmd.ErrOrStderr())
}
