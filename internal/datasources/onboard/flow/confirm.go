package flow

import (
	"bufio"
	"fmt"
	"io"
	"strings"
)

// NewConfirm returns the gate between a printed plan and the first change. It
// reports true only when yes is set or an interactive person answers "y".
// Without a terminal, or in agent mode, interactive returns false: the gate
// never prompts and never applies, so an agent cannot apply a plan without
// explicit confirmation.
func NewConfirm(yes bool, interactive func() bool, in io.Reader, out io.Writer) func() (bool, error) {
	return func() (bool, error) {
		if yes {
			return true, nil
		}
		if !interactive() {
			return false, nil
		}
		fmt.Fprint(out, "\nApply this plan? (y/n): ")
		line, err := bufio.NewReader(in).ReadString('\n')
		if err != nil && line == "" {
			return false, nil
		}
		return strings.EqualFold(strings.TrimSpace(line), "y"), nil
	}
}
