package flow_test

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"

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

func TestExecRunnerStopsACommandThatDoesNotAnswer(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	start := time.Now()
	_, err := flow.ExecRunner{Timeout: 100 * time.Millisecond}.Run(context.Background(), "sh", "-c", "sleep 30")
	if err == nil || !strings.Contains(err.Error(), "no answer within") {
		t.Fatalf("expected a timeout error, got %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Errorf("the command was not stopped promptly: %s", time.Since(start))
	}
}
