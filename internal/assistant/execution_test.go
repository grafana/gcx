package assistant_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/grafana/gcx/internal/assistant"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type approvalFunc func(assistant.ApprovalRequest) bool

func (f approvalFunc) HandleApproval(req assistant.ApprovalRequest) bool { return f(req) }

func TestServerToolConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name        string
		allow, fail bool
	}{
		{name: "approved", allow: true}, {name: "declined"}, {name: "failed decision", allow: true, fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, msg := uuid.NewString(), uuid.NewString()
			path := "/api/cli/v1/chats/" + id + "/execution"
			var requestID string
			var decisions int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if discoverPrompt(w, r, id) {
					return
				}
				tools := path + "/" + requestID + "/browser-tool/v2"
				switch r.Method + " " + r.URL.Path {
				case "POST " + path:
					var body struct {
						Execution struct {
							RequestID string `json:"requestId"`
						} `json:"execution"`
					}
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
					requestID = body.Execution.RequestID
					fmt.Fprintln(w, `data: {"sequence":1,"chunks":[{"type":"start","messageId":"`+msg+`"},{"type":"tool-input-available","toolCallId":"run","toolName":"query","input":{"expr":"up"}}]}`)
					fmt.Fprintln(w, "data: [DONE]")
				case "GET " + tools:
					assert.Equal(t, msg, r.URL.Query().Get("messageId"))
					assert.Equal(t, "run", r.URL.Query().Get("toolCallId"))
					fmt.Fprint(w, `{"data":{"status":"available","backendAvailable":true}}`)
				case "POST " + tools + "/decision":
					decisions++
					var body map[string]any
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
					assert.Equal(t, map[string]any{"messageId": msg, "toolCallId": "run", "approved": tc.allow, "backendExecution": true}, body)
					if tc.fail {
						http.Error(w, "conflict", http.StatusConflict)
						return
					}
					fmt.Fprintf(w, `{"data":{"approved":%t}}`, tc.allow)
				case "GET " + path + "/" + requestID + "/events":
					assert.Equal(t, "1", r.URL.Query().Get("after"))
					fmt.Fprintln(w, `data: {"sequence":2,"chunks":[{"type":"text-delta","delta":"Done"},{"type":"finish"}]}`)
					fmt.Fprintln(w, "data: [DONE]")
				default:
					t.Errorf("unexpected request %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			client := assistant.New(assistant.ClientOptions{APIEndpoint: server.URL, HTTPClient: server.Client()})
			result, err := client.Prompt(t.Context(), "query", assistant.StreamOptions{ContextID: id}, approvalFunc(func(req assistant.ApprovalRequest) bool {
				assert.Equal(t, "query", req.ToolName)
				assert.JSONEq(t, `{"expr":"up"}`, string(req.ToolInput))
				return tc.allow
			}), nil)
			require.NoError(t, err)
			require.Equal(t, 1, decisions)
			require.Equal(t, tc.fail, result.Failed, result.ErrorMessage)
			require.Equal(t, !tc.fail, result.Completed)
		})
	}
}

func TestPromptInterrupted(t *testing.T) {
	for _, tc := range []struct {
		name, frame string
		cancel      bool
	}{
		{name: "empty", frame: "data: [DONE]"},
		{name: "disconnect", frame: `data: {"sequence":1,"chunks":[{"type":"text-delta","delta":"partial"}]}`},
		{name: "abort", frame: `data: {"sequence":1,"chunks":[{"type":"abort"}]}`},
		{name: "cancel", cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			id := uuid.NewString()
			var posts int
			stopped := make(chan string, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if discoverPrompt(w, r, id) {
					return
				}
				if strings.HasSuffix(r.URL.Path, "/cancel") {
					assert.Equal(t, http.MethodPost, r.Method)
					assert.Equal(t, "true", r.URL.Query().Get("stoppedByUser"))
					stopped <- r.URL.Path
					return
				}
				if r.Method == http.MethodPost {
					posts++
				}
				if tc.cancel {
					cancel()
					return
				}
				fmt.Fprintln(w, tc.frame)
			}))
			defer server.Close()
			client := assistant.New(assistant.ClientOptions{APIEndpoint: server.URL, HTTPClient: server.Client()})
			var final []assistant.StreamEvent
			result, err := client.Prompt(ctx, "hello", assistant.StreamOptions{ContextID: id, OnEvent: func(e assistant.StreamEvent) {
				if e.Final {
					final = append(final, e)
				}
			}}, nil, nil)
			require.NoError(t, err)
			require.False(t, result.Completed)
			require.Equal(t, id, result.ContextID)
			require.NotEmpty(t, result.TaskID)
			if tc.cancel || tc.name == "abort" {
				require.Equal(t, []assistant.StreamEvent{{Type: "status", State: "canceled", Final: true, ContextID: id, TaskID: result.TaskID}}, final)
			}
			switch {
			case tc.cancel:
				require.True(t, result.Canceled)
				select {
				case path := <-stopped:
					require.Equal(t, "/api/cli/v1/chats/"+id+"/execution/"+result.TaskID+"/cancel", path)
				default:
					t.Fatal("missing stop request")
				}
			case tc.name == "disconnect":
				require.False(t, result.Failed)
				require.NotEmpty(t, result.ErrorMessage)
			case tc.name == "abort":
				require.True(t, result.Canceled)
			default:
				require.True(t, result.Failed)
			}
			require.Equal(t, 1, posts)
		})
	}
}

func discoverPrompt(w http.ResponseWriter, r *http.Request, id string) bool {
	switch {
	case strings.HasSuffix(r.URL.Path, "/chats/"+id):
		fmt.Fprintf(w, `{"data":{"id":"%s","engine":"aisdk"}}`, id)
	case strings.HasSuffix(r.URL.Path, "agent-card.json"):
		_, _ = io.WriteString(w, `{"capabilities":{"extensions":[{"uri":"https://grafana.com/extensions/chat-execution/v1","params":{"create":true}}]}}`)
	default:
		return false
	}
	return true
}
