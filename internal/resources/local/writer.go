package local

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/logs"
	"github.com/grafana/gcx/internal/resources"
	"github.com/grafana/grafana-app-sdk/logging"
)

type FileNamer func(resource *resources.Resource) (string, error)

// GroupResourcesByKind organizes resources by their full GVK, writing resources
// in a folder named after their plural resource name, version, and group.
// This matches the resource selector syntax used by `resources get`.
//
// Directory format: `{plural}.{version}.{group}/{name}.{extension}`
// Example: `dashboards.v1alpha1.dashboard.grafana.app/my-dash.yaml`
//
// The plurals map provides GVK → plural name mappings from the discovery registry.
// If a GVK is not found in the map, falls back to lowercase kind + "s".
func GroupResourcesByKind(extension string, plurals map[string]string) FileNamer {
	return func(resource *resources.Resource) (string, error) {
		if resource.Name() == "" {
			return "", errors.New("resource has no name")
		}

		return filepath.Join(kindDir(resource, plurals), resource.Name()+"."+extension), nil
	}
}

func kindDir(resource *resources.Resource, plurals map[string]string) string {
	gvk := resource.GroupVersionKind()
	plural := plurals[gvk.String()]
	if plural == "" {
		// Fallback: lowercase kind + "s" (matches K8s convention for most resources).
		plural = strings.ToLower(gvk.Kind) + "s"
	}
	return plural + "." + gvk.Version + "." + gvk.Group
}

// PluralsFromFilters builds a GVK→plural mapping from resource filters.
// Used by GroupResourcesByKind to produce directory names that match selector syntax.
func PluralsFromFilters(filters resources.Filters) map[string]string {
	m := make(map[string]string, len(filters))
	for _, f := range filters {
		gvk := f.Descriptor.GroupVersionKind()
		m[gvk.String()] = f.Descriptor.Plural
	}
	return m
}

type FSWriter struct {
	// Path on the filesystem where resources should be written.
	Path string
	// Namer is a function mapping a resource to a path on the filesystem
	// (relative to Directory).
	// The naming strategy used here directly controls the file hierarchy created
	// by FSWriter.
	// Note: the path should contain an extension.
	Namer FileNamer

	// OnWritten, when set, is invoked after each resource file is written
	// successfully with the path (relative to Path, as the user sees it)
	// and the resource. Used by callers that report a receipt of written
	// files. Write is sequential, so the callback needs no locking.
	OnWritten func(path string, resource *resources.Resource)

	// OnWriteError, when set, is invoked for each resource whose file write
	// failed when StopOnError is false (with StopOnError the first error is
	// returned instead). Without it, skipped writes are only logged — a
	// receipt built solely from OnWritten would silently overstate success.
	OnWriteError func(resource *resources.Resource, err error)
	// Encoder to use when encoding resources.
	Encoder format.Encoder
	// Whether to stop writing resources upon encountering an error.
	StopOnError bool
}

func (writer *FSWriter) Write(ctx context.Context, resources *resources.Resources) error {
	if resources.Len() == 0 {
		return nil
	}

	logger := logging.FromContext(ctx).With(slog.String("path", writer.Path))
	logger.Debug("Writing resources", slog.Int("resources", resources.Len()))

	// Create the directory if it doesn't exist
	if err := ensureDirectoryExists(writer.Path); err != nil {
		return err
	}
	rootAbs, err := filepath.Abs(writer.Path)
	if err != nil {
		return fmt.Errorf("could not resolve writer root path: %w", err)
	}
	root, err := os.OpenRoot(rootAbs)
	if err != nil {
		return fmt.Errorf("could not open writer root: %w", err)
	}
	defer root.Close()

	for _, resource := range resources.AsList() {
		if err := writer.writeSingle(root, rootAbs, resource); err != nil {
			if writer.StopOnError {
				return err
			}

			if writer.OnWriteError != nil {
				writer.OnWriteError(resource, err)
			}
			logger.Warn("could not write resource: skipping", slog.String("kind", resource.Kind()), logs.Err(err))
		}
	}

	return nil
}

