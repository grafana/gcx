package onboard

import (
	"bytes"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/agent"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

//nolint:paralleltest // t.Setenv changes the process environment, which the confirmation rules read.
func TestConfirmApply(t *testing.T) {
	tests := []struct {
		name       string
		force      bool
		agentMode  bool
		autoApply  string
		input      string
		want       bool
		wantErr    string
		wantPrompt bool
	}{
		{name: "force proceeds without a prompt", force: true, want: true},
		{name: "force proceeds in agent mode", force: true, agentMode: true, want: true},
		{name: "agent mode without force is refused", agentMode: true, wantErr: "--force"},
		{name: "auto-approval proceeds in agent mode", agentMode: true, autoApply: "true", want: true},
		{name: "a person answers y", input: "y\n", want: true, wantPrompt: true},
		{name: "a person answers n", input: "n\n", want: false, wantPrompt: true},
		{name: "a blank answer declines", input: "\n", want: false, wantPrompt: true},
		{name: "closed input is an error naming --force", input: "", wantErr: "--force", wantPrompt: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agent.SetFlag(tt.agentMode)
			t.Cleanup(agent.ResetForTesting)
			t.Setenv("GCX_AUTO_APPROVE", tt.autoApply)
			var errOut bytes.Buffer
			cmd := &cobra.Command{}
			cmd.SetIn(strings.NewReader(tt.input))
			cmd.SetErr(&errOut)
			got, err := confirmApply(cmd, tt.force)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("confirm = %v, want %v", got, tt.want)
			}
			if prompted := strings.Contains(errOut.String(), "[y/N]"); prompted != tt.wantPrompt {
				t.Errorf("prompted = %v, want %v (stderr %q)", prompted, tt.wantPrompt, errOut.String())
			}
		})
	}
}

func TestOptsValidateRejectsAnUnknownOutputFormat(t *testing.T) {
	t.Parallel()
	for name, opts := range map[string]interface{ Validate() error }{
		"gcp":   newTestGCPOpts("nonsense"),
		"azure": newTestAzureOpts("nonsense"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := opts.Validate(); err == nil {
				t.Error("an unknown output format must be rejected before anything runs")
			}
		})
	}
}

func newTestGCPOpts(format string) *gcpOpts {
	o := &gcpOpts{}
	o.setup(pflag.NewFlagSet("t", pflag.ContinueOnError))
	o.IO.OutputFormat = format
	return o
}

func newTestAzureOpts(format string) *azureOpts {
	o := &azureOpts{}
	o.setup(pflag.NewFlagSet("t", pflag.ContinueOnError))
	o.IO.OutputFormat = format
	return o
}
