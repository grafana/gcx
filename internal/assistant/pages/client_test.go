package pages_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/grafana/gcx/internal/assistant/assistanthttp"
	"github.com/grafana/gcx/internal/assistant/pages"
	"github.com/grafana/gcx/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

const base = "/api/plugins/grafana-assistant-app/resources/api/v1"

// fakeAssistant is enough of the Pages API for gcx's commands: one
// conversation whose sandbox holds one page project and builds it after every
// write operation, which can write several files. A file containing BROKEN
// fails to compile.
type fakeAssistant struct {
	t *testing.T
	// designNotes are what an HTML save and a build answer with.
	designNotes []string
	mu          sync.Mutex
	started     bool
	files       map[string][]byte
	release     string
	builds      int
	requests    []string
	writes      []string
	// operations lists the files of each write operation, in order.
	operations [][]string
	patches    []string
	accepted   []string
	publish    map[string]any
	catalog    pages.Entry
	refuse     string
	omitted    []string
	// url is the fake's address, for a client of another stack.
	url string
	// noDownload makes it an Assistant without the whole-project download.
	noDownload bool
	// downloadStatus refuses the download with this status, as the Assistant
	// refuses a reader (403) or a service account (401).
	downloadStatus int
	// candidate is the build waiting to become the release.
	candidate string
	// acceptFailures, skipWrites and writeError inject failures.
	acceptFailures int
	skipWrites     int
	writeError     string
	fileEdits      int
	failFileEdit   int
	editExitCode   int
	// neverStarts makes a sandbox that keeps reporting it is not started,
	// and editError fails copying the published page into a draft.
	neverStarts bool
	editError   bool
	// sourceError fails reading a release's source.
	sourceError bool
	// archiveStatus, when set, answers an archive with this status and no
	// body.
	archiveStatus int
	// archived lists the conversations archived.
	archived []string
	// oneFilePerWrite refuses a multi-file write with 422, as an Assistant
	// that predates them refuses the unknown property.
	oneFilePerWrite bool
	refusedWrites   int
	// merged answers merge-latest; nil answers it as an Assistant without the route.
	merged map[string]any
	// noImages refuses a base64 file with 422, as an Assistant that predates
	// them refuses the unknown property.
	noImages bool
	// notes is the draft's presenter notes; noteWrites records each bulk PUT.
	notes      map[string]string
	noteWrites []map[string]string
	// runtime is the draft's runtime: html once an HTML page was created.
	runtime string
	// htmlSaves lists each HTML save's written and deleted paths.
	htmlSaves [][]string
	// htmlDisabled answers the HTML routes as a stack with HTML Pages off.
	htmlDisabled bool
	// editOf and editBase are the publication the draft edits and the
	// revision it started from; history is that publication's versions.
	editOf, editBase string
	history          []pages.Version
	// extraPages are more pages of the conversation, after the draft.
	extraPages []any
	// ownPublication is the caller's publication of the draft page itself,
	// which the catalog lists by sourcePageId; nil when it was never published.
	ownPublication *pages.Entry
}

const (
	chatID  = "11111111-1111-1111-1111-111111111111"
	pageID  = "22222222-2222-2222-2222-222222222222"
	project = "checkout-health"
)

func newFake(t *testing.T) (*fakeAssistant, *pages.Client) {
	t.Helper()
	f := &fakeAssistant{t: t, catalog: pages.Entry{ID: "pub-1", Title: "Checkout health", Category: "report", FolderUID: "ops", Version: 3, Tags: []string{"checkout"}}}
	server := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(server.Close)
	f.url = server.URL
	return f, f.client("https://example.grafana.net")
}

// client calls the fake as the stack at host.
func (f *fakeAssistant) client(host string) *pages.Client {
	baseClient, err := assistanthttp.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: f.url}, Namespace: "stacks-1"})
	require.NoError(f.t, err)
	return pages.NewClient(baseClient, host)
}

// publishedProject is the whole project of the fake's published page.
func publishedProject() map[string][]byte {
	return map[string][]byte{
		"page.json":                       []byte(`{"apiVersion":"grafana.ai/v0alpha1","kind":"Page","metadata":{"name":"Checkout health","uid":"pub-uid"}}`),
		"pages.bindings.json":             []byte("{}\n"),
		"src/App.tsx":                     []byte("export const App = () => null;\n"),
		"src/App.css":                     []byte("h1 { color: rebeccapurple; }\n"),
		"packages/pages-sdk/src/index.ts": []byte("export {};\n"),
		"assets/logo.png":                 []byte("\x89PNG\x00"),
	}
}

func (f *fakeAssistant) respond(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	assert.NoError(f.t, json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": data}))
}

func (f *fakeAssistant) page(candidate string, buildError string) map[string]any {
	return map[string]any{"id": pageID, "chatId": chatID, "title": "Checkout health", "releaseId": f.release, "candidateId": candidate, "error": buildError, "projectPath": project, "runtime": f.runtime, "editOfId": f.editOf, "editBaseRevisionId": f.editBase}
}

// build is what the sandbox reports after a change to the project.
func (f *fakeAssistant) build() map[string]any {
	for name, data := range f.files {
		if strings.Contains(string(data), "BROKEN") {
			errs := "src/" + filepath.Base(name) + "(1,1): error TS2304: Cannot find name 'BROKEN'."
			return map[string]any{"output": "", "exitCode": 0, "pages": []any{f.page("", errs)}, "projects": []any{map[string]any{"uid": pageID, "directory": project, "status": "failed", "error": errs}}}
		}
	}
	f.builds++
	candidate := fmt.Sprintf("33333333-3333-3333-3333-%012d", f.builds)
	f.candidate = candidate
	return map[string]any{"output": "", "exitCode": 0, "pages": []any{f.page(candidate, "")}, "projects": []any{map[string]any{"uid": pageID, "directory": project, "status": "compiled", "designNotes": f.designNotes}}}
}

//nolint:gocyclo // A fake server routing every Assistant route in one function.
func (f *fakeAssistant) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	assert.Equal(f.t, pages.ClientVersion, r.Header.Get(pages.ClientHeader), "every Pages request names gcx's Pages client")
	path := strings.TrimPrefix(r.URL.Path, base)
	f.requests = append(f.requests, r.Method+" "+path)
	if f.refuse != "" {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(f.refuse))
		return
	}
	var body map[string]any
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	draft := "/chats/" + chatID + "/pages/" + pageID
	switch {
	case r.Method == http.MethodPost && path == "/chats":
		assert.Equal(f.t, "grafana-assistant-app/pages", body["origin"])
		f.respond(w, map[string]any{"id": chatID})
	case r.Method == http.MethodPost && path == "/chats/"+chatID:
		f.archive(w, body)
	case r.Method == http.MethodPost && path == "/chats/"+chatID+"/sandbox/commands":
		f.workspace(w, body)
	case f.htmlDisabled && strings.HasSuffix(path, "/html"):
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"name":"NOT_FOUND","message":"HTML Pages not found: disabled"}`))
	case r.Method == http.MethodPost && path == "/chats/"+chatID+"/pages/html":
		f.files = map[string][]byte{"/workspace/pages/" + project + "/page.json": []byte(`{"apiVersion":"grafana.ai/v0alpha1","kind":"Page","metadata":{"name":"Checkout health","uid":"` + pageID + `"},"spec":{"runtime":"html"}}`)}
		f.runtime = "html"
		f.saveHTML(w, body["files"], nil)
	case r.Method == http.MethodPatch && path == draft+"/html":
		f.saveHTML(w, body["write"], body["delete"])
	case r.Method == http.MethodPost && path == draft+"/accept":
		if f.acceptFailures > 0 {
			f.acceptFailures--
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"name":"PAGE_API_UNAVAILABLE","message":"try again"}`))
			return
		}
		f.release, f.candidate = str(body["candidate"]), ""
		f.accepted = append(f.accepted, f.release)
		f.respond(w, map[string]any{"page": f.page("", "")})
	case r.Method == http.MethodGet && path == draft+"/releases/"+f.release+"/source":
		f.source(w)
	case r.Method == http.MethodGet && path == draft+"/releases/"+f.release:
		f.respond(w, map[string]any{"bundle": map[string]any{"version": 1, "javascript": "document.body.append('built')", "css": "body{color:red}", "bindings": map[string]any{}}})
	case r.Method == http.MethodGet && path == "/chats/"+chatID+"/pages":
		f.respond(w, map[string]any{"pages": append([]any{f.page(f.candidate, "")}, f.extraPages...)})
	case r.Method == http.MethodPost && path == draft+"/screenshot":
		f.respond(w, map[string]any{"releaseId": f.release, "image": "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("\x89PNG"))})
	case path == draft+"/speaker-notes" && r.Method == http.MethodGet:
		f.respond(w, map[string]any{"notes": f.notes})
	case path == draft+"/speaker-notes" && r.Method == http.MethodPut:
		write := map[string]string{}
		if f.notes == nil {
			f.notes = map[string]string{}
		}
		for id, text := range object(body["notes"]) {
			write[id], f.notes[id] = str(text), str(text)
		}
		f.noteWrites = append(f.noteWrites, write)
		f.respond(w, map[string]any{"notes": f.notes})
	case r.Method == http.MethodGet && path == "/page-catalog/pub-1":
		f.respond(w, map[string]any{"page": f.catalog})
	case r.Method == http.MethodGet && path == "/page-catalog" && r.URL.Query().Get("sourcePageId") == pageID:
		listed := []pages.Entry{}
		if f.ownPublication != nil {
			listed = append(listed, *f.ownPublication)
		}
		f.respond(w, map[string]any{"pages": listed})
	case r.Method == http.MethodGet && path == "/page-catalog/pub-1/history":
		f.respond(w, map[string]any{"versions": f.history})
	case r.Method == http.MethodGet && path == "/page-catalog/pub-1/source":
		f.download(w, r)
	case r.Method == http.MethodGet && path == "/page-catalog/pub-1/content" && r.URL.Query().Get("speakerNotes") == "true":
		assert.Empty(f.t, r.URL.Query().Get("source"))
		f.respond(w, map[string]any{"page": f.catalog, "queries": []any{}, "speakerNotes": f.notes})
	case r.Method == http.MethodGet && path == "/page-catalog/pub-1/content":
		assert.Equal(f.t, "true", r.URL.Query().Get("source"))
		f.respond(w, map[string]any{"page": f.catalog, "queries": []any{}, "files": map[string]string{
			"page.json":           `{"apiVersion":"grafana.ai/v0alpha1","kind":"Page","metadata":{"name":"Checkout health","uid":"pub-uid"}}`,
			"pages.bindings.json": "{}\n",
			"src/App.tsx":         "export const App = () => null;\n",
		}, "omittedFiles": []string{"assets/logo.png"}})
	case r.Method == http.MethodPost && path == "/page-catalog/pub-1/merge-latest":
		if f.merged == nil {
			// An Assistant that predates merges has no route.
			w.WriteHeader(http.StatusNotFound)
			return
		}
		assert.Equal(f.t, map[string]any{"chatId": chatID, "pageId": pageID, "includeFiles": true}, body)
		f.candidate = "merged-release"
		f.respond(w, f.merged)
	case r.Method == http.MethodPost && path == "/page-catalog/pub-1/edit":
		f.edit(w)
	case r.Method == http.MethodPost && path == "/page-catalog":
		f.publish = body
		published := f.catalog
		if body["id"] != "pub-1" {
			published = pages.Entry{ID: pageID, Title: str(object(body["metadata"])["title"])}
		}
		published.Version++
		f.respond(w, map[string]any{"page": published})
	default:
		f.t.Errorf("unexpected request %s %s", r.Method, path)
		w.WriteHeader(http.StatusNotFound)
	}
}

