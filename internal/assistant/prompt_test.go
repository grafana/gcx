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
	"time"

	"github.com/google/uuid"
	"github.com/grafana/gcx/internal/assistant"
	"github.com/grafana/gcx/internal/retry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func retryingPromptClient(server *httptest.Server) *assistant.Client {
	client := server.Client()
	client.Transport = &retry.Transport{Base: client.Transport, MinBackoff: time.Millisecond, MaxBackoff: time.Millisecond}
	return assistant.New(assistant.ClientOptions{APIEndpoint: server.URL, HTTPClient: client})
}

func TestPromptDoesNotReplayRateLimitedWrites(t *testing.T) {
	for _, tc := range []struct {
		path, contextID string
	}{
		{"chats", ""},
		{"execution", uuid.NewString()},
	} {
		t.Run(tc.path, func(t *testing.T) {
			var posts int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if discoverPrompt(w, r, tc.contextID) {
					return
				}
				assert.Equal(t, http.MethodPost, r.Method)
				assert.True(t, strings.HasSuffix(r.URL.Path, "/"+tc.path))
				posts++
				http.Error(w, "rate limited", http.StatusTooManyRequests)
			}))
			defer server.Close()

			result, err := retryingPromptClient(server).Prompt(t.Context(), "hello", assistant.StreamOptions{ContextID: tc.contextID}, nil, nil)
			require.Equal(t, 1, posts)
			if tc.contextID == "" {
				require.ErrorContains(t, err, "HTTP 429")
			} else {
				require.NoError(t, err)
				require.Contains(t, result.ErrorMessage, "HTTP 429")
			}
		})
	}
}

