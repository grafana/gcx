package onboard

import (
	"testing"

	"github.com/grafana/gcx/internal/datasources/onboard/flow"
	"github.com/spf13/pflag"
)

func TestGateFlagsValidate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		flags   gateFlags
		wantErr bool
	}{
		{name: "defaults", flags: gateFlags{MaxAccounts: flow.DefaultLargePlanThreshold}},
		{name: "zero would switch the second confirmation off", flags: gateFlags{MaxAccounts: 0}, wantErr: true},
		{name: "negative limit", flags: gateFlags{MaxAccounts: -1}, wantErr: true},
		{name: "negative count", flags: gateFlags{MaxAccounts: 10, ConfirmCount: -3}, wantErr: true},
		{name: "a lower limit is fine", flags: gateFlags{MaxAccounts: 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if err := tt.flags.Validate(); (err != nil) != tt.wantErr {
				t.Errorf("validate() = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestGateFlagsThreshold(t *testing.T) {
	t.Parallel()
	d := flow.DefaultLargePlanThreshold
	tests := []struct {
		name        string
		max         int
		interactive bool
		want        int
	}{
		{name: "default stays", max: d, want: d},
		{name: "a person may raise the limit", max: 100, interactive: true, want: 100},
		{name: "without a terminal the limit cannot be raised", max: 100000, want: d},
		{name: "without a terminal it can be lowered", max: 2, want: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := gateFlags{MaxAccounts: tt.max}
			if got := f.threshold(tt.interactive); got != tt.want {
				t.Errorf("threshold = %d, want %d", got, tt.want)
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
