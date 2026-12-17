package pages

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// LinkFile records which draft page a local project directory mirrors and
// what it last synced, so push writes only what changed.
const LinkFile = ".gcx-page.json"

const (
	filePerm = 0o600
	dirPerm  = 0o750
)

// savedRoots are the project paths the sandbox saves with a page; nothing
// else survives a restart. Keep in sync with grafana-assistant-app's
// sandbox/pages/export.mjs.
var savedRoots = []string{"page.json", "package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml", "tsconfig.json", "pages.bindings.json", "pages.design.json", "pages.packages-lock.yaml", "AGENTS.md", "src", "packages", "public", "assets", ".agents/skills"} //nolint:gochecknoglobals // Mirrors the server's fixed list.

// errNotLinked reports a directory without LinkFile.
var errNotLinked = errors.New("not a page project directory")

// Link is the content of LinkFile. A directory made by create, or pushed
// once, names its draft: ChatID, PageID and Project. A directory pulled from
// the catalog names only its Publication until its first push makes a draft.
type Link struct {
	// Grafana is the stack the page lives on.
	Grafana   string `json:"grafana"`
	ChatID    string `json:"chatId,omitempty"`
	PageID    string `json:"pageId,omitempty"`
	Project   string `json:"project,omitempty"`
	Title     string `json:"title"`
	ReleaseID string `json:"releaseId,omitempty"`
	// PendingCandidate is a build a push made but could not yet make the
	// draft's version; the next push finishes it.
	PendingCandidate string `json:"pendingCandidate,omitempty"`
	// MergePending marks a draft a merge of the page's newer version left
	// with conflict markers or a build that failed: publishing waits until a
	// push builds the draft again.
	MergePending bool `json:"mergePending,omitempty"`
	// Files maps each synced path to the SHA-256 of what was synced.
	// An empty digest records a write that may be incomplete on the server.
	Files map[string]string `json:"files"`
	// Publication is the published page this directory updates, once there
	// is one: the page pulled, or the page publish made.
	Publication *Publication `json:"publication,omitempty"`
	// Runtime is RuntimeHTML for an HTML Page, whose pushes save without a
	// build; empty for a React page, which the stack's sandbox builds.
	Runtime string `json:"runtime,omitempty"`
	// Copies are the directory's page on other stacks, by Grafana URL. The
	// first push with another stack's context makes a draft there, and later
	// pushes keep it in step with the directory.
	Copies map[string]*Link `json:"copies,omitempty"`

	// isCopy marks a Link from Copies. A copy keeps its own stack's SDK and
	// agent guidance, so its files leave them out.
	isCopy bool
}

// on returns the directory's page on the stack at host: the page itself, or
// its copy there, which is nil when the directory has none yet.
func (l *Link) on(host string) *Link {
	if l.Grafana == "" || sameHost(l.Grafana, host) {
		return l
	}
	for stack, link := range l.Copies {
		if sameHost(stack, host) {
			link.isCopy = true
			return link
		}
	}
	return nil
}

func sameHost(a, b string) bool {
	return strings.EqualFold(strings.TrimSuffix(a, "/"), strings.TrimSuffix(b, "/"))
}

// copied reports whether a copy on another stack takes a saved path from the
// directory: everything but the SDK under packages/ and the agent guidance,
// which the copy keeps from its own stack.
func copied(name string) bool {
	return name != "AGENTS.md" && !strings.HasPrefix(name, "packages/") && !strings.HasPrefix(name, ".agents/")
}

// stylePackID is the form of a style pack's id.
var stylePackID = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// IsStylePackID reports whether id has a style pack's form, such as keynote or
// grafana-native. Whether the stack has the pack is the Assistant's to say.
func IsStylePackID(id string) bool { return stylePackID.MatchString(id) }

// customStylePack is the directory, such as packages/pages-sdk/styles/arena/,
// of the style pack pages.design.json declares when the page made it itself:
// the SDK's styles/index.json, which lists the packs the template ships,
// doesn't name it. No other stack has that pack, so a copy takes it with the
// page. It is "" for a built-in pack, no declaration, or an unreadable one.
func customStylePack(root *os.Root) string {
	var design struct {
		Style string `json:"style"`
	}
	data, err := root.ReadFile(designFile)
	if err != nil || json.Unmarshal(data, &design) != nil || !stylePackID.MatchString(design.Style) {
		return ""
	}
	const styles = "packages/pages-sdk/styles/"
	var shipped []struct {
		ID string `json:"id"`
	}
	data, err = root.ReadFile(styles + "index.json")
	if err != nil || json.Unmarshal(data, &shipped) != nil {
		return ""
	}
	for _, pack := range shipped {
		if pack.ID == design.Style {
			return ""
		}
	}
	if info, err := root.Stat(styles + design.Style); err != nil || !info.IsDir() {
		return ""
	}
	return styles + design.Style + "/"
}

