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
type Gate struct {
	// Yes is the --yes flag: it replaces the "apply this plan" question.
	Yes bool
	// Interactive reports whether a person can answer prompts. It must be false
	// in agent mode and without a terminal, so an agent is never asked a
	// question it could answer for itself: it can only approve with the explicit
	// --yes flag, and for a large plan also --confirm-count with the exact
	// number, which it can only know by having read the plan.
	Interactive func() bool
	In          io.Reader
	Out         io.Writer
	// Threshold is the number of accounts above which a second confirmation is
	// needed. Zero or less turns the second confirmation off.
	Threshold int
	// ConfirmCount is the --confirm-count flag: the number of accounts the
	// person acknowledges when the plan is above the threshold.
	ConfirmCount int
}

// Approve asks for the first confirmation and, when the plan creates more than
// Threshold accounts, a second one that names the exact number. Both are
// required for a granted Approval.
func (g Gate) Approve(accounts int) (Approval, error) {
	// One buffered reader serves both questions, so the first read cannot
	// swallow the answer to the second.
	in := bufio.NewReader(g.In)
	if !g.firstConfirmation(in) {
		return Approval{reason: "the plan was not confirmed; run again with --yes to apply it"}, nil
	}
	if g.Threshold <= 0 || accounts <= g.Threshold {
		return Approval{granted: true}, nil
	}
	if g.ConfirmCount == accounts {
		return Approval{granted: true}, nil
	}
	if g.Interactive != nil && g.Interactive() {
		fmt.Fprintf(g.Out, "\nThis plan creates %d accounts and credentials, more than the limit of %d.\nType %d to continue: ", accounts, g.Threshold, accounts)
		line, _ := in.ReadString('\n')
		if n, err := strconv.Atoi(strings.TrimSpace(line)); err == nil && n == accounts {
			return Approval{granted: true}, nil
		}
		return Approval{reason: "the account count was not confirmed"}, nil
	}
	return Approval{reason: fmt.Sprintf("the plan creates %d accounts and credentials, more than the limit of %d; run again with --confirm-count %d to acknowledge it", accounts, g.Threshold, accounts)}, nil
}

func (g Gate) firstConfirmation(in io.Reader) bool {
	interactive := func() bool { return g.Interactive != nil && g.Interactive() }
	ok, _ := NewConfirm(g.Yes, interactive, in, g.Out)()
	return ok
}
