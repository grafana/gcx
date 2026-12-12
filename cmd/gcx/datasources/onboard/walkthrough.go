package onboard

import (
	"fmt"
	"io"

	"charm.land/huh/v2"
	"github.com/grafana/gcx/internal/datasources/onboard/gcp"
)

// stepChoice is what the user picks after reading one setup step.
type stepChoice int

const (
	choiceNext    stepChoice = iota // ran the step (or skipped it): show the next
	choiceShowAll                   // print the remaining steps at once
	choiceRunNow                    // last step only: run the onboarding dry run
	choiceQuit
)

// defaultChooseStep returns the standard step chooser that prompts the user.
func defaultChooseStep(i, n int) (stepChoice, error) {
	var c stepChoice
	var opts []huh.Option[stepChoice]
	if i == n-1 {
		opts = []huh.Option[stepChoice]{
			huh.NewOption("Run it now (dry run, changes nothing)", choiceRunNow),
			huh.NewOption("Quit, I'll run it myself", choiceQuit),
		}
	} else {
		opts = []huh.Option[stepChoice]{
			huh.NewOption("Done, show the next step", choiceNext),
			huh.NewOption("Show all remaining steps", choiceShowAll),
			huh.NewOption("Quit (run the command again to resume)", choiceQuit),
		}
	}
	err := huh.NewForm(huh.NewGroup(
		huh.NewSelect[stepChoice]().Title(fmt.Sprintf("Step %d of %d", i+1, n)).Options(opts...).Value(&c),
	)).Run()
	return c, err
}

// walkSetup shows the setup one step at a time. The commands are printed as
// plain text, outside the prompt, so they can be copied. gcx runs none of
// them. It reports whether the user asked to run the final command. ready
// checks that the final command can run (the key exists); while it fails, the
// last step is offered again instead of ending the walk-through. choose is the
// function to ask what to do after each step (injected for testing).
func walkSetup(w io.Writer, steps []gcp.NextStep, ready func() error, choose func(int, int) (stepChoice, error)) (bool, error) {
	fmt.Fprintln(w, "Set up GCP one step at a time. Run each command in another terminal; gcx runs none of them.")
	for i, s := range steps {
		fmt.Fprintf(w, "\nStep %d of %d: %s\n", i+1, len(steps), s.Issue)
		for _, c := range s.Commands {
			fmt.Fprintf(w, "  %s\n", c)
		}
		fmt.Fprintln(w)
		for {
			c, err := choose(i, len(steps))
			if err != nil {
				return false, err
			}
			switch c {
			case choiceShowAll:
				writeSteps(w, "Remaining steps", steps[i+1:], i+2)
				return false, nil
			case choiceQuit:
				return false, nil
			case choiceRunNow:
				if err := ready(); err != nil {
					fmt.Fprintf(w, "Not yet: %v\n\n", err)
					continue
				}
				return true, nil
			}
			break
		}
	}
	return false, nil
}
