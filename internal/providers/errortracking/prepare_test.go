package errortracking_test

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const browserJS = "\"use strict\";\nfunction pay(){throw Error('checkout')}\n//# sourceMappingURL=app.js.map\n"

func contents(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(b)
}

// Compare bytes, not JSON values: a rejected operation must not even reformat a map.
func requireFileBytes(t *testing.T, path, want string) {
	t.Helper()
	require.Equal(t, want, contents(t, path))
}

func prepare(t *testing.T, paths ...string) (string, error) {
	t.Helper()
	return runUpsert(t, io.Discard, append([]string{"sourcemaps", "prepare", "-o", "json"}, paths...)...)
}

func TestPrepareInputs(t *testing.T) {
	scratchEnv(t)
	const rawMap = " \n{\"version\":3,\"file\":\"app.mjs\",\"sources\":[\"web.ts\"],\"names\":[],\"mappings\":\"AAAA\",\"custom\":1.00 }\r\n"
	const js = "function f(){}\n//# sourceMappingURL=app.mjs.map\n"
	var ids [4]string
	for i, tc := range []struct{ bundle, sm string }{{js, rawMap}, {js, rawMap}, {js + "\n", rawMap}, {js, rawMap + " "}} {
		dir := t.TempDir()
		path := write(t, dir, "app.mjs", tc.bundle)
		sm := write(t, dir, "app.mjs.map", tc.sm)
		_, err := prepare(t, "--dry-run", path)
		require.NoError(t, err)
		require.Equal(t, tc.sm, contents(t, sm))
		require.Equal(t, tc.bundle, contents(t, path))
		out, err := prepare(t, sm, path, dir)
		require.NoError(t, err)
		var receipt struct {
			Files []struct {
				Path string `json:"path"`
			} `json:"files"`
			Summary struct {
				Succeeded int `json:"succeeded"`
			} `json:"summary"`
		}
		require.NoError(t, json.Unmarshal([]byte(out), &receipt))
		require.Len(t, receipt.Files, 2)
		require.Equal(t, 2, receipt.Summary.Succeeded)
		var m struct {
			ID string `json:"debug_id"`
		}
		require.NoError(t, json.Unmarshal([]byte(contents(t, sm)), &m))
		require.NotEmpty(t, m.ID)
		ids[i] = m.ID
		require.Equal(t, tc.sm, strings.Replace(contents(t, sm), `,"debug_id":"`+m.ID+`"`, "", 1))
		before, tail, _ := strings.Cut(tc.bundle, "//# sourceMappingURL=")
		require.True(t, strings.HasPrefix(contents(t, path), before))
		require.True(t, strings.HasSuffix(contents(t, path), "//# sourceMappingURL="+tail))
		if i > 1 {
			require.NotEqual(t, ids[0], m.ID)
		}
	}
	require.Equal(t, ids[0], ids[1])
}

