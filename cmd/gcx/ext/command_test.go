//go:build !wasip1

package ext_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/grafana/gcx/cmd/gcx/ext"
	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// setup isolates the extensions directory and agent mode, and returns a local
// extension source directory.
func setup(t *testing.T, agentMode bool) string {
	t.Helper()
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("GCX_AUTO_APPROVE", "")
	agent.SetFlag(agentMode)
	t.Cleanup(func() { agent.SetFlag(false) })

	src := t.TempDir()
	manifest := "name: hello\nversion: 1.0.0\nplatforms: [{os: '*', arch: '*', path: hello}]\n"
	require.NoError(t, os.WriteFile(filepath.Join(src, "gcx-extension.yaml"), []byte(manifest), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(src, "hello"), nil, 0o600))
	return src
}

func execute(input string, args ...string) (string, error) {
	cmd := ext.Command()
	var out bytes.Buffer
	cmd.SetIn(strings.NewReader(input))
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func installed(t *testing.T) bool {
	t.Helper()
	out, err := execute("", "list", "-o", "json")
	require.NoError(t, err)
	return strings.Contains(out, `"hello"`)
}

func TestInstallConfirmation(t *testing.T) {
	t.Run("agent mode requires force", func(t *testing.T) {
		src := setup(t, true)
		_, err := execute("", "install", src)
		var usage *gcxerrors.UsageError
		require.ErrorAs(t, err, &usage)
		assert.False(t, installed(t))
	})

	t.Run("agent mode with GCX_AUTO_APPROVE", func(t *testing.T) {
		src := setup(t, true)
		t.Setenv("GCX_AUTO_APPROVE", "1")
		_, err := execute("", "install", src)
		require.NoError(t, err)
		assert.True(t, installed(t))
	})

	t.Run("declined prompt", func(t *testing.T) {
		src := setup(t, false)
		_, err := execute("n\n", "install", src)
		var detailed *gcxerrors.DetailedError
		require.ErrorAs(t, err, &detailed)
		require.NotNil(t, detailed.ExitCode)
		assert.Equal(t, gcxerrors.ExitCancelled, *detailed.ExitCode)
		assert.False(t, installed(t))
	})

	t.Run("accepted prompt", func(t *testing.T) {
		src := setup(t, false)
		_, err := execute("y\n", "install", src)
		require.NoError(t, err)
		assert.True(t, installed(t))
	})
}

func TestInstallRejectsSourceBeforePrompt(t *testing.T) {
	setup(t, false)
	out, err := execute("y\n", "install", "https://alice:s3cr3t@git.example.com/team/ext.git")
	var usage *gcxerrors.UsageError
	require.ErrorAs(t, err, &usage)
	assert.NotContains(t, out, "[y/N]")
	assert.NotContains(t, out, "s3cr3t")
	assert.NotContains(t, err.Error(), "s3cr3t")
}

func TestExtensionErrors(t *testing.T) {
	src := setup(t, false)
	require.NoError(t, os.Remove(filepath.Join(src, "gcx-extension.yaml")))

	for _, args := range [][]string{
		{"nope"},
		{"uninstall", "nope"},
		{"update", "nope"},
		{"install", "--force", filepath.Join(src, "missing")},
	} {
		_, err := execute("", args...)
		var usage *gcxerrors.UsageError
		require.ErrorAs(t, err, &usage, args)
	}

	_, err := execute("", "install", "--force", src)
	var detailed *gcxerrors.DetailedError
	require.ErrorAs(t, err, &detailed)
	assert.Equal(t, "Invalid extension manifest", detailed.Summary)
}