// saveHTML saves an HTML page's files as the Assistant does without a
// sandbox: a file holding BROKEN is refused with 400, as a syntax error is,
// and nothing is saved.
func (f *fakeAssistant) saveHTML(w http.ResponseWriter, writes, deletes any) {
	files := maps.Clone(f.files)
	if files == nil {
		files = map[string][]byte{}
	}
	var saved []string
	for _, item := range list(writes) {
		file := object(item)
		content := []byte(str(file["content"]))
		if file["encoding"] == "base64" {
			decoded, err := base64.StdEncoding.DecodeString(str(file["content"]))
			require.NoError(f.t, err)
			content = decoded
		}
		if strings.Contains(string(content), "BROKEN") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"name":"BAD_REQUEST","message":"invalid Pages request: the page was not saved. Fix these problems and save it again:
` + str(file["path"]) + `:1:1: syntax error: unexpected BROKEN"}`))
			return
		}
		files["/workspace/pages/"+project+"/"+str(file["path"])] = content
		saved = append(saved, str(file["path"]))
	}
	for _, name := range list(deletes) {
		delete(files, "/workspace/pages/"+project+"/"+str(name))
		saved = append(saved, "-"+str(name))
	}
	f.files = files
	f.htmlSaves = append(f.htmlSaves, saved)
	f.builds++
	f.candidate = fmt.Sprintf("44444444-4444-4444-4444-%012d", f.builds)
	f.respond(w, map[string]any{"page": f.page(f.candidate, ""), "designNotes": f.designNotes})
}

func list(value any) []any {
	items, _ := value.([]any)
	return items
}

// source sends the files of the draft's current release.
func (f *fakeAssistant) source(w http.ResponseWriter) {
	if f.sourceError {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"name":"INTERNAL","message":"the source is unavailable"}`))
		return
	}
	files := map[string][]byte{}
	for name, data := range f.files {
		files[strings.TrimPrefix(name, "/workspace/pages/"+project+"/")] = data
	}
	f.respond(w, map[string]any{"source": map[string]any{"version": 1, "files": files}, "omittedFiles": f.omitted})
}

// download sends the published page's whole project.
func (f *fakeAssistant) download(w http.ResponseWriter, r *http.Request) {
	if f.noDownload {
		http.NotFound(w, r)
		return
	}
	if f.downloadStatus != 0 {
		w.WriteHeader(f.downloadStatus)
		_, _ = w.Write([]byte(`{"name":"FORBIDDEN","message":"Denied"}`))
		return
	}
	f.respond(w, map[string]any{"page": f.catalog, "source": map[string]any{"version": 1, "files": publishedProject()}, "omittedFiles": []string{"AGENTS.md"}})
}

// archive archives the conversation, the only change gcx makes to one.
func (f *fakeAssistant) archive(w http.ResponseWriter, body map[string]any) {
	assert.Equal(f.t, map[string]any{"archived": true}, body)
	f.archived = append(f.archived, chatID)
	if f.archiveStatus != 0 {
		w.WriteHeader(f.archiveStatus)
		return
	}
	f.respond(w, map[string]any{"id": chatID, "archived": true})
}

// edit copies the published page into the conversation's draft.
func (f *fakeAssistant) edit(w http.ResponseWriter) {
	if f.editError {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"name":"INTERNAL","message":"the copy failed"}`))
		return
	}
	// The copy restores with a manifest naming the copy, as the real
	// restore writes it.
	root := "/workspace/pages/" + project + "/"
	f.files = map[string][]byte{
		root + "page.json":           []byte(`{"apiVersion":"grafana.ai/v0alpha1","kind":"Page","metadata":{"name":"Checkout health","uid":"` + pageID + `"}}`),
		root + "pages.bindings.json": []byte("{}\n"),
		root + "src/App.tsx":         []byte("export const App = () => null;\n"),
	}
	f.release = "44444444-4444-4444-4444-444444444444"
	f.omitted = []string{"AGENTS.md", "packages/pages-sdk/README.md"}
	f.respond(w, map[string]any{"page": f.page("", "")})
}

