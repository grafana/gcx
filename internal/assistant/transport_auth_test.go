package assistant_test

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/grafana/gcx/internal/assistant"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// transportAuth mimics an exec-authenticated client: the transport owns the
// Authorization header, so the assistant code must not overwrite it when it
// has no static token.
type transportAuth struct {
	base http.RoundTripper
}

func (t transportAuth) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Header.Get("Authorization") == "" {
		req.Header.Set("Authorization", "Bearer transport-minted")
	}
	return t.base.RoundTrip(req)
}

func TestEmptyTokenLeavesTransportAuthorizationAlone(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen[r.Method+" "+r.URL.Path] = r.Header.Get("Authorization")
		mu.Unlock()
		http.Error(w, "not found", http.StatusNotFound)
	}))
	t.Cleanup(server.Close)

	httpClient := &http.Client{Transport: transportAuth{base: http.DefaultTransport}}
	client := assistant.New(assistant.ClientOptions{GrafanaURL: server.URL, HTTPClient: httpClient})

	_, _ = client.GetChat(t.Context(), "chat-1")
	_, _ = client.ListChats(t.Context(), assistant.ListChatsOptions{})
	_ = assistant.SubmitApproval(t.Context(), server.URL, "", "approval", "chat", "tenant", "user", true, httpClient)
	_ = assistant.StreamChat(t.Context(), server.URL, "", "agent", "hello", assistant.StreamOptions{}, nil, httpClient)
	_, _ = client.GetConversation(t.Context(), assistant.ConversationReference{ID: "conv-1"})

	mu.Lock()
	defer mu.Unlock()
	require.NotEmpty(t, seen)
	for request, auth := range seen {
		assert.Equal(t, "Bearer transport-minted", auth, request)
	}
	assert.GreaterOrEqual(t, len(seen), 5, "every code path must have issued a request: %v", seen)
}

func TestStaticTokenStillSetsAuthorization(t *testing.T) {
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
		http.Error(w, "not found", http.StatusNotFound)
	}))
	t.Cleanup(server.Close)

	client := assistant.New(assistant.ClientOptions{GrafanaURL: server.URL, Token: "static", HTTPClient: server.Client()})
	_, _ = client.GetChat(t.Context(), "chat-1")
	assert.Equal(t, "Bearer static", got)
}