// savedPath reports whether a path relative to the directory is saved with
// its page, by the page's kind.
func (l *Link) savedPath(rel string) bool {
	if l.Runtime == RuntimeHTML {
		return htmlSavedPath(rel)
	}
	return SavedPath(rel)
}

// HasDraft reports whether the directory has a draft on the stack yet.
func (l *Link) HasDraft() bool { return l.ChatID != "" && l.PageID != "" && l.Project != "" }

// identity is what a directory mirrors: its draft, or the published page it
// was pulled from.
func (l *Link) identity() string {
	if l.PageID != "" {
		return "draft:" + l.PageID
	}
	if l.Publication != nil {
		return "page:" + l.Publication.ID
	}
	return ""
}

// Publication names a published page and the version a directory was based
// on.
type Publication struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
}

// Change is a local file that differs from what was last synced.
type Change struct {
	Path    string
	Content []byte
}

// Diff is how a project directory differs from what was last synced.
type Diff struct {
	// Changed are the saved files that are new or changed, in the order to
	// write them.
	Changed []Change
	// Deleted are the synced files that are gone.
	Deleted []string
	// Ignored are local files outside the paths a page saves.
	Ignored []string
}

// Empty reports whether nothing needs to be synced.
func (d Diff) Empty() bool { return len(d.Changed)+len(d.Deleted) == 0 }

// SavedPath reports whether a path relative to a project is saved with the
// page: under a saved root, with no dot-prefixed, node_modules or dist part.
func SavedPath(rel string) bool {
	if checkPath(rel) != nil {
		return false
	}
	for _, root := range savedRoots {
		rest, ok := strings.CutPrefix(rel, root)
		if !ok || (rest != "" && rest[0] != '/') {
			continue
		}
		for part := range strings.SplitSeq(strings.TrimPrefix(rest, "/"), "/") {
			if strings.HasPrefix(part, ".") || part == "node_modules" || part == "dist" {
				return false
			}
		}
		return true
	}
	return false
}

// ReadLink reads a project directory's LinkFile.
func ReadLink(dir string) (*Link, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	link, err := readLink(root)
	if errors.Is(err, errNotLinked) {
		return nil, fmt.Errorf("%s has no %s; start a page with gcx pages drafts create --dir %s, or pull one with gcx pages drafts pull PAGE --dir %s", dir, LinkFile, dir, dir)
	}
	return link, err
}

func readLink(root *os.Root) (*Link, error) {
	data, err := root.ReadFile(LinkFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errNotLinked
	}
	if err != nil {
		return nil, err
	}
	var link Link
	if err := json.Unmarshal(data, &link); err != nil {
		return nil, fmt.Errorf("read %s: %w", LinkFile, err)
	}
	if !link.HasDraft() && (link.Publication == nil || link.Publication.ID == "") {
		return nil, fmt.Errorf("%s names neither a draft nor a published page", LinkFile)
	}
	// A hand-edited link may leave out what was synced; push then sends
	// every file.
	if link.Files == nil {
		link.Files = map[string]string{}
	}
	return &link, nil
}

// WriteLink saves link in dir.
func WriteLink(dir string, link *Link) error {
	data, err := json.MarshalIndent(link, "", "  ")
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return root.WriteFile(LinkFile, append(data, '\n'), filePerm)
}

