package pages

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
)

// Build statuses a push reports.
const (
	// StatusBuilt: files were sent and the page built a new version.
	StatusBuilt = "built"
	// StatusSaved: files were sent, but none changes the page's build, so
	// its version stays.
	StatusSaved = "saved"
	// StatusFailed: files were sent and the build failed.
	StatusFailed = "failed"
	// StatusUnchanged: nothing changed since the last push or pull.
	StatusUnchanged = "unchanged"
)

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// errNoDraft reports a pulled directory that has not been pushed: it has no
// build of its own to capture or publish yet.
var errNoDraft = errors.New("this directory has no draft yet: push a change first (a push with no changes makes no draft), which builds a draft from the pulled page")

// parseManifest reads page.json and checks that it has the metadata a draft's
// manifest needs. The import format, which a page's export and its git
// repository hold, has none.
func parseManifest(data []byte) (map[string]any, map[string]any, error) {
	var manifest map[string]any
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, nil, fmt.Errorf("page.json is not valid JSON: %w", err)
	}
	metadata, _ := manifest["metadata"].(map[string]any)
	if metadata != nil {
		return manifest, metadata, nil
	}
	if _, has := manifest["apiVersion"]; !has && (manifest["version"] != nil || manifest["title"] != nil) {
		return nil, nil, errors.New("page.json is in the import format; push needs the page.json from the pull: restore just that file, or pull the page into a separate directory and copy its page.json here")
	}
	return nil, nil, errors.New(`page.json has no metadata; keep {"apiVersion":"grafana.ai/v0alpha1","kind":"Page","metadata":{"name":"…","uid":"…"}}`)
}

// checkManifest refuses a page.json that push would send but could not write,
// so the push fails before it makes a draft or writes any file. Publish and
// Refresh don't send files, so they keep working with such a file.
func checkManifest(diff Diff) error {
	for _, change := range diff.Changed {
		if change.Path == "page.json" {
			if _, _, err := parseManifest(change.Content); err != nil {
				return err
			}
		}
	}
	return nil
}

