package agento11y_test

import (
	"testing"

	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers/agento11y/eval/collections"
	"github.com/grafana/gcx/internal/providers/agento11y/eval/savedconversations"
	"github.com/grafana/gcx/internal/providers/agento11y/eval/templates"
	"github.com/grafana/gcx/internal/providers/agento11y/generations"
	"github.com/grafana/gcx/internal/providers/agento11y/modelrates"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A negative --limit must be a usage error raised before any client is built.
func TestListCommands_RejectNegativeLimitBeforeAPICall(t *testing.T) {
	tests := []struct {
		name string
		cmd  func() *cobra.Command
		args []string
	}{
		{"templates list", func() *cobra.Command { return templates.Commands(nil) }, []string{"list", "--limit", "-1"}},
		{"model-rates list", func() *cobra.Command { return modelrates.Commands(nil) }, []string{"list", "--limit", "-1"}},
		{"saved-conversations list", func() *cobra.Command { return savedconversations.Commands(nil) }, []string{"list", "--limit", "-1"}},
		{"collections list", func() *cobra.Command { return collections.Commands(nil) }, []string{"list", "--limit", "-1"}},
		{"collections list-conversations", func() *cobra.Command { return collections.Commands(nil) }, []string{"list-conversations", "col-1", "--limit", "-1"}},
		{"generations list-scores", func() *cobra.Command { return generations.Commands(nil) }, []string{"list-scores", "gen-1", "--limit", "-1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := tt.cmd()
			cmd.SetArgs(tt.args)
			cmd.SilenceUsage = true
			cmd.SilenceErrors = true

			err := cmd.Execute()
			require.Error(t, err)
			var usageErr *gcxerrors.UsageError
			require.ErrorAs(t, err, &usageErr)
			assert.Contains(t, err.Error(), "--limit -1")
		})
	}
}
