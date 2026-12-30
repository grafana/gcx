package flow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Runner runs an external command, such as gcloud or az, and returns its
// standard output. It is the seam that lets tests replace the cloud CLI.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// DefaultCommandTimeout bounds one run of a cloud CLI. A CLI that does not
// answer, such as one waiting on a network or a prompt, must not hang gcx.
const DefaultCommandTimeout = 12 * time.Second

// ExecRunner runs real commands.
type ExecRunner struct {
	// Timeout bounds each command. Zero means DefaultCommandTimeout.
	Timeout time.Duration
}

// Run runs the command and returns its standard output. The error names the
// command and how it ended, not its output, which may hold credentials.
func (r ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = DefaultCommandTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	// Cloud CLIs do not need gcx's working directory, and a process that
	// outlives its parent must not keep the person's current directory in use.
	cmd.Dir = workDir()
	// A wrapper script can leave a child that still holds the output pipe after
	// it is killed; do not wait for it forever.
	cmd.WaitDelay = time.Second
	cmd.Cancel = func() error { return killTree(ctx, cmd) }
	out, err := cmd.Output()
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("running %s: no answer within %s", name, timeout)
		}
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

// workDir is the directory cloud CLIs run in: the root of the current volume.
func workDir() string {
	wd, err := os.Getwd()
	if err != nil {
		return string(os.PathSeparator)
	}
	if vol := filepath.VolumeName(wd); vol != "" {
		return vol + string(os.PathSeparator)
	}
	return string(os.PathSeparator)
}

// killTree stops the command. On Windows the Azure CLI is a batch wrapper
// around a Python child, and killing only the wrapper leaves the child running,
// so the whole tree is stopped.
func killTree(ctx context.Context, cmd *exec.Cmd) error {
	if runtime.GOOS == "windows" {
		kctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = exec.CommandContext(kctx, "taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid)).Run() //nolint:gosec // the argument is our child's process ID
	}
	return cmd.Process.Kill()
}
