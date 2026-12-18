package local_test

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/resources"
	"github.com/grafana/gcx/internal/resources/local"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestFSWriter_Write(t *testing.T) {
	req := require.New(t)
	outputDir := filepath.Join(t.TempDir(), "output")

	writer := local.FSWriter{
		Path:    outputDir,
		Encoder: format.NewYAMLCodec(),
		Namer: func(resource *resources.Resource) (string, error) {
			return resource.Name() + ".yaml", nil
		},
	}

	err := writer.Write(t.Context(), testResources())
	req.NoError(err)

	req.FileExists(filepath.Join(outputDir, "folder-uid.yaml"))
	req.FileExists(filepath.Join(outputDir, "sa-uid.yaml"))
}

func TestFSWriter_Write_continueOnError(t *testing.T) {
	req := require.New(t)
	outputDir := filepath.Join(t.TempDir(), "output")

	writer := local.FSWriter{
		Path:        outputDir,
		Encoder:     format.NewYAMLCodec(),
		StopOnError: false,
		Namer: func(resource *resources.Resource) (string, error) {
			if resource.Kind() == "Folder" {
				return "", errors.New("woops, folders are causing some trouble :(")
			}
			return resource.Name() + ".yaml", nil
		},
	}

	err := writer.Write(t.Context(), testResources())
	req.NoError(err)

	req.NoFileExists(filepath.Join(outputDir, "folder-uid.yaml"), "not created because of an error somewhere")
	req.FileExists(filepath.Join(outputDir, "sa-uid.yaml"), "continued on error and got created")
}

func TestFSWriter_Write_groupedByKind(t *testing.T) {
	req := require.New(t)
	outputDir := filepath.Join(t.TempDir(), "output")

	writer := local.FSWriter{
		Path:    outputDir,
		Encoder: format.NewJSONCodec(),
		Namer:   local.GroupResourcesByKind("json", nil),
	}

	err := writer.Write(t.Context(), testResources())
	req.NoError(err)

	req.FileExists(filepath.Join(outputDir, "folders.v0alpha1.folder.grafana.app", "folder-uid.json"))
	req.FileExists(filepath.Join(outputDir, "serviceaccounts.v0alpha1.iam.grafana.app", "sa-uid.json"))
}

func TestFSWriter_Write_doesNothingWithNoResources(t *testing.T) {
	req := require.New(t)
	outputDir := filepath.Join(t.TempDir(), "output")
	input, err := resources.NewResourcesFromUnstructured(unstructured.UnstructuredList{
		Items: []unstructured.Unstructured{},
	})
	req.NoError(err)

	writer := local.FSWriter{
		Path:    outputDir,
		Encoder: format.NewYAMLCodec(),
		Namer: func(resource *resources.Resource) (string, error) {
			return resource.Name() + ".yaml", nil
		},
	}

	err = writer.Write(t.Context(), input)
	req.NoError(err)

	req.NoDirExists(outputDir)
}

func TestFSWriter_PathContainment_TraversalRejected(t *testing.T) {
	outputDir := t.TempDir()

	writer := local.FSWriter{
		Path:        outputDir,
		Encoder:     format.NewYAMLCodec(),
		StopOnError: true,
		Namer: func(_ *resources.Resource) (string, error) {
			return "../etc/passwd", nil
		},
	}

	err := writer.Write(t.Context(), singleResource())
	require.Error(t, err, "path traversal should be rejected")
}

func TestFSWriter_PathContainment_AbsoluteFilenameRejected(t *testing.T) {
	outputDir := t.TempDir()
	absFilename := filepath.Join(t.TempDir(), "outside.yaml")

	writer := local.FSWriter{
		Path:        outputDir,
		Encoder:     format.NewYAMLCodec(),
		StopOnError: true,
		Namer: func(_ *resources.Resource) (string, error) {
			return absFilename, nil
		},
	}

	err := writer.Write(t.Context(), singleResource())
	require.Error(t, err, "absolute filename should be rejected")
}

func TestFSWriter_PathContainment_NestedPathAllowed(t *testing.T) {
	outputDir := t.TempDir()

	writer := local.FSWriter{
		Path:    outputDir,
		Encoder: format.NewYAMLCodec(),
		Namer: func(_ *resources.Resource) (string, error) {
			return "subdir/foo.yaml", nil
		},
	}

	err := writer.Write(t.Context(), singleResource())
	require.NoError(t, err, "nested path inside root should succeed")
	require.FileExists(t, filepath.Join(outputDir, "subdir", "foo.yaml"))
}

