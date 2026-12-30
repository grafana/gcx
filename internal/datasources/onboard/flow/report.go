package flow

import (
	"fmt"
	"io"
	"strings"
)

// Status is the outcome of one preflight check.
type Status string

// Check outcomes. Warn means the check could not run, which is not a block.
const (
	StatusOK   Status = "ok"
	StatusWarn Status = "warn"
	StatusFail Status = "fail"
	StatusSkip Status = "skipped"
)

// Check is one preflight result. Fix says what to run or whom to ask.
type Check struct {
	ID     string `json:"id"`
	Status Status `json:"status"`
	Detail string `json:"detail,omitempty"`
	Fix    string `json:"fix,omitempty"`
}

// Report is the full preflight result.
type Report struct {
	Account string  `json:"account,omitempty"`
	Checks  []Check `json:"checks"`
}

// Ready is true when no check failed.
func (r Report) Ready() bool {
	for _, c := range r.Checks {
		if c.Status == StatusFail {
			return false
		}
	}
	return true
}

// FailureSummary describes every failed check on one line, with its fix.
func (r Report) FailureSummary() string {
	var parts []string
	for _, c := range r.Checks {
		if c.Status == StatusFail {
			msg := c.ID + ": " + c.Detail
			if c.Fix != "" {
				msg += " (" + c.Fix + ")"
			}
			parts = append(parts, msg)
		}
	}
	return strings.Join(parts, "; ")
}

// WriteProblems prints the failed and warned checks with their fixes. It
// prints nothing when every check passed.
func (r Report) WriteProblems(w io.Writer) {
	var problems []Check
	for _, c := range r.Checks {
		if c.Status == StatusFail || c.Status == StatusWarn {
			problems = append(problems, c)
		}
	}
	if len(problems) == 0 {
		return
	}
	fmt.Fprintln(w, "\nPreflight checks:")
	for _, c := range problems {
		fmt.Fprintf(w, "  %s %s: %s\n", c.Status, c.ID, c.Detail)
		if c.Fix != "" {
			fmt.Fprintf(w, "    %s\n", c.Fix)
		}
	}
}
