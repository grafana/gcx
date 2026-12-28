package pages

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
)

// MergedFile is one file a merge changed in the draft, or decided between the
// draft's version and the newer one, with the content it wrote.
type MergedFile struct {
	Path      string `json:"path"`
	Outcome   string `json:"outcome"`
	Conflicts int    `json:"conflicts,omitempty"`
	Content   string `json:"content,omitempty"`
	Encoding  string `json:"encoding,omitempty"`
}

// MergeResult is what merging a publication's newest version into a draft did.
type MergeResult struct {
	// Status is up_to_date, merged or conflicts.
	Status  string       `json:"status"`
	Files   []MergedFile `json:"files"`
	Rebuilt bool         `json:"rebuilt"`
	Version uint64       `json:"version"`
	Page    Page         `json:"page"`
}

// ErrMergeConflicts reports a merge that left lines both sides changed
// between conflict markers in the directory, to resolve before publishing.
var ErrMergeConflicts = errors.New("you and the newer version changed the same lines")

// errNoMerge reports an Assistant that predates merging a newer version.
var errNoMerge = errors.New("the Assistant cannot merge a newer version into a draft")

// MergeLatest merges the newest version of publication into the draft page,
// in conversation chatID, and returns the files it wrote.
func (c *Client) MergeLatest(ctx context.Context, publication, chatID, pageID string) (*MergeResult, error) {
	var out MergeResult
	body := map[string]any{"chatId": chatID, "pageId": pageID, "includeFiles": true}
	err := c.do(ctx, http.MethodPost, catalogPath+"/"+url.PathEscape(publication)+"/merge-latest", body, &out, "merge the newer version")
	if routeMissing(err) {
		return nil, fmt.Errorf("%w (%w)", errNoMerge, err)
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// mergeNewer brings the changes of current, the publication's version
// published since the draft started, into the draft and into dir, so
// publishing keeps both. It refuses while dir has unpushed changes, which the
// merged files would overwrite. Where both changed the same lines, dir's
// files hold both between conflict markers and it returns ErrMergeConflicts.
func (c *Client) mergeNewer(ctx context.Context, dir string, root, link *Link, current *Entry) error {
	stale := fmt.Errorf("page %s is at version %d, and this draft was pulled at version %d", current.Title, current.Version, link.Publication.Version)
	diff, err := Changes(dir, link)
	if err != nil {
		return err
	}
	if !diff.Empty() {
		return fmt.Errorf("%w; push your changes with gcx pages drafts push --dir %s, then publish again, which merges the newer version into them", stale, dir)
	}
	result, err := c.MergeLatest(ctx, link.Publication.ID, link.ChatID, link.PageID)
	if errors.Is(err, errNoMerge) {
		return fmt.Errorf("%w; this stack's Grafana Assistant can't merge the newer version, so pull it into a new directory, reapply your changes, push and publish", stale)
	}
	if err != nil {
		return err
	}
	if err := applyMerge(dir, link, result.Files); err != nil {
		// The stack holds the merge; the directory only part of it.
		link.MergePending = true
		return errors.Join(fmt.Errorf("write the merged files into %s: %w; the draft on the stack holds the merge, so download it with gcx pages drafts pull --dir %s --force", dir, err, dir), WriteLink(dir, root))
	}
	// The draft now starts from the newer version.
	link.Publication.Version = current.Version
	var conflicted []string
	for _, f := range result.Files {
		if f.Outcome == "conflict" {
			conflicted = append(conflicted, f.Path)
		}
	}
	if len(conflicted) > 0 {
		link.MergePending = true
		if err := WriteLink(dir, root); err != nil {
			return err
		}
		return fmt.Errorf("%w in %s; %s now hold both versions between <<<<<<< and >>>>>>> markers. Resolve them, push, and publish again", ErrMergeConflicts, strings.Join(conflicted, ", "), dir)
	}
	if result.Rebuilt {
		page := result.Page
		switch {
		case page.CandidateID != "":
			// Record the build first, as a push does: if accepting it fails,
			// the next push finishes it.
			link.PendingCandidate = page.CandidateID
			accepted, err := c.Accept(ctx, link.ChatID, link.PageID, page.CandidateID)
			if err != nil {
				return errors.Join(err, WriteLink(dir, root))
			}
			link.ReleaseID, link.PendingCandidate = accepted.ReleaseID, ""
		case page.Error != "":
			link.MergePending = true
			if err := WriteLink(dir, root); err != nil {
				return err
			}
			return fmt.Errorf("the newer version is merged into %s, but the merged draft doesn't build: %s. Fix it, push, and publish again", dir, page.Error)
		default:
			link.ReleaseID = page.ReleaseID
		}
	}
	return WriteLink(dir, root)
}

// applyMerge writes the files a merge changed into dir and records them as
// synced, so the next push sends only what changes after the merge.
func applyMerge(dir string, link *Link, files []MergedFile) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, f := range files {
		switch f.Outcome {
		case "kept_yours":
			continue
		case "removed":
			if err := root.Remove(f.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			delete(link.Files, f.Path)
			continue
		}
		data := []byte(f.Content)
		if f.Encoding == "base64" {
			if data, err = base64.StdEncoding.DecodeString(f.Content); err != nil {
				return fmt.Errorf("decode %s: %w", f.Path, err)
			}
		}
		if parent := path.Dir(f.Path); parent != "." {
			if err := root.MkdirAll(parent, dirPerm); err != nil {
				return err
			}
		}
		if err := root.WriteFile(f.Path, data, filePerm); err != nil {
			return err
		}
		link.Files[f.Path] = digest(data)
	}
	return nil
}