func TestFSWriter_PathContainment_SymlinkedRootAllowed(t *testing.T) {
	realDir := t.TempDir()
	symlinkDir := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(realDir, symlinkDir))

	writer := local.FSWriter{
		Path:    symlinkDir,
		Encoder: format.NewYAMLCodec(),
		Namer: func(_ *resources.Resource) (string, error) {
			return "res.yaml", nil
		},
	}

	err := writer.Write(t.Context(), singleResource())
	require.NoError(t, err, "symlinked root resolving inside bounds should succeed")
}

func singleResource() *resources.Resources {
	res, err := resources.NewResourcesFromUnstructured(unstructured.UnstructuredList{
		Items: []unstructured.Unstructured{
			{
				Object: map[string]any{
					"apiVersion": "folder.grafana.app/v0alpha1",
					"kind":       "Folder",
					"metadata": map[string]any{
						"name":      "test-resource",
						"namespace": "default",
					},
					"spec": map[string]any{"title": "Test"},
				},
			},
		},
	})
	if err != nil {
		panic(err)
	}
	return res
}

func testResources() *resources.Resources {
	res, err := resources.NewResourcesFromUnstructured(unstructured.UnstructuredList{
		Items: []unstructured.Unstructured{
			{
				Object: map[string]any{
					"apiVersion": "folder.grafana.app/v0alpha1",
					"kind":       "Folder",
					"metadata": map[string]any{
						"name":      "folder-uid",
						"namespace": "default",
					},
					"spec": map[string]any{
						"title": "Test folder",
					},
				},
			},
			{
				Object: map[string]any{
					"apiVersion": "iam.grafana.app/v0alpha1",
					"kind":       "ServiceAccount",
					"metadata": map[string]any{
						"name":      "sa-uid",
						"namespace": "default",
					},
					"spec": map[string]any{
						"title": "editor",
					},
				},
			},
		},
	})

	if err != nil {
		panic(err)
	}

	return res
}

func TestFSWriter_PathContainment_SymlinkEscapeRejected(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "link")))
	writer := local.FSWriter{Path: root, Encoder: format.NewYAMLCodec(), StopOnError: true, Namer: namedAs(filepath.Join("link", "res.yaml"))}
	require.Error(t, writer.Write(t.Context(), singleResource()))
	_, err := os.Stat(filepath.Join(outside, "res.yaml"))
	require.ErrorIs(t, err, os.ErrNotExist)
}

// Absolute links are refused even when they point inside the root.
func TestFSWriter_PathContainment_AbsoluteInRootSymlinkRejected(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, "real"), 0755))
	require.NoError(t, os.Symlink(filepath.Join(root, "real"), filepath.Join(root, "link")))
	writer := local.FSWriter{Path: root, Encoder: format.NewYAMLCodec(), StopOnError: true, Namer: namedAs(filepath.Join("link", "res.yaml"))}
	require.Error(t, writer.Write(t.Context(), singleResource()))
}

func TestFSWriter_PathContainment_RelativeInRootSymlinkAllowed(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, "real"), 0755))
	require.NoError(t, os.Symlink("real", filepath.Join(root, "link")))
	writer := local.FSWriter{Path: root, Encoder: format.NewYAMLCodec(), StopOnError: true, Namer: namedAs(filepath.Join("link", "res.yaml"))}
	require.NoError(t, writer.Write(t.Context(), singleResource()))
	_, err := os.Stat(filepath.Join(root, "real", "res.yaml"))
	require.NoError(t, err)
}

// Existing links at the target path are replaced, never written through.
func TestFSWriter_ReplacesLinksAtTarget(t *testing.T) {
	for _, hard := range []bool{false, true} {
		t.Run(fmt.Sprintf("hard=%v", hard), func(t *testing.T) {
			root := t.TempDir()
			outside := filepath.Join(t.TempDir(), "res.yaml")
			require.NoError(t, os.WriteFile(outside, []byte("original"), 0600))
			link := filepath.Join(root, "res.yaml")
			if hard {
				require.NoError(t, os.Link(outside, link))
			} else {
				require.NoError(t, os.Symlink(outside, link))
			}
			writer := local.FSWriter{Path: root, Encoder: format.NewYAMLCodec(), StopOnError: true, Namer: namedAs("res.yaml")}
			require.NoError(t, writer.Write(t.Context(), singleResource()))
			got, err := os.ReadFile(outside)
			require.NoError(t, err)
			require.Equal(t, "original", string(got))
			info, err := os.Lstat(link)
			require.NoError(t, err)
			require.True(t, info.Mode().IsRegular())
		})
	}
}

func TestFSWriter_FailedEncodeKeepsExistingFile(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "res.yaml")
	require.NoError(t, os.WriteFile(target, []byte("original"), 0600))
	writer := local.FSWriter{Path: root, Encoder: failingEncoder{}, StopOnError: true, Namer: namedAs("res.yaml")}
	require.Error(t, writer.Write(t.Context(), singleResource()))
	got, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "original", string(got))
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	require.Len(t, entries, 1, "temporary file left behind")
}