func TestPromptExecution(t *testing.T) {
	chatID, next, reply := uuid.NewString(), uuid.NewString(), uuid.NewString()
	const prefix = "/api/cli/v1"
	path := prefix + "/chats/" + chatID + "/execution"
	var posts int
	var streamID, requestID string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer token", r.Header.Get("Authorization"))
		switch r.Method + " " + r.URL.Path {
		case "GET " + prefix + "/a2a/agents/" + assistant.DefaultAgentID + "/.well-known/agent-card.json":
			fmt.Fprintf(w, `{"capabilities":{"extensions":[{"uri":"%s","params":{"create":true}}]}}`, "https://grafana.com/extensions/chat-execution/v1")
		case "POST " + prefix + "/chats":
			var body map[string]any
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			assert.Equal(t, "aisdk", body["engine"])
			assert.Equal(t, true, body["backendExecution"])
			fmt.Fprintf(w, `{"data":{"id":"%s","engine":"aisdk"}}`, chatID)
		case "POST " + path:
			var body struct {
				ID                 string `json:"id"`
				StreamID           string `json:"streamId"`
				Type               string `json:"type"`
				AssistantMessageID string `json:"assistantMessageId"`
				Execution          struct {
					RequestID string `json:"requestId"`
				} `json:"execution"`
				BrowserExecutionContext struct {
					Browserless bool   `json:"browserless"`
					TimeZone    string `json:"timeZone"`
				} `json:"browserExecutionContext"`
				Message struct {
					Parts []struct {
						Text string `json:"text"`
					} `json:"parts"`
				} `json:"message"`
				ApprovalResponses []struct {
					ApprovalID string `json:"approvalId"`
					Approved   bool   `json:"approved"`
				} `json:"approvalResponses"`
			}
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			assert.Equal(t, chatID, body.ID)
			assert.True(t, body.BrowserExecutionContext.Browserless)
			assert.NotEmpty(t, body.BrowserExecutionContext.TimeZone)
			posts++
			switch posts {
			case 1:
				streamID, requestID = body.StreamID, body.Execution.RequestID
				assert.NotEmpty(t, streamID)
				assert.NotEmpty(t, requestID)
				assert.Equal(t, "user", body.Type)
				if assert.Len(t, body.Message.Parts, 1) {
					assert.Equal(t, "Check the service", body.Message.Parts[0].Text)
				}
				fmt.Fprintln(w, `data: {"sequence":1,"chunks":[{"type":"start","messageId":"`+reply+`"},{"type":"text-delta","delta":"Looking"}]}`)
				fmt.Fprint(w, `data: {"sequence":2,"chunks":[`)
			case 2:
				assert.Equal(t, streamID, body.StreamID)
				assert.NotEqual(t, requestID, body.Execution.RequestID)
				assert.Equal(t, "approval-response", body.Type)
				assert.Equal(t, reply, body.AssistantMessageID)
				if assert.Len(t, body.ApprovalResponses, 1) {
					assert.Equal(t, "approval", body.ApprovalResponses[0].ApprovalID)
					assert.False(t, body.ApprovalResponses[0].Approved)
				}
				fmt.Fprintf(w, "data: {\"sequence\":1,\"chunks\":[{\"type\":\"data-execution-continuation\",\"data\":{\"requestId\":%q}}]}\n\ndata: [DONE]\n", next)
			default:
				t.Error("unexpected prompt replay")
				w.WriteHeader(http.StatusConflict)
			}
		case "GET " + path + "/" + requestID + "/events":
			assert.Equal(t, "1", r.URL.Query().Get("after"))
			fmt.Fprintln(w, `data: {"sequence":2,"chunks":[{"type":"tool-input-available","toolName":"update","toolCallId":"call","input":{"title":"demo"}},{"type":"tool-approval-request","toolCallId":"call","approvalId":"approval"}]}`)
			fmt.Fprintln(w, "data: [DONE]")
		case "GET " + path + "/" + next + "/events":
			assert.Equal(t, "0", r.URL.Query().Get("after"))
			fmt.Fprintln(w, `data: {"sequence":1,"chunks":[{"type":"text-delta","delta":"Done"},{"type":"finish"}]}`)
			fmt.Fprintln(w, "data: [DONE]")
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	c := assistant.New(assistant.ClientOptions{APIEndpoint: server.URL, Token: "token", HTTPClient: server.Client()})
	result, err := c.Prompt(t.Context(), "Check the service", assistant.StreamOptions{}, nil, nil)
	require.NoError(t, err)
	require.True(t, result.Completed, result.ErrorMessage)
	require.Equal(t, "Looking\nDone", result.Response)
	require.Equal(t, chatID, result.ContextID)
	require.Equal(t, 2, posts)
}

func TestPromptCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name, engine, metadata, agent, message string
		capable, wantExecution, wantError      bool
	}{
		{name: "shared", engine: "legacy", metadata: `,"isPublic":true`, wantError: true},
		{name: "saved mode", engine: "aisdk", metadata: `,"lastMode":"analyst"`, capable: true, wantError: true},
		{name: "legacy", engine: "legacy"},
		{name: "specialist", agent: "specialist", capable: true},
		{name: "default disallows creation", capable: true},
		{name: "slash command", engine: "aisdk", capable: true, wantExecution: true, message: "/status service"},
		{name: "older server"},
		{name: "existing chat", engine: "aisdk", capable: true, wantExecution: true},
		{name: "unsupported server", engine: "aisdk", wantError: true},
		{name: "unknown engine", engine: "other", wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := uuid.NewString()
			var sends int
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/chats/"+id):
					fmt.Fprintf(w, `{"data":{"id":"%s","engine":"%s"%s}}`, id, tc.engine, tc.metadata)
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "agent-card.json"):
					if !tc.capable {
						http.NotFound(w, r)
						return
					}
					fmt.Fprintf(w, `{"capabilities":{"extensions":[{"uri":"%s","params":{"create":false}}]}}`, "https://grafana.com/extensions/chat-execution/v1")
				case r.Method == http.MethodPost:
					sends++
					if tc.wantExecution {
						assert.True(t, strings.HasSuffix(r.URL.Path, "/chats/"+id+"/execution"))
						fmt.Fprintln(w, `data: {"sequence":1,"chunks":[{"type":"text-delta","delta":"hello"},{"type":"finish"}]}`)
						fmt.Fprintln(w, "data: [DONE]")
					} else {
						agent := tc.agent
						if agent == "" {
							agent = assistant.DefaultAgentID
						}
						assert.True(t, strings.HasSuffix(r.URL.Path, "/agents/"+agent))
						fmt.Fprintln(w, `data: {"jsonrpc":"2.0","result":{"kind":"task","status":{"state":"completed"}}}`)
					}
				default:
					t.Errorf("unexpected %s", r.URL)
				}
			}))
			defer s.Close()
			if tc.engine == "" {
				id = ""
			}
			c := assistant.New(assistant.ClientOptions{APIEndpoint: s.URL, HTTPClient: s.Client(), AgentID: tc.agent})
			text := tc.message
			if text == "" {
				text = "hello"
			}
			result, err := c.Prompt(context.Background(), text, assistant.StreamOptions{ContextID: id}, nil, nil)
			if tc.wantError {
				require.Error(t, err)
				require.Zero(t, sends)
				return
			}
			require.NoError(t, err)
			require.True(t, result.Completed, result.ErrorMessage)
			require.Equal(t, 1, sends)
		})
	}
}