func (writer *FSWriter) writeSingle(root *os.Root, rootAbs string, resource *resources.Resource) error {
	filename, err := writer.Namer(resource)
	if err != nil {
		return fmt.Errorf("could not generate resource path: %w", err)
	}

	// Reject absolute filenames — filepath.Join would silently discard the
	// root prefix on Unix, but we must also guard against hostile names.
	if filepath.IsAbs(filename) {
		return fmt.Errorf("resource filename must be relative, got %q", filename)
	}

	targetAbs, err := filepath.Abs(filepath.Join(rootAbs, filename))
	if err != nil {
		return fmt.Errorf("could not resolve target path: %w", err)
	}
	rel, err := filepath.Rel(rootAbs, targetAbs)
	if err != nil || strings.HasPrefix(rel, "..") || rel == ".." {
		return fmt.Errorf("resource path %q escapes writer root", filename)
	}

	if err := root.MkdirAll(filepath.Dir(rel), 0755); err != nil {
		return fmt.Errorf("could not ensure resource directory exists: %w", err)
	}

	obj := resource.ToUnstructured()
	// MarshalJSON() methods for [unstructured.UnstructuredList] and
	// [unstructured.Unstructured] types are defined on pointer receivers,
	// so we need to make sure we dereference `resource` before formatting it.
	if err := replaceFile(root, rel, func(w io.Writer) error { return writer.Encoder.Encode(w, &obj) }); err != nil {
		return fmt.Errorf("could not write resource: %w", err)
	}

	if writer.OnWritten != nil {
		writer.OnWritten(filepath.Join(writer.Path, rel), resource)
	}

	return nil
}

// ReplaceFile writes the file at path with encode, replacing it rather than
// writing through a hard link. A symlink at path is followed, since the caller
// chose the path and expects its target to change.
func ReplaceFile(path string, encode func(io.Writer) error) error {
	target := path
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		target = resolved
	}
	root, err := os.OpenRoot(filepath.Dir(target))
	if err != nil {
		return fmt.Errorf("could not write %s: %w", path, err)
	}
	defer root.Close()
	if err := replaceFile(root, filepath.Base(target), encode); err != nil {
		return fmt.Errorf("could not write %s: %w", path, err)
	}
	return nil
}

// replaceFile writes to a temporary file and renames it into place:
// truncating the target would write through an existing link, and a failed
// encode would leave a truncated file behind.
func replaceFile(root *os.Root, rel string, encode func(io.Writer) error) error {
	// Stat follows a link that stays in root, so its target's mode is kept.
	existing, statErr := root.Stat(rel)
	replacingFile := statErr == nil && existing.Mode().IsRegular()
	// Renaming would replace a read-only file that truncating refused to
	// touch, and that Windows still refuses to rename over.
	if replacingFile && existing.Mode().Perm()&0200 == 0 {
		return fmt.Errorf("%q is read-only: %w", rel, fs.ErrPermission)
	}
	tmp, tmpName, err := createTemp(root, rel)
	if err != nil {
		return err
	}
	err = encode(tmp)
	// Keep the mode of a file being replaced, as truncating it in place did.
	if err == nil && replacingFile {
		err = tmp.Chmod(existing.Mode().Perm())
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = root.Rename(tmpName, rel)
	}
	if err != nil {
		_ = root.Remove(tmpName)
		return err
	}
	return nil
}

const (
	tempPrefix = ".gcx-"
	tempSuffix = ".tmp"
)

// IsTempFile reports whether path is a temporary file this package writes
// before renaming it into place.
func IsTempFile(path string) bool {
	name := filepath.Base(path)
	return strings.HasPrefix(name, tempPrefix) && strings.HasSuffix(name, tempSuffix)
}

// createTemp creates an exclusive temporary file next to rel inside root.
func createTemp(root *os.Root, rel string) (*os.File, string, error) {
	dir := filepath.Dir(rel)
	for range 10 {
		suffix := make([]byte, 8)
		if _, err := rand.Read(suffix); err != nil {
			return nil, "", err
		}
		// Fixed length, so a name the target can hold always fits.
		name := filepath.Join(dir, tempPrefix+hex.EncodeToString(suffix)+tempSuffix)
		file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if !errors.Is(err, fs.ErrExist) {
			return file, name, err
		}
	}
	return nil, "", errors.New("could not pick a temporary file name")
}

func ensureDirectoryExists(directory string) error {
	info, err := os.Stat(directory)
	if os.IsNotExist(err) {
		return os.MkdirAll(directory, 0755)
	}

	if err != nil {
		return err
	}

	if !info.IsDir() {
		return &fs.PathError{
			Op:   "mkdir",
			Path: directory,
			Err:  os.ErrInvalid,
		}
	}

	return nil
}
