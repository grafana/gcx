package agents_test

import (
	"testing"

	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers/agento11y/agents"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListCommand_RejectsNegativeLimitBeforeAPICall(t *testing.T) {
	// A nil loader would fail if the command got as far as building a client.
	cmd := agents.Commands(nil)
	cmd.SetArgs([]string{"list", "--limit", "-1"})
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true

	err := cmd.Execute()
	require.Error(t, err)
	var usageErr *gcxerrors.UsageError
	require.ErrorAs(t, err, &usageErr)
	assert.Contains(t, err.Error(), "--limit -1")
}
