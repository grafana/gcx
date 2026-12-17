package pages_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/assistant/pages"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPushLargeFiles(t *testing.T) {
	for _, tc := range []struct {
		name          string
		content       string
		chunked       bool
		maxOperations int
	}{
		{name: "empty"},
		{name: "small", content: "export {};\n"},
		{name: "above old limit", content: strings.Repeat("x", 121<<10)},
		{name: "operation boundary", content: strings.Repeat("x", 128<<10), chunked: true},
		{name: "minified", content: strings.Repeat("x", 2<<20), chunked: true, maxOperations: 17},
		{name: "unicode", content: "x" + strings.Repeat("😀é", 50<<10), chunked: true},
		{name: "JSON escapes below old limit", content: strings.Repeat("\"\\\n\t<>&\u2028\u0001", 8<<10), chunked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, client := newFake(t)
			dir := filepath.Join(t.TempDir(), "page")
			_, err := client.Create(context.Background(), dir, "Checkout health", "")
			require.NoError(t, err)
			write(t, dir, "src/atlas3d.js", tc.content)

			result, err := client.Push(context.Background(), dir, mustLink(t, dir))
			require.NoError(t, err)
			assert.Equal(t, pages.StatusBuilt, result.Status)
			assert.Equal(t, []string{"src/atlas3d.js"}, result.Written)
			assert.Equal(t, tc.content, string(f.files["/workspace/pages/"+project+"/src/atlas3d.js"]))
			assert.Equal(t, tc.chunked, f.fileEdits > 0)
			if tc.maxOperations > 0 {
				assert.LessOrEqual(t, len(f.writes)+f.fileEdits, tc.maxOperations, "fill the operation budget to avoid unnecessary rebuilds")
			}
			assert.Len(t, f.accepted, 2, "only the completed file's build is accepted after the starter")
			requests := len(f.requests)
			again, err := client.Push(context.Background(), dir, mustLink(t, dir))
			require.NoError(t, err)
			assert.Equal(t, pages.StatusUnchanged, again.Status)
			assert.Len(t, f.requests, requests, "the completed file is synced")
		})
	}
}

func TestPushRestartsAnInterruptedLargeFile(t *testing.T) {
	for _, exitCode := range []int{0, 1} {
		t.Run(map[int]string{0: "error", 1: "exit code"}[exitCode], func(t *testing.T) {
			f, client := newFake(t)
			dir := filepath.Join(t.TempDir(), "page")
			_, err := client.Create(context.Background(), dir, "Checkout health", "")
			require.NoError(t, err)
			link := mustLink(t, dir)
			content := strings.Repeat("x", 512<<10)
			write(t, dir, "src/App.tsx", content)
			f.failFileEdit, f.editExitCode = 2, exitCode

			_, err = client.Push(context.Background(), dir, link)
			require.ErrorContains(t, err, "write src/App.tsx: edit failed")
			assert.Empty(t, mustLink(t, dir).Files["src/App.tsx"], "the incomplete file must be rewritten even if reverted locally")
			assert.Len(t, f.accepted, 1, "no partial upload is accepted")
			assert.Equal(t, link.ReleaseID, f.release)

			result, err := client.Push(context.Background(), dir, mustLink(t, dir))
			require.NoError(t, err)
			assert.Equal(t, pages.StatusBuilt, result.Status)
			assert.Equal(t, []string{"src/App.tsx", "src/App.tsx"}, f.writes, "retry starts by replacing the partial file")
			assert.Equal(t, content, string(f.files["/workspace/pages/"+project+"/src/App.tsx"]))
			assert.Len(t, f.accepted, 2)
		})
	}
}

func TestPushReconcilesFilesAfterAnInterruptedUpload(t *testing.T) {
	for _, action := range []string{"retry", "delete", "rename", "revert existing"} {
		t.Run(action, func(t *testing.T) {
			f, client := newFake(t)
			dir := filepath.Join(t.TempDir(), "page")
			_, err := client.Create(context.Background(), dir, "Checkout health", "")
			require.NoError(t, err)
			name := "src/large.js"
			if action == "revert existing" {
				name = "src/App.tsx"
			}
			remote := "/workspace/pages/" + project + "/"
			original := string(f.files[remote+name])
			content := strings.Repeat("x", 512<<10)
			write(t, dir, name, content)
			f.failFileEdit = 2

			_, err = client.Push(context.Background(), dir, mustLink(t, dir))
			require.ErrorContains(t, err, "edit failed")
			link := mustLink(t, dir)
			require.Contains(t, link.Files, name, "track new files even when their first upload fails")
			assert.Empty(t, link.Files[name])
			assert.Contains(t, string(f.files[remote+name]), "gcx-upload-")
			assert.Len(t, f.accepted, 1)

			wantName, wantContent := name, content
			switch action {
			case "delete":
				require.NoError(t, os.Remove(filepath.Join(dir, name)))
			case "rename":
				wantName = "src/renamed.js"
				require.NoError(t, os.Rename(filepath.Join(dir, name), filepath.Join(dir, wantName)))
			case "revert existing":
				wantContent = original
				write(t, dir, name, original)
			}
			result, err := client.Push(context.Background(), dir, mustLink(t, dir))
			require.NoError(t, err)
			assert.Equal(t, pages.StatusBuilt, result.Status)
			if action == "delete" || action == "rename" {
				assert.Equal(t, []string{name}, result.Deleted)
				assert.NotContains(t, f.files, remote+name)
				assert.NotContains(t, mustLink(t, dir).Files, name)
			}
			if action != "delete" {
				assert.Equal(t, []string{wantName}, result.Written)
				assert.Equal(t, wantContent, string(f.files[remote+wantName]))
			}
			assert.Len(t, f.accepted, 2, "accept only the reconciled project")
		})
	}
}

func TestPushImages(t *testing.T) {
	f, client := newFake(t)
	dir := filepath.Join(t.TempDir(), "page")
	_, err := client.Create(context.Background(), dir, "Checkout health", "")
	require.NoError(t, err)
	photo := append([]byte{0x89, 'P', 'N', 'G', 0}, bytes.Repeat([]byte{0xff}, 1<<20)...)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "src/assets"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "src/assets/photo.png"), photo, 0o600))
	write(t, dir, "src/App.tsx", "import photo from './assets/photo.png';\n")

	result, err := client.Push(context.Background(), dir, mustLink(t, dir))
	require.NoError(t, err)
	assert.Equal(t, pages.StatusBuilt, result.Status)
	assert.Equal(t, photo, f.files["/workspace/pages/"+project+"/src/assets/photo.png"])
	assert.Zero(t, f.fileEdits, "an image is written whole, in one operation")
	assert.Equal(t, []string{"src/assets/photo.png"}, f.operations[len(f.operations)-2], "images go first, so the code importing them builds once")
	assert.Equal(t, []string{"src/App.tsx"}, f.operations[len(f.operations)-1])

	t.Run("an Assistant without base64 files", func(t *testing.T) {
		f, client := newFake(t)
		f.noImages = true
		dir := filepath.Join(t.TempDir(), "page")
		_, err := client.Create(context.Background(), dir, "Checkout health", "")
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "src/logo.png"), []byte{0x89, 'P', 'N', 'G', 0}, 0o600))

		_, err = client.Push(context.Background(), dir, mustLink(t, dir))
		require.ErrorContains(t, err, "src/logo.png cannot be pushed: this stack's Grafana Assistant can't take image files yet")
		assert.Zero(t, f.refusedWrites, "text files still go several to an operation")
	})
}