func (f *fakeAssistant) workspace(w http.ResponseWriter, body map[string]any) {
	assert.EqualValues(f.t, 120, body["timeout"])
	switch {
	case body["start"] == true:
		f.started = !f.neverStarts
		f.respond(w, map[string]any{"output": "started", "pages": []any{}, "projects": []any{}})
	case !f.started:
		f.respond(w, map[string]any{"output": "Sandbox is not started. Call start_sandbox first, then retry this operation.", "pages": []any{}, "projects": []any{}})
	case body["createPage"] != nil:
		create := object(body["createPage"])
		assert.Equal(f.t, project, create["directory"])
		assert.Equal(f.t, "Checkout health", create["name"])
		root := "/workspace/pages/" + project + "/"
		f.files = map[string][]byte{
			root + "page.json":                    []byte(`{"apiVersion":"grafana.ai/v0alpha1","kind":"Page","metadata":{"name":"Checkout health","uid":"` + pageID + `"}}`),
			root + "pages.bindings.json":          []byte("{}\n"),
			root + "src/main.tsx":                 []byte("import { App } from './App';\n"),
			root + "src/App.tsx":                  []byte("export const App = () => null;\n"),
			root + "packages/pages-sdk/README.md": []byte("# Pages SDK\n"),
		}
		f.respond(w, f.build())
	case body["file"] != nil:
		encoded, err := json.Marshal(body)
		require.NoError(f.t, err)
		// Every Assistant that takes base64 files takes 2 MiB operations.
		limit := 128 << 10
		if strings.Contains(string(encoded), `"encoding":"base64"`) {
			limit = 2 << 20
		}
		if len(encoded) > limit {
			f.t.Errorf("sandbox operation exceeds %d KiB: %d bytes", limit>>10, len(encoded))
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		file := object(body["file"])
		switch file["tool"] {
		case "sandbox_write":
			if f.skipWrites > 0 {
				f.skipWrites--
				f.respond(w, map[string]any{"output": "The workspace was restarted from saved sources on a new VM, so your sandbox_write of x did not run. Files outside the saved source paths were not restored. Send it again if you still need it.\n\n", "pages": []any{}, "projects": []any{}})
				return
			}
			if f.writeError != "" {
				f.respond(w, map[string]any{"output": "", "error": f.writeError, "exitCode": 0, "pages": []any{}, "projects": []any{}})
				return
			}
			writes := []any{map[string]any{"path": file["path"], "content": file["content"]}}
			if list, ok := file["files"].([]any); ok {
				if f.oneFilePerWrite {
					f.refusedWrites++
					http.Error(w, `{"title":"Unprocessable Entity","status":422,"detail":"validation failed","errors":[{"message":"unexpected property","location":"body.file.files"}]}`, http.StatusUnprocessableEntity)
					return
				}
				assert.NotContains(f.t, file, "path", "a multi-file write names no single path")
				writes = list
			}
			var names []string
			guidanceOnly := true
			for _, entry := range writes {
				write := object(entry)
				name := str(write["path"])
				names = append(names, strings.TrimPrefix(name, "/workspace/pages/"+project+"/"))
				f.files[name] = []byte(str(write["content"]))
				if write["encoding"] != nil {
					if f.noImages {
						http.Error(w, `{"title":"Unprocessable Entity","status":422,"detail":"validation failed","errors":[{"message":"unexpected property","location":"body.file.files[0].encoding"}]}`, http.StatusUnprocessableEntity)
						return
					}
					assert.Equal(f.t, "base64", write["encoding"])
					data, err := base64.StdEncoding.DecodeString(str(write["content"]))
					require.NoError(f.t, err)
					f.files[name] = data
				}
				guidanceOnly = guidanceOnly && strings.HasSuffix(name, "/AGENTS.md")
			}
			f.writes = append(f.writes, names...)
			f.operations = append(f.operations, names)
			if guidanceOnly {
				// Guidance is saved with the page but isn't part of its build.
				f.respond(w, map[string]any{"output": "", "exitCode": 0, "pages": []any{f.page("", "")}, "projects": []any{map[string]any{"uid": pageID, "directory": project, "status": "unchanged"}}})
				return
			}
		case "sandbox_edit":
			f.fileEdits++
			if f.fileEdits == f.failFileEdit {
				if f.editExitCode != 0 {
					f.respond(w, map[string]any{"output": "edit failed", "exitCode": f.editExitCode})
				} else {
					f.respond(w, map[string]any{"error": "edit failed"})
				}
				return
			}
			name := str(file["path"])
			old, replacement := str(file["old_text"]), str(file["new_text"])
			require.NotEmpty(f.t, old)
			require.Equal(f.t, 1, strings.Count(string(f.files[name]), old), "edits must match exactly once")
			assert.NotContains(f.t, replacement, old, "replayed edits must not append a chunk twice")
			f.files[name] = []byte(strings.Replace(string(f.files[name]), old, replacement, 1))
		case "sandbox_patch":
			patch := str(file["patch"])
			f.patches = append(f.patches, patch)
			for line := range strings.SplitSeq(patch, "\n") {
				if name, ok := strings.CutPrefix(line, "*** Delete File: "); ok {
					delete(f.files, "/workspace/"+name)
				}
			}
		}
		f.respond(w, f.build())
	default:
		f.t.Errorf("unexpected sandbox operation %v", body)
	}
}

func TestCreateMirrorsTheStarterAndLinksTheDraft(t *testing.T) {
	f, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "checkout-health")

	draft, err := client.Create(context.Background(), dir, "Checkout health", "")
	require.NoError(t, err)

	assert.Equal(t, chatID, draft.ChatID)
	assert.Equal(t, pageID, draft.PageID)
	assert.Equal(t, "https://example.grafana.net/a/grafana-assistant-app/pages/new/"+chatID+"?page="+pageID, draft.URL)
	assert.Equal(t, 5, draft.Files)
	assert.Len(t, f.accepted, 1, "the starter's build is accepted, so the draft has a version to download")
	sdk, err := os.ReadFile(filepath.Join(dir, "packages/pages-sdk/README.md"))
	require.NoError(t, err)
	assert.Equal(t, "# Pages SDK\n", string(sdk))
	link, err := pages.ReadLink(dir)
	require.NoError(t, err)
	assert.Equal(t, project, link.Project)
	assert.Equal(t, f.release, link.ReleaseID)
	assert.Nil(t, link.Publication)
	assert.Empty(t, draft.PublishedURL, "a new draft has no published page yet")
}

func TestCreateArchivesTheConversationOfADraftThatFailedToStart(t *testing.T) {
	f, client := newFake(t)
	f.neverStarts = true

	_, err := client.Create(context.Background(), filepath.Join(t.TempDir(), "page"), "Checkout health", "")
	require.ErrorContains(t, err, "the sandbox kept restarting")
	assert.Equal(t, []string{chatID}, f.archived, "a failed create leaves no empty conversation in the user's chats")
}

func TestCreateArchivesTheConversationOfADraftItCouldNotDownload(t *testing.T) {
	f, client := newFake(t)
	f.sourceError = true

	_, err := client.Create(context.Background(), filepath.Join(t.TempDir(), "page"), "Checkout health", "")
	require.ErrorContains(t, err, "the source is unavailable")
	assert.Equal(t, []string{chatID}, f.archived, "no directory links the draft, so its conversation is archived")
}

func TestArchiveChatAcceptsAnAnswerWithoutABody(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusNoContent} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			f, client := newFake(t)
			f.archiveStatus = status
			require.NoError(t, client.ArchiveChat(context.Background(), chatID))
			assert.Equal(t, []string{chatID}, f.archived)
		})
	}
}

func TestCreateKeepsTheConversationOfADraftItStarted(t *testing.T) {
	f, client := newFake(t)

	_, err := client.Create(context.Background(), filepath.Join(t.TempDir(), "page"), "Checkout health", "")
	require.NoError(t, err)
	assert.Empty(t, f.archived)
}

func TestFirstPushOfAPulledPageArchivesTheConversationOfAFailedCopy(t *testing.T) {
	f, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Pull(context.Background(), dir, "pub-1")
	require.NoError(t, err)
	write(t, dir, "src/App.tsx", "export const App = () => 'faster';\n")
	f.editError = true

	_, err = client.Push(context.Background(), dir, mustLink(t, dir))
	require.ErrorContains(t, err, "the copy failed")
	assert.Equal(t, []string{chatID}, f.archived)
	assert.False(t, mustLink(t, dir).HasDraft(), "the directory doesn't link the archived conversation")
}

func TestCreateRefusesANonEmptyDirectoryBeforeCallingTheStack(t *testing.T) {
	f, client := newFake(t)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.md"), []byte("mine"), 0o600))

	_, err := client.Create(context.Background(), dir, "Checkout health", "")
	require.ErrorContains(t, err, "is not empty")
	assert.Empty(t, f.requests)
}

func TestPushWritesChangesInBuildOrderAndAcceptsTheBuild(t *testing.T) {
	f, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Create(context.Background(), dir, "Checkout health", "")
	require.NoError(t, err)
	write(t, dir, "src/App.tsx", "import { Chart } from './Chart';\nexport const App = () => <Chart />;\n")
	write(t, dir, "src/Chart.tsx", "export const Chart = () => null;\n")
	write(t, dir, "pages.bindings.json", `{"requests":{"title":"Requests","datasourceUid":"prom","query":{"expr":"up"}}}`)
	write(t, dir, "notes.txt", "not part of the page")
	link, err := pages.ReadLink(dir)
	require.NoError(t, err)
	f.designNotes = []string{"src/styles.css dashes the border of .state."}

	result, err := client.Push(context.Background(), dir, link)
	require.NoError(t, err)

	assert.Equal(t, pages.StatusBuilt, result.Status)
	assert.Equal(t, f.designNotes, result.DesignNotes, "the build's design notes reach the push result")
	assert.Equal(t, []string{"pages.bindings.json", "src/Chart.tsx", "src/App.tsx"}, f.writes, "data, then modules, then the entry point")
	assert.Equal(t, [][]string{{"pages.bindings.json", "src/Chart.tsx", "src/App.tsx"}}, f.operations, "one operation, so one build")
	assert.Equal(t, []string{"notes.txt"}, result.Ignored)
	assert.Equal(t, f.release, result.ReleaseID)
	assert.False(t, result.DraftCreated, "create made the draft")
	assert.Len(t, f.accepted, 2)

	again, err := client.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)
	assert.Equal(t, pages.StatusUnchanged, again.Status)
	assert.Len(t, f.writes, 3, "an unchanged project sends nothing")
}

