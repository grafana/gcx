package flow_test

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/datasources/onboard/flow"
)

func TestGateApprove(t *testing.T) {
	t.Parallel()
	force := func() (bool, error) { return true, nil }
	noBypass := func() (bool, error) { return false, nil }
	terminal := func() bool { return true }
	tests := []struct {
		name        string
		gate        flow.Gate
		input       string
		accounts    int
		wantGranted bool
		wantReason  string
		wantErr     string
	}{
		{name: "force approves a small plan", gate: flow.Gate{Bypass: force, Threshold: 10}, accounts: 3, wantGranted: true},
		{name: "agent mode without force is refused", gate: flow.Gate{Bypass: func() (bool, error) { return false, errors.New("use --force") }, Threshold: 10}, accounts: 3, wantErr: "--force"},
		{name: "a person answers y", gate: flow.Gate{Bypass: noBypass, Interactive: terminal, Threshold: 10}, input: "y\n", accounts: 3, wantGranted: true},
		{name: "yes is accepted too", gate: flow.Gate{Bypass: noBypass, Interactive: terminal, Threshold: 10}, input: "yes\n", accounts: 3, wantGranted: true},
		{name: "a person answers n", gate: flow.Gate{Bypass: noBypass, Interactive: terminal, Threshold: 10}, input: "n\n", accounts: 3, wantReason: "not confirmed"},
		{name: "a blank answer declines", gate: flow.Gate{Bypass: noBypass, Interactive: terminal, Threshold: 10}, input: "\n", accounts: 3, wantReason: "not confirmed"},
		{name: "closed input is an error, not a decline", gate: flow.Gate{Bypass: noBypass, Interactive: terminal, Threshold: 10}, input: "", accounts: 3, wantErr: "--force"},
		{name: "at the threshold is still small", gate: flow.Gate{Bypass: force, Threshold: 10}, accounts: 10, wantGranted: true},
		{name: "force alone does not approve a large plan", gate: flow.Gate{Bypass: force, Threshold: 10}, accounts: 11, wantReason: "--confirm-count 11"},
		{name: "force with the right count approves a large plan", gate: flow.Gate{Bypass: force, Threshold: 10, ConfirmCount: 11}, accounts: 11, wantGranted: true},
		{name: "force with the wrong count does not", gate: flow.Gate{Bypass: force, Threshold: 10, ConfirmCount: 5}, accounts: 11, wantReason: "--confirm-count 11"},
		{name: "a person types the count", gate: flow.Gate{Bypass: noBypass, Interactive: terminal, Threshold: 10}, input: "y\n11\n", accounts: 11, wantGranted: true},
		{name: "a person types the wrong count", gate: flow.Gate{Bypass: noBypass, Interactive: terminal, Threshold: 10}, input: "y\n12\n", accounts: 11, wantReason: "count was not confirmed"},
		{name: "a person types nothing", gate: flow.Gate{Bypass: noBypass, Interactive: terminal, Threshold: 10}, input: "y\n", accounts: 11, wantReason: "count was not confirmed"},
		{name: "second confirmation can be turned off", gate: flow.Gate{Bypass: force}, accounts: 500, wantGranted: true},
		{name: "without a terminal a typed count is never read", gate: flow.Gate{Bypass: force, Interactive: func() bool { return false }, Threshold: 10}, input: "11\n", accounts: 11, wantReason: "--confirm-count 11"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			g := tt.gate
			g.In, g.Out = bufio.NewReader(strings.NewReader(tt.input)), &out
			g.Prompt = func(q string) (bool, error) { return prompt(g.In, g.Out, q) }
			got, err := g.Approve(tt.accounts)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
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

// prompt is a stand-in for the command layer's [y/N] prompt.
func prompt(in *bufio.Reader, out io.Writer, question string) (bool, error) {
	fmt.Fprintf(out, "%s [y/N] ", question)
	line, err := in.ReadString('\n')
	if err != nil {
		return false, errors.New("confirmation unavailable (no interactive input): use --force to proceed")
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true, nil
	}
	return false, nil
}

func TestZeroApprovalIsNotGranted(t *testing.T) {
	t.Parallel()
	var a flow.Approval
	if a.Granted() {
		t.Fatal("the zero Approval must never be granted: code that forgets to ask must not apply")
	}
}
