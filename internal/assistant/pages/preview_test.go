package pages_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/assistant/pages"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBundleReadsTheDraftsBuild(t *testing.T) {
	f, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Create(context.Background(), dir, "Checkout health", "")
	require.NoError(t, err)

	bundle, err := client.Bundle(context.Background(), chatID, pageID, f.release)
	require.NoError(t, err)
	assert.Equal(t, 1, bundle.Version)
	assert.Equal(t, "document.body.append('built')", bundle.JavaScript)
	assert.Equal(t, "body{color:red}", bundle.CSS)
}

func TestPreviewDocumentInlinesTheBundleSafely(t *testing.T) {
	document, err := pages.PreviewDocument(&pages.Bundle{Version: 1, JavaScript: `console.log("</script><script>alert(1)</script>")`, CSS: "a{}"})
	require.NoError(t, err)
	assert.NotContains(t, document, "__PAGES_BUNDLE__")
	assert.NotContains(t, document, "<script>alert(1)", "the bundle can't end the document's script")
	assert.Contains(t, document, `</script>`)
	assert.Contains(t, document, "script-src 'nonce-pages-bootstrap'", "the page keeps Grafana's policy")
}

func TestPreviewServesThePageAndReportsWhatItSays(t *testing.T) {
	var events []pages.PreviewEvent
	handler, err := pages.NewPreview(&pages.Bundle{Version: 1, JavaScript: "1", CSS: ""}, pages.PreviewOptions{
		Title: "Checkout <health>", ReleaseID: "release-1", ColorMode: "light",
		Events: func(event pages.PreviewEvent) { events = append(events, event) },
	})
	require.NoError(t, err)
	server := httptest.NewServer(handler)
	defer server.Close()

	get := func(path string) *http.Response {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL+path, nil)
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		return resp
	}
	resp := get("/")
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode)
	page := string(body)
	policy := resp.Header.Get("Content-Security-Policy")
	assert.Contains(t, policy, "'nonce-pages-bootstrap'", "the srcdoc frame inherits this policy, so it must allow the page's bootstrap")
	assert.Contains(t, policy, "default-src 'none'")
	assert.Contains(t, page, `<iframe id="page" sandbox="allow-scripts"`, "the page runs in an opaque frame, as in Grafana")
	assert.Contains(t, page, "Checkout &lt;health&gt;")
	assert.NotContains(t, page, "Checkout <health>")
	token := regexp.MustCompile(`"token":"([0-9a-f]{64})"`).FindStringSubmatch(page)
	require.Len(t, token, 2, "the host page carries its event token")

	post := func(token, body string) int {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, server.URL+"/events", strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("X-Preview-Token", token)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode
	}
	assert.Equal(t, http.StatusForbidden, post("", `{"kind":"error","message":"x"}`), "another site can't print to the terminal")
	assert.Equal(t, http.StatusForbidden, post(strings.Repeat("0", 64), `{"kind":"error","message":"x"}`))
	assert.Equal(t, http.StatusBadRequest, post(token[1], `{}`))
	assert.Equal(t, http.StatusNoContent, post(token[1], `{"kind":"error","message":"boom"}`))
	assert.Equal(t, []pages.PreviewEvent{{Kind: "error", Message: "boom"}}, events)

	resp = get("/other")
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
}
