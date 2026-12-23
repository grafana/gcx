package onboard

import (
	"fmt"
	"io"

	cmdio "github.com/grafana/gcx/internal/output"
	internalonboard "github.com/grafana/gcx/internal/datasources/onboard"
)

// RunPrerequisiteChecks runs all prerequisite checks and reports results
func RunPrerequisiteChecks(stderr io.Writer, checks []internalonboard.PrerequisiteChecker) error {
	if len(checks) == 0 {
		return nil
	}

	cmdio.Info(stderr, "Checking prerequisites...")
	fmt.Fprintf(stderr, "\n")

	var failures []string

	for _, check := range checks {
		passed, details := check.Check()
		if passed {
			cmdio.Success(stderr, "%s: %s", check.Name, details)
		} else {
			cmdio.Error(stderr, "%s: %s", check.Name, details)
			failures = append(failures, details)
		}
	}

	fmt.Fprintf(stderr, "\n")

	if len(failures) > 0 {
		cmdio.Error(stderr, "Prerequisites check failed. Please fix the following:")
		for i, failure := range failures {
			fmt.Fprintf(stderr, "%d. %s\n", i+1, failure)
		}
		fmt.Fprintf(stderr, "\n")
		return fmt.Errorf("prerequisites check failed")
	}

	cmdio.Success(stderr, "All prerequisites met!")
	fmt.Fprintf(stderr, "\n")
	return nil
}
