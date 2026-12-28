package prometheus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"
	"github.com/grafana/gcx/internal/fileutil"
	"github.com/grafana/gcx/internal/xdg"
)

const searchCursorsFileName = "search-cursors.json"

// errNoStateHome is returned when the state directory is empty or relative.
// A relative path would make --next depend on the working directory.
var errNoStateHome = errors.New("the state directory is not known: set XDG_STATE_HOME to an absolute path, or set HOME")

func searchCursorsPath() (string, error) {
	stateHome := xdg.StateHome()
	if !filepath.IsAbs(stateHome) {
		return "", errNoStateHome
	}
	return filepath.Join(stateHome, "gcx", searchCursorsFileName), nil
}

// searchCursorKey identifies the search that --next continues. It holds no
// search terms or filters: --next continues the most recent search for the
// key. Server and OrgID are in the key because one context name can point to
// a different Grafana, for example through GRAFANA_SERVER or --config. Host
// is where the requests go: with OAuth it is the proxy endpoint, which
// GRAFANA_PROXY_ENDPOINT changes while Server stays the same.
type searchCursorKey struct {
	Context    string `json:"context"`
	Server     string `json:"server"`
	Host       string `json:"host"`
	OrgID      int64  `json:"org_id,omitempty"`
	Datasource string `json:"datasource"`
	Endpoint   string `json:"endpoint"`
	Label      string `json:"label,omitempty"`
}

// withoutUserinfo returns rawURL without its user name and password, because
// the key is saved to disk and a URL from GRAFANA_SERVER can hold a password.
// A URL that does not parse gives "", so that its userinfo is never saved.
func withoutUserinfo(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	if u.User == nil {
		return rawURL
	}
	u.User = nil
	return u.String()
}

type savedSearchCursor struct {
	searchCursorKey

	Cursor string `json:"cursor"`
	// Generation is new for each search that saves a cursor, and the pages of
	// --next keep it. The server can give a restarted search the same cursor,
	// so a page of --next compares the generation too: a page of the older
	// search must not move or delete the cursor of the restarted one.
	Generation string `json:"generation,omitempty"`
	// The include flags are saved because a cursor request cannot send them:
	// the server reads them from the cursor, but the table output needs them
	// to choose its columns.
	IncludeScore    bool `json:"include_score,omitempty"`
	IncludeMetadata bool `json:"include_metadata,omitempty"`
}

type searchCursorFile struct {
	Cursors []savedSearchCursor `json:"cursors"`
}

// corruptSearchCursorsError is a state file that does not parse. A write
// replaces such a file and reports that it did; --next reports the error.
type corruptSearchCursorsError struct {
	path string
	err  error
}

func (e *corruptSearchCursorsError) Error() string {
	return fmt.Sprintf("read search cursors from %s: %v; delete the file to reset --next", e.path, e.err)
}

func (e *corruptSearchCursorsError) Unwrap() error { return e.err }

// readSearchCursors reads the file unlocked: modifySearchCursors replaces it
// with a rename, so a read sees the complete old or new file. On Windows an
// open reader blocks the rename, so the rename waits for the reader to close.
func readSearchCursors() (searchCursorFile, error) {
	var file searchCursorFile
	path, err := searchCursorsPath()
	if err != nil {
		return file, fmt.Errorf("read search cursors: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return file, nil
		}
		return file, fmt.Errorf("read search cursors: %w", err)
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return searchCursorFile{}, &corruptSearchCursorsError{path: path, err: err}
	}
	return file, nil
}

// readSearchCursorsForWrite reads the file and reports whether it must be
// written even when modify changes nothing: a file that does not parse is
// replaced, so that it does not make every later search warn.
func readSearchCursorsForWrite() (searchCursorFile, bool, error) {
	file, err := readSearchCursors()
	if _, ok := errors.AsType[*corruptSearchCursorsError](err); ok {
		return searchCursorFile{}, true, nil
	}
	return file, false, err
}

func (f searchCursorFile) find(key searchCursorKey) (int, bool) {
	for i, c := range f.Cursors {
		if c.searchCursorKey == key {
			return i, true
		}
	}
	return -1, false
}

// holds reports whether the entry at i has the cursor and generation of want.
func (f searchCursorFile) holds(i int, want *savedSearchCursor) bool {
	return f.Cursors[i].Cursor == want.Cursor && f.Cursors[i].Generation == want.Generation
}

func loadSearchCursor(key searchCursorKey) (savedSearchCursor, bool, error) {
	file, err := readSearchCursors()
	if err != nil {
		return savedSearchCursor{}, false, err
	}
	i, ok := file.find(key)
	// An entry with an empty cursor would make --next send a new search
	// without its terms and filters, so it counts as no saved cursor.
	if !ok || file.Cursors[i].Cursor == "" {
		return savedSearchCursor{}, false, nil
	}
	return file.Cursors[i], true, nil
}

