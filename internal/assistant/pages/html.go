package pages

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/grafana/gcx/internal/gcxerrors"
)

// HTML Pages are Pages written as plain HTML, CSS and JavaScript: an
// index.html with optional scripts, styles, data and images. The Assistant
// saves them from their files without a sandbox or a build, so a push saves
// in a second. See grafana-assistant-app's
// internal/docs/assistant-internals/pages-html.md.

// RuntimeHTML is the runtime of an HTML Page, as the Assistant reports it.
const RuntimeHTML = "html"

const (
	htmlEntry    = "index.html"
	htmlManifest = "page.json"
	// designFile declares a page's style pack, in a React or an HTML Page.
	designFile = "pages.design.json"
)

// htmlTextExtensions and htmlBinaryExtensions are the files an HTML Page can
// hold. Keep in sync with grafana-assistant-app's api/internal/pages/htmlpage.go.
var (
	htmlTextExtensions   = []string{".html", ".js", ".mjs", ".css", ".json", ".svg", ".md", ".txt", ".csv", ".tsv"} //nolint:gochecknoglobals // Mirrors the server's fixed list.
	htmlBinaryExtensions = []string{".png", ".jpg", ".jpeg", ".gif", ".webp", ".avif"}                              //nolint:gochecknoglobals // Mirrors the server's fixed list.
)

func htmlBinary(name string) bool {
	return slices.Contains(htmlBinaryExtensions, strings.ToLower(path.Ext(name)))
}

// htmlSavedPath reports whether a path relative to an HTML Page's directory
// is saved with the page: a clean path of letters, digits, '.', '-', '_' and
// '/', with an allowed extension and no dot-prefixed or node_modules part.
// page.json is saved too, but the Assistant writes it.
func htmlSavedPath(rel string) bool {
	if checkPath(rel) != nil || len(rel) > 256 {
		return false
	}
	if rel == htmlManifest {
		return true
	}
	for _, r := range rel {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '.' && r != '-' && r != '_' && r != '/' {
			return false
		}
	}
	for part := range strings.SplitSeq(rel, "/") {
		if part == "" || strings.HasPrefix(part, ".") || part == "node_modules" {
			return false
		}
	}
	extension := strings.ToLower(path.Ext(rel))
	return slices.Contains(htmlTextExtensions, extension) || slices.Contains(htmlBinaryExtensions, extension)
}

// isHTMLSource reports whether a page's source is an HTML Page's: a root
// index.html and no package manifest, which every React page has.
func isHTMLSource(files map[string][]byte) bool {
	_, entry := files[htmlEntry]
	_, manifest := files["package.json"]
	return entry && !manifest
}

// htmlStarter is a new HTML Page's index.html.
func htmlStarter(title string) []byte {
	escaped := html.EscapeString(title)
	return []byte("<!doctype html>\n<html lang=\"en\">\n<head>\n  <title>" + escaped + "</title>\n</head>\n<body>\n  <h1>" + escaped + "</h1>\n  <p class=\"muted\">Write index.html to build this page.</p>\n</body>\n</html>\n")
}

// htmlFile is a file as the HTML Pages API takes it: text as it is, binary
// images in base64.
type htmlFile struct {
	Path     string `json:"path"`
	Content  string `json:"content"`
	Encoding string `json:"encoding,omitempty"`
}

func htmlFiles(files []WriteRequest) []htmlFile {
	out := make([]htmlFile, 0, len(files))
	for _, file := range files {
		if htmlBinary(file.Path) {
			out = append(out, htmlFile{Path: file.Path, Content: base64.StdEncoding.EncodeToString(file.Content), Encoding: "base64"})
		} else {
			out = append(out, htmlFile{Path: file.Path, Content: string(file.Content)})
		}
	}
	return out
}

// CreateHTMLPage creates an HTML Page in a conversation from its files and
// saves its first version, which waits to be accepted. No sandbox starts.
func (c *Client) CreateHTMLPage(ctx context.Context, chatID, title string, files []WriteRequest) (*Page, error) {
	body := map[string]any{"title": title, "files": htmlFiles(files)}
	page, err := c.pageRequest(ctx, http.MethodPost, chatsPath+"/"+chatID+"/pages/html", body, "create HTML page")
	return page, noHTMLPages(err)
}

// noHTMLPages names a stack that doesn't take HTML Pages: an Assistant
// without the routes, or one with HTML Pages turned off.
func noHTMLPages(err error) error {
	if err != nil && (routeMissing(err) || errors.Is(err, ErrUnavailable) && strings.Contains(err.Error(), "HTML Pages")) {
		return fmt.Errorf("%w: %w", ErrNoHTMLPages, err)
	}
	return err
}

// ChangeHTMLPage saves the next version of an HTML Page: files written whole
// and deleted together.
func (c *Client) ChangeHTMLPage(ctx context.Context, chatID, pageID string, files []WriteRequest, deletes []string) (*Page, error) {
	body := map[string]any{}
	if len(files) > 0 {
		body["write"] = htmlFiles(files)
	}
	if len(deletes) > 0 {
		body["delete"] = deletes
	}
	page, err := c.pageRequest(ctx, http.MethodPatch, c.draftPath(chatID, pageID)+"/html", body, "save HTML page")
	return page, noHTMLPages(err)
}