func TestPrepareRefusesWholeBatch(t *testing.T) {
	scratchEnv(t)
	for _, tc := range []struct{ name, bundle, sm, stem string }{
		{"inline map", "x();\n//# sourceMappingURL=data:application/json,abc", okMap, "b.js"},
		{"multiple references", "//# sourceMappingURL=other.js.map\n//# sourceMappingURL=b.js.map", okMap, "b.js"},
		{"block map reference", "x();\n/*# sourceMappingURL=other.map */", okMap, "b.js"},
		{"different file", "x();", `{"version":3,"file":"other.js","sources":[],"mappings":""}`, "b.js"},
		{"Hermes offsets", "x();", `{"version":3,"sources":[],"mappings":"","x_hermes_function_offsets":{}}`, "b.js"},
		{"names are not an array", "x();", `{"version":3,"sources":[],"mappings":"","names":false}`, "b.js"},
		{"invalid source content", "x();", `{"version":3,"sources":["b.ts"],"mappings":"A","sourcesContent":42}`, "b.js"},
		{"invalid name element", "x();", `{"version":3,"sources":[],"mappings":"","names":[null]}`, "b.js"},
		{"invalid content element", "x();", `{"version":3,"sources":["b.ts"],"mappings":"","sourcesContent":[false]}`, "b.js"},
		{"invalid sourceRoot", "x();", `{"version":3,"sources":[],"mappings":"","sourceRoot":false}`, "b.js"},
		{"invalid ignoreList", "x();", `{"version":3,"sources":[],"mappings":"","ignoreList":["b.ts"]}`, "b.js"},
		{"embedded CSS map directive", `const css = "/*# sourceMappingURL=theme.css.map */";` + "\n//# sourceMappingURL=b.js.map", okMap, "b.js"},
		{"other version", "x();", `{"version":2,"sources":[],"mappings":""}`, "b.js"},
		{"sections", "x();", `{"version":3,"sources":[],"mappings":"","sections":[]}`, "b.js"},
		{"duplicate mappings", "x();", `{"version":3,"sources":[],"mappings":"","mappings":"A"}`, "b.js"},
		{"map ID only", "x();", `{"version":3,"sources":[],"mappings":"","debug_id":"5615d118-a112-4524-9db3-cfef5773ca84"}`, "b.js"},
		{"foreign JS ID", "x();\n//# debugId=5615d118-a112-4524-9db3-cfef5773ca84", okMap, "b.js"},
		{"native", "x();", okMap, "b.jsbundle"},
		{"missing map", "x();", "", "b.js"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			a := write(t, dir, "a.js", "a();")
			am := write(t, dir, "a.js.map", okMap)
			b := write(t, dir, tc.stem, tc.bundle)
			if tc.sm != "" {
				write(t, dir, tc.stem+".map", tc.sm)
			}
			_, err := prepare(t, dir)
			require.Error(t, err)
			requireFileBytes(t, a, "a();")
			requireFileBytes(t, am, okMap)
			requireFileBytes(t, b, tc.bundle)
		})
	}
	t.Run("duplicate basenames cannot upload together", func(t *testing.T) {
		dir := t.TempDir()
		a := write(t, dir, "a.js", "a();")
		write(t, dir, "a.js.map", okMap)
		nested := filepath.Join(dir, "nested")
		require.NoError(t, os.Mkdir(nested, 0o700))
		write(t, nested, "a.js", "b();")
		write(t, nested, "a.js.map", okMap)
		_, err := prepare(t, dir)
		require.Error(t, err)
		require.Equal(t, "a();", contents(t, a))
	})
}

func TestPrepareDoesNotLeaveStaleCompressedBundles(t *testing.T) {
	dir := scratchEnv(t)
	js := write(t, dir, "app.js", browserJS)
	sm := write(t, dir, "app.js.map", okMap)
	write(t, dir, "app.js.br", "previous compressed build")
	_, err := prepare(t, js)
	require.Error(t, err)
	require.Contains(t, rendered(t, err), "app.js.br")
	requireFileBytes(t, js, browserJS)
	requireFileBytes(t, sm, okMap)
}

func TestPreparePreflightsFiles(t *testing.T) {
	scratchEnv(t)
	t.Run("read-only map leaves bundle unchanged", func(t *testing.T) {
		dir := t.TempDir()
		js := write(t, dir, "app.js", browserJS)
		sm := write(t, dir, "app.js.map", okMap)
		require.NoError(t, os.Chmod(sm, 0o444))
		t.Cleanup(func() { require.NoError(t, os.Chmod(sm, 0o600)) })
		_, err := prepare(t, dir)
		require.Error(t, err)
		require.Equal(t, browserJS, contents(t, js))
		requireFileBytes(t, sm, okMap)
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		require.Len(t, entries, 2)
	})
	t.Run("linked map", func(t *testing.T) {
		dir := t.TempDir()
		js := write(t, dir, "app.js", browserJS)
		outside := write(t, t.TempDir(), "original.map", okMap)
		symlink(t, outside, filepath.Join(dir, "app.js.map"))
		_, err := prepare(t, js)
		require.Error(t, err)
		require.Equal(t, browserJS, contents(t, js))
		requireFileBytes(t, outside, okMap)
	})
}