func TestPushWritesAStyleDeclarationAfterItsPack(t *testing.T) {
	f, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Create(context.Background(), dir, "Checkout health", "")
	require.NoError(t, err)
	write(t, dir, "pages.design.json", `{"style":"arena"}`)
	write(t, dir, "packages/pages-sdk/styles/arena/style.json", `{"id":"arena"}`)
	write(t, dir, "src/App.tsx", "export const App = () => null; // styled\n")

	_, err = client.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)
	assert.Equal(t, []string{"packages/pages-sdk/styles/arena/style.json", "pages.design.json", "src/App.tsx"}, f.writes,
		"a build never sees a declaration naming a pack it doesn't have yet")
}

func TestPushWritesALargeFileAloneAndTheRestTogether(t *testing.T) {
	f, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Create(context.Background(), dir, "Checkout health", "")
	require.NoError(t, err)
	large := strings.Repeat("a,b,c\n", 40<<10)
	write(t, dir, "assets/large.csv", large)
	write(t, dir, "pages.bindings.json", "{}\n{}\n")
	write(t, dir, "src/App.tsx", "export const App = () => 'with data';\n")

	result, err := client.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)
	assert.Equal(t, pages.StatusBuilt, result.Status)
	assert.Equal(t, [][]string{{"assets/large.csv"}, {"pages.bindings.json", "src/App.tsx"}}, f.operations,
		"the large file starts in an operation of its own and goes on in chunks")
	assert.Equal(t, large, string(f.files["/workspace/pages/"+project+"/assets/large.csv"]))
	assert.Equal(t, []string{"assets/large.csv", "pages.bindings.json", "src/App.tsx"}, result.Written)
}

func TestPushWritesOneFileAtATimeToAnOlderAssistant(t *testing.T) {
	f, client := newFake(t)
	f.oneFilePerWrite = true
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Create(context.Background(), dir, "Checkout health", "")
	require.NoError(t, err)
	write(t, dir, "src/App.tsx", "import { Chart } from './Chart';\nexport const App = () => <Chart />;\n")
	write(t, dir, "src/Chart.tsx", "export const Chart = () => null;\n")

	result, err := client.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)
	assert.Equal(t, pages.StatusBuilt, result.Status)
	assert.Equal(t, [][]string{{"src/Chart.tsx"}, {"src/App.tsx"}}, f.operations)
	assert.Equal(t, []string{"src/Chart.tsx", "src/App.tsx"}, result.Written)

	write(t, dir, "src/Chart.tsx", "export const Chart = () => 'v2';\n")
	write(t, dir, "src/App.tsx", "import { Chart } from './Chart';\nexport const App = () => <Chart />; // v2\n")
	_, err = client.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)
	assert.Equal(t, [][]string{{"src/Chart.tsx"}, {"src/App.tsx"}, {"src/Chart.tsx"}, {"src/App.tsx"}}, f.operations)
	assert.Equal(t, 1, f.refusedWrites, "the client remembers the refusal")
}

func TestPushReportsAFailedBuildAndSendsOnlyTheFixNext(t *testing.T) {
	f, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Create(context.Background(), dir, "Checkout health", "")
	require.NoError(t, err)
	release := f.release
	write(t, dir, "src/App.tsx", "export const App = () => BROKEN;\n")
	write(t, dir, "src/Chart.tsx", "export const Chart = () => null;\n")

	result, err := client.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)
	assert.Equal(t, pages.StatusFailed, result.Status)
	assert.Contains(t, result.Errors, "error TS2304")
	assert.Equal(t, release, mustLink(t, dir).ReleaseID, "a failed build keeps the previous version")

	write(t, dir, "src/App.tsx", "export const App = () => null;\n")
	fixed, err := client.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)
	assert.Equal(t, pages.StatusBuilt, fixed.Status)
	assert.Equal(t, []string{"src/App.tsx"}, fixed.Written)
}

func TestPushDeletesRemovedFilesInOnePatch(t *testing.T) {
	f, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Create(context.Background(), dir, "Checkout health", "")
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(dir, "packages/pages-sdk/README.md")))

	result, err := client.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)
	assert.Equal(t, []string{"packages/pages-sdk/README.md"}, result.Deleted)
	require.Len(t, f.patches, 1)
	assert.Equal(t, "*** Begin Patch\n*** Delete File: pages/"+project+"/packages/pages-sdk/README.md\n*** End Patch\n", f.patches[0])
	assert.NotContains(t, mustLink(t, dir).Files, "packages/pages-sdk/README.md")
}

func TestPushStartsAStoppedSandbox(t *testing.T) {
	f, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Create(context.Background(), dir, "Checkout health", "")
	require.NoError(t, err)
	f.started = false
	write(t, dir, "src/App.tsx", "export const App = () => 'hi';\n")

	result, err := client.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)
	assert.Equal(t, pages.StatusBuilt, result.Status)
	assert.True(t, f.started)
}

func TestPullOnlyReadsThePublishedPage(t *testing.T) {
	f, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")

	local, err := client.Pull(context.Background(), dir, "pub-1")
	require.NoError(t, err)
	assert.Equal(t, []string{"GET /page-catalog/pub-1/source"}, f.requests, "pull makes no conversation and no draft")
	assert.Empty(t, local.ChatID)
	assert.Equal(t, &pages.Publication{ID: "pub-1", Version: 3}, local.Publication)
	assert.Equal(t, "https://example.grafana.net/a/grafana-assistant-app/pages/pub-1", local.URL, "with no draft, the URL is the published page")
	assert.Equal(t, []string{"AGENTS.md"}, local.Omitted)
	assert.False(t, local.TextOnly)
	for name, want := range publishedProject() {
		got, err := os.ReadFile(filepath.Join(dir, name))
		require.NoError(t, err)
		assert.Equal(t, want, got, "%s: the whole project, with styles, the SDK and binary assets", name)
	}
	link := mustLink(t, dir)
	assert.False(t, link.HasDraft())

	shot, data, ext, err := client.Snapshot(context.Background(), link, pages.ScreenshotOptions{})
	require.ErrorContains(t, err, "no draft yet")
	assert.Nil(t, shot)
	assert.Empty(t, data)
	assert.Empty(t, ext)
	_, err = client.PublishDraft(context.Background(), dir, link, pages.Metadata{}, nil)
	require.ErrorContains(t, err, "no draft yet")

	result, err := client.Push(context.Background(), dir, link)
	require.NoError(t, err)
	assert.Equal(t, pages.StatusUnchanged, result.Status)
	assert.NotContains(t, f.requests, "POST /chats", "a push with nothing to build makes no draft")
	assert.True(t, result.NoDraft)
	assert.Equal(t, "https://example.grafana.net/a/grafana-assistant-app/pages/pub-1", result.URL, "with no draft, the URL is the published page, not a draft link")
}