// errSearchCursorChanged is returned by saveSearchCursor when the saved
// cursor is no longer the one that the page continued.
var errSearchCursorChanged = errors.New("another search in this context, datasource and command changed the saved cursor after this page was requested")

// saveSearchCursor saves entry under key. A non-nil ifSaved saves it only
// when the saved cursor and generation are those of ifSaved, and else returns
// errSearchCursorChanged: a page that took long must not replace the cursor
// of a newer search or page. The bool reports that the file did not parse
// and was replaced, which loses the cursors of other keys.
func saveSearchCursor(ctx context.Context, key searchCursorKey, entry savedSearchCursor, ifSaved *savedSearchCursor) (bool, error) {
	entry.searchCursorKey = key
	var changed bool
	replaced, err := modifySearchCursors(ctx, func(f *searchCursorFile) bool {
		i, found := f.find(key)
		changed = ifSaved != nil && (!found || !f.holds(i, ifSaved))
		switch {
		case changed, found && f.Cursors[i] == entry:
			return false
		case found:
			f.Cursors[i] = entry
		default:
			f.Cursors = append(f.Cursors, entry)
		}
		return true
	})
	if err == nil && changed {
		err = errSearchCursorChanged
	}
	return replaced, err
}

// deleteSearchCursor deletes the cursor saved under key. A non-nil ifSaved
// deletes it only when the saved cursor and generation are those of ifSaved.
// The bool is as for saveSearchCursor.
func deleteSearchCursor(ctx context.Context, key searchCursorKey, ifSaved *savedSearchCursor) (bool, error) {
	return modifySearchCursors(ctx, func(f *searchCursorFile) bool {
		i, found := f.find(key)
		if !found || (ifSaved != nil && !f.holds(i, ifSaved)) {
			return false
		}
		f.Cursors = append(f.Cursors[:i], f.Cursors[i+1:]...)
		return true
	})
}

// modifySearchCursors applies modify to the file and writes the result when
// modify reports a change. It writes nothing otherwise, so a search with no
// cursor to save does not create the file. The bool reports that the file
// did not parse and was replaced.
func modifySearchCursors(ctx context.Context, modify func(*searchCursorFile) bool) (bool, error) {
	path, err := searchCursorsPath()
	if err != nil {
		// Without a state directory no cursor is saved, so only a save fails.
		if !modify(&searchCursorFile{}) {
			return false, nil
		}
		return false, fmt.Errorf("save search cursors: %w", err)
	}
	lockPath := path + ".lock"
	// A write creates the lock file before it takes the lock, and renames
	// the cursors file only while it holds the lock. So when the cursors file
	// is missing, and then the lock file is missing too, no write has started
	// and no cursor is saved. With the lock file checked first, a write could
	// take the lock between the two checks. Every other decision is made
	// under the lock: a decision made before it can miss a write that holds
	// the lock and has not yet renamed its file.
	if isMissing(path) && isMissing(lockPath) && !modify(&searchCursorFile{}) {
		return false, nil
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, fmt.Errorf("create search cursors dir: %w", err)
	}

	lock := flock.New(lockPath)
	lockCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if ok, err := lock.TryLockContext(lockCtx, 50*time.Millisecond); err != nil || !ok {
		if err != nil {
			return false, fmt.Errorf("lock search cursors %s: %w", lockPath, err)
		}
		return false, fmt.Errorf("lock search cursors %s: timed out", lockPath)
	}
	defer func() { _ = lock.Unlock() }()

	// Read under the lock, so a concurrent writer's entries for other keys
	// are kept.
	file, rewrite, err := readSearchCursorsForWrite()
	if err != nil {
		return false, err
	}
	if !modify(&file) && !rewrite {
		return false, nil
	}

	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return false, fmt.Errorf("encode search cursors: %w", err)
	}

	// os.CreateTemp creates the file with 0o600 permissions: a cursor holds
	// the search parameters, label matchers included.
	tmp, err := os.CreateTemp(dir, searchCursorsFileName+"-*.tmp")
	if err != nil {
		return false, fmt.Errorf("create search cursors temp: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		return false, fmt.Errorf("write search cursors: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return false, fmt.Errorf("close search cursors temp: %w", err)
	}
	if err := fileutil.RenameWithRetry(tmpName, path); err != nil {
		return false, fmt.Errorf("rename search cursors: %w", err)
	}
	return rewrite, nil
}

// statSearchState is a test seam: a test takes the lock between the checks
// of modifySearchCursors.
//
//nolint:gochecknoglobals // narrow filesystem test seam.
var statSearchState = os.Stat

func isMissing(path string) bool {
	_, err := statSearchState(path)
	return errors.Is(err, os.ErrNotExist)
}