// ownManifest makes page.json name the draft it is written to. A pulled page's
// manifest names the published page, and a draft whose page.json names another
// page loses its project.
func ownManifest(data []byte, pageID string) ([]byte, error) {
	manifest, metadata, err := parseManifest(data)
	if err != nil {
		return nil, err
	}
	if metadata["uid"] == pageID {
		return data, nil
	}
	metadata["uid"] = pageID
	out, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// LocalPage is a page project in a local directory: the draft it mirrors,
// once it has one, and the published page it updates, if any.
type LocalPage struct {
	ChatID    string `json:"chatId,omitempty"`
	PageID    string `json:"pageId,omitempty"`
	Title     string `json:"title"`
	ReleaseID string `json:"releaseId,omitempty"`
	// URL is where the draft opens, or the published page while there is no
	// draft yet.
	URL   string `json:"url"`
	Dir   string `json:"dir"`
	Files int    `json:"files"`
	// Publication is the published page the directory updates, and
	// PublishedURL where it opens.
	Publication  *Publication `json:"publication,omitempty"`
	PublishedURL string       `json:"publishedUrl,omitempty"`
	// Omitted are files the download left out: saved agent guidance, which
	// the stack gives a draft instead, or for a reader or an older Grafana
	// Assistant, the files of a pulled page it does not return as text.
	Omitted []string `json:"omitted,omitempty"`
	// TextOnly reports a pulled page whose whole project the Grafana
	// Assistant wouldn't download. The directory holds its text source only:
	// its stylesheets and the SDK under packages/, which Omitted does not
	// name, stay on the stack, and a push keeps them.
	TextOnly bool `json:"textOnly,omitempty"`
}

// PushResult reports a push.
type PushResult struct {
	Status    string   `json:"status"`
	URL       string   `json:"url"`
	ReleaseID string   `json:"releaseId,omitempty"`
	Written   []string `json:"written"`
	Deleted   []string `json:"deleted"`
	// Ignored are local files outside the paths a page saves.
	Ignored []string `json:"ignored,omitempty"`
	// Errors are the type, build or startup errors of a failed build.
	Errors string `json:"errors,omitempty"`
	// DesignNotes are the Assistant's notes on the CSS the push wrote that
	// make the page look worse, each with what to do instead.
	DesignNotes []string `json:"designNotes,omitempty"`
	// DraftCreated reports that this push made a draft: from the directory's
	// published page, the first push after a pull, or the page's copy on
	// another stack, the first push with that stack's context.
	DraftCreated bool `json:"draftCreated,omitempty"`
	// NoDraft reports a push of a pulled directory with no changes: it makes
	// no draft, and URL is the published page.
	NoDraft bool `json:"noDraft,omitempty"`
	// Copied reports that the draft this push made is the page's copy on
	// another stack. The copy has its files but not the page's speaker notes.
	Copied bool `json:"copied,omitempty"`
}

// pointAtPublishedPage marks a no-change push of a pulled directory, which has
// no draft to link to, and points its URL at the published page.
func (c *Client) pointAtPublishedPage(out *PushResult, link *Link) {
	if !link.HasDraft() && link.Publication != nil {
		out.NoDraft, out.URL = true, c.PageURL(link.Publication.ID)
	}
}

// Create starts a draft page from the Pages template in a new conversation,
// builds it, and mirrors its project into dir, which must be missing or
// empty. When the mirror fails, no directory links the draft, so it archives
// the conversation.
func (c *Client) Create(ctx context.Context, dir, title, style string) (*LocalPage, error) {
	if err := checkEmpty(dir); err != nil {
		return nil, err
	}
	page, err := c.newDraft(ctx, title, style)
	if err != nil {
		return nil, err
	}
	local, err := c.mirror(ctx, dir, page, nil)
	if err != nil {
		return nil, c.archiveFailed(ctx, page.ChatID, err)
	}
	return local, nil
}

// newDraft starts a draft page from the Pages template in a new
// conversation and makes its starter build the draft's version. When that
// fails, it archives the conversation. A caller that fails after newDraft
// returns, before a directory links the draft, archives it too.
func (c *Client) newDraft(ctx context.Context, title, style string) (Page, error) {
	chatID, err := c.CreateChat(ctx, title)
	if err != nil {
		return Page{}, err
	}
	page, err := c.buildStarter(ctx, chatID, title, style)
	if err != nil {
		return Page{}, c.archiveFailed(ctx, chatID, err)
	}
	return page, nil
}

// buildStarter creates the page from the Pages template in the
// conversation's sandbox and makes its build the draft's version.
func (c *Client) buildStarter(ctx context.Context, chatID, title, style string) (Page, error) {
	if _, err := c.StartSandbox(ctx, chatID); err != nil {
		return Page{}, err
	}
	result, err := c.CreatePage(ctx, chatID, Slug(title), title, style)
	if err != nil {
		return Page{}, err
	}
	if result.ExitCode != 0 || len(result.Pages) == 0 {
		return Page{}, fmt.Errorf("the sandbox could not create the page: %s", strings.TrimSpace(result.Output+"\n"+result.Error))
	}
	page := result.Pages[len(result.Pages)-1]
	page.ChatID = chatID
	if page.CandidateID != "" && page.CandidateID != page.ReleaseID {
		accepted, err := c.Accept(ctx, chatID, page.ID, page.CandidateID)
		if err != nil {
			return Page{}, err
		}
		page = *accepted
	}
	if page.ReleaseID == "" {
		return Page{}, fmt.Errorf("the starter page did not build: %s", strings.TrimSpace(page.Error+"\n"+result.Output))
	}
	return page, nil
}

// startCopy makes the directory's page on this client's stack: a draft from
// the Pages template in a new conversation, linked with the files it starts
// with, so the push that follows writes the directory's files over them and
// deletes the template's others. The copy keeps its stack's SDK and agent
// guidance. Files gcx cannot write fail before anything is created.
func (c *Client) startCopy(ctx context.Context, dir string, root *Link) (*Link, error) {
	diff, err := Changes(dir, &Link{Files: map[string]string{}, isCopy: true})
	if err == nil {
		err = checkManifest(diff)
	}
	if err != nil {
		return nil, fmt.Errorf("copy the page to %s: %w", c.host, err)
	}
	page, err := c.newDraft(ctx, root.Title, "")
	if err != nil {
		return nil, err
	}
	source, _, err := c.Source(ctx, page.ChatID, page.ID, page.ReleaseID)
	if err != nil {
		// The link doesn't name the copy yet, so the next push would open
		// another conversation.
		return nil, c.archiveFailed(ctx, page.ChatID, err)
	}
	files := make(map[string]string, len(source.Files))
	for name, data := range source.Files {
		if SavedPath(name) && copied(name) {
			files[name] = digest(data)
		}
	}
	link := &Link{
		Grafana: c.host, ChatID: page.ChatID, PageID: page.ID, Project: page.ProjectPath,
		Title: root.Title, ReleaseID: page.ReleaseID, Files: files, isCopy: true,
	}
	if root.Copies == nil {
		root.Copies = map[string]*Link{}
	}
	root.Copies[c.host] = link
	return link, nil
}

// sourceRuntime is the runtime of a page's source: the Assistant's report,
// or, from a stack that reports none, what its files show.
func sourceRuntime(reported string, source *Source) string {
	if reported == RuntimeHTML || (source != nil && isHTMLSource(source.Files)) {
		return RuntimeHTML
	}
	return ""
}

// Pull writes a published page's whole project into dir, which must be
// missing or empty; an empty dir is a folder named after the page. It only
// reads. The first push makes a draft from the page, and publishing it makes
// the page's next version.
func (c *Client) Pull(ctx context.Context, dir, ref string) (*LocalPage, error) {
	if dir != "" {
		if err := checkEmpty(dir); err != nil {
			return nil, err
		}
	}
	if chat, page, ok := draftRef(ref); ok {
		return c.pullDraft(ctx, dir, chat, page)
	}
	published, err := c.published(ctx, ref)
	if err != nil {
		return nil, err
	}
	if dir == "" {
		dir = Slug(published.Page.Title)
		if err := checkEmpty(dir); err != nil {
			return nil, err
		}
	}
	return c.writePublished(dir, published)
}

// draftRef returns the conversation, and the page when it names one, in a
// link to a conversation's draft: the Pages builder's .../pages/new/CHAT?page=PAGE,
// as push prints it, or a conversation's .../workspace/CHAT or
// .../conversations/CHAT. Its bool is false for anything else.
func draftRef(ref string) (string, string, bool) {
	u, err := url.Parse(ref)
	if err != nil || u.Host == "" {
		return "", "", false
	}
	_, after, found := strings.Cut(u.Path, "/a/grafana-assistant-app/")
	if !found {
		return "", "", false
	}
	parts := strings.Split(strings.Trim(after, "/"), "/")
	switch {
	case len(parts) == 3 && parts[0] == "pages" && parts[1] == "new" && parts[2] != "":
		return parts[2], u.Query().Get("page"), true
	case len(parts) == 2 && (parts[0] == "workspace" || parts[0] == "conversations") && parts[1] != "":
		return parts[1], u.Query().Get("page"), true
	}
	return "", "", false
}

// pullDraft writes the draft pageID of conversation chatID, or its only page,
// into dir, which must be missing or empty; an empty dir is a folder named
// after the page. Push and publish then continue that draft, as from a
// directory pull made.
func (c *Client) pullDraft(ctx context.Context, dir, chatID, pageID string) (*LocalPage, error) {
	drafts, err := c.Pages(ctx, chatID)
	if err != nil {
		return nil, err
	}
	page, err := pickDraft(drafts, chatID, pageID)
	if err != nil {
		return nil, err
	}
	if dir == "" {
		dir = Slug(page.Title)
		if err := checkEmpty(dir); err != nil {
			return nil, err
		}
	}
	page.ChatID = chatID
	publication, err := c.draftPublication(ctx, page)
	if errors.Is(err, errNeverPublished) {
		return c.mirror(ctx, dir, page, nil)
	}
	if err != nil {
		return nil, err
	}
	return c.mirror(ctx, dir, page, publication)
}

// pickDraft is the page pageID of a conversation's pages, or with no pageID
// its only one.
func pickDraft(drafts []Page, chatID, pageID string) (Page, error) {
	if pageID == "" && len(drafts) == 1 {
		return drafts[0], nil
	}
	names := make([]string, 0, len(drafts))
	for _, page := range drafts {
		if page.ID == pageID {
			return page, nil
		}
		names = append(names, page.ID+" ("+page.Title+")")
	}
	switch {
	case len(drafts) == 0:
		return Page{}, fmt.Errorf("conversation %s has no pages", chatID)
	case pageID != "":
		return Page{}, fmt.Errorf("conversation %s has no page %s; its pages are %s", chatID, pageID, strings.Join(names, ", "))
	}
	return Page{}, fmt.Errorf("conversation %s has %d pages: %s; name one with ?page=ID in the link", chatID, len(drafts), strings.Join(names, ", "))
}

// errNeverPublished is a draft whose page was never published, so publishing
// it makes a new page.
var errNeverPublished = errors.New("the page was never published")

// draftPublication is the publication page's draft saves to, with the
// version it started from, or errNeverPublished. That is the newest version
// the draft itself published or its base names, as the Assistant decides when
// it merges: the draft's own build or its editBaseRevisionId. The history
// doesn't say which page built a version, so a draft changed since it last
// published, with no base, can get an older version, or 0 when the history
// doesn't show one; publishing then merges first, which changes nothing when
// the draft already has the newest version.
func (c *Client) draftPublication(ctx context.Context, page Page) (*Publication, error) {
	current, err := c.publicationOf(ctx, page)
	if err != nil {
		return nil, err
	}
	publication := &Publication{ID: current.ID}
	startedFrom := func(revision string) bool {
		return revision != "" && (revision == page.ReleaseID || revision == page.EditBaseRevisionID)
	}
	if startedFrom(current.RevisionID) {
		publication.Version = current.Version
		return publication, nil
	}
	before := 0
	for range maxHistoryBatches {
		batch, err := c.History(ctx, current.ID, before)
		if err != nil {
			return nil, err
		}
		for _, version := range batch.Versions {
			if startedFrom(version.RevisionID) {
				publication.Version = version.Version
				return publication, nil
			}
		}
		if batch.NextBefore == 0 {
			break
		}
		before = batch.NextBefore
	}
	return publication, nil
}

// publicationOf is the publication page saves to: the one it edits, or the
// caller's publication of the page itself, found as the publish dialog finds
// it. That publication's ID is the page's own only for pages published since
// publications shared their draft's row.
func (c *Client) publicationOf(ctx context.Context, page Page) (*Entry, error) {
	if page.EditOfID != "" {
		return c.Get(ctx, page.EditOfID)
	}
	batch, err := c.List(ctx, ListOptions{SourcePageID: page.ID, Limit: 1})
	if err != nil {
		return nil, err
	}
	if len(batch.Pages) == 0 {
		return nil, errNeverPublished
	}
	// Linking another page's publication would publish this draft over it.
	if entry := batch.Pages[0]; entry.SourcePageID != page.ID {
		return nil, fmt.Errorf("the catalog answered the lookup of page %s's publication with %s (%s), which was published from another page; this stack's Grafana Assistant may be too old to find it, so pull the published page by its link instead", page.ID, entry.ID, entry.Title)
	}
	return &batch.Pages[0], nil
}

// maxHistoryBatches bounds how far back draftPublication looks for the
// version a draft started from.
const maxHistoryBatches = 5

// published downloads a published page's whole project. When the Assistant
// won't, because it predates the download or the caller can't create pages,
// the page's text source stands in, as a reader sees it: without the SDK, the
// stylesheets, binary files and what does not fit one read. The stack keeps
// them for a draft, so pushing still works.
func (c *Client) published(ctx context.Context, ref string) (*PublishedSource, error) {
	published, err := c.PublishedSource(ctx, ref)
	if !errors.Is(err, errNoDownload) {
		return published, err
	}
	content, err := c.Content(ctx, ref, ContentOptions{Source: true})
	if err != nil {
		return nil, err
	}
	files := make(map[string][]byte, len(content.Files))
	for name, text := range content.Files {
		files[name] = []byte(text)
	}
	return &PublishedSource{Page: content.Page, Source: Source{Version: 1, Files: files}, OmittedFiles: content.OmittedFiles, textOnly: true}, nil
}

// writePublished writes a published page's project into dir.
func (c *Client) writePublished(dir string, published *PublishedSource) (*LocalPage, error) {
	link, err := WriteProject(dir, Link{
		Grafana: c.host, Title: published.Page.Title,
		Publication: &Publication{ID: published.Page.ID, Version: published.Page.Version},
		Runtime:     sourceRuntime("", &published.Source),
	}, &published.Source)
	if err != nil {
		return nil, err
	}
	local := c.local(dir, link)
	local.Omitted, local.TextOnly = published.OmittedFiles, published.textOnly
	return local, nil
}

// Stack returns the directory's page on this client's stack: the page
// itself, or its copy there. Until a push copies the page to this stack,
// there is nothing to snapshot or publish here.
func (c *Client) Stack(root *Link) (*Link, error) {
	if link := root.on(c.host); link != nil {
		return link, nil
	}
	return nil, fmt.Errorf("this directory's page is on %s and has no copy on %s yet; push with this context to copy it here", root.Grafana, c.host)
}

// Draft returns the directory's draft on this client's stack: the page's
// own draft, or its copy there. A pulled page gets a draft at its first push,
// and another stack gets a copy at the first push with its context.
func (c *Client) Draft(root *Link) (*Link, error) {
	link, err := c.Stack(root)
	if err != nil {
		return nil, err
	}
	if link.ChatID == "" || link.PageID == "" {
		return nil, fmt.Errorf("this directory has no draft on %s yet; push it with this context first, which builds one", c.host)
	}
	return link, nil
}

// PageNotes returns the presenter notes of the directory's page on this
// client's stack: its draft's, or for a page pulled but not pushed yet, its
// published page's, which are the same notes.
func (c *Client) PageNotes(ctx context.Context, root *Link) (map[string]string, error) {
	link, err := c.Stack(root)
	if err != nil {
		return nil, err
	}
	if link.ChatID != "" && link.PageID != "" {
		return c.SpeakerNotes(ctx, link.ChatID, link.PageID)
	}
	if link.Publication == nil {
		return nil, fmt.Errorf("this directory's page on %s has no draft or publication to read notes from", c.host)
	}
	content, err := c.Content(ctx, link.Publication.ID, ContentOptions{SpeakerNotes: true})
	if err != nil {
		return nil, err
	}
	if content.SpeakerNotes == nil {
		return map[string]string{}, nil
	}
	return content.SpeakerNotes, nil
}

// Refresh downloads the directory's page into it again, for changes made in
// Grafana: the draft's current version, or for a page pulled but not pushed
// yet, its published version. It refuses while dir has unpushed changes
// unless force is set.
func (c *Client) Refresh(ctx context.Context, dir string, link *Link, force bool) (*LocalPage, error) {
	if link.on(c.host) != link {
		return nil, fmt.Errorf("this directory follows its page on %s, not on %s; pull with a context for %s, then push with this one to update the copy here. If that stack's URL changed, set \"grafana\" in %s to it", link.Grafana, c.host, link.Grafana, LinkFile)
	}
	if !force {
		diff, err := Changes(dir, link)
		if err != nil {
			return nil, err
		}
		if !diff.Empty() {
			return nil, fmt.Errorf("%s has %d unpushed change(s); push them first, or pass --force to discard them", dir, len(diff.Changed)+len(diff.Deleted))
		}
	}
	if !link.HasDraft() {
		published, err := c.published(ctx, link.Publication.ID)
		if err != nil {
			return nil, err
		}
		return c.writePublished(dir, published)
	}
	pages, err := c.Pages(ctx, link.ChatID)
	if err != nil {
		return nil, err
	}
	for _, page := range pages {
		if page.ID == link.PageID {
			page.ChatID = link.ChatID
			return c.mirror(ctx, dir, page, link.Publication)
		}
	}
	return nil, fmt.Errorf("the conversation no longer has page %s (%s)", link.PageID, link.Title)
}

func (c *Client) mirror(ctx context.Context, dir string, page Page, publication *Publication) (*LocalPage, error) {
	if page.ReleaseID == "" {
		return nil, fmt.Errorf("page %s has no working version to download yet", page.Title)
	}
	source, omitted, err := c.Source(ctx, page.ChatID, page.ID, page.ReleaseID)
	if err != nil {
		return nil, err
	}
	link, err := WriteProject(dir, Link{
		Grafana: c.host, ChatID: page.ChatID, PageID: page.ID, Project: page.ProjectPath,
		Title: page.Title, ReleaseID: page.ReleaseID, Publication: publication, Runtime: sourceRuntime(page.Runtime, source),
	}, source)
	if err != nil {
		return nil, err
	}
	local := c.local(dir, link)
	local.Omitted = omitted
	return local, nil
}

func (c *Client) local(dir string, link *Link) *LocalPage {
	local := &LocalPage{
		ChatID: link.ChatID, PageID: link.PageID, Title: link.Title, ReleaseID: link.ReleaseID,
		Dir: dir, Files: len(link.Files), Publication: link.Publication,
	}
	if link.Publication != nil {
		local.PublishedURL = c.PageURL(link.Publication.ID)
		local.URL = local.PublishedURL
	}
	if link.HasDraft() {
		local.URL = c.DraftURL(link.ChatID, link.PageID)
	}
	return local
}

// startDraft makes the draft a pulled directory pushes into: a copy of its
// published page in a new conversation, as Edit does in Grafana. It refuses
// when the page was published again since the pull, so the push cannot
// overwrite that version with changes made to an older one. When the copy
// fails, it archives the new conversation.
func (c *Client) startDraft(ctx context.Context, link *Link) error {
	current, err := c.Get(ctx, link.Publication.ID)
	if err != nil {
		return err
	}
	if current.Version != link.Publication.Version {
		return fmt.Errorf("page %s is at version %d, and this directory was pulled at version %d; pull it into a new directory, reapply your changes and push", current.Title, current.Version, link.Publication.Version)
	}
	chatID, err := c.CreateChat(ctx, current.Title)
	if err != nil {
		return err
	}
	page, err := c.Edit(ctx, current.ID, chatID)
	if err != nil {
		return c.archiveFailed(ctx, chatID, err)
	}
	link.ChatID, link.PageID, link.Project, link.ReleaseID = chatID, page.ID, page.ProjectPath, page.ReleaseID
	return nil
}

// Push writes dir's changes into the draft's sandbox, which builds the page,
// and makes a build that compiles the draft's version. Files go in as few
// operations as fit, because the sandbox builds after each one. A failed
// build keeps the previous version and reports its errors; the files stay
// written, so the next push sends only the fix.
func (c *Client) Push(ctx context.Context, dir string, root *Link) (*PushResult, error) {
	save := func() error { return WriteLink(dir, root) }
	link, madeCopy := root.on(c.host), false
	if link == nil {
		var err error
		if root.Runtime == RuntimeHTML {
			link, err = c.startHTMLCopy(ctx, dir, root)
		} else {
			link, err = c.startCopy(ctx, dir, root)
		}
		if err != nil {
			return nil, err
		}
		if err := save(); err != nil {
			return nil, err
		}
		madeCopy = true
	}
	diff, err := pushChanges(dir, link)
	if err != nil {
		return nil, err
	}
	if err := checkManifest(diff); err != nil {
		return nil, err
	}
	out := &PushResult{Status: StatusUnchanged, URL: c.DraftURL(link.ChatID, link.PageID), ReleaseID: link.ReleaseID, Written: []string{}, Deleted: []string{}, Ignored: diff.Ignored, DraftCreated: madeCopy, Copied: madeCopy}
	if diff.Empty() {
		if madeCopy && link.Runtime == RuntimeHTML {
			// The copy was saved from the directory's files.
			out.Status = StatusBuilt
			return out, save()
		}
		if link.PendingCandidate == "" {
			c.pointAtPublishedPage(out, link)
			return out, nil
		}
		// An earlier push built a version but stopped before making it the
		// draft's version: finish that.
		if err := c.finishPending(ctx, link); err != nil {
			return nil, errors.Join(err, save())
		}
		out.Status, out.ReleaseID = StatusBuilt, link.ReleaseID
		return out, save()
	}
	if !link.HasDraft() {
		if err := c.startDraft(ctx, link); err != nil {
			return nil, err
		}
		if err := save(); err != nil {
			return nil, err
		}
		out.URL, out.DraftCreated = c.DraftURL(link.ChatID, link.PageID), true
	}
	if link.Runtime == RuntimeHTML {
		return c.pushHTML(ctx, dir, root, link, diff, out)
	}
	last, err := c.writeAll(ctx, dir, root, link, diff.Changed, out)
	if err != nil {
		return nil, errors.Join(err, save())
	}
	if len(diff.Deleted) > 0 {
		result, err := c.DeleteFiles(ctx, link.ChatID, link.Project, diff.Deleted)
		if err != nil {
			return nil, errors.Join(err, save())
		}
		if result.ExitCode != 0 {
			return nil, errors.Join(fmt.Errorf("delete files: %s", strings.TrimSpace(result.Output)), save())
		}
		for _, name := range diff.Deleted {
			delete(link.Files, name)
		}
		out.Deleted = diff.Deleted
		last = result
	}
	page, project := findPage(last, link)
	switch {
	case project != nil && project.Status == StatusFailed:
		out.Status, out.Errors = StatusFailed, project.Error
	case page != nil && page.Error != "" && page.CandidateID == "":
		out.Status, out.Errors = StatusFailed, page.Error
	case page != nil && page.CandidateID != "" && page.CandidateID != page.ReleaseID:
		// Record the build first: if accepting it fails, the next push
		// finishes it, though no file has changed by then.
		link.PendingCandidate = page.CandidateID
		accepted, err := c.Accept(ctx, link.ChatID, link.PageID, page.CandidateID)
		if err != nil {
			return nil, errors.Join(err, save())
		}
		// A build of the pushed files resolves what a merge left.
		link.ReleaseID, link.PendingCandidate, link.MergePending = accepted.ReleaseID, "", false
		out.Status = StatusBuilt
	default:
		out.Status = StatusSaved
	}
	out.ReleaseID = link.ReleaseID
	return out, save()
}

// writeAll writes changes in the groups writeGroups makes, adding each
// written file to out, and returns the last operation's result. A group an
// Assistant without multi-file writes refuses goes again one file at a time.
func (c *Client) writeAll(ctx context.Context, dir string, root, link *Link, changes []Change, out *PushResult) (*WorkspaceResult, error) {
	var last *WorkspaceResult
	for _, group := range writeGroups(link.Project, changes) {
		result, err := c.writeGroup(ctx, dir, root, link, group, out)
		if errors.Is(err, errOneFilePerWrite) {
			// Nothing was written: write this group again one file at a time.
			for _, change := range group {
				if result, err = c.writeGroup(ctx, dir, root, link, []Change{change}, out); err != nil {
					break
				}
			}
		}
		if err != nil {
			return nil, err
		}
		last = result
	}
	return last, nil
}

// writeGroup writes one group of changes and adds them to out once written.
func (c *Client) writeGroup(ctx context.Context, dir string, root, link *Link, group []Change, out *PushResult) (*WorkspaceResult, error) {
	result, err := c.writeChanges(ctx, dir, root, link, group)
	if err != nil {
		return nil, err
	}
	if result.ExitCode != 0 {
		return nil, fmt.Errorf("%s: %s", writeName(group), strings.TrimSpace(result.Output))
	}
	for _, change := range group {
		out.Written = append(out.Written, change.Path)
	}
	// Each build notes only the CSS its write changed.
	if _, project := findPage(result, link); project != nil {
		out.DesignNotes = append(out.DesignNotes, project.DesignNotes...)
	}
	return result, nil
}

// writeChanges prepares files for the draft and persists the write intent
// before uploading: even a new file may be left partially written. An empty
// digest makes the next push rewrite it, or delete it if removed locally.
// One text change is written as WriteFile writes it, in chunks when it is
// large; several, or images, are written whole in one operation. A written file's digest is
// recorded once the operation runs.
func (c *Client) writeChanges(ctx context.Context, dir string, root, link *Link, changes []Change) (*WorkspaceResult, error) {
	contents := make([][]byte, len(changes))
	for i, change := range changes {
		contents[i] = change.Content
		if change.Path == "page.json" {
			var err error
			if contents[i], err = ownManifest(change.Content, link.PageID); err != nil {
				return nil, err
			}
		}
		link.Files[change.Path] = ""
	}
	if err := WriteLink(dir, root); err != nil {
		return nil, err
	}
	var result *WorkspaceResult
	var err error
	if len(changes) == 1 && !isImage(changes[0].Path) {
		result, err = c.WriteFile(ctx, link.ChatID, link.Project, changes[0].Path, contents[0])
	} else {
		files := make([]WriteRequest, len(changes))
		for i, change := range changes {
			files[i] = WriteRequest{Path: change.Path, Content: contents[i]}
		}
		result, err = c.WriteFiles(ctx, link.ChatID, link.Project, files)
		if errors.Is(err, errImagesUnsupported) {
			return nil, fmt.Errorf("%s cannot be pushed: %w", writeName(changes), err)
		}
	}
	if err != nil || result.ExitCode != 0 {
		return result, err
	}
	for _, change := range changes {
		link.Files[change.Path] = digest(change.Content)
	}
	return result, nil
}

// writeName names a write operation of changes in errors.
func writeName(changes []Change) string {
	names := make([]string, 0, min(len(changes), 3))
	for _, change := range changes[:min(len(changes), 3)] {
		names = append(names, change.Path)
	}
	if len(changes) > 3 {
		return fmt.Sprintf("write %s and %d more files", strings.Join(names, ", "), len(changes)-3)
	}
	return "write " + strings.Join(names, ", ")
}

// finishPending makes the build an earlier push recorded the draft's
// version. It reads the draft first: the build may have become its version
// meanwhile, or been replaced by a newer one.
func (c *Client) finishPending(ctx context.Context, link *Link) error {
	pages, err := c.Pages(ctx, link.ChatID)
	if err != nil {
		return err
	}
	pending := link.PendingCandidate
	for _, page := range pages {
		if page.ID != link.PageID {
			continue
		}
		switch pending {
		case page.ReleaseID:
			link.ReleaseID, link.PendingCandidate = pending, ""
			return nil
		case page.CandidateID:
			accepted, err := c.Accept(ctx, link.ChatID, link.PageID, pending)
			if err != nil {
				return err
			}
			link.ReleaseID, link.PendingCandidate = accepted.ReleaseID, ""
			return nil
		}
		link.PendingCandidate = ""
		return errors.New("the version an earlier push built was replaced by a newer build of the draft; pull the draft with gcx pages drafts pull --dir, or change a file and push again")
	}
	return fmt.Errorf("the conversation no longer has page %s (%s)", link.PageID, link.Title)
}

// Snapshot captures the draft's latest build on the server and returns the
// image's bytes and file extension.
func (c *Client) Snapshot(ctx context.Context, root *Link, opts ScreenshotOptions) (*Screenshot, []byte, string, error) {
	link, err := c.Stack(root)
	if err != nil {
		return nil, nil, "", err
	}
	if !link.HasDraft() {
		return nil, nil, "", errNoDraft
	}
	shot, err := c.Screenshot(ctx, link.ChatID, link.PageID, opts)
	if err != nil {
		return nil, nil, "", err
	}
	data, ext, err := decodeImage(shot.Image)
	if err != nil {
		return nil, nil, "", err
	}
	return shot, data, ext, nil
}

// PublishDraft publishes the draft's version: as the next version of its
// publication when it has one, with that publication's details unless meta
// overrides them, or else as a new page with meta. When the publication was
// published again since the draft started, it first merges that version into
// the draft and dir (see mergeNewer).
func (c *Client) PublishDraft(ctx context.Context, dir string, root *Link, meta Metadata, sharing *Sharing) (*Entry, error) {
	link, err := c.Stack(root)
	if err != nil {
		return nil, err
	}
	if !link.HasDraft() {
		return nil, errNoDraft
	}
	if link.PendingCandidate != "" {
		return nil, fmt.Errorf("the last push built a version that is not the draft's version yet; run gcx pages drafts push --dir %s to finish it, then publish", dir)
	}
	if link.MergePending {
		return nil, fmt.Errorf("%w: the newer version merged into this draft left conflict markers or a build that failed; resolve them in %s, push, and publish again", ErrMergeConflicts, dir)
	}
	req := PublishRequest{PageID: link.PageID, ReleaseID: link.ReleaseID, Metadata: meta, Sharing: sharing}
	if link.Publication != nil {
		current, err := c.Get(ctx, link.Publication.ID)
		if err != nil {
			return nil, err
		}
		if current.Version != link.Publication.Version {
			// Someone published since the draft started: publishing it as it is
			// would discard their version, so it takes their changes first.
			if err := c.mergeNewer(ctx, dir, root, link, current); err != nil {
				return nil, err
			}
			req.ReleaseID = link.ReleaseID
		}
		req.ID, req.Version = current.ID, current.Version
		req.Metadata = mergeMetadata(*current, meta)
	}
	entry, err := c.Publish(ctx, req)
	if err != nil {
		return nil, err
	}
	link.Publication = &Publication{ID: entry.ID, Version: entry.Version}
	return entry, WriteLink(dir, root)
}

// mergeMetadata keeps a publication's details where meta leaves them empty.
func mergeMetadata(current Entry, meta Metadata) Metadata {
	merged := Metadata{
		Title: current.Title, Description: current.Description, Category: current.Category,
		Tags: current.Tags, FolderUID: current.FolderUID, Unlisted: current.Unlisted,
	}
	if meta.Title != "" {
		merged.Title = meta.Title
	}
	if meta.Description != "" {
		merged.Description = meta.Description
	}
	if meta.Category != "" {
		merged.Category = meta.Category
	}
	if meta.Tags != nil {
		merged.Tags = meta.Tags
	}
	return merged
}

func findPage(result *WorkspaceResult, link *Link) (*Page, *Project) {
	if result == nil {
		return nil, nil
	}
	var page *Page
	for i := range result.Pages {
		if result.Pages[i].ID == link.PageID {
			page = &result.Pages[i]
		}
	}
	var project *Project
	for i := range result.Projects {
		p := &result.Projects[i]
		if p.UID == link.PageID || strings.TrimSuffix(strings.TrimPrefix(p.Directory, "/workspace/pages/"), "/") == link.Project {
			project = p
		}
	}
	return page, project
}

func decodeImage(dataURL string) ([]byte, string, error) {
	meta, payload, ok := strings.Cut(dataURL, ",")
	if !ok || !strings.HasPrefix(meta, "data:image/") || !strings.HasSuffix(meta, ";base64") {
		return nil, "", errors.New("the capture is not an image data URL")
	}
	ext := "png"
	if strings.HasPrefix(meta, "data:image/jpeg") {
		ext = "jpg"
	}
	data, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return nil, "", fmt.Errorf("decode the capture: %w", err)
	}
	return data, ext, nil
}

// Slug is a project folder name for title.
func Slug(title string) string {
	s := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if len(s) > 48 {
		s = strings.TrimRight(s[:48], "-")
	}
	if s == "" {
		return "page"
	}
	return s
}

// checkEmpty accepts a missing or empty directory.
func checkEmpty(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("%s is not empty; use a new or empty directory", dir)
	}
	return nil
}
