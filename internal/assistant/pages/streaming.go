package pages

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// readyFile names the modules of a streaming Page that are complete, by the
// SHA-256 of their content. The page shows a module only once this names its
// current content, so the Assistant can stream a page while it writes it.
const readyFile = "src/pages.ready.json"

// streamingModule matches the paths the Assistant's streaming build loads as
// modules, as tools/pagebuild's browserPath does.
var streamingModule = regexp.MustCompile(`^src/(?:[\w.-]+/)*[\w.-]+\.(?:js|jsx|ts|tsx)$`)

func readyModule(name string) bool {
	return streamingModule.MatchString(name) && !strings.Contains(name, "/.") && !strings.Contains(name, "/node_modules/") &&
		!strings.Contains(name, "/dist/") && !strings.HasPrefix(name, "src/pages-compiled/")
}

// isStreaming reports whether dir's page.json names the streaming runtime.
func isStreaming(dir string) bool {
	data, err := os.ReadFile(filepath.Join(dir, "page.json"))
	if err != nil {
		return false
	}
	var manifest struct {
		Spec struct {
			Runtime string `json:"runtime"`
		} `json:"spec"`
	}
	return json.Unmarshal(data, &manifest) == nil && manifest.Spec.Runtime == "streaming"
}

// markReady marks each module diff writes as complete in dir's streaming
// manifest, and drops the modules it deletes, since a pushed file is the
// whole module. Without it a streaming Page keeps showing a module's earlier
// version, or never shows a new one. It reports whether it changed the
// manifest.
func markReady(dir string, diff Diff) (bool, error) {
	name := filepath.Join(dir, filepath.FromSlash(readyFile))
	manifest := struct {
		Version int               `json:"version"`
		Files   map[string]string `json:"files"`
	}{Version: 1}
	changed := false
	data, err := os.ReadFile(name)
	switch {
	case err == nil:
		if json.Unmarshal(data, &manifest) != nil {
			// Unreadable, as after a hand edit: every module here is
			// complete, so mark them all again.
			files, err := localModules(dir)
			if err != nil {
				return false, err
			}
			manifest.Version, manifest.Files, changed = 1, files, true
		}
	case !errors.Is(err, fs.ErrNotExist):
		return false, err
	}
	if manifest.Files == nil {
		manifest.Files = map[string]string{}
	}
	for _, change := range diff.Changed {
		if !readyModule(change.Path) {
			continue
		}
		if sum := digest(change.Content); manifest.Files[change.Path] != sum {
			manifest.Files[change.Path], changed = sum, true
		}
	}
	for _, path := range diff.Deleted {
		if _, ok := manifest.Files[path]; ok {
			delete(manifest.Files, path)
			changed = true
		}
	}
	if !changed {
		return false, nil
	}
	out, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return false, err
	}
	return true, os.WriteFile(name, append(out, '\n'), filePerm)
}

// localModules is the digest of each module under dir's src/.
func localModules(dir string) (map[string]string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	files := map[string]string{}
	err = fs.WalkDir(root.FS(), "src", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !readyModule(name) {
			return err
		}
		data, err := root.ReadFile(name)
		if err != nil {
			return err
		}
		files[name] = digest(data)
		return nil
	})
	return files, err
}

// pushChanges is what a push from dir sends: Changes, with a streaming Page's
// manifest marking the modules it writes.
func pushChanges(dir string, link *Link) (Diff, error) {
	diff, err := Changes(dir, link)
	if err != nil || !isStreaming(dir) {
		return diff, err
	}
	marked, err := markReady(dir, diff)
	if err != nil || !marked {
		return diff, err
	}
	return Changes(dir, link)
}
