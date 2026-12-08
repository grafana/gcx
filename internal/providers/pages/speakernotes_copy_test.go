package pages //nolint:testpackage // Verify copyNotes, which update --from-context wraps.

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

	_, err = writeDraftNotes(context.Background(), client, link, map[string]string{"intro": "Welcome"}, false)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"intro": "Welcome"}, staging.drafts["chat-s/pages/page-s"])

	_, err = draftLink(clientpages.NewClient(nil, prodHost), dir)
	require.ErrorContains(t, err, "no draft on https://prod.grafana.net yet", "the page's own stack has no draft until a push there")
}

func TestCopyNotesBringsTheNotesToTheCopy(t *testing.T) {
	prod, from := newNotesStack(t, prodHost)
	prod.published["pub-1"] = map[string]string{"intro": "Welcome", "demo": "Show the graph"}
	staging, to := newNotesStack(t, stagingHost)
	staging.drafts["chat-s/pages/page-s"] = map[string]string{"intro": "Welcome", "old": "Gone"}
	dir := pulledAndCopied(t, true)

	target, change, err := copyNotes(context.Background(), from, to, dir, false)
	require.NoError(t, err)
	assert.Equal(t, "page-s", target.PageID)
	assert.Equal(t, []string{"demo"}, change.Set)
	assert.Equal(t, []string{"intro"}, change.Unchanged)
	assert.Empty(t, change.Cleared, "without --prune, slides without notes on prod keep theirs")
	assert.Equal(t, []map[string]string{{"demo": "Show the graph"}}, staging.writes, "only what changes is sent")
	assert.Equal(t, []string{"GET /page-catalog/pub-1/content"}, prod.requests, "the other stack is only read")

	staging.writes = nil
	_, change, err = copyNotes(context.Background(), from, to, dir, true)
	require.NoError(t, err)
	assert.Equal(t, []string{"old"}, change.Cleared)
	assert.Equal(t, []map[string]string{{"old": ""}}, staging.writes)
}

func TestCopyNotesRefusals(t *testing.T) {
	_, prod := newNotesStack(t, prodHost)
	_, staging := newNotesStack(t, stagingHost)

	_, _, err := copyNotes(context.Background(), prod, staging, pulledAndCopied(t, false), false)
	require.ErrorContains(t, err, "no copy on https://staging.grafana.net yet", "push with staging's context first")

	_, _, err = copyNotes(context.Background(), staging, staging, pulledAndCopied(t, true), false)
	require.ErrorContains(t, err, "names this context's stack")

	require.ErrorContains(t, bound(&notesUpdateOpts{}, func(o *notesUpdateOpts) { o.Dir = "." }).Validate(), "--file or --from-context is required")
	require.ErrorContains(t, bound(&notesUpdateOpts{}, func(o *notesUpdateOpts) { o.Dir, o.File, o.FromContext = ".", "notes.json", "production" }).Validate(), "mutually exclusive")
}
