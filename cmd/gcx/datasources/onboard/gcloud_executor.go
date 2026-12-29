package onboard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"

	"github.com/grafana/gcx/internal/datasources/onboard/gcp"
	cmdio "github.com/grafana/gcx/internal/output"
)

// gcloudExecutor runs gcloud commands from setup steps.
//
//nolint:containedctx // context.Context is needed for all command executions
type gcloudExecutor struct {
	ctx    context.Context
	stderr io.Writer
}

// newGcloudExecutor creates an executor that logs to stderr.
//
//nolint:contextcheck // context can be nil, we provide a default
func newGcloudExecutor(ctx context.Context, stderr io.Writer) *gcloudExecutor {
	if ctx == nil {
		ctx = context.Background()
	}
	return &gcloudExecutor{ctx: ctx, stderr: stderr}
}

// ExecuteSetupSteps runs all setup steps: enable APIs, create service account,
// grant roles, and create the key. It stops on the first error and returns it.
func (e *gcloudExecutor) ExecuteSetupSteps(steps []gcp.NextStep) error {
	for i, step := range steps {
		// Skip the final onboarding command (that's handled separately).
		if strings.Contains(step.Issue, "Run onboarding") {
			continue
		}

		cmdio.Info(e.stderr, "Step %d: %s", i+1, step.Issue)

		// Execute each command in the step.
		for _, cmd := range step.Commands {
			if err := e.executeCommand(cmd); err != nil {
				return fmt.Errorf("step %d failed: %w", i+1, err)
			}
		}
		cmdio.Success(e.stderr, "Step %d complete.", i+1)
	}
	return nil
}

// executeCommand runs a shell command. It passes the full command string to
// sh -c so that redirections (>, >>) and pipes (||, &&) work correctly.
// Captures stderr separately to provide better error messages on failure.
func (e *gcloudExecutor) executeCommand(cmd string) error {
	if strings.TrimSpace(cmd) == "" {
		return errors.New("empty command")
	}

	cmdio.Info(e.stderr, "  $ %s", cmd)

	// Execute via shell to handle redirections and pipes.
	// Let stdout go to terminal directly, but capture stderr for error reporting.
	var stderrBuf bytes.Buffer
	c := exec.CommandContext(e.ctx, "sh", "-c", cmd)
	c.Stdout = nil // Let output go to inherited stdout
	c.Stderr = &stderrBuf

	if err := c.Run(); err != nil {
		// Extract the error message from stderr if available
		stderrStr := stderrBuf.String()
		errorMsg := e.extractErrorMessage(stderrStr)

		// Show the full stderr output
		if stderrBuf.Len() > 0 {
			fmt.Fprintf(e.stderr, "\nError output:\n%s\n", stderrStr)
		}

		// Return error with extracted message if available
		if errorMsg != "" {
			return fmt.Errorf("%s", errorMsg)
		}
		return fmt.Errorf("command failed with exit status %d", c.ProcessState.ExitCode())
	}
	return nil
}

// extractErrorMessage pulls the first useful error message from gcloud output.
// gcloud typically starts errors with "ERROR: (command.name) message"
// This extracts just the message part, skipping the command prefix.
func (e *gcloudExecutor) extractErrorMessage(stderr string) string {
	//nolint:modernize // Split is clearer than SplitSeq for this use case
	lines := strings.Split(stderr, "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "ERROR:") {
			continue
		}
		return e.extractMessageFromError(line)
	}
	return ""
}

// extractMessageFromError extracts the message portion from an ERROR line.
func (e *gcloudExecutor) extractMessageFromError(errorLine string) string {
	// Find the closing paren + space: "ERROR: (command) [account] message"
	//nolint:modernize // Index is clearer than Cut for finding separator position
	idx := strings.Index(errorLine, ") ")
	if idx == -1 {
		// Fallback: just remove the ERROR: prefix
		return strings.TrimPrefix(errorLine, "ERROR: ")
	}

	msg := strings.TrimSpace(errorLine[idx+2:])

	// Skip account info if present (e.g., "[account@example.com] actual message")
	if strings.HasPrefix(msg, "[") {
		closeIdx := strings.Index(msg, "] ")
		if closeIdx != -1 {
			msg = strings.TrimSpace(msg[closeIdx+2:])
		}
	}

	// Return only the first line, skip multi-line suggestions
	if idx := strings.Index(msg, "\n"); idx != -1 {
		msg = msg[:idx]
	}

	return msg
}

// GetActiveAccount returns the currently authenticated gcloud account.
func (e *gcloudExecutor) GetActiveAccount() (string, error) {
	c := exec.CommandContext(e.ctx, "gcloud", "auth", "list", "--filter=status:ACTIVE", "--format=value(account)")
	var stdout bytes.Buffer
	c.Stdout = &stdout
	c.Stderr = io.Discard

	if err := c.Run(); err != nil {
		return "", fmt.Errorf("could not get active account: %w", err)
	}

	account := strings.TrimSpace(stdout.String())
	if account == "" {
		return "", errors.New("no active gcloud account found")
	}
	return account, nil
}

// GetCurrentProject returns the currently configured gcloud project.
// Returns empty string if no project is configured.
func (e *gcloudExecutor) GetCurrentProject() (string, error) {
	c := exec.CommandContext(e.ctx, "gcloud", "config", "get-value", "project")
	var stdout bytes.Buffer
	c.Stdout = &stdout
	c.Stderr = io.Discard

	if err := c.Run(); err != nil {
		return "", nil // No error if not set
	}

	project := strings.TrimSpace(stdout.String())
	return project, nil
}

// ProjectInfo represents a GCP project.
type ProjectInfo struct {
	ID   string
	Name string
}

// ListProjects returns a list of accessible GCP projects.
// Returns up to maxProjects entries.
func (e *gcloudExecutor) ListProjects(maxProjects int) ([]ProjectInfo, error) {
	// Use a high limit in gcloud to filter locally
	c := exec.CommandContext(e.ctx, "gcloud", "projects", "list", "--limit=100", "--format=value(projectId,name)")
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	c.Stdout = &stdout
	c.Stderr = &stderr

	// Intentionally ignore errors from list command - user may not have permission or no projects
	_ = c.Run()

	var projects []ProjectInfo
	//nolint:modernize // Split is clearer than SplitSeq for this use case
	for _, line := range strings.Split(stdout.String(), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) >= 1 {
			proj := ProjectInfo{ID: parts[0]}
			if len(parts) >= 2 {
				proj.Name = strings.Join(parts[1:], " ")
			}
			projects = append(projects, proj)
			if len(projects) >= maxProjects {
				break
			}
		}
	}
	return projects, nil
}
