package conversations_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers/agento11y/conversations"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTableCodec_TitleTruncation(t *testing.T) {
	convs := []conversations.Conversation{
		{ID: "c1", Title: strings.Repeat("A", 50), GenerationCount: 1},
	}

	codec := conversations.Table().Codec("table")
	var buf bytes.Buffer
	require.NoError(t, codec.Encode(&buf, convs))
	assert.Contains(t, buf.String(), "...")
	assert.NotContains(t, buf.String(), strings.Repeat("A", 50))
}

func TestCommands_HasAnnotationCommands(t *testing.T) {
	cmd := conversations.Commands(nil)

	for _, sub := range []string{"list-annotations", "annotate"} {
		c, _, err := cmd.Find([]string{sub})
		require.NoError(t, err)
		assert.Equal(t, sub, c.Name())
	}
}

func TestAnnotateCommand_RequiresBody(t *testing.T) {
	cmd := conversations.Commands(nil)
	cmd.SetArgs([]string{"annotate", "conv-1"})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--body is required")
}

func TestAnnotateCommand_RejectsInvalidTag(t *testing.T) {
	cmd := conversations.Commands(nil)
	cmd.SetArgs([]string{"annotate", "conv-1", "--body", "note", "--tag", "not-a-tag"})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid --tag")
}

func TestAnnotateCommand_RejectsInvalidMetadataJSON(t *testing.T) {
	cmd := conversations.Commands(nil)
	cmd.SetArgs([]string{"annotate", "conv-1", "--body", "note", "--metadata-json", "[]"})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid --metadata-json")
}

func TestListCommands_RejectInvalidLimitBeforeAPICall(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"list negative", []string{"list", "--limit", "-1"}},
		{"list-annotations zero", []string{"list-annotations", "conv-1", "--limit", "0"}},
		{"list-annotations negative", []string{"list-annotations", "conv-1", "--limit", "-3"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// A nil loader would fail if the command got as far as building a client.
			cmd := conversations.Commands(nil)
			cmd.SetArgs(tt.args)
			cmd.SilenceUsage = true
			cmd.SilenceErrors = true
			err := cmd.Execute()
			require.Error(t, err)
			var usageErr *gcxerrors.UsageError
			require.ErrorAs(t, err, &usageErr)
			assert.Contains(t, err.Error(), "--limit")
		})
	}
}
