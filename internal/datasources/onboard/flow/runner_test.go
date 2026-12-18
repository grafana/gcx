package flow_test

import (
	"context"
	"testing"

	"github.com/grafana/gcx/internal/datasources/onboard/flow"
)

func TestFirstLine(t *testing.T) {
	t.Parallel()
	tests := map[string]struct{ in, want string }{
		"empty":             {"", ""},
		"single line":       {"user@example.com\n", "user@example.com"},
		"first of many":     {"a\nb\nc\n", "a"},
		"surrounding space": {"  a  \n b", "a"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := flow.FirstLine([]byte(tt.in)); got != tt.want {
				t.Errorf("FirstLine(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestExecRunnerErrorHidesOutput(t *testing.T) {
	t.Parallel()
	_, err := flow.ExecRunner{}.Run(context.Background(), "sh", "-c", "echo secret-output >&2; exit 3")
	if err == nil {
		t.Fatal("expected an error")
	}
	if got := err.Error(); got != "running sh: exit status 3" {
		t.Errorf("error = %q", got)
	}
}
