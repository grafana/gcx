package onboard

import (
	"errors"
	"testing"

	"github.com/grafana/gcx/internal/datasources/onboard/flow"
	"github.com/grafana/gcx/internal/gcxerrors"
)

func TestResultStatus(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		failed       int
		total        int
		wantNil      bool
		wantExitCode int
	}{
		{name: "all succeeded", failed: 0, total: 3, wantNil: true},
		{name: "some failed is a partial failure", failed: 1, total: 3, wantExitCode: gcxerrors.ExitPartialFailure},
		{name: "all failed is a general failure", failed: 3, total: 3, wantExitCode: gcxerrors.ExitGeneralError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := resultStatus(tt.failed, tt.total)
			if tt.wantNil {
				if err != nil {
					t.Fatalf("expected no error, got %v", err)
				}
				return
			}
			var emitted *gcxerrors.EmittedError
			if !errors.As(err, &emitted) || emitted.Code != tt.wantExitCode {
				t.Errorf("got %v, want an emitted error with exit %d", err, tt.wantExitCode)
			}
		})
	}
}

func TestCancelledErrorIsExitFive(t *testing.T) {
	t.Parallel()
	err := cancelledError("the plan was not confirmed")
	var detailed *gcxerrors.DetailedError
	if !errors.As(err, &detailed) || detailed.ExitCode == nil || *detailed.ExitCode != gcxerrors.ExitCancelled {
		t.Fatalf("a declined plan must exit %d, got %v", gcxerrors.ExitCancelled, err)
	}
	if detailed.Summary != gcxerrors.SummaryOperationCancelled || len(detailed.Suggestions) == 0 {
		t.Errorf("the error should say what happened and what to do: %+v", detailed)
	}
}

func TestPreflightFailureIsAnAuthorizationFailure(t *testing.T) {
	t.Parallel()
	report := flow.Report{Checks: []flow.Check{{ID: "permissions", Status: flow.StatusFail, Detail: "cannot assign roles", Fix: "ask an administrator"}}}
	err := preflightFailure(report)
	var detailed *gcxerrors.DetailedError
	if !errors.As(err, &detailed) || detailed.ExitCode == nil || *detailed.ExitCode != gcxerrors.ExitAuthFailure {
		t.Fatalf("a missing right must exit %d, got %v", gcxerrors.ExitAuthFailure, err)
	}
	if detailed.Details == "" {
		t.Error("the failed check must be named")
	}
}
