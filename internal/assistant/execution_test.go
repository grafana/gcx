package assistant_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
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
		{name: "stop failed", cancel: true},
		{name: "broken pipe"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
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
					if tc.name == "stop failed" {
						w.WriteHeader(http.StatusInternalServerError)
					}
					stopped <- r.URL.Path
					return
				}
				if r.Method == http.MethodPost {
					posts++
				}
				if tc.name == "broken pipe" {
					cancel(io.ErrClosedPipe)
					return
				}
				if tc.cancel {
					cancel(context.Canceled)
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
			if tc.name == "stop failed" {
				require.Empty(t, final)
				require.False(t, result.Canceled)
				require.ErrorIs(t, result.Cause, context.Canceled)
				require.Contains(t, result.ErrorMessage, id)
			} else if tc.cancel || tc.name == "abort" {
				require.Equal(t, []assistant.StreamEvent{{Type: "status", State: "canceled", Final: true, ContextID: id, TaskID: result.TaskID}}, final)
			}
			switch {
			case tc.cancel:
				require.Equal(t, tc.name != "stop failed", result.Canceled)
				select {
				case path := <-stopped:
					require.Equal(t, "/api/cli/v1/chats/"+id+"/execution/"+result.TaskID+"/cancel", path)
				default:
					t.Fatal("missing stop request")
				}
			case tc.name == "broken pipe":
				require.Empty(t, stopped)
				require.Empty(t, final)
				require.False(t, result.Canceled)
				require.ErrorIs(t, result.Cause, io.ErrClosedPipe)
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

func TestPromptRecoversWithoutReplayingOutput(t *testing.T) {
	id := uuid.NewString()
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if discoverPrompt(w, r, id) {
			return
		}
		calls++
		if calls == 1 {
			assert.Equal(t, http.MethodPost, r.Method)
			fmt.Fprintln(w, `data: {"sequence":1,"chunks":[{"type":"start","messageId":"m"},{"type":"text-delta","delta":"old"},{"type":"text-end"}]}`)
			return
		}
		assert.Equal(t, http.MethodGet, r.Method)
		if calls == 2 {
			http.Error(w, "try again", http.StatusServiceUnavailable)
			return
		}
		assert.Equal(t, strconv.Itoa(calls-2), r.URL.Query().Get("after"))
		switch calls {
		case 3:
			fmt.Fprintln(w, `data: {"sequence":2,"chunks":[{"type":"start","messageId":"m"},{"type":"text-delta","delta":"one"},{"type":"text-end"}]}`)
		case 4:
			fmt.Fprintln(w, `data: {"sequence":3,"chunks":[{"type":"text-delta","delta":"two"},{"type":"text-end"}]}`)
		default:
			fmt.Fprintln(w, `data: {"sequence":4,"chunks":[{"type":"finish"}]}`)
			fmt.Fprintln(w, "data: [DONE]")
		}
	}))
	defer server.Close()
	var messages []string
	c := assistant.New(assistant.ClientOptions{APIEndpoint: server.URL, HTTPClient: server.Client()})
	result, err := c.Prompt(t.Context(), "hello", assistant.StreamOptions{ContextID: id, OnEvent: func(e assistant.StreamEvent) {
		if e.Type == "message" {
			messages = append(messages, e.Text)
		}
	}}, nil, nil)
	require.NoError(t, err)
	require.True(t, result.Completed, result.ErrorMessage)
	require.Equal(t, "one\ntwo", result.Response)
	require.Equal(t, []string{"one", "two"}, messages)
}

func TestPromptTimeoutLeavesTurnRunning(t *testing.T) {
	id := uuid.NewString()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if discoverPrompt(w, r, id) {
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/execution") {
			t.Errorf("unexpected request on timeout: %s", r.URL)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		fmt.Fprintln(w, ": heartbeat")
		assert.NoError(t, http.NewResponseController(w).Flush())
		<-r.Context().Done()
	}))
	defer server.Close()
	c := assistant.New(assistant.ClientOptions{APIEndpoint: server.URL, HTTPClient: server.Client()})
	result, err := c.Prompt(t.Context(), "hello", assistant.StreamOptions{ContextID: id, Timeout: 1}, nil, nil)
	require.NoError(t, err)
	require.True(t, result.TimedOut)
	require.False(t, result.Canceled)
	require.Equal(t, id, result.ContextID)
}

func TestPromptRefreshFailureBeforeSubmit(t *testing.T) {
	id := uuid.NewString()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !discoverPrompt(w, r, id) {
			t.Errorf("unexpected submission: %s", r.URL)
		}
	}))
	defer server.Close()
	var calls int
	c := assistant.New(assistant.ClientOptions{APIEndpoint: server.URL, HTTPClient: server.Client(), TokenRefresher: func(context.Context) (string, error) {
		calls++
		if calls > 2 {
			return "", errors.New("sign in again")
		}
		return "token", nil
	}})
	result, err := c.Prompt(t.Context(), "hello", assistant.StreamOptions{ContextID: id}, nil, nil)
	require.NoError(t, err)
	require.True(t, result.Failed)
	require.Contains(t, result.ErrorMessage, "sign in again")
	require.Equal(t, 3, calls)
}

func TestPromptServerErrorPreservesCause(t *testing.T) {
	for _, onSubmit := range []bool{true, false} {
		t.Run(fmt.Sprintf("onSubmit=%t", onSubmit), func(t *testing.T) {
			id := uuid.NewString()
			var posts, reads int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if discoverPrompt(w, r, id) {
					return
				}
				if r.Method == http.MethodPost {
					posts++
					if !onSubmit {
						return
					}
				} else {
					reads++
				}
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
			}))
			defer server.Close()
			c := assistant.New(assistant.ClientOptions{APIEndpoint: server.URL, HTTPClient: server.Client()})
			result, err := c.Prompt(t.Context(), "hello", assistant.StreamOptions{ContextID: id}, nil, nil)
			require.NoError(t, err)
			require.Contains(t, result.ErrorMessage, "HTTP 503")
			require.Equal(t, 1, posts)
			if onSubmit {
				require.Zero(t, reads)
			} else {
				require.Equal(t, 3, reads)
			}
		})
	}
}

func TestPromptAmbiguousSubmission(t *testing.T) {
	id := uuid.NewString()
	var posts int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if discoverPrompt(w, r, id) {
			return
		}
		if r.Method == http.MethodPost {
			posts++
			panic(http.ErrAbortHandler)
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	c := assistant.New(assistant.ClientOptions{APIEndpoint: server.URL, HTTPClient: server.Client()})
	result, err := c.Prompt(t.Context(), "hello", assistant.StreamOptions{ContextID: id}, nil, nil)
	require.NoError(t, err)
	require.Equal(t, 1, posts)
	require.Contains(t, result.ErrorMessage, "send prompt request")
	require.Contains(t, result.ErrorMessage, "HTTP 404")
}
