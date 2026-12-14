package local_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
	for _, directory := range []bool{false, true} {
		t.Run(fmt.Sprintf("directory=%v", directory), func(t *testing.T) {
			root := t.TempDir()
			outside := t.TempDir()
			target := filepath.Join(outside, "res.yaml")
			require.NoError(t, os.WriteFile(target, []byte("original"), 0600))
			name := "res.yaml"
			if directory {
				require.NoError(t, os.Symlink(outside, filepath.Join(root, "link")))
				name = filepath.Join("link", name)
			} else {
				require.NoError(t, os.Symlink(target, filepath.Join(root, name)))
			}
			writer := local.FSWriter{Path: root, Encoder: format.NewYAMLCodec(), StopOnError: true, Namer: func(*resources.Resource) (string, error) { return name, nil }}
			require.Error(t, writer.Write(t.Context(), singleResource()))
			got, err := os.ReadFile(target)
			require.NoError(t, err)
			require.Equal(t, "original", string(got))
		})
	}
}
