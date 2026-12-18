package gcp

import (
	"context"
	"fmt"
	"os/exec"
)

// ExecRunner runs real commands, such as gcloud.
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