func TestFSWriter_KeepsExistingFileMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no Unix permission bits")
	}
	root := t.TempDir()
	target := filepath.Join(root, "res.yaml")
	require.NoError(t, os.WriteFile(target, []byte("original"), 0600))
	writer := local.FSWriter{Path: root, Encoder: format.NewYAMLCodec(), StopOnError: true, Namer: namedAs("res.yaml")}
	require.NoError(t, writer.Write(t.Context(), singleResource()))
	info, err := os.Stat(target)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
}

func TestFSWriter_RefusesReadOnlyTarget(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "res.yaml")
	require.NoError(t, os.WriteFile(target, []byte("original"), 0600))
	require.NoError(t, os.Chmod(target, 0400))
	t.Cleanup(func() { _ = os.Chmod(target, 0600) })
	writer := local.FSWriter{Path: root, Encoder: format.NewYAMLCodec(), StopOnError: true, Namer: namedAs("res.yaml")}
	require.ErrorIs(t, writer.Write(t.Context(), singleResource()), fs.ErrPermission)
	got, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "original", string(got))
}

// A link inside the root is replaced with a file carrying its target's mode.
func TestFSWriter_InRootSymlinkKeepsTargetMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no Unix permission bits")
	}
	for _, mode := range []os.FileMode{0600, 0400} {
		t.Run(mode.String(), func(t *testing.T) {
			root := t.TempDir()
			target := filepath.Join(root, "target.yaml")
			require.NoError(t, os.WriteFile(target, []byte("original"), 0600))
			require.NoError(t, os.Chmod(target, mode))
			t.Cleanup(func() { _ = os.Chmod(target, 0600) })
			link := filepath.Join(root, "res.yaml")
			require.NoError(t, os.Symlink("target.yaml", link))
			writer := local.FSWriter{Path: root, Encoder: format.NewYAMLCodec(), StopOnError: true, Namer: namedAs("res.yaml")}
			err := writer.Write(t.Context(), singleResource())
			if mode == 0400 {
				require.ErrorIs(t, err, fs.ErrPermission)
				return
			}
			require.NoError(t, err)
			info, err := os.Lstat(link)
			require.NoError(t, err)
			require.True(t, info.Mode().IsRegular())
			require.Equal(t, mode, info.Mode().Perm())
		})
	}
}

func TestReplaceFile_ReplacesHardLink(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "dash.json")
	require.NoError(t, os.WriteFile(outside, []byte("original"), 0600))
	path := filepath.Join(dir, "dash.json")
	require.NoError(t, os.Link(outside, path))
	require.NoError(t, local.ReplaceFile(path, func(w io.Writer) error {
		_, err := io.WriteString(w, "saved")
		return err
	}))
	got, err := os.ReadFile(outside)
	require.NoError(t, err)
	require.Equal(t, "original", string(got))
	got, err = os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "saved", string(got))
}

func TestReplaceFile_FollowsSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no Unix permission bits")
	}
	target := filepath.Join(t.TempDir(), "dash.json")
	require.NoError(t, os.WriteFile(target, []byte("original"), 0600))
	link := filepath.Join(t.TempDir(), "dash.json")
	require.NoError(t, os.Symlink(target, link))
	require.NoError(t, local.ReplaceFile(link, func(w io.Writer) error {
		_, err := io.WriteString(w, "saved")
		return err
	}))
	info, err := os.Lstat(link)
	require.NoError(t, err)
	require.Equal(t, os.ModeSymlink, info.Mode().Type())
	got, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "saved", string(got))
	info, err = os.Stat(target)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
}

func TestReplaceFile_ErrorNamesPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dash.json")
	err := local.ReplaceFile(path, func(io.Writer) error { return errors.New("encode failed") })
	require.ErrorContains(t, err, path)
}

func TestFSWriter_LongNames(t *testing.T) {
	root := t.TempDir()
	name := strings.Repeat("a", 240) + ".yaml"
	writer := local.FSWriter{Path: root, Encoder: format.NewYAMLCodec(), StopOnError: true, Namer: namedAs(name)}
	require.NoError(t, writer.Write(t.Context(), singleResource()))
	_, err := os.Stat(filepath.Join(root, name))
	require.NoError(t, err)
}

func namedAs(name string) local.FileNamer {
	return func(*resources.Resource) (string, error) { return name, nil }
}

type failingEncoder struct{}

func (failingEncoder) Encode(w io.Writer, _ any) error {
	_, _ = w.Write([]byte("partial"))
	return errors.New("encode failed")
}
