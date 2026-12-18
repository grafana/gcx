package onboard

import (
	"bytes"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/datasources/onboard/gcp"
)

func TestNewConfirm(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		yes         bool
		interactive bool
		input       string
		want        bool
		wantPrompt  bool
	}{
		{name: "yes flag applies without prompting", yes: true, want: true},
		{name: "no terminal never applies", interactive: false, input: "y\n", want: false},
		{name: "person answers y", interactive: true, input: "y\n", want: true, wantPrompt: true},
		{name: "answer is case and space insensitive", interactive: true, input: " Y \n", want: true, wantPrompt: true},
		{name: "person answers n", interactive: true, input: "n\n", want: false, wantPrompt: true},
		{name: "any other answer declines", interactive: true, input: "yes please\n", want: false, wantPrompt: true},
		{name: "closed input declines", interactive: true, input: "", want: false, wantPrompt: true},
		{name: "answer without newline is read", interactive: true, input: "y", want: true, wantPrompt: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			confirm := newConfirm(tt.yes, func() bool { return tt.interactive }, strings.NewReader(tt.input), &out)
			got, err := confirm(gcp.Plan{})
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("confirm = %v, want %v", got, tt.want)
			}
			if prompted := out.Len() > 0; prompted != tt.wantPrompt {
				t.Errorf("prompted = %v, want %v", prompted, tt.wantPrompt)
			}
		})
	}
}
