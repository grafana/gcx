package onboard

import (
	"fmt"
	"os"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/datasources/onboard/flow"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/term"
)

// gateFlags are the flags that control the confirmation of a plan. Both
// onboarding commands share them so the rules are the same everywhere.
type gateFlags struct {
	Yes          bool
	MaxAccounts  int
	ConfirmCount int
}

func (g *gateFlags) bind(flags *pflag.FlagSet) {
	flags.BoolVar(&g.Yes, "yes", false, "Apply the plan without asking for confirmation")
	flags.IntVar(&g.MaxAccounts, "max-accounts", flow.DefaultLargePlanThreshold,
		"Plans that create more accounts than this need a second confirmation by number. Without a terminal it can only lower the default, not raise it")
	flags.IntVar(&g.ConfirmCount, "confirm-count", 0,
		"Acknowledge a plan above --max-accounts by giving the exact number of accounts it creates")
}

// validate rejects values that would switch the second confirmation off.
func (g *gateFlags) validate() error {
	if g.MaxAccounts < 1 {
		return fmt.Errorf("--max-accounts must be at least 1, got %d", g.MaxAccounts)
	}
	if g.ConfirmCount < 0 {
		return fmt.Errorf("--confirm-count must not be negative, got %d", g.ConfirmCount)
	}
	return nil
}

// threshold is the limit the gate enforces. Without a terminal, which includes
// every agent, the flag can lower the default but never raise it, so an
// automated run cannot widen its own limit; it acknowledges a large plan by
// number with --confirm-count instead.
func (g *gateFlags) threshold(interactive bool) int {
	if !interactive && g.MaxAccounts > flow.DefaultLargePlanThreshold {
		return flow.DefaultLargePlanThreshold
	}
	return g.MaxAccounts
}

// gate returns the approval gate between a printed plan and the first change.
// It applies only with --yes or an interactive "y", never in agent mode and
// never without a terminal; a plan above --max-accounts also needs its count.
func (g *gateFlags) gate(cmd *cobra.Command) flow.Gate {
	return flow.Gate{
		Yes:          g.Yes,
		Interactive:  isInteractive,
		In:           cmd.InOrStdin(),
		Out:          cmd.ErrOrStderr(),
		Threshold:    g.threshold(isInteractive()),
		ConfirmCount: g.ConfirmCount,
	}
}

// isInteractive reports whether a person can answer a prompt: a terminal on
// stdin and not agent mode.
func isInteractive() bool { return !agent.IsAgentMode() && term.IsTerminal(int(os.Stdin.Fd())) }
