package pages //nolint:testpackage // Verify draftLink on another stack's context.

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/assistant/assistanthttp"
	clientpages "github.com/grafana/gcx/internal/assistant/pages"
	"github.com/grafana/gcx/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

const pluginAPI = "/api/plugins/grafana-assistant-app/resources/api/v1"

// notesStack is a stack's Pages API for presenter notes: a published page's
// notes, and its drafts' notes by conversation and page.
type notesStack struct {
	t         *testing.T
	published map[string]map[string]string
	drafts    map[string]map[string]string
	writes    []map[string]string
	requests  []string
}

func (s *notesStack) serve(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, pluginAPI)
	s.requests = append(s.requests, r.Method+" "+path)
	w.Header().Set("Content-Type", "application/json")
	respond := func(data any) {
		assert.NoError(s.t, json.NewEncoder(w).Encode(map[string]any{"data": data}))
	}
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/page-catalog/") && strings.HasSuffix(path, "/content"):
		assert.Equal(s.t, "true", r.URL.Query().Get("speakerNotes"))
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/page-catalog/"), "/content")
		respond(map[string]any{"page": map[string]any{"id": id}, "queries": []any{}, "speakerNotes": s.published[id]})
	case strings.HasPrefix(path, "/chats/") && strings.HasSuffix(path, "/speaker-notes"):
		draft := strings.TrimSuffix(strings.TrimPrefix(path, "/chats/"), "/speaker-notes")
		if r.Method == http.MethodPut {
			var body struct {
				Notes map[string]string `json:"notes"`
			}
			assert.NoError(s.t, json.NewDecoder(r.Body).Decode(&body))
			s.writes = append(s.writes, body.Notes)
			if s.drafts[draft] == nil {
				s.drafts[draft] = map[string]string{}
			}
			maps.Copy(s.drafts[draft], body.Notes)
		}
		respond(map[string]any{"notes": s.drafts[draft]})
	default:
		s.t.Errorf("unexpected request %s %s", r.Method, path)
		w.WriteHeader(http.StatusNotFound)
	}
}

func newNotesStack(t *testing.T, host string) (*notesStack, *clientpages.Client) {
	t.Helper()
	s := &notesStack{t: t, published: map[string]map[string]string{}, drafts: map[string]map[string]string{}}
	server := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(server.Close)
	base, err := assistanthttp.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}})
	require.NoError(t, err)
	return s, clientpages.NewClient(base, host)
}

const (
	prodHost    = "https://prod.grafana.net"
	stagingHost = "https://staging.grafana.net"
)

// pulledAndCopied writes the link of a directory pulled from prod, not
// pushed there, and pushed once with staging's context, which made a copy.
func pulledAndCopied(t *testing.T, copied bool) string {
	t.Helper()
	dir := t.TempDir()
	link := clientpages.Link{Grafana: prodHost, Title: "Q3 review", Files: map[string]string{}, Publication: &clientpages.Publication{ID: "pub-1", Version: 3}}
	if copied {
		link.Copies = map[string]*clientpages.Link{stagingHost: {Grafana: stagingHost, ChatID: "chat-s", PageID: "page-s", Project: "q3-review", Title: "Q3 review", Files: map[string]string{}}}
	}
	data, err := json.Marshal(link)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, clientpages.LinkFile), data, 0o600))
	return dir
}

func TestNotesCommandsUseTheCopyOnTheContextsStack(t *testing.T) {
	dir := pulledAndCopied(t, true)
	staging, client := newNotesStack(t, stagingHost)
	link, err := draftLink(client, dir)
	require.NoError(t, err)
	assert.Equal(t, "chat-s", link.ChatID, "the copy's draft, not the page's own")

	require.NoError(t, client.SetSpeakerNotes(context.Background(), link.ChatID, link.PageID, map[string]string{"intro": "Welcome"}))
	assert.Equal(t, map[string]string{"intro": "Welcome"}, staging.drafts["chat-s/pages/page-s"])

	_, err = draftLink(clientpages.NewClient(nil, prodHost), dir)
	require.ErrorContains(t, err, "no draft on https://prod.grafana.net yet", "the page's own stack has no draft until a push there")
}
