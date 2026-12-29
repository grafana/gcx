//nolint:testpackage // Testing unexported functions requires same package
package onboard

import (
	"bytes"
	"context"
	"testing"

	"github.com/grafana/gcx/internal/datasources/onboard/gcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGcloudExecutor(t *testing.T) {
	t.Run("executes all setup including key creation", func(t *testing.T) {
		var buf bytes.Buffer
		executor := newGcloudExecutor(context.Background(), &buf)

		steps := []gcp.NextStep{
			{Issue: "Enable the APIs", Commands: []string{"echo 'APIs enabled'"}},
			{Issue: "Create a key. Each run adds a new key...", Commands: []string{
				"echo 'Key created'",
				"echo 'File written'",
			}},
		}

		err := executor.ExecuteSetupSteps(steps)
		require.NoError(t, err)

		output := buf.String()
		assert.Contains(t, output, "Enable the APIs")
		assert.Contains(t, output, "Create a key")
		// Verify commands are logged
		assert.Contains(t, output, "$ echo")
	})

	t.Run("executes valid commands", func(t *testing.T) {
		var buf bytes.Buffer
		executor := newGcloudExecutor(context.Background(), &buf)

		steps := []gcp.NextStep{
			{Issue: "Echo test", Commands: []string{"echo 'hello world'"}},
		}

		err := executor.ExecuteSetupSteps(steps)
		require.NoError(t, err)

		output := buf.String()
		assert.Contains(t, output, "Echo test")
		assert.Contains(t, output, "hello world")
	})

	t.Run("stops on first error", func(t *testing.T) {
		var buf bytes.Buffer
		executor := newGcloudExecutor(context.Background(), &buf)

		steps := []gcp.NextStep{
			{Issue: "Fail command", Commands: []string{"false"}},
			{Issue: "Should not run", Commands: []string{"echo 'should not appear'"}},
		}

		err := executor.ExecuteSetupSteps(steps)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "step 1 failed")

		output := buf.String()
		assert.NotContains(t, output, "should not appear")
	})
}

func TestExecuteCommand(t *testing.T) {
	t.Run("handles empty command", func(t *testing.T) {
		var buf bytes.Buffer
		executor := newGcloudExecutor(context.Background(), &buf)
		err := executor.executeCommand("")
		assert.Error(t, err)
	})

	t.Run("executes echo command", func(t *testing.T) {
		var buf bytes.Buffer
		executor := newGcloudExecutor(context.Background(), &buf)
		err := executor.executeCommand("echo test")
		require.NoError(t, err)
		assert.Contains(t, buf.String(), "test")
	})

	t.Run("handles shell redirections", func(t *testing.T) {
		var buf bytes.Buffer
		executor := newGcloudExecutor(context.Background(), &buf)
		// This should work because sh -c handles >/dev/null
		err := executor.executeCommand("echo 'test' >/dev/null 2>&1")
		require.NoError(t, err)
	})

	t.Run("handles pipes and logic operators", func(t *testing.T) {
		var buf bytes.Buffer
		executor := newGcloudExecutor(context.Background(), &buf)
		// This should work: false || echo 'fallback'
		err := executor.executeCommand("false || echo 'fallback'")
		require.NoError(t, err)
		assert.Contains(t, buf.String(), "fallback")
	})
}

func TestExtractErrorMessage(t *testing.T) {
	t.Run("unauthenticated error", func(t *testing.T) {
		var buf bytes.Buffer
		executor := newGcloudExecutor(context.Background(), &buf)
		stderr := `ERROR: (gcloud.services.enable) You do not currently have an active account selected.
Please run:

  $ gcloud auth login

to obtain new credentials.`
		msg := executor.extractErrorMessage(stderr)
		assert.Equal(t, "You do not currently have an active account selected.", msg)
	})

	t.Run("project not found error", func(t *testing.T) {
		var buf bytes.Buffer
		executor := newGcloudExecutor(context.Background(), &buf)
		stderr := `ERROR: (gcloud.services.enable) [account@example.com] does not have permission to access projects instance [invalid-proj] (or it may not exist): Project 'invalid-proj' not found or permission denied.`
		msg := executor.extractErrorMessage(stderr)
		// Should skip the [account@example.com] part
		assert.Equal(t, `does not have permission to access projects instance [invalid-proj] (or it may not exist): Project 'invalid-proj' not found or permission denied.`, msg)
	})

	t.Run("simple error format", func(t *testing.T) {
		var buf bytes.Buffer
		executor := newGcloudExecutor(context.Background(), &buf)
		stderr := `ERROR: (gcloud.command) Something went wrong`
		msg := executor.extractErrorMessage(stderr)
		assert.Equal(t, "Something went wrong", msg)
	})

	t.Run("no error message", func(t *testing.T) {
		var buf bytes.Buffer
		executor := newGcloudExecutor(context.Background(), &buf)
		stderr := "Some output without ERROR"
		msg := executor.extractErrorMessage(stderr)
		assert.Empty(t, msg)
	})
}
