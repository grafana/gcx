package assistant_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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

func TestTaskNeedsInput(t *testing.T) {
	for _, event := range []string{
		`"kind":"task","id":"task"`,
		`"kind":"status-update","taskId":"task","final":true`,
	} {
		t.Run(event, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `data: {"jsonrpc":"2.0","result":{%s,"contextId":"chat","status":{"state":"input-required","message":{"parts":[{"kind":"text","text":"Which service?"}]}}}}`, event)
			}))
			defer server.Close()
			var events []assistant.StreamEvent
			got := assistant.StreamChat(t.Context(), server.URL, "", assistant.DefaultAgentID, "hello", assistant.StreamOptions{OnEvent: func(e assistant.StreamEvent) { events = append(events, e) }}, nil, server.Client())
			require.True(t, got.InputRequired)
			require.False(t, got.Completed)
			require.Empty(t, got.ErrorMessage)
			require.Equal(t, "Which service?", got.Response)
			require.Len(t, events, 2)
			require.True(t, events[1].Final)
			require.Equal(t, "input-required", events[1].State)
		})
	}
}

func TestInterruptedApprovalKeepsReply(t *testing.T) {
	for _, stop := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel=%t", stop), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "/approval/") {
					if stop {
						cancel()
					}
					http.Error(w, "unavailable", http.StatusInternalServerError)
					return
				}
				_, _ = io.WriteString(w, `data: {"jsonrpc":"2.0","result":{"kind":"artifact-update","taskId":"task","contextId":"chat","artifact":{"name":"step.message","parts":[{"kind":"text","text":"Checking logs"}]}}}
data: {"jsonrpc":"2.0","result":{"kind":"artifact-update","taskId":"task","contextId":"chat","artifact":{"name":"step.approval","parts":[{"kind":"data","data":{"id":"approval","chatId":"chat","toolName":"query","toolInput":{}}}]}}}
`)
			}))
			defer server.Close()
			var last assistant.StreamEvent
			got := assistant.StreamChat(ctx, server.URL, "", assistant.DefaultAgentID, "test", assistant.StreamOptions{OnEvent: func(e assistant.StreamEvent) { last = e }}, nil, server.Client())
			require.Equal(t, stop, got.Canceled)
			require.Equal(t, !stop, got.Failed)
			require.Equal(t, "Checking logs", got.Response)
			if stop {
				require.True(t, last.Final)
				require.Equal(t, "canceled", last.State)
			} else {
				require.Contains(t, got.ErrorMessage, "HTTP 500")
			}
		})
	}
}
