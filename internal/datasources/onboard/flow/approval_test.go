package flow_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/datasources/onboard/flow"
)

func TestGateApprove(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		gate        flow.Gate
		input       string
		accounts    int
		wantGranted bool
		wantReason  string
	}{
		{name: "yes approves a small plan", gate: flow.Gate{Yes: true, Threshold: 10}, accounts: 3, wantGranted: true},
		{name: "no terminal and no yes never approves", gate: flow.Gate{Threshold: 10}, input: "y\n", accounts: 3, wantReason: "--yes"},
		{name: "interactive y approves a small plan", gate: flow.Gate{Interactive: func() bool { return true }, Threshold: 10}, input: "y\n", accounts: 3, wantGranted: true},
		{name: "interactive n declines", gate: flow.Gate{Interactive: func() bool { return true }, Threshold: 10}, input: "n\n", accounts: 3, wantReason: "not confirmed"},
		{name: "at the threshold is still small", gate: flow.Gate{Yes: true, Threshold: 10}, accounts: 10, wantGranted: true},
		{name: "yes alone does not approve a large plan", gate: flow.Gate{Yes: true, Threshold: 10}, accounts: 11, wantReason: "--confirm-count 11"},
		{name: "yes with the right count approves a large plan", gate: flow.Gate{Yes: true, Threshold: 10, ConfirmCount: 11}, accounts: 11, wantGranted: true},
		{name: "yes with the wrong count does not", gate: flow.Gate{Yes: true, Threshold: 10, ConfirmCount: 5}, accounts: 11, wantReason: "--confirm-count 11"},
		{name: "interactive person types the count", gate: flow.Gate{Interactive: func() bool { return true }, Threshold: 10}, input: "y\n11\n", accounts: 11, wantGranted: true},
		{name: "interactive person types the wrong count", gate: flow.Gate{Interactive: func() bool { return true }, Threshold: 10}, input: "y\n12\n", accounts: 11, wantReason: "count was not confirmed"},
		{name: "interactive person types nothing", gate: flow.Gate{Interactive: func() bool { return true }, Threshold: 10}, input: "y\n", accounts: 11, wantReason: "count was not confirmed"},
		{name: "second confirmation can be turned off", gate: flow.Gate{Yes: true}, accounts: 500, wantGranted: true},
		{name: "without a terminal a typed count is never read", gate: flow.Gate{Yes: true, Interactive: func() bool { return false }, Threshold: 10}, input: "11\n", accounts: 11, wantReason: "--confirm-count 11"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			g := tt.gate
			g.In, g.Out = strings.NewReader(tt.input), &out
			got, err := g.Approve(tt.accounts)
			if err != nil {
				t.Fatal(err)
			}
			if got.Granted() != tt.wantGranted {
				t.Fatalf("Granted = %v, want %v (reason %q)", got.Granted(), tt.wantGranted, got.Reason())
			}
			if tt.wantGranted && got.Reason() != "" {
				t.Errorf("a granted approval has no reason, got %q", got.Reason())
			}
			if !tt.wantGranted && !strings.Contains(got.Reason(), tt.wantReason) {
				t.Errorf("reason %q should contain %q", got.Reason(), tt.wantReason)
			}
		})
	}
}

func TestZeroApprovalIsNotGranted(t *testing.T) {
	t.Parallel()
	var a flow.Approval
	if a.Granted() {
		t.Fatal("the zero Approval must never be granted: code that forgets to ask must not apply")
	}
}