// WriteProject writes a page's source into dir and returns the link with
// the files it wrote. dir must be missing, empty, or a project of the same
// draft page; files that project synced and the source no longer has are
// removed.
func WriteProject(dir string, link Link, source *Source) (*Link, error) {
	names := make([]string, 0, len(source.Files))
	for name := range source.Files {
		if err := checkPath(name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	slices.Sort(names)

	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	previous, err := checkTarget(root, dir, &link)
	if errors.Is(err, errNotLinked) {
		previous = &Link{}
	} else if err != nil {
		return nil, err
	}
	// Downloading the page again leaves its copies on other stacks linked.
	if link.Copies == nil {
		link.Copies = previous.Copies
	}

	link.Files = make(map[string]string, len(names))
	for _, name := range names {
		if parent := path.Dir(name); parent != "." {
			if err := root.MkdirAll(parent, dirPerm); err != nil {
				return nil, err
			}
		}
		if err := root.WriteFile(name, source.Files[name], filePerm); err != nil {
			return nil, err
		}
		link.Files[name] = digest(source.Files[name])
	}
	for name := range previous.Files {
		if _, kept := link.Files[name]; kept || checkPath(name) != nil {
			continue
		}
		if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	data, err := json.MarshalIndent(link, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := root.WriteFile(LinkFile, append(data, '\n'), filePerm); err != nil {
		return nil, err
	}
	return &link, nil
}

// Changes compares dir with what link last synced. For a copy on another
// stack, it leaves out the SDK and the agent guidance, but not a style pack
// the page made itself.
func Changes(dir string, link *Link) (Diff, error) {
	var diff Diff
	root, err := os.OpenRoot(dir)
	if err != nil {
		return diff, err
	}
	defer root.Close()
	// A copy takes a custom style pack with the page; see customStylePack.
	pack := ""
	if link.isCopy {
		pack = customStylePack(root)
	}
	present := map[string]bool{}
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name == "." {
			return nil
		}
		if d.IsDir() {
			if d.Name() == "node_modules" || d.Name() == "dist" || d.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		if name == LinkFile {
			return nil
		}
		if !link.savedPath(name) {
			diff.Ignored = append(diff.Ignored, name)
			return nil
		}
		// The Assistant writes an HTML Page's page.json; a push never sends it.
		if link.Runtime == RuntimeHTML && name == htmlManifest {
			present[name] = true
			return nil
		}
		if link.isCopy && !copied(name) && (pack == "" || !strings.HasPrefix(name, pack)) {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file; pages save regular files only", name)
		}
		present[name] = true
		data, err := root.ReadFile(name)
		if err != nil {
			return err
		}
		if link.Files[name] == digest(data) {
			return nil
		}
		switch {
		case isImage(name):
			if len(data) > maxImageBytes {
				return fmt.Errorf("%s cannot be pushed: gcx writes images of at most %d KiB. Shrink it", name, maxImageBytes>>10)
			}
		case !utf8.Valid(data) || slices.Contains(data, 0):
			return fmt.Errorf("%s cannot be pushed: gcx writes UTF-8 text files without NUL bytes, and PNG, JPEG, GIF, WebP and AVIF images. Use an SVG or one of those formats", name)
		}
		diff.Changed = append(diff.Changed, Change{Path: name, Content: data})
		return nil
	})
	if err != nil {
		return Diff{}, err
	}
	for name := range link.Files {
		if !present[name] {
			diff.Deleted = append(diff.Deleted, name)
		}
	}
	slices.Sort(diff.Deleted)
	slices.SortStableFunc(diff.Changed, func(a, b Change) int { return writeRank(a.Path) - writeRank(b.Path) })
	return diff, nil
}

// writeRank orders writes so that every build sees the files the next one
// imports: data and assets first, then modules, then the style declaration,
// which can name a pack under packages/, then the entry points.
func writeRank(name string) int {
	switch name {
	case designFile:
		return 3
	case "src/App.tsx":
		return 4
	case "src/main.tsx":
		return 5
	}
	if strings.HasPrefix(name, "src/") || strings.HasPrefix(name, "packages/") {
		return 2
	}
	return 1
}

// checkTarget accepts a directory that mirrors the same draft or published
// page as want, whose link it returns, and a missing or empty one, for which
// it returns errNotLinked.
func checkTarget(root *os.Root, dir string, want *Link) (*Link, error) {
	link, err := readLink(root)
	if err == nil {
		if link.identity() != want.identity() {
			return nil, fmt.Errorf("%s holds another page (%s); use a new directory", dir, link.Title)
		}
		return link, nil
	}
	if !errors.Is(err, errNotLinked) {
		return nil, err
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, err
	}
	if len(entries) > 0 {
		return nil, fmt.Errorf("%s is not empty; use a new or empty directory", dir)
	}
	return nil, errNotLinked
}

// checkPath rejects a source path that could leave the project directory.
func checkPath(name string) error {
	if name == "" || path.IsAbs(name) || strings.Contains(name, `\`) || path.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../") || name == LinkFile {
		return fmt.Errorf("unsafe page source path %q", name)
	}
	return nil
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
