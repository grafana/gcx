package pages_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/assistant/pages"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPushLargeFiles(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content string
		chunked bool
	}{
		{name: "empty"},
		{name: "small", content: "export {};\n"},
		{name: "above old limit", content: strings.Repeat("x", 121<<10)},
		{name: "operation boundary", content: strings.Repeat("x", 128<<10), chunked: true},
		{name: "minified", content: strings.Repeat("x", 2<<20), chunked: true},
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
			previousDigest := link.Files["src/App.tsx"]
			content := strings.Repeat("x", 512<<10)
			write(t, dir, "src/App.tsx", content)
			f.failFileEdit, f.editExitCode = 2, exitCode

			_, err = client.Push(context.Background(), dir, link)
			require.ErrorContains(t, err, "write src/App.tsx: edit failed")
			assert.Equal(t, previousDigest, mustLink(t, dir).Files["src/App.tsx"])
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