// A draft started in Grafana pulls by its link, so push and publish continue
// it: publish merges the versions published since it started.
func TestPullOfAConversationDraftContinuesIt(t *testing.T) {
	f, client := newFake(t)
	f.release, f.editOf, f.editBase = "release-1", "pub-1", "revision-2"
	f.files = map[string][]byte{"/workspace/pages/" + project + "/src/App.tsx": []byte("export const App = () => 'mine';\n")}
	f.catalog.RevisionID = "revision-3"
	f.history = []pages.Version{{Version: 3, RevisionID: "revision-3"}, {Version: 2, RevisionID: "revision-2"}}
	dir := filepath.Join(t.TempDir(), "draft")

	local, err := client.Pull(context.Background(), dir, "https://example.grafana.net/a/grafana-assistant-app/workspace/"+chatID)
	require.NoError(t, err)
	assert.Equal(t, chatID, local.ChatID)
	assert.Equal(t, pageID, local.PageID)
	assert.Equal(t, &pages.Publication{ID: "pub-1", Version: 2}, local.Publication, "the version the draft started from, so publish merges version 3 first")
	assert.Equal(t, []string{"GET /chats/" + chatID + "/pages", "GET /page-catalog/pub-1", "GET /page-catalog/pub-1/history", "GET /chats/" + chatID + "/pages/" + pageID + "/releases/release-1/source"}, f.requests, "pull only reads")
	got, err := os.ReadFile(filepath.Join(dir, "src/App.tsx"))
	require.NoError(t, err)
	assert.Equal(t, "export const App = () => 'mine';\n", string(got))
	link := mustLink(t, dir)
	assert.True(t, link.HasDraft())
	assert.Equal(t, project, link.Project)

	f.extraPages = []any{map[string]any{"id": "other-page", "chatId": chatID, "title": "Notes"}}
	_, err = client.Pull(context.Background(), filepath.Join(t.TempDir(), "two"), "https://example.grafana.net/a/grafana-assistant-app/workspace/"+chatID)
	require.ErrorContains(t, err, "has 2 pages: "+pageID+" (Checkout health), other-page (Notes); name one with ?page=ID")
	local, err = client.Pull(context.Background(), filepath.Join(t.TempDir(), "named"), "https://example.grafana.net/a/grafana-assistant-app/pages/new/"+chatID+"?page="+pageID)
	require.NoError(t, err, "the builder link push prints names the page")
	assert.Equal(t, pageID, local.PageID)
}

// A draft that edits no publication saves to the caller's publication of the
// page itself, which the catalog finds by the page; an older one has an ID of
// its own. With none, publishing makes a new page.
func TestPullOfAConversationDraftFindsItsOwnPublication(t *testing.T) {
	f, client := newFake(t)
	f.release, f.editBase = "release-1", "revision-3"
	f.catalog.RevisionID, f.catalog.SourcePageID = "revision-3", pageID
	f.ownPublication = &f.catalog
	link := "https://example.grafana.net/a/grafana-assistant-app/workspace/" + chatID

	local, err := client.Pull(context.Background(), filepath.Join(t.TempDir(), "published"), link)
	require.NoError(t, err)
	assert.Equal(t, &pages.Publication{ID: "pub-1", Version: 3}, local.Publication, "found by the page, not assumed to share its ID")
	assert.Contains(t, f.requests, "GET /page-catalog")

	// With no base, the draft's own build names the version it started from:
	// one it published before someone else published another,
	f.editBase = ""
	f.history = []pages.Version{{Version: 3, RevisionID: "revision-3"}, {Version: 2, RevisionID: "release-1"}}
	local, err = client.Pull(context.Background(), filepath.Join(t.TempDir(), "own-build"), link)
	require.NoError(t, err)
	assert.Equal(t, &pages.Publication{ID: "pub-1", Version: 2}, local.Publication, "the version the draft's own build was published as")
	// or the newest one, when its build is what's published.
	f.catalog.RevisionID = "release-1"
	local, err = client.Pull(context.Background(), filepath.Join(t.TempDir(), "current"), link)
	require.NoError(t, err)
	assert.Equal(t, &pages.Publication{ID: "pub-1", Version: 3}, local.Publication)

	other := f.catalog
	other.SourcePageID = ""
	f.ownPublication = &other
	_, err = client.Pull(context.Background(), filepath.Join(t.TempDir(), "other"), link)
	require.ErrorContains(t, err, "published from another page", "an Assistant that ignores the filter lists another page, which publish would replace")

	f.ownPublication = nil
	local, err = client.Pull(context.Background(), filepath.Join(t.TempDir(), "new"), link)
	require.NoError(t, err)
	assert.Nil(t, local.Publication, "publishing a page never published makes a new one")
	assert.Nil(t, mustLink(t, local.Dir).Publication)
}

// A streaming Page shows a module only once its manifest names that content,
// so push marks each module it sends ready, and drops the ones it deletes.
func TestPushMarksAStreamingPagesModulesReady(t *testing.T) {
	f, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Pull(context.Background(), dir, "pub-1")
	require.NoError(t, err)
	write(t, dir, "page.json", `{"apiVersion":"grafana.ai/v0alpha1","kind":"Page","metadata":{"name":"Checkout health","uid":"pub-uid"},"spec":{"runtime":"streaming"}}`)
	app, extra := "export default function App() { return 'faster'; }\n", "export const extra = 1;\n"
	write(t, dir, "src/App.tsx", app)
	write(t, dir, "src/Extra.js", extra)
	ready := "/workspace/pages/" + project + "/" + "src/pages.ready.json"

	result, err := client.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)
	assert.Contains(t, result.Written, "src/pages.ready.json")
	assert.JSONEq(t, `{"version":1,"files":{"src/App.tsx":"`+sha(app)+`","src/Extra.js":"`+sha(extra)+`"}}`, string(f.files[ready]))

	require.NoError(t, os.Remove(filepath.Join(dir, "src/Extra.js")))
	result, err = client.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)
	assert.Equal(t, []string{"src/Extra.js"}, result.Deleted)
	assert.JSONEq(t, `{"version":1,"files":{"src/App.tsx":"`+sha(app)+`"}}`, string(f.files[ready]), "a deleted module is no longer marked")

	write(t, dir, "src/pages.ready.json", "<<<<<<< your changes\n")
	_, err = client.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err, "an unreadable manifest doesn't stop pushes")
	assert.JSONEq(t, `{"version":1,"files":{"src/App.tsx":"`+sha(app)+`"}}`, string(f.files[ready]), "it marks every module again")
}

func sha(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func TestPushRefusesAnImportFormatManifestBeforeMakingADraft(t *testing.T) {
	f, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Pull(context.Background(), dir, "pub-1")
	require.NoError(t, err)
	write(t, dir, "src/App.tsx", "export const App = () => 'faster';\n")
	write(t, dir, "page.json", `{"version":1,"title":"Checkout health"}`)
	before := len(f.requests)

	_, err = client.Push(context.Background(), dir, mustLink(t, dir))
	require.ErrorContains(t, err, "import format")
	assert.NotContains(t, err.Error(), "--force", "the recovery must not discard other edits")
	assert.Len(t, f.requests, before, "the manifest is checked before any request, so no conversation is left behind")
}

func TestFirstPushOfAPulledPageBuildsADraftAndPublishUpdatesThePage(t *testing.T) {
	f, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Pull(context.Background(), dir, "pub-1")
	require.NoError(t, err)
	write(t, dir, "src/App.tsx", "export const App = () => 'faster';\n")
	write(t, dir, "page.json", `{"apiVersion":"grafana.ai/v0alpha1","kind":"Page","metadata":{"name":"Checkout health, faster","uid":"pub-uid"}}`)

	result, err := client.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)
	assert.Equal(t, pages.StatusBuilt, result.Status)
	assert.Equal(t, "https://example.grafana.net/a/grafana-assistant-app/pages/new/"+chatID+"?page="+pageID, result.URL)
	assert.Contains(t, f.requests, "POST /page-catalog/pub-1/edit")
	assert.ElementsMatch(t, []string{"page.json", "src/App.tsx"}, result.Written, "only the files changed since the pull")
	assert.JSONEq(t, `{"apiVersion":"grafana.ai/v0alpha1","kind":"Page","metadata":{"name":"Checkout health, faster","uid":"`+pageID+`"}}`,
		string(f.files["/workspace/pages/"+project+"/page.json"]), "the manifest names the draft, not the published page")
	assert.True(t, result.DraftCreated)
	assert.True(t, mustLink(t, dir).HasDraft())

	entry, err := client.PublishDraft(context.Background(), dir, mustLink(t, dir), pages.Metadata{Description: "Errors and latency"}, nil)
	require.NoError(t, err)
	assert.Equal(t, 4, entry.Version)
	assert.Equal(t, "https://example.grafana.net/a/grafana-assistant-app/pages/pub-1", entry.URL)
	assert.Equal(t, "pub-1", f.publish["id"])
	assert.EqualValues(t, 3, f.publish["version"])
	meta := object(f.publish["metadata"])
	assert.Equal(t, "Checkout health", meta["title"], "details the flags leave out are kept")
	assert.Equal(t, "Errors and latency", meta["description"])
	assert.Equal(t, "ops", meta["folderUid"])
	assert.Equal(t, &pages.Publication{ID: "pub-1", Version: 4}, mustLink(t, dir).Publication)
}

func TestFirstPushRefusesAPageRepublishedSincePull(t *testing.T) {
	f, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Pull(context.Background(), dir, "pub-1")
	require.NoError(t, err)
	f.catalog.Version = 5
	write(t, dir, "src/App.tsx", "export const App = () => 'faster';\n")

	_, err = client.Push(context.Background(), dir, mustLink(t, dir))
	require.ErrorContains(t, err, "is at version 5, and this directory was pulled at version 3")
	assert.NotContains(t, f.requests, "POST /chats")
}

