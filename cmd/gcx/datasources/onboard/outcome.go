package onboard

import (
	"errors"
	"fmt"
	"strings"

	"github.com/grafana/gcx/internal/datasources/onboard/flow"
	"github.com/grafana/gcx/internal/gcxerrors"
)

// cancelledError reports a plan that was not approved. Nothing was changed, so
// the exit status is the cancellation status and the reason names the input that
// would have approved it.
func cancelledError(reason string) error {
	code := gcxerrors.ExitCancelled
	return &gcxerrors.DetailedError{
		Summary:     gcxerrors.SummaryOperationCancelled,
		Details:     capitalize(reason) + ". Nothing was changed.",
		Suggestions: []string{"Review the plan with --dry-run, then run again with --force to apply it"},
		ExitCode:    &code,
	}
}

// preflightFailure reports a failed rights check. The person lacks a permission
// the plan needs, so it is an authorization failure, and the fixes name who can
// grant it or run the plan instead.
func preflightFailure(report flow.Report) error {
	code := gcxerrors.ExitAuthFailure
	return &gcxerrors.DetailedError{
		Summary:     "Preflight checks failed",
		Details:     report.FailureSummary() + ". Nothing was changed.",
		Suggestions: []string{"Ask an administrator to grant the missing rights or to run the commands printed above"},
		ExitCode:    &code,
	}
}

// resultStatus maps an applied plan to the exit status of the command, after its
// result was written. All accounts done is success; some failed after others
// succeeded is a partial failure; all failed is a general failure.
func resultStatus(failed, total int) error {
	switch {
	case failed == 0:
		return nil
	case failed < total:
		return gcxerrors.NewEmittedError(gcxerrors.ExitPartialFailure, fmt.Errorf("%d of %d accounts failed", failed, total))
	default:
		return gcxerrors.NewEmittedError(gcxerrors.ExitGeneralError, errors.New("every account failed"))
	}
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