// htmlDesign is a new HTML Page's pages.design.json: the style pack it
// declares, which the Assistant applies when it saves the page.
func htmlDesign(style string) ([]byte, error) {
	data, err := json.Marshal(map[string]string{"style": style})
	return append(data, '\n'), err
}

// CreateHTML starts a draft HTML Page in a new conversation, saves its
// starter and mirrors it into dir, which must be missing or empty. A style
// declares a style pack in pages.design.json; the Assistant refuses one it
// doesn't have, with the packs it has. No sandbox starts. When the draft
// can't start, it archives the conversation.
func (c *Client) CreateHTML(ctx context.Context, dir, title, style string) (*LocalPage, error) {
	if err := checkEmpty(dir); err != nil {
		return nil, err
	}
	files := []WriteRequest{{Path: htmlEntry, Content: htmlStarter(title)}}
	if style != "" {
		if !stylePackID.MatchString(style) {
			return nil, fmt.Errorf("--style %q is no style pack id; use one such as keynote or newsroom", style)
		}
		design, err := htmlDesign(style)
		if err != nil {
			return nil, err
		}
		files = append(files, WriteRequest{Path: designFile, Content: design})
	}
	chatID, err := c.CreateChat(ctx, title)
	if err != nil {
		return nil, err
	}
	page, err := c.saveHTMLDraft(ctx, chatID, title, files)
	if err != nil {
		return nil, c.archiveFailed(ctx, chatID, err)
	}
	local, err := c.mirror(ctx, dir, *page, nil)
	if err != nil {
		return nil, c.archiveFailed(ctx, chatID, err)
	}
	return local, nil
}

// saveHTMLDraft creates an HTML Page and makes its first version the draft's.
func (c *Client) saveHTMLDraft(ctx context.Context, chatID, title string, files []WriteRequest) (*Page, error) {
	page, err := c.CreateHTMLPage(ctx, chatID, title, files)
	if err != nil {
		return nil, err
	}
	page.ChatID = chatID
	if page.CandidateID != "" && page.CandidateID != page.ReleaseID {
		if page, err = c.Accept(ctx, chatID, page.ID, page.CandidateID); err != nil {
			return nil, err
		}
		page.ChatID = chatID
	}
	return page, nil
}

// startHTMLCopy makes an HTML Page's copy on this client's stack from the
// directory's files, so the push that follows has nothing left to send.
func (c *Client) startHTMLCopy(ctx context.Context, dir string, root *Link) (*Link, error) {
	diff, err := Changes(dir, &Link{Files: map[string]string{}, Runtime: RuntimeHTML, isCopy: true})
	if err != nil {
		return nil, fmt.Errorf("copy the page to %s: %w", c.host, err)
	}
	files := make([]WriteRequest, 0, len(diff.Changed))
	digests := map[string]string{}
	for _, change := range diff.Changed {
		files = append(files, WriteRequest(change))
		digests[change.Path] = digest(change.Content)
	}
	chatID, err := c.CreateChat(ctx, root.Title)
	if err != nil {
		return nil, err
	}
	page, err := c.saveHTMLDraft(ctx, chatID, root.Title, files)
	if err != nil {
		return nil, c.archiveFailed(ctx, chatID, err)
	}
	link := &Link{
		Grafana: c.host, ChatID: chatID, PageID: page.ID, Project: page.ProjectPath, Title: root.Title,
		ReleaseID: page.ReleaseID, Runtime: RuntimeHTML, Files: digests, isCopy: true,
	}
	if root.Copies == nil {
		root.Copies = map[string]*Link{}
	}
	root.Copies[c.host] = link
	return link, nil
}

// pushHTML saves an HTML Page's changes as one version and makes it the
// draft's. A save the Assistant refuses, such as one with a script syntax
// error or a missing file, saves nothing: the push fails with its findings,
// and the next push sends the same changes again.
func (c *Client) pushHTML(ctx context.Context, dir string, root, link *Link, diff Diff, out *PushResult) (*PushResult, error) {
	files := make([]WriteRequest, 0, len(diff.Changed))
	for _, change := range diff.Changed {
		files = append(files, WriteRequest(change))
	}
	page, err := c.ChangeHTMLPage(ctx, link.ChatID, link.PageID, files, diff.Deleted)
	var status *gcxerrors.HTTPStatusError
	if errors.As(err, &status) && status.Status == http.StatusBadRequest {
		out.Status, out.Errors = StatusFailed, status.ServerMessage
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, change := range diff.Changed {
		link.Files[change.Path] = digest(change.Content)
		out.Written = append(out.Written, change.Path)
	}
	for _, name := range diff.Deleted {
		delete(link.Files, name)
	}
	out.Deleted = slices.Clone(diff.Deleted)
	if page.CandidateID != "" && page.CandidateID != page.ReleaseID {
		link.PendingCandidate = page.CandidateID
		accepted, err := c.Accept(ctx, link.ChatID, link.PageID, page.CandidateID)
		if err != nil {
			return nil, errors.Join(err, WriteLink(dir, root))
		}
		link.ReleaseID, link.PendingCandidate = accepted.ReleaseID, ""
		out.Status = StatusBuilt
	} else {
		out.Status = StatusSaved
	}
	out.ReleaseID = link.ReleaseID
	return out, WriteLink(dir, root)
}