func TestRefreshOfAPulledPageReadsItAgain(t *testing.T) {
	f, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Pull(context.Background(), dir, "pub-1")
	require.NoError(t, err)

	local, err := client.Refresh(context.Background(), dir, mustLink(t, dir), false)
	require.NoError(t, err)
	assert.Equal(t, "pub-1", local.Publication.ID)
	assert.Equal(t, []string{"GET /page-catalog/pub-1/source", "GET /page-catalog/pub-1/source"}, f.requests)
}

// When the Assistant won't download the whole project, pull writes the text
// a reader sees, and names what it left out.
func TestPullWritesTheTextSourceWhenTheDownloadIsRefused(t *testing.T) {
	for name, refuse := range map[string]func(*fakeAssistant){
		"an older Assistant":              func(f *fakeAssistant) { f.noDownload = true },
		"a reader who can't create pages": func(f *fakeAssistant) { f.downloadStatus = http.StatusForbidden },
		"a service account":               func(f *fakeAssistant) { f.downloadStatus = http.StatusUnauthorized },
	} {
		t.Run(name, func(t *testing.T) {
			f, client := newFake(t)
			refuse(f)
			dir := filepath.Join(t.TempDir(), "page")

			local, err := client.Pull(context.Background(), dir, "pub-1")
			require.NoError(t, err)
			assert.Equal(t, []string{"GET /page-catalog/pub-1/source", "GET /page-catalog/pub-1/content"}, f.requests)
			assert.Equal(t, []string{"assets/logo.png"}, local.Omitted, "what the text read leaves out is named")
			assert.True(t, local.TextOnly, "and that its stylesheets and SDK are not in the directory")
			assert.FileExists(t, filepath.Join(dir, "src/App.tsx"))
			assert.NoFileExists(t, filepath.Join(dir, "src/App.css"))
		})
	}
}

func TestPullFailsWhenTheAssistantRefusesGcx(t *testing.T) {
	f, client := newFake(t)
	f.refuse = `{"name":"FORBIDDEN","message":"Pages can't be used through gcx's generic API commands. Use gcx pages, or open Pages in Grafana."}`

	_, err := client.Pull(context.Background(), filepath.Join(t.TempDir(), "page"), "pub-1")
	require.ErrorIs(t, err, pages.ErrRefused)
	assert.Equal(t, []string{"GET /page-catalog/pub-1/source"}, f.requests, "a refusal of gcx is not a reader's")
}

// A directory pulled from one stack and pushed with another stack's context
// makes a copy of the page there, which later pushes keep in step.
func TestPushToAnotherStackCopiesThePage(t *testing.T) {
	prod, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Pull(context.Background(), dir, "pub-1")
	require.NoError(t, err)
	staging, _ := newFake(t)
	other := staging.client("https://staging.grafana.net")
	pulled := len(prod.requests)

	write(t, dir, "assets/font.woff2", "wOF2\x00")
	_, err = other.Push(context.Background(), dir, mustLink(t, dir))
	require.ErrorContains(t, err, "assets/font.woff2 cannot be pushed")
	assert.Empty(t, staging.requests, "a file gcx cannot write fails before the copy is made")

	require.NoError(t, os.Remove(filepath.Join(dir, "assets/font.woff2")))
	result, err := other.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)
	assert.Equal(t, pages.StatusBuilt, result.Status)
	assert.True(t, result.DraftCreated)
	assert.True(t, result.Copied, "the draft is the page's copy on another stack")
	assert.Equal(t, "https://staging.grafana.net/a/grafana-assistant-app/pages/new/"+chatID+"?page="+pageID, result.URL)
	assert.ElementsMatch(t, []string{"assets/logo.png", "page.json", "src/App.css"}, result.Written, "the files that differ from the template")
	assert.Equal(t, []string{"src/main.tsx"}, result.Deleted, "the template's files the page doesn't have")
	root := "/workspace/pages/" + project + "/"
	assert.Equal(t, []byte("\x89PNG\x00"), staging.files[root+"assets/logo.png"], "an image is copied byte for byte")
	assert.Equal(t, []byte("# Pages SDK\n"), staging.files[root+"packages/pages-sdk/README.md"], "the copy keeps its stack's SDK")
	assert.NotContains(t, staging.files, root+"packages/pages-sdk/src/index.ts")
	assert.JSONEq(t, `{"apiVersion":"grafana.ai/v0alpha1","kind":"Page","metadata":{"name":"Checkout health","uid":"`+pageID+`"}}`, string(staging.files[root+"page.json"]))
	assert.Len(t, prod.requests, pulled, "the page's own stack is not called")
	link := mustLink(t, dir)
	assert.False(t, link.HasDraft(), "the directory's own page is unchanged")
	require.Contains(t, link.Copies, "https://staging.grafana.net")
	assert.True(t, link.Copies["https://staging.grafana.net"].HasDraft())

	write(t, dir, "src/App.css", "h1 { color: teal; }\n")
	staging.writes = nil
	result, err = other.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)
	assert.False(t, result.DraftCreated)
	assert.Equal(t, []string{"src/App.css"}, staging.writes, "a later push sends only what changed")

	entry, err := other.PublishDraft(context.Background(), dir, mustLink(t, dir), pages.Metadata{Title: "Checkout health", Category: "report", FolderUID: "ops"}, nil)
	require.NoError(t, err)
	assert.Equal(t, "00000000-0000-0000-0000-000000000000", staging.publish["id"], "a new page on that stack")
	link = mustLink(t, dir)
	assert.Equal(t, &pages.Publication{ID: entry.ID, Version: entry.Version}, link.Copies["https://staging.grafana.net"].Publication)
	assert.Equal(t, &pages.Publication{ID: "pub-1", Version: 3}, link.Publication)

	_, err = client.Refresh(context.Background(), dir, link, true)
	require.NoError(t, err)
	assert.Contains(t, mustLink(t, dir).Copies, "https://staging.grafana.net", "downloading the page again keeps its copies")
}

func TestPushToAnotherStackTakesTheStylePackThePageMade(t *testing.T) {
	_, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Pull(context.Background(), dir, "pub-1")
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(dir, "assets/logo.png")))
	write(t, dir, "pages.design.json", `{"style":"arena"}`)
	write(t, dir, "packages/pages-sdk/styles/index.json", `[{"id":"keynote"}]`)
	write(t, dir, "packages/pages-sdk/styles/keynote/style.css", ":root { --style-accent: red; }\n")
	write(t, dir, "packages/pages-sdk/styles/arena/style.json", `{"id":"arena"}`)
	write(t, dir, "packages/pages-sdk/styles/arena/style.css", ":root { --style-accent: gold; }\n")
	staging, _ := newFake(t)

	result, err := staging.client("https://staging.grafana.net").Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)
	assert.Contains(t, result.Written, "packages/pages-sdk/styles/arena/style.css", "no other stack has the page's own pack")
	assert.Contains(t, result.Written, "packages/pages-sdk/styles/arena/style.json")
	assert.Contains(t, result.Written, "pages.design.json")
	assert.NotContains(t, result.Written, "packages/pages-sdk/styles/keynote/style.css", "the copy keeps its stack's built-in packs")
	assert.NotContains(t, result.Written, "packages/pages-sdk/styles/index.json")
}

func TestOnlyThePagesOwnStackRefreshesIt(t *testing.T) {
	_, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Pull(context.Background(), dir, "pub-1")
	require.NoError(t, err)
	staging, _ := newFake(t)

	_, err = staging.client("https://staging.grafana.net").Refresh(context.Background(), dir, mustLink(t, dir), false)
	require.ErrorContains(t, err, "this directory follows its page on https://example.grafana.net")
	assert.Empty(t, staging.requests)
}

func TestPushToAnotherStackArchivesTheConversationOfACopyItCouldNotRead(t *testing.T) {
	_, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Pull(context.Background(), dir, "pub-1")
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(dir, "assets/logo.png")))
	staging, _ := newFake(t)
	staging.sourceError = true

	_, err = staging.client("https://staging.grafana.net").Push(context.Background(), dir, mustLink(t, dir))
	require.ErrorContains(t, err, "the source is unavailable")
	assert.Equal(t, []string{chatID}, staging.archived, "the link doesn't name the copy, so its conversation is archived")
	assert.NotContains(t, mustLink(t, dir).Copies, "https://staging.grafana.net")
}