func TestPreparedPairUploadsUnchanged(t *testing.T) {
	e := newUpsertEnv(t)
	dir := t.TempDir()
	js := write(t, dir, "app.js", browserJS)
	sm := write(t, dir, "app.js.map", okMap)
	_, err := prepare(t, dir)
	require.NoError(t, err)
	require.Empty(t, e.seen, "preparation must not contact Grafana or the upload host")
	beforeJS, beforeMap := contents(t, js), contents(t, sm)
	args := []string{"sourcemaps", "upsert", "--config", e.cfg, "--project", "314", "-f", dir, "-o", "json"}
	_, err = runUpsert(t, &e.stderr, args...)
	require.Error(t, err)
	require.Contains(t, err.Error(), "release")
	require.Empty(t, e.seen)
	_, err = runUpsert(t, &e.stderr, append(args, "--release", "v1 a/b")...)
	require.NoError(t, err)
	require.Equal(t, []tarEntry{{"app.js.map", beforeMap}, {"app.js", beforeJS}}, untgz(t, e.body))
	require.Equal(t, beforeJS, contents(t, js))
	require.Equal(t, beforeMap, contents(t, sm))
}

func TestPrepareModuleWithLocalWindow(t *testing.T) {
	dir := scratchEnv(t)
	js := write(t, dir, "app.mjs", `const window={}; export {window};`)
	sm := write(t, dir, "app.mjs.map", `{"version":3,"sources":["app.ts"],"names":[],"ignoreList":[],"sourceRoot":"","sourcesContent":[null],"mappings":"AAAA"}`)
	_, err := prepare(t, js)
	require.NoError(t, err)
	var m struct {
		ID string `json:"debug_id"`
	}
	require.NoError(t, json.Unmarshal([]byte(contents(t, sm)), &m))
	require.NotEmpty(t, m.ID)
	// Optionally execute the prepared ES module, with browser globals but no network or SDK.
	// The CLI itself does not require a JavaScript runtime.
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node is not available for the module execution check")
	}
	cmd := exec.CommandContext(t.Context(), node, "--input-type=module", "--eval", `globalThis.window=globalThis;globalThis.self=globalThis;await import('./app.mjs');for(const [stack,id] of Object.entries(globalThis._sentryDebugIds||{})){if(stack.includes('app.mjs'))console.log(id);}`)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	require.Equal(t, m.ID, strings.TrimSpace(string(out)))
}

func TestPrepareBrowserPair(t *testing.T) {
	dir := scratchEnv(t)
	js := write(t, dir, "app.js", browserJS)
	sm := write(t, dir, "app.js.map", okMap)
	_, err := prepare(t, dir)
	require.NoError(t, err)
	var m struct {
		ID       string `json:"debug_id"`
		Mappings string `json:"mappings"`
	}
	require.NoError(t, json.Unmarshal([]byte(contents(t, sm)), &m))
	// Independent SHA-256/UUIDv8 vector for browserJS and okMap. Pin v1 across releases.
	require.Equal(t, "092e01ff-87b5-8c36-b459-532ecc8caae1", m.ID)
	require.Equal(t, "AAAA", m.Mappings)
	got := contents(t, js)
	before, tail, _ := strings.Cut(browserJS, "//# sourceMappingURL=")
	require.True(t, strings.HasPrefix(got, before))
	require.True(t, strings.HasSuffix(got, "//# sourceMappingURL="+tail))
	require.Contains(t, got, "//# debugId="+m.ID)
	require.Contains(t, got, "_sentryDebugIds")
	originalMap := contents(t, sm)
	_, err = prepare(t, dir)
	require.NoError(t, err)
	require.Equal(t, originalMap, contents(t, sm))
	require.Equal(t, got, contents(t, js))
	write(t, dir, "app.js", "// changed\n"+got)
	_, err = prepare(t, dir)
	require.Error(t, err, "an intact footer cannot vouch for changed bundle bytes")
	require.Equal(t, originalMap, contents(t, sm))
}