func TestPrompt_ResumesWebChat(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/agents/"+assistant.DefaultAgentID) {
			fmt.Fprintln(w, `data: {"jsonrpc":"2.0","result":{"kind":"task","status":{"state":"completed"}}}`)
			return
		}
		if r.URL.Path != "/api/plugins/grafana-assistant-app/resources/api/v1/chats/web-chat-id" {
			http.NotFound(w, r)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": assistant.Chat{
				ID:     "web-chat-id",
				Source: "assistant",
			},
		})
	}))
	t.Cleanup(server.Close)

	client := assistant.New(assistant.ClientOptions{
		GrafanaURL: server.URL,
		Token:      "test-token",
	})

	var notice string
	result, err := client.Prompt(t.Context(), "hello", assistant.StreamOptions{ContextID: "web-chat-id"}, nil, func(text string) { notice = text })
	require.True(t, result.Completed, result.ErrorMessage)
	if err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	if notice == "" {
		t.Fatal("expected notice for web conversation")
	}
}

func TestPrompt_RejectsMissingChat(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)

	client := assistant.New(assistant.ClientOptions{
		GrafanaURL: server.URL,
		Token:      "test-token",
	})

	_, err := client.Prompt(t.Context(), "hello", assistant.StreamOptions{ContextID: "missing-chat-id"}, nil, nil)
	if err == nil {
		t.Fatal("expected error when chat does not exist")
	}
}

func TestPromptConversationIdentity(t *testing.T) {
	const id = "35e66d55-7fa4-4575-923d-90f1fb07baaa"
	for _, tc := range []struct {
		requested, returned string
		match               bool
	}{
		{strings.ToUpper(id), id, true},
		{id, uuid.NewString(), false},
		{"opaque", "OPAQUE", false},
		{"opaque", "opaque", true},
	} {
		t.Run(tc.requested, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					fmt.Fprintf(w, `{"data":{"id":%q,"engine":"legacy"}}`, tc.returned)
					return
				}
				assert.True(t, tc.match)
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				assert.Contains(t, string(body), tc.returned)
				fmt.Fprintln(w, `data: {"jsonrpc":"2.0","result":{"kind":"status-update","status":{"state":"completed"},"final":true}}`)
			}))
			defer server.Close()
			c := assistant.New(assistant.ClientOptions{GrafanaURL: server.URL, HTTPClient: server.Client()})
			result, err := c.Prompt(t.Context(), "hello", assistant.StreamOptions{ContextID: tc.requested}, nil, nil)
			if tc.match {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "unexpected conversation ID")
			}
			require.Equal(t, tc.match, result.Completed)
		})
	}
}

func TestPromptDeadlineIncludesDiscovery(t *testing.T) {
	id := uuid.NewString()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if discoverPrompt(w, r, id) {
			return
		}
		fmt.Fprintln(w, `data: {"sequence":1,"chunks":[{"type":"finish","finishReason":"stop"}]}`)
		fmt.Fprintln(w, "data: [DONE]")
	}))
	defer server.Close()
	var deadlines []time.Time
	c := assistant.New(assistant.ClientOptions{APIEndpoint: server.URL, HTTPClient: server.Client(), TokenRefresher: func(ctx context.Context) (string, error) {
		d, ok := ctx.Deadline()
		require.True(t, ok)
		deadlines = append(deadlines, d)
		return "token", nil
	}})
	result, err := c.Prompt(t.Context(), "hello", assistant.StreamOptions{ContextID: id, Timeout: 5}, nil, nil)
	require.NoError(t, err)
	require.True(t, result.Completed)
	require.Len(t, deadlines, 3)
	require.Equal(t, deadlines[0], deadlines[1])
	require.Equal(t, deadlines[0], deadlines[2])
}