func TestAStackWithoutACopyHasNothingToPublish(t *testing.T) {
	_, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Pull(context.Background(), dir, "pub-1")
	require.NoError(t, err)
	staging, _ := newFake(t)
	other := staging.client("https://staging.grafana.net")

	shot, data, _, err := other.Snapshot(context.Background(), mustLink(t, dir), pages.ScreenshotOptions{})
	require.ErrorContains(t, err, "has no copy on https://staging.grafana.net yet; push with this context")
	assert.Nil(t, shot)
	assert.Empty(t, data)
	_, err = other.PublishDraft(context.Background(), dir, mustLink(t, dir), pages.Metadata{}, nil)
	require.ErrorContains(t, err, "has no copy on https://staging.grafana.net yet")
	assert.Empty(t, staging.requests)
}

func TestPullNamesTheDirectoryAfterThePage(t *testing.T) {
	_, client := newFake(t)
	t.Chdir(t.TempDir())

	local, err := client.Pull(context.Background(), "", "pub-1")
	require.NoError(t, err)
	assert.Equal(t, "checkout-health", local.Dir)
	assert.FileExists(t, filepath.Join("checkout-health", "src/App.tsx"))
}

func TestPushReportsFilesThatDontRebuild(t *testing.T) {
	_, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Create(context.Background(), dir, "Checkout health", "")
	require.NoError(t, err)
	write(t, dir, "AGENTS.md", "Keep the summary first.\n")

	result, err := client.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)
	assert.Equal(t, pages.StatusSaved, result.Status, "files were sent, so the push is not unchanged")
	assert.Equal(t, []string{"AGENTS.md"}, result.Written)
}

func TestPushToleratesALinkWithoutFiles(t *testing.T) {
	_, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Create(context.Background(), dir, "Checkout health", "")
	require.NoError(t, err)
	link := mustLink(t, dir)
	link.Files = nil
	data, err := json.Marshal(link)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, pages.LinkFile), data, 0o600))

	result, err := client.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err, "a hand-edited link sends every file instead of panicking")
	assert.Equal(t, pages.StatusBuilt, result.Status)
}

func TestPushResendsAWriteTheSandboxSkipped(t *testing.T) {
	f, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Create(context.Background(), dir, "Checkout health", "")
	require.NoError(t, err)
	f.skipWrites = 1
	write(t, dir, "src/App.tsx", "export const App = () => 'new';\n")

	result, err := client.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)
	assert.Equal(t, pages.StatusBuilt, result.Status)
	assert.Equal(t, "export const App = () => 'new';\n", string(f.files["/workspace/pages/"+project+"/src/App.tsx"]), "the write ran after the restart")
}

func TestPushFailsOnASandboxErrorAndSendsTheFileAgain(t *testing.T) {
	f, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Create(context.Background(), dir, "Checkout health", "")
	require.NoError(t, err)
	f.writeError = "the workspace file change timed out"
	write(t, dir, "src/App.tsx", "export const App = () => 'new';\n")

	_, err = client.Push(context.Background(), dir, mustLink(t, dir))
	require.ErrorContains(t, err, "timed out")

	f.writeError = ""
	result, err := client.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)
	assert.Equal(t, []string{"src/App.tsx"}, result.Written, "the failed write is not recorded as synced")
	assert.Equal(t, pages.StatusBuilt, result.Status)
}

func TestPushFinishesABuildWhoseAcceptanceFailed(t *testing.T) {
	f, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Create(context.Background(), dir, "Checkout health", "")
	require.NoError(t, err)
	before := f.release
	f.acceptFailures = 1
	write(t, dir, "src/App.tsx", "export const App = () => 'new';\n")

	_, err = client.Push(context.Background(), dir, mustLink(t, dir))
	require.Error(t, err)
	link := mustLink(t, dir)
	assert.NotEmpty(t, link.PendingCandidate)
	assert.Equal(t, before, link.ReleaseID)
	_, err = client.PublishDraft(context.Background(), dir, link, pages.Metadata{Title: "Checkout", Category: "report", FolderUID: "ops"}, nil)
	require.ErrorContains(t, err, "not the draft's version yet", "publishing would share the version before the push")

	result, err := client.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)
	assert.Equal(t, pages.StatusBuilt, result.Status, "a retry finishes the build though no file changed")
	link = mustLink(t, dir)
	assert.Empty(t, link.PendingCandidate)
	assert.Equal(t, f.release, link.ReleaseID)
	assert.NotEqual(t, before, link.ReleaseID)
}

func TestListReportsDegradedBatches(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":{"pages":[],"nextCursor":"","degraded":true}}`))
	}))
	t.Cleanup(server.Close)
	baseClient, err := assistanthttp.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}})
	require.NoError(t, err)
	batch, err := pages.NewClient(baseClient, server.URL).List(context.Background(), pages.ListOptions{})
	require.NoError(t, err)
	assert.True(t, batch.Degraded)
	assert.Empty(t, batch.Pages)
}

func TestPublishMergesANewerVersion(t *testing.T) {
	f, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Pull(context.Background(), dir, "pub-1")
	require.NoError(t, err)
	write(t, dir, "src/App.tsx", "export const App = () => 'faster';\n")
	_, err = client.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)
	f.catalog.Version = 5

	t.Run("an Assistant that can't merge refuses as before", func(t *testing.T) {
		_, err := client.PublishDraft(context.Background(), dir, mustLink(t, dir), pages.Metadata{}, nil)
		require.ErrorContains(t, err, "is at version 5, and this draft was pulled at version 3; this stack's Grafana Assistant can't merge")
		assert.Nil(t, f.publish)
	})

	t.Run("unpushed changes are pushed first", func(t *testing.T) {
		write(t, dir, "src/App.tsx", "export const App = () => 'unpushed';\n")
		defer write(t, dir, "src/App.tsx", "export const App = () => 'faster';\n")
		_, err := client.PublishDraft(context.Background(), dir, mustLink(t, dir), pages.Metadata{}, nil)
		require.ErrorContains(t, err, "push your changes with gcx pages drafts push")
	})

	f.merged = map[string]any{"status": "merged", "rebuilt": true, "version": 5, "page": f.page("merged-release", ""), "files": []any{
		map[string]any{"path": "src/App.tsx", "outcome": "combined", "content": "export const App = () => 'faster and theirs';\n"},
		map[string]any{"path": "src/logo.png", "outcome": "added", "content": base64.StdEncoding.EncodeToString([]byte("\x89PNG\x00")), "encoding": "base64"},
	}}
	_, err = client.PublishDraft(context.Background(), dir, mustLink(t, dir), pages.Metadata{}, nil)
	require.NoError(t, err)
	assert.Equal(t, "merged-release", f.publish["releaseId"], "the merged build is published")
	assert.EqualValues(t, 5, f.publish["version"])
	assert.Equal(t, "export const App = () => 'faster and theirs';\n", read(t, dir, "src/App.tsx"), "the directory holds the merge")
	assert.Equal(t, "\x89PNG\x00", read(t, dir, "src/logo.png"))
	diff, err := pages.Changes(dir, mustLink(t, dir))
	require.NoError(t, err)
	assert.True(t, diff.Empty(), "the merged files are recorded as synced")

	t.Run("lines both changed stop the publish", func(t *testing.T) {
		f.catalog.Version, f.publish = 7, nil
		f.merged = map[string]any{"status": "conflicts", "rebuilt": true, "version": 7, "page": f.page("", "src/App.tsx(1,1): error TS1185: Merge conflict marker encountered."), "files": []any{
			map[string]any{"path": "src/App.tsx", "outcome": "conflict", "conflicts": 1, "content": "<<<<<<< your changes\nmine\n||||||| version you started from\nbase\n=======\ntheirs\n>>>>>>> latest saved version\n"},
		}}
		_, err := client.PublishDraft(context.Background(), dir, mustLink(t, dir), pages.Metadata{}, nil)
		require.ErrorIs(t, err, pages.ErrMergeConflicts)
		assert.Contains(t, read(t, dir, "src/App.tsx"), "<<<<<<< your changes")
		assert.Nil(t, f.publish)

		// Publishing again straight away would send the build from before the merge.
		_, err = client.PublishDraft(context.Background(), dir, mustLink(t, dir), pages.Metadata{}, nil)
		require.ErrorIs(t, err, pages.ErrMergeConflicts)
		assert.Nil(t, f.publish)

		write(t, dir, "src/App.tsx", "export const App = () => 'mine and theirs';\n")
		_, err = client.Push(context.Background(), dir, mustLink(t, dir))
		require.NoError(t, err)
		_, err = client.PublishDraft(context.Background(), dir, mustLink(t, dir), pages.Metadata{}, nil)
		require.NoError(t, err, "a push that builds the resolved files lets it publish")
		assert.EqualValues(t, 7, f.publish["version"])
	})
}

