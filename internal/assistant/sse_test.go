package assistant_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/grafana/gcx/internal/assistant"
	"github.com/stretchr/testify/require"
)

func TestInterruptedTaskPreservesProgress(t *testing.T) {
	stream := `data: {"jsonrpc":"2.0","result":{"kind":"status-update","taskId":"task","contextId":"chat","status":{"state":"working"}}}
data: {"jsonrpc":"2.0","result":{"kind":"artifact-update","taskId":"task","contextId":"chat","artifact":{"name":"step.message","parts":[{"kind":"text","text":"Checking logs"}]}}}
`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, stream) }))
	defer server.Close()
	got := assistant.StreamChat(t.Context(), server.URL, "", assistant.DefaultAgentID, "hello", assistant.StreamOptions{}, assistant.NopLogger{}, server.Client())
	require.False(t, got.Failed)
	require.NotEmpty(t, got.ErrorMessage)
	require.False(t, got.Completed)
	require.Equal(t, "Checking logs", got.Response)
	require.Equal(t, "task", got.TaskID)
	require.Equal(t, "chat", got.ContextID)
}
