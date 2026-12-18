package onboard

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"os"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/datasources/onboard/flow"
	"github.com/grafana/gcx/internal/httputils"
	"github.com/grafana/gcx/internal/providers"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/term"
)

// gateFlags are the flags that control the confirmation of a plan. Both
// onboarding commands share them so the rules are the same everywhere.
type gateFlags struct {
	Force        bool
	MaxAccounts  int
	ConfirmCount int
}

func (g *gateFlags) bind(flags *pflag.FlagSet) {
	flags.BoolVar(&g.Force, "force", false, "Apply the plan without asking for confirmation")
	flags.IntVar(&g.MaxAccounts, "max-accounts", flow.DefaultLargePlanThreshold,
		"Plans that create more accounts than this need a second confirmation by number. Without a terminal it can only lower the default, not raise it")
	flags.IntVar(&g.ConfirmCount, "confirm-count", 0,
		"Acknowledge a plan above --max-accounts by giving the exact number of accounts it creates")
}

// Validate rejects values that would switch the second confirmation off.
func (g *gateFlags) Validate() error {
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

// gate returns the approval gate between a printed plan and the first change. It
// follows the shared destructive-operation rules: --force or GCX_AUTO_APPROVE
// proceed, agent mode without them is refused, and otherwise a person is asked
// [y/N]. A plan above --max-accounts also needs its exact count.
func (g *gateFlags) gate(cmd *cobra.Command) flow.Gate {
	// One buffered reader serves the prompt and the typed count.
	in := bufio.NewReader(cmd.InOrStdin())
	out := cmd.ErrOrStderr()
	return flow.Gate{
		Bypass:       func() (bool, error) { return providers.CheckDestructiveBypass(g.Force) },
		Prompt:       func(question string) (bool, error) { return providers.Prompt(in, out, question) },
		Interactive:  isInteractive,
		In:           in,
		Out:          out,
		Threshold:    g.threshold(isInteractive()),
		ConfirmCount: g.ConfirmCount,
	}
}

// isInteractive reports whether a person can answer a prompt: a terminal on
// stdin and not agent mode.
func isInteractive() bool { return !agent.IsAgentMode() && term.IsTerminal(int(os.Stdin.Fd())) }

// cloudClient returns the HTTP client for cloud provider APIs. It goes through
// the shared transport chain, but retries are off so an ambiguous failure of a
// write cannot create a second account or credential, and payload dumps are off
// because the requests carry credentials.
func cloudClient(ctx context.Context) *http.Client {
	return httputils.NewClient(ctx, httputils.ClientOpts{DisableRetry: true, OmitPayloadDump: true})
}