func TestFirstPublishCreatesAPublication(t *testing.T) {
	f, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Create(context.Background(), dir, "Checkout health", "")
	require.NoError(t, err)

	_, err = client.PublishDraft(context.Background(), dir, mustLink(t, dir), pages.Metadata{Title: "Checkout health", Category: "report", Unlisted: true}, &pages.Sharing{Users: []pages.Share{}, LinkSharing: true})
	require.NoError(t, err)
	assert.Equal(t, "00000000-0000-0000-0000-000000000000", f.publish["id"])
	assert.Equal(t, f.release, f.publish["releaseId"])
	assert.Equal(t, map[string]any{"users": []any{}, "linkSharing": true}, f.publish["sharing"])
}

func TestSnapshotDecodesTheImage(t *testing.T) {
	_, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Create(context.Background(), dir, "Checkout health", "")
	require.NoError(t, err)

	shot, data, ext, err := client.Snapshot(context.Background(), mustLink(t, dir), pages.ScreenshotOptions{Width: 800, ColorMode: "light"})
	require.NoError(t, err)
	assert.Equal(t, "png", ext)
	assert.Equal(t, []byte("\x89PNG"), data)
	assert.False(t, shot.Failed)
}

func TestErrorsNameWhatToDo(t *testing.T) {
	for name, tt := range map[string]struct {
		body string
		want error
	}{
		"assistant refuses gcx": {`{"name":"FORBIDDEN","message":"Pages can't be used with gcx. Open Pages in Grafana instead."}`, pages.ErrRefused},
		"older pages client":    {`{"name":"FORBIDDEN","message":"This Grafana Assistant does not support this gcx release's Pages commands (gcx/1)."}`, pages.ErrRefused},
	} {
		t.Run(name, func(t *testing.T) {
			f, client := newFake(t)
			f.refuse = tt.body
			_, err := client.List(context.Background(), pages.ListOptions{Section: "mine", Limit: 1})
			require.ErrorIs(t, err, tt.want)
		})
	}
}

func TestUnavailablePages(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"name":"NOT_FOUND","message":"Pages catalog not found: disabled"}`))
	}))
	t.Cleanup(server.Close)
	baseClient, err := assistanthttp.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}})
	require.NoError(t, err)
	_, err = pages.NewClient(baseClient, server.URL).List(context.Background(), pages.ListOptions{})
	require.ErrorIs(t, err, pages.ErrUnavailable)
}

// str and object read decoded JSON values; a missing or mistyped value is
// zero, which the assertions then report.
func str(v any) string {
	s, _ := v.(string)
	return s
}

func object(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
}

func read(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	require.NoError(t, err)
	return string(data)
}

func mustLink(t *testing.T, dir string) *pages.Link {
	t.Helper()
	link, err := pages.ReadLink(dir)
	require.NoError(t, err)
	return link
}

func TestSourceOnAnAssistantWithoutTheRoute(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.NotFound(w, nil)
	}))
	t.Cleanup(server.Close)
	baseClient, err := assistanthttp.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}})
	require.NoError(t, err)
	_, _, err = pages.NewClient(baseClient, server.URL).Source(context.Background(), chatID, pageID, "release")
	require.ErrorIs(t, err, pages.ErrRefused)
	require.ErrorContains(t, err, "cannot download a page's project")
}

func TestSpeakerNotesRoundTrip(t *testing.T) {
	f, client := newFake(t)
	f.notes = map[string]string{"intro": "Welcome"}

	notes, err := client.SpeakerNotes(context.Background(), chatID, pageID)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"intro": "Welcome"}, notes)

	require.NoError(t, client.SetSpeakerNotes(context.Background(), chatID, pageID, map[string]string{"demo": "Show the graph", "intro": ""}))
	assert.Equal(t, []map[string]string{{"demo": "Show the graph", "intro": ""}}, f.noteWrites)
}

func TestSpeakerNotesOfADraftWithoutNotesAreEmpty(t *testing.T) {
	_, client := newFake(t)
	notes, err := client.SpeakerNotes(context.Background(), chatID, pageID)
	require.NoError(t, err)
	assert.NotNil(t, notes)
	assert.Empty(t, notes)
}

func TestContentAsksForSpeakerNotes(t *testing.T) {
	f, client := newFake(t)
	f.notes = map[string]string{"intro": "Welcome"}
	content, err := client.Content(context.Background(), "pub-1", pages.ContentOptions{SpeakerNotes: true})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"intro": "Welcome"}, content.SpeakerNotes)
}

func TestValidateSpeakerNotes(t *testing.T) {
	tooMany := map[string]string{}
	for i := range 201 {
		tooMany[fmt.Sprintf("s%d", i)] = "x"
	}
	for name, tt := range map[string]struct {
		notes map[string]string
		err   string
	}{
		"valid":           {map[string]string{"intro": "Welcome", "slide_2.b-1": ""}, ""},
		"limit length":    {map[string]string{"intro": strings.Repeat("é", 4000)}, ""},
		"too long":        {map[string]string{"intro": strings.Repeat("é", 4001)}, `slide "intro" are 4001 characters`},
		"bad id":          {map[string]string{"slide 1": "x"}, `slide ID "slide 1"`},
		"empty id":        {map[string]string{"": "x"}, "slide ID"},
		"id too long":     {map[string]string{strings.Repeat("a", 65): "x"}, "slide ID"},
		"too many slides": {tooMany, "at most 200"},
	} {
		t.Run(name, func(t *testing.T) {
			err := pages.ValidateSpeakerNotes(tt.notes)
			if tt.err == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.err)
		})
	}
}

func TestChangesAndPublishAcceptAnImportFormatManifest(t *testing.T) {
	_, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Create(context.Background(), dir, "Checkout health", "")
	require.NoError(t, err)
	write(t, dir, "page.json", `{"version":1,"title":"Checkout health"}`)

	diff, err := pages.Changes(dir, mustLink(t, dir))
	require.NoError(t, err, "only a push that would send the file refuses it")
	assert.Equal(t, "page.json", diff.Changed[0].Path)
}

func TestHistoryReadsABatchAndItsCursor(t *testing.T) {
	var queries []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, base+"/page-catalog/"+pageID+"/history", r.URL.Path)
		queries = append(queries, r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":{"versions":[{"version":52,"revisionId":"rev-52","publishedAt":"2026-12-01T10:00:00Z","publishedBy":"ana","title":"Checkout health","summary":"Added the latency panel.","restoredFrom":40}],"nextBefore":52}}`))
	}))
	t.Cleanup(server.Close)
	baseClient, err := assistanthttp.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}})
	require.NoError(t, err)
	client := pages.NewClient(baseClient, server.URL)

	batch, err := client.History(context.Background(), pageID, 0)
	require.NoError(t, err)
	require.Len(t, batch.Versions, 1)
	assert.Equal(t, pages.Version{Version: 52, RevisionID: "rev-52", PublishedAt: batch.Versions[0].PublishedAt, PublishedBy: "ana", Title: "Checkout health", Summary: "Added the latency panel.", RestoredFrom: 40}, batch.Versions[0])
	assert.Equal(t, "2026-12-01T10:00:00Z", batch.Versions[0].PublishedAt.UTC().Format("2006-01-02T15:04:05Z"))
	assert.Equal(t, 52, batch.NextBefore)

	_, err = client.History(context.Background(), pageID, 52)
	require.NoError(t, err)
	assert.Equal(t, []string{"", "before=52"}, queries)
}

func TestPageIDResolvesAReferenceOnlyWhenItIsNotAnID(t *testing.T) {
	f, client := newFake(t)
	id, err := client.PageID(context.Background(), pageID)
	require.NoError(t, err)
	assert.Equal(t, pageID, id)
	assert.Empty(t, f.requests, "an ID needs no request")

	id, err = client.PageID(context.Background(), "https://example.grafana.net/a/grafana-assistant-app/pages/"+pageID)
	require.NoError(t, err)
	assert.Equal(t, pageID, id, "a link names the page's ID")
	assert.Empty(t, f.requests)

	id, err = client.PageID(context.Background(), "pub-1")
	require.NoError(t, err)
	assert.Equal(t, "pub-1", id)
	assert.Equal(t, []string{"GET /page-catalog/pub-1"}, f.requests)

	f.catalog.ID = ""
	_, err = client.PageID(context.Background(), "pub-1")
	require.ErrorContains(t, err, `no published page "pub-1"`, "an entry without an ID is no page to read")
}
