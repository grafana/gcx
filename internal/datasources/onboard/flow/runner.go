package flow

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// Runner runs an external command, such as gcloud or az, and returns its
// standard output. It is the seam that lets tests replace the cloud CLI.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// ExecRunner runs real commands.
type ExecRunner struct{}

// Run runs the command and returns its standard output. The error names the
// command and how it ended, not its output, which may hold credentials.
func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return nil, fmt.Errorf("running %s: %w", name, err)
	}
	return out, nil
}

// FirstLine returns the first line of command output, trimmed.
func FirstLine(b []byte) string {
	s := strings.TrimSpace(string(b))
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}
