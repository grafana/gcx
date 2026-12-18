package flow

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// DefaultLargePlanThreshold is the number of accounts above which a plan needs
// a second confirmation. Discovering everything a person can see can mean
// hundreds of accounts and credentials, so a large plan must be acknowledged by
// number, not just approved.
const DefaultLargePlanThreshold = 10

// Approval is proof that a plan was approved. Only Gate.Approve returns a
// granted one, so code that creates accounts and credentials can require it and
// no caller can skip the confirmation by passing a flag or a boolean.
type Approval struct {
	granted bool
	reason  string
}

// Granted reports whether the plan was approved.
func (a Approval) Granted() bool { return a.granted }

// Reason says why a plan was not approved, in words that name the next step.
// It is empty for a granted approval.
func (a Approval) Reason() string { return a.reason }

// Gate decides whether a plan may be applied. It is the single place where
// approval is given, for every cloud and every credential the plan creates.
//
// The first confirmation follows gcx's destructive-operation rules: --force or
// auto-approval proceed, agent mode without them is refused, and otherwise a
// person is asked [y/N]. Callers supply those rules as Bypass and Prompt so this
// package does not depend on the command layer.
type Gate struct {
	// Bypass reports whether --force or auto-approval approves without a prompt.
	// It returns an error when the operation must be refused, such as in agent
	// mode without --force.
	Bypass func() (bool, error)
	// Prompt asks a yes/no question and reports the answer. It returns an
	// error, not "no", when no input is available.
	Prompt func(question string) (bool, error)
	// Interactive reports whether a person can type a response. It must be
	// false in agent mode and without a terminal, so an agent is never asked a
	// question it could answer for itself: it can only approve with --force,
	// and for a large plan also --confirm-count with the exact number, which it
	// can only know by having read the plan.
	Interactive func() bool
	// In is shared with Prompt, so that reading the first answer cannot swallow
	// the second.
	In  *bufio.Reader
	Out io.Writer
	// Threshold is the number of accounts above which a second confirmation is
	// needed. Zero or less turns the second confirmation off.
	Threshold int
	// ConfirmCount is the --confirm-count flag: the number of accounts the
	// person acknowledges when the plan is above the threshold.
	ConfirmCount int
}

// Approve asks for the first confirmation and, when the plan creates more than
// Threshold accounts, a second one that names the exact number. Both are
// required for a granted Approval. A refusal that needs different input, such as
// agent mode without --force or closed stdin, is returned as an error; a
// declined plan is an Approval that is not granted.
func (g Gate) Approve(accounts int) (Approval, error) {
	bypass, err := g.Bypass()
	if err != nil {
		return Approval{}, err
	}
	if !bypass {
		ok, err := g.Prompt("Apply this plan?")
		if err != nil {
			return Approval{}, err
		}
		if !ok {
			return Approval{reason: "the plan was not confirmed"}, nil
		}
	}
	if g.Threshold <= 0 || accounts <= g.Threshold || g.ConfirmCount == accounts {
		return Approval{granted: true}, nil
	}
	if g.Interactive != nil && g.Interactive() {
		fmt.Fprintf(g.Out, "\nThis plan creates %d accounts and credentials, more than the limit of %d.\nType %d to continue: ", accounts, g.Threshold, accounts)
		line, _ := g.In.ReadString('\n')
		if n, err := strconv.Atoi(strings.TrimSpace(line)); err == nil && n == accounts {
			return Approval{granted: true}, nil
		}
		return Approval{reason: "the account count was not confirmed"}, nil
	}
	return Approval{reason: fmt.Sprintf("the plan creates %d accounts and credentials, more than the limit of %d; pass --confirm-count %d to acknowledge it", accounts, g.Threshold, accounts)}, nil
}
