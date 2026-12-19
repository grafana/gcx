package flow_test

import (
	"bytes"
	"testing"

	"github.com/grafana/gcx/internal/datasources/onboard/flow"
)

func TestReport(t *testing.T) {
	t.Parallel()
	ok := flow.Check{ID: "a", Status: flow.StatusOK}
	warn := flow.Check{ID: "b", Status: flow.StatusWarn, Detail: "could not read"}
	fail := flow.Check{ID: "c", Status: flow.StatusFail, Detail: "missing right", Fix: "ask an administrator"}
	tests := []struct {
		name         string
		checks       []flow.Check
		ready        bool
		wantSummary  string
		wantProblems string
	}{
		{name: "empty is ready", ready: true},
		{name: "ok only", checks: []flow.Check{ok}, ready: true},
		{name: "warn does not block", checks: []flow.Check{ok, warn}, ready: true,
			wantProblems: "\nPreflight checks:\n  warn b: could not read\n"},
		{name: "fail blocks", checks: []flow.Check{ok, warn, fail}, ready: false,
			wantSummary:  "c: missing right (ask an administrator)",
			wantProblems: "\nPreflight checks:\n  warn b: could not read\n  fail c: missing right\n    ask an administrator\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := flow.Report{Checks: tt.checks}
			if r.Ready() != tt.ready {
				t.Errorf("Ready = %v, want %v", r.Ready(), tt.ready)
			}
			if got := r.FailureSummary(); got != tt.wantSummary {
				t.Errorf("FailureSummary = %q, want %q", got, tt.wantSummary)
			}
			var buf bytes.Buffer
			r.WriteProblems(&buf)
			if buf.String() != tt.wantProblems {
				t.Errorf("WriteProblems = %q, want %q", buf.String(), tt.wantProblems)
			}
		})
	}
}
