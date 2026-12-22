package pages_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/grafana/gcx/internal/assistant/pages"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCreateHTMLSavesTheStarterWithoutASandbox(t *testing.T) {
	f, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "incident")

	draft, err := client.CreateHTML(context.Background(), dir, "Incident <summary>", "")
	require.NoError(t, err)

	assert.False(t, f.started, "no sandbox starts")
	assert.NotContains(t, f.requests, "POST /chats/"+chatID+"/sandbox/commands")
	assert.Len(t, f.accepted, 1, "the first version becomes the draft's")
	assert.Equal(t, 2, draft.Files, "index.html and page.json")
	index, err := os.ReadFile(filepath.Join(dir, "index.html"))
	require.NoError(t, err)
	assert.Contains(t, string(index), "<title>Incident &lt;summary&gt;</title>")
	link := mustLink(t, dir)
	assert.Equal(t, pages.RuntimeHTML, link.Runtime)
	assert.Equal(t, f.release, link.ReleaseID)
}

func TestCreateHTMLDeclaresAStylePack(t *testing.T) {
	f, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "launch")

	draft, err := client.CreateHTML(context.Background(), dir, "Launch review", "keynote")
	require.NoError(t, err)

	assert.Equal(t, 3, draft.Files, "index.html, page.json and pages.design.json")
	design, err := os.ReadFile(filepath.Join(dir, "pages.design.json"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"style":"keynote"}`, string(design))
	assert.JSONEq(t, `{"style":"keynote"}`, string(f.files["/workspace/pages/"+project+"/pages.design.json"]), "saved with the starter")
}

func TestPushSavesAnHTMLPageAsOneVersion(t *testing.T) {
	f, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "incident")
	_, err := client.CreateHTML(context.Background(), dir, "Incident summary", "")
	require.NoError(t, err)
	write(t, dir, "index.html", "<h1>Incident</h1><script src=\"app.js\"></script>")
	write(t, dir, "app.js", "grafana.subscribe('errors', () => {});")
	write(t, dir, "assets/logo.png", "\x89PNG\x00")
	write(t, dir, "notes.docx", "not part of the page")
	write(t, dir, "page.json", `{"edited":true}`)

	result, err := client.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)

	assert.Equal(t, pages.StatusBuilt, result.Status)
	assert.ElementsMatch(t, []string{"index.html", "app.js", "assets/logo.png"}, result.Written, "page.json is Grafana's, so a push never sends it")
	assert.Equal(t, []string{"notes.docx"}, result.Ignored)
	require.Len(t, f.htmlSaves, 2)
	assert.ElementsMatch(t, []string{"index.html", "app.js", "assets/logo.png"}, f.htmlSaves[1], "one save for every change, binary images included")
	assert.Equal(t, "\x89PNG\x00", string(f.files["/workspace/pages/"+project+"/assets/logo.png"]))
	assert.Equal(t, f.release, result.ReleaseID)
	assert.False(t, f.started, "pushes need no sandbox either")

	require.NoError(t, os.Remove(filepath.Join(dir, "app.js")))
	removed, err := client.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)
	assert.Equal(t, []string{"app.js"}, removed.Deleted)
	assert.Equal(t, []string{"-app.js"}, f.htmlSaves[2])
	assert.Empty(t, removed.DesignNotes)

	f.designNotes = []string{"styles.css dashes the border of .state."}
	write(t, dir, "styles.css", ".state { border: 1px dashed red }")
	styled, err := client.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)
	assert.Equal(t, f.designNotes, styled.DesignNotes, "the Assistant's design notes reach the push result")
}

func TestPushReportsARefusedHTMLSaveAndSendsTheChangesAgain(t *testing.T) {
	f, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "incident")
	_, err := client.CreateHTML(context.Background(), dir, "Incident summary", "")
	require.NoError(t, err)
	write(t, dir, "app.js", "BROKEN")

	failed, err := client.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)
	assert.Equal(t, pages.StatusFailed, failed.Status)
	assert.Contains(t, failed.Errors, "app.js:1:1: syntax error")
	assert.Empty(t, failed.Written, "a refused save writes nothing")

	write(t, dir, "app.js", "console.log('fixed');")
	fixed, err := client.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)
	assert.Equal(t, pages.StatusBuilt, fixed.Status)
	assert.Equal(t, []string{"app.js"}, fixed.Written)
	assert.Len(t, f.htmlSaves, 2, "the refused save didn't count")
}

func TestCreateHTMLNamesAStackWithoutHTMLPages(t *testing.T) {
	f, client := newFake(t)
	f.htmlDisabled = true

	_, err := client.CreateHTML(context.Background(), filepath.Join(t.TempDir(), "page"), "Incident summary", "")

	require.ErrorIs(t, err, pages.ErrNoHTMLPages)
	assert.Equal(t, []string{chatID}, f.archived, "the conversation the draft would have used is archived")
}
