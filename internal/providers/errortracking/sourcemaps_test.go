package errortracking_test

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/grafana/gcx/cmd/gcx/root"
	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"
)

const okMap = `{"version":3,"sources":["main.js"],"mappings":"AAAA"}`

const (
	stackRoute  = "grafana GET /api/instances/test"
	readProject = "grafana GET " + etPrefix + "projects/314"
	listProject = "grafana GET " + etPrefix + "projects"
	uploadRoute = "upload POST /u/314/sourcemaps/v1 a/b"
)

func sent() []string { return []string{stackRoute, readProject, uploadRoute} }

// cloudToken is a synthetic token, distinctive enough to assert it never leaks into output.
const cloudToken = "synthetic-cloud-token-5c1e"

func cloudEnv(t *testing.T, gcom string) {
	t.Helper()
	t.Setenv("GRAFANA_CLOUD_TOKEN", cloudToken)
	t.Setenv("GRAFANA_CLOUD_API_URL", gcom)
	t.Setenv("GRAFANA_CLOUD_STACK", "test")
}

func serveStack(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path != "/api/instances/test" {
		return false
	}
	_, _ = io.WriteString(w, `{"id":123,"slug":"test"}`)
	return true
}

func agentMode(t *testing.T) {
	t.Helper()
	agent.SetFlag(true)
	t.Cleanup(func() { agent.SetFlag(false) })
}

func runUpsert(t *testing.T, stderr io.Writer, args ...string) (string, error) {
	t.Helper()
	cmd := root.Command("test")
	var out bytes.Buffer
	cmd.SetIn(strings.NewReader(""))
	cmd.SetOut(&out)
	cmd.SetErr(stderr)
	cmd.SetArgs(append([]string{"error-tracking"}, args...))
	err := cmd.ExecuteContext(t.Context())
	return out.String(), err
}

func configFor(t *testing.T, dir, server string) string {
	t.Helper()
	return write(t, dir, "config.yaml", `version: 1
current-context: test
contexts:
  test:
    stack: test
stacks:
  test:
    grafana:
      server: `+server+`
`)
}

type tarEntry struct{ Name, Body string }

func untgz(t *testing.T, body []byte) []tarEntry {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(body))
	require.NoError(t, err)
	tr := tar.NewReader(zr)
	var out []tarEntry
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		require.NoError(t, err)
		b, err := io.ReadAll(tr)
		require.NoError(t, err)
		out = append(out, tarEntry{h.Name, string(b)})
	}
}

func sparse(t *testing.T, name string, size int64) {
	t.Helper()
	require.NoError(t, os.WriteFile(name, []byte("{"), 0o600))
	require.NoError(t, os.Truncate(name, size))
}

func symlink(t *testing.T, target, name string) {
	t.Helper()
	require.NoError(t, os.Symlink(target, name))
}

func unreadable(t *testing.T, name string) {
	t.Helper()
	require.NoError(t, os.Chmod(name, 0))
	t.Cleanup(func() { require.NoError(t, os.Chmod(name, 0o700)) })
	if f, err := os.Open(filepath.Join(name, ".")); err == nil {
		require.NoError(t, f.Close())
		t.Skip("the file is still readable to this user")
	}
}

type upsertEnv struct {
	got           *http.Request
	body          []byte
	seen          []string
	stderr        bytes.Buffer
	cfg, noServer string
	host          string
}

type upsertCase struct {
	name, project, release, format, cfg string
	files                               []string
	write                               map[string]string
	setup                               func(t *testing.T)
	exit                                int
	err                                 string
	calls                               []string
	check                               func(t *testing.T, out string, err error)
}

func newUpsertEnv(t *testing.T) *upsertEnv {
	t.Helper()
	e := &upsertEnv{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.seen = append(e.seen, "upload "+r.Method+" "+r.URL.Path)
		e.got = r
		e.body, _ = io.ReadAll(r.Body)
		if r.Method == http.MethodGet {
			switch strings.TrimPrefix(r.URL.Path, "/u/314/sourcemaps/") {
			case "v1 a/b":
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, nameStatusBody)
			case "expired":
				http.Error(w, "Send Authorization: Bearer <stack ID>:<token> with a valid token.", http.StatusUnauthorized)
			case "old":
				http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			case "busy":
				http.Error(w, "The auth service did not answer; try again.", http.StatusServiceUnavailable)
			default:
				http.Error(w, "No maps are stored for that bundle.", http.StatusNotFound)
			}
			return
		}
		switch r.URL.Query().Get("file") {
		case "denied.js.map":
			http.Error(w, "The token does not cover stack 123.", http.StatusForbidden)
			return
		case "gone.js.map":
			http.NotFound(w, r)
			return
		case "expired.js.map":
			http.Error(w, "token expired", http.StatusUnauthorized)
			return
		case "busy.js.map":
			http.Error(w, "auth service did not answer; try again", http.StatusServiceUnavailable)
			return
		case "ok200.js.map":
			w.WriteHeader(http.StatusOK)
			return
		case "ok204.js.map":
			w.WriteHeader(http.StatusNoContent)
			return
		case "moved.js.map":
			w.Header().Set("Location", "/else\u202ewhere")
			w.WriteHeader(http.StatusFound)
			return
		case "json.js.map":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"message":"bad\u001b]0;x\u0007 \u202emap\u2028end","traceID":"t\u001b[2J1"}`)
			return
		case "text.js.map":
			http.Error(w, "bad\x1b[31m \u2029map\u2066", http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(up.Close)
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.seen = append(e.seen, "grafana "+r.Method+" "+r.URL.Path)
		if serveStack(w, r) {
			return
		}
		switch r.URL.Path {
		case "/bootdata", "/apis/iam.grafana.app/v0alpha1/whoami":
			_, _ = io.WriteString(w, `{"settings":{"namespace":"stacks-123"}}`)
		case etPrefix + "projects":
			_, _ = io.WriteString(w, `{"projects":[{"id":314,"name":"Checkout API"}]}`)
		case etPrefix + "projects/314":
			_, _ = io.WriteString(w, `{"id":314,"name":"Checkout API","sourceMapUploadUrl":"`+up.URL+`/u/314/sourcemaps/"}`)
		case etPrefix + "projects/315":
			_, _ = io.WriteString(w, `{"id":315,"name":"web","sourceMapUploadUrl":"`+closed.URL+`/u/315/sourcemaps"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":{"code":"not_found","message":"project 99 not found"}}`)
		}
	}))
	t.Cleanup(srv.Close)

	dir := scratchEnv(t)
	e.cfg = configFor(t, dir, srv.URL)
	e.noServer = write(t, dir, "no-server.yaml", `version: 1
current-context: test
contexts:
  test:
    stack: test
stacks:
  test:
    slug: test
`)
	cloudEnv(t, srv.URL)
	e.host = strings.TrimPrefix(up.URL, "http://")
	return e
}

func (e *upsertEnv) calls() []string {
	var out []string
	for _, s := range e.seen {
		if s != "grafana GET /bootdata" && s != "grafana GET /apis/iam.grafana.app/v0alpha1/whoami" {
			out = append(out, s)
		}
	}
	return out
}

func (e *upsertEnv) runCases(t *testing.T, cases []upsertCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			agent.SetFlag(false)
			t.Chdir(t.TempDir())
			write(t, ".", "main.js.map", okMap)
			for name, content := range tc.write {
				require.NoError(t, os.MkdirAll(filepath.Dir(name), 0o700))
				write(t, ".", name, content)
			}
			if tc.setup != nil {
				tc.setup(t)
			}
			project, release := cmp.Or(tc.project, "314"), cmp.Or(tc.release, " v1 a/b ")
			files := tc.files
			if files == nil {
				files = []string{"main.js.map"}
			}
			args := []string{"--config", cmp.Or(tc.cfg, e.cfg), "sourcemaps", "upsert", "--project", project, "--release", release}
			for _, f := range files {
				args = append(args, "-f", f)
			}
			if tc.format != "none" {
				args = append(args, "-o", cmp.Or(tc.format, "json"))
			}
			e.got, e.body, e.seen = nil, nil, nil
			e.stderr.Reset()
			out, err := runUpsert(t, &e.stderr, args...)
			if tc.exit == 0 {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.Equal(t, tc.exit, exitCode(err), "%v", err)
			}
			if tc.err != "" {
				assert.Contains(t, rendered(t, err), tc.err)
			}
			assert.Equal(t, tc.calls, e.calls(), "what reaches Grafana besides /bootdata, and the upload host")
			if tc.exit == gcxerrors.ExitUsageError {
				assert.Empty(t, e.seen, "a usage error sends nothing at all")
			}
			if tc.check != nil {
				tc.check(t, out, err)
			}
		})
	}
}

func usageCase(name string, files []string, write map[string]string, want string) upsertCase {
	return upsertCase{name: name, files: files, write: write, exit: gcxerrors.ExitUsageError, err: want}
}

func TestUpsertInput(t *testing.T) {
	e := newUpsertEnv(t)
	e.runCases(t, []upsertCase{
		{name: "an empty release fails before any request", release: " ", exit: gcxerrors.ExitUsageError, err: "--release must not be empty"},
		{name: "a project ID of 0", project: "0", exit: gcxerrors.ExitUsageError, err: "--project must be a positive project ID"},
		usageCase("an empty -f", []string{" "}, nil, "-f must not be empty"),
		usageCase("a file of another type", []string{"notes.txt"}, map[string]string{"notes.txt": "x"},
			"-f notes.txt: the file must be a .map file, a bundle or a directory"),
		usageCase("an empty bundle named with -f", []string{"main.js.map", "main.js"}, map[string]string{"main.js": ""},
			"-f main.js: not a file, or empty"),
		usageCase("an empty file", []string{"empty.js.map"}, map[string]string{"empty.js.map": ""}, "-f empty.js.map: not a file, or empty"),
		usageCase("a directory without maps", []string{"dir.js.map"}, map[string]string{"dir.js.map/notes.txt": "hi"},
			"-f dir.js.map: no .map files or bundles in the directory"),
		{name: "a file over 256 MiB", files: []string{"big.js.map"}, setup: func(t *testing.T) {
			t.Helper()
			sparse(t, "big.js.map", 256<<20+1)
		}, exit: gcxerrors.ExitUsageError, err: "-f big.js.map: 268435457 bytes is over the 256 MiB limit"},
		{name: "maps that add up to over 256 MiB", files: []string{"main.js.map", "big.js.map"}, setup: func(t *testing.T) {
			t.Helper()
			sparse(t, "big.js.map", 256<<20)
		}, exit: gcxerrors.ExitUsageError, err: "-f: the maps add up to over the 256 MiB limit at big.js.map"},
		usageCase("a map that is not JSON", []string{"bad.js.map"}, map[string]string{"bad.js.map": "//# not json"},
			"-f bad.js.map: not a source map (not JSON)"),
		usageCase("a map without mappings", []string{"nomap.js.map"}, map[string]string{"nomap.js.map": `{"version":3}`},
			`-f nomap.js.map: not a source map (no "mappings")`),
		usageCase("a map whose mappings are null", []string{"nullmap.js.map"}, map[string]string{"nullmap.js.map": `{"version":3,"mappings":null}`},
			`-f nullmap.js.map: not a source map (no "mappings")`),
		usageCase("a map whose version is null", []string{"nullver.js.map"}, map[string]string{"nullver.js.map": `{"version":null,"mappings":"AAAA"}`},
			`-f nullver.js.map: not a source map (no "version")`),
		usageCase("a map without a version", []string{"nover.js.map"}, map[string]string{"nover.js.map": `{"mappings":"AAAA"}`},
			`-f nover.js.map: not a source map (no "version")`),
		usageCase("a map that is a JSON array", []string{"list.js.map"}, map[string]string{"list.js.map": `[1]`},
			"-f list.js.map: not a source map (not a JSON object)"),
		usageCase("one bad map in a directory stops the whole upload", []string{"mixed"},
			map[string]string{"mixed/a.js.map": okMap, "mixed/b.js.map": "nope"},
			"-f "+filepath.FromSlash("mixed/b.js.map")+": not a source map (not JSON)"),
		usageCase("two maps with the same name", []string{"one", "two"},
			map[string]string{"one/app.js.map": okMap, "two/app.js.map": okMap},
			"-f: "+filepath.FromSlash("one/app.js.map")+" and "+filepath.FromSlash("two/app.js.map")+" are both named app.js.map"),
		{name: "a directory whose only map is a broken link", files: []string{"dist"}, write: map[string]string{"dist/notes.txt": "hi"}, setup: func(t *testing.T) {
			t.Helper()
			symlink(t, "nowhere.js.map", "dist/gone.js.map")
		}, exit: gcxerrors.ExitUsageError, err: "-f dist: no .map files or bundles in the directory"},
		{name: "a dangling link named with -f", files: []string{"gone.js.map"}, setup: func(t *testing.T) {
			t.Helper()
			symlink(t, "nowhere.js.map", "gone.js.map")
		}, exit: gcxerrors.ExitUsageError, err: "gone.js.map"},
		usageCase("only AppleDouble files", []string{"._main.js.map"}, map[string]string{"._main.js.map": "x"},
			"no source maps to upload: every -f input was skipped"),
		{name: "a missing file is a usage error before any request", files: []string{"missing.js.map"}, exit: gcxerrors.ExitUsageError,
			check: func(t *testing.T, _ string, err error) {
				t.Helper()
				assert.Contains(t, rendered(t, err), "-f missing.js.map: the file does not exist")
				assert.Empty(t, e.seen)
			}},
	})
}

const (
	appMap    = `{"version":3,"sources":["app.js"],"mappings":";;AAAA"}`
	vendorMap = `{"version":3,"sources":["vendor.js"],"mappings":"A"}`
)

func nativeList(key string, paths ...string) string {
	native := make([]string, len(paths))
	for i, p := range paths {
		native[i] = filepath.FromSlash(p)
	}
	b, err := json.Marshal(native)
	if err != nil {
		panic(err)
	}
	return `,"` + key + `":` + string(b)
}

func (e *upsertEnv) mutation(files, extra string) string {
	return `{"type":"gcx.mutation","schema_version":"1","action":"uploaded","changed":true,` +
		`"target":{"kind":"SourceMap","namespace":"stacks-123"},"project":{"id":314,"name":"Checkout API"},"release":"v1 a/b",` +
		`"host":"` + e.host + `","files":` + files + extra + `}`
}

func entry(file, body string) string {
	return `{"file":"` + file + `","bundle":"` + strings.TrimSuffix(file, ".map") + `","size":` + strconv.Itoa(len(body)) + `}`
}

func (e *upsertEnv) asJSON(t *testing.T, name string) {
	t.Helper()
	assert.Equal(t, "/u/314/sourcemaps/v1%20a%2Fb", e.got.URL.EscapedPath())
	assert.Equal(t, name, e.got.URL.Query().Get("file"))
	assert.Equal(t, "application/json", e.got.Header.Get("Content-Type"))
}

func (e *upsertEnv) asArchive(t *testing.T) {
	t.Helper()
	assert.Equal(t, "/u/314/sourcemaps/v1%20a%2Fb", e.got.URL.EscapedPath())
	assert.Empty(t, e.got.URL.RawQuery)
	assert.Equal(t, "application/gzip", e.got.Header.Get("Content-Type"))
}

func TestUpsert(t *testing.T) {
	e := newUpsertEnv(t)
	one := `[` + entry("main.js.map", okMap) + `]`
	noBundle := "Uploaded 1 map without its bundle. Stack traces from that bundle show minified method names. " +
		"Add the bundle to the files passed with -f to see the method names from your source code. To see which map, run: " +
		cmdio.ShellCommand([]string{"gcx", "error-tracking", "sourcemaps", "status", "--project", "314", "--release", "v1 a/b"})
	e.runCases(t, []upsertCase{
		{name: "one map", calls: sent(), check: func(t *testing.T, out string, _ error) {
			t.Helper()
			e.asJSON(t, "main.js.map")
			assert.Equal(t, "Bearer 123:"+cloudToken, e.got.Header.Get("Authorization"))
			assert.JSONEq(t, okMap, string(e.body))
			assert.Equal(t, int64(len(okMap)), e.got.ContentLength)
			assert.Equal(t, "grafana GET /apis/iam.grafana.app/v0alpha1/whoami", e.seen[0])
			assert.JSONEq(t, e.mutation(one, ""), out)
			assert.Equal(t, "warn: "+noBundle+"\n", e.stderr.String())
		}},
		{name: "text says what went where", format: "text", calls: sent(), check: func(t *testing.T, out string, _ error) {
			t.Helper()
			e.asJSON(t, "main.js.map")
			assert.Contains(t, out, "✔ Uploaded 1 source map for release v1 a/b to project Checkout API (ID 314)\n")
			for _, s := range []string{"FILE", "BUNDLE", "SIZE", "main.js.map", "main.js", strconv.Itoa(len(okMap)) + " B"} {
				assert.Contains(t, out, s)
			}
			assert.NotContains(t, out, "skipped")
			assert.Equal(t, "warn: "+noBundle+"\n", e.stderr.String())
		}},
		{name: "several files go up as one archive", files: []string{"a/app.js.map", "vendor.js.map"}, calls: sent(),
			write: map[string]string{"a/app.js.map": appMap, "vendor.js.map": vendorMap},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asArchive(t)
				assert.Equal(t, []tarEntry{{"app.js.map", appMap}, {"vendor.js.map", vendorMap}}, untgz(t, e.body))
				assert.JSONEq(t, e.mutation(`[`+entry("app.js.map", appMap)+`,`+entry("vendor.js.map", vendorMap)+`]`, ""), out)
			}},
		{name: "the same file twice is sent once", files: []string{"main.js.map", "./main.js.map"}, calls: sent(),
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asJSON(t, "main.js.map")
				assert.JSONEq(t, okMap, string(e.body))
				assert.JSONEq(t, e.mutation(one, ""), out)
			}},
		{name: "an AppleDouble file named explicitly is skipped", files: []string{"main.js.map", "._main.js.map"}, calls: sent(),
			write: map[string]string{"._main.js.map": "x"},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asJSON(t, "main.js.map")
				assert.JSONEq(t, e.mutation(one, `,"skipped":["._main.js.map"]`), out)
			}},
		{name: "a project by name", project: "Checkout API", calls: []string{stackRoute, listProject, readProject, uploadRoute},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asJSON(t, "main.js.map")
				assert.JSONEq(t, e.mutation(one, ""), out)
			}},
		{name: "yaml", format: "yaml", calls: sent(), check: func(t *testing.T, out string, _ error) {
			t.Helper()
			j, yerr := yaml.YAMLToJSON([]byte(out))
			require.NoError(t, yerr)
			assert.JSONEq(t, e.mutation(one, ""), string(j))
		}},
		{name: "agents", format: "none", setup: agentMode, calls: sent(), check: func(t *testing.T, out string, _ error) {
			t.Helper()
			assert.JSONEq(t, e.mutation(one, ""), out)
			want, err := json.Marshal(map[string]string{"class": "warning", "summary": noBundle})
			require.NoError(t, err)
			assert.JSONEq(t, string(want), e.stderr.String())
		}},
	})
}

func TestUpsertDirectories(t *testing.T) {
	e := newUpsertEnv(t)
	e.runCases(t, []upsertCase{
		{name: "a directory sends its maps as one archive and skips the rest", files: []string{"dist"}, calls: sent(),
			write: map[string]string{"dist/app.js.map": appMap, "dist/._app.js.map": "x", "dist/notes.txt": "hi", "dist/vendor/vendor.js.map": vendorMap},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asArchive(t)
				assert.Equal(t, []tarEntry{{"app.js.map", appMap}, {"vendor.js.map", vendorMap}}, untgz(t, e.body))
				assert.JSONEq(t, e.mutation(`[`+entry("app.js.map", appMap)+`,`+entry("vendor.js.map", vendorMap)+`]`,
					nativeList("skipped", "dist/._app.js.map", "dist/notes.txt")), out)
			}},
		{name: "a directory in text warns about what was skipped", files: []string{"web"}, format: "text", calls: sent(),
			write: map[string]string{"web/app.js.map": appMap, "web/._app.js.map": "x", "web/notes.txt": "hi", "web/vendor.js.map": vendorMap},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asArchive(t)
				assert.Contains(t, out, "✔ Uploaded 2 source maps for release v1 a/b to project Checkout API (ID 314)\n")
				assert.Contains(t, out, "vendor.js.map")
				assert.NotContains(t, out, "skipped")
				assert.Contains(t, e.stderr.String(), "warn: skipped 2 files that are not source maps: "+filepath.FromSlash("web/._app.js.map")+", "+filepath.FromSlash("web/notes.txt")+"\n")
			}},
		{name: "links in a directory are skipped, not followed", files: []string{"dist"}, calls: sent(),
			write: map[string]string{"dist/app.js.map": appMap, "linked.js.map": vendorMap, "vendor/vendor.js.map": vendorMap},
			setup: func(t *testing.T) {
				t.Helper()
				symlink(t, "../linked.js.map", "dist/linked.js.map")
				symlink(t, "../vendor", "dist/vendor")
			},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asJSON(t, "app.js.map")
				assert.JSONEq(t, appMap, string(e.body))
				assert.JSONEq(t, e.mutation(`[`+entry("app.js.map", appMap)+`]`, nativeList("skippedLinks", "dist/linked.js.map", "dist/vendor")), out)
			}},
		{name: "links are reported as links in text, not as files that are not maps", files: []string{"dist"}, format: "text", calls: sent(),
			write: map[string]string{"dist/app.js.map": appMap, "dist/notes.txt": "hi", "linked.js.map": vendorMap},
			setup: func(t *testing.T) {
				t.Helper()
				symlink(t, "../linked.js.map", "dist/linked.js.map")
			},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				assert.NotContains(t, out, "skipped")
				assert.Contains(t, e.stderr.String(), "warn: skipped 1 file that is not a source map: "+filepath.FromSlash("dist/notes.txt")+"\n")
				assert.Contains(t, e.stderr.String(), "warn: skipped 1 link, since links are not followed: "+filepath.FromSlash("dist/linked.js.map")+"\n")
			}},
		{name: "a broken link in a directory is skipped", files: []string{"dist"}, calls: sent(),
			write: map[string]string{"dist/app.js.map": appMap},
			setup: func(t *testing.T) {
				t.Helper()
				symlink(t, "nowhere.js.map", "dist/gone.js.map")
			},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asJSON(t, "app.js.map")
				assert.JSONEq(t, appMap, string(e.body))
				assert.JSONEq(t, e.mutation(`[`+entry("app.js.map", appMap)+`]`, nativeList("skippedLinks", "dist/gone.js.map")), out)
			}},
		{name: "a link to a directory named with -f walks that directory", files: []string{"link"}, calls: sent(),
			write: map[string]string{"dist/app.js.map": appMap, "dist/vendor/vendor.js.map": vendorMap},
			setup: func(t *testing.T) {
				t.Helper()
				symlink(t, "dist", "link")
			},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asArchive(t)
				assert.Equal(t, []tarEntry{{"app.js.map", appMap}, {"vendor.js.map", vendorMap}}, untgz(t, e.body))
				assert.JSONEq(t, e.mutation(`[`+entry("app.js.map", appMap)+`,`+entry("vendor.js.map", vendorMap)+`]`, ""), out)
			}},
		{name: "a directory and a directory inside it send each map once", files: []string{"dist", "dist/assets"}, calls: sent(),
			write: map[string]string{"dist/app.js.map": appMap, "dist/assets/vendor.js.map": vendorMap},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asArchive(t)
				assert.Equal(t, []tarEntry{{"app.js.map", appMap}, {"vendor.js.map", vendorMap}}, untgz(t, e.body))
				assert.JSONEq(t, e.mutation(`[`+entry("app.js.map", appMap)+`,`+entry("vendor.js.map", vendorMap)+`]`, ""), out)
			}},
		{name: "a directory after one inside it sends each map once", files: []string{"dist/assets", "dist"}, calls: sent(),
			write: map[string]string{"dist/app.js.map": appMap, "dist/assets/vendor.js.map": vendorMap},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asArchive(t)
				assert.ElementsMatch(t, []tarEntry{{"app.js.map", appMap}, {"vendor.js.map", vendorMap}}, untgz(t, e.body))
				assert.JSONEq(t, `["app.js.map","vendor.js.map"]`, fileNames(t, out))
			}},
		{name: "a link named with -f is followed", files: []string{"link.js.map"}, calls: sent(),
			write: map[string]string{"dist/app.js.map": appMap},
			setup: func(t *testing.T) {
				t.Helper()
				symlink(t, "dist/app.js.map", "link.js.map")
			},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asJSON(t, "link.js.map")
				assert.JSONEq(t, appMap, string(e.body))
				assert.JSONEq(t, e.mutation(`[`+entry("link.js.map", appMap)+`]`, ""), out)
			}},
	})
}

// bundled is entry for a map sent with its bundle.
func bundled(file, body, bundle string) string {
	return strings.TrimSuffix(entry(file, body), "}") + `,"bundleSize":` + strconv.Itoa(len(bundle)) + `}`
}

func TestUpsertBundles(t *testing.T) {
	e := newUpsertEnv(t)
	const (
		mainJS = `var t={release:"v1 a/b",pay(){}};t.pay();`
		appJS  = `function a(){return"v1 a/b"}a();`
	)
	e.runCases(t, []upsertCase{
		{name: "a map with its bundle next to it goes up as one archive with both", calls: sent(),
			write: map[string]string{"main.js": mainJS},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asArchive(t)
				assert.Equal(t, []tarEntry{{"main.js.map", okMap}, {"main.js", mainJS}}, untgz(t, e.body))
				assert.JSONEq(t, e.mutation(`[`+bundled("main.js.map", okMap, mainJS)+`]`, ""), out)
				assert.Empty(t, e.stderr.String())
			}},
		{name: "a directory sends each bundle with its map, and a bundle without a map is skipped", files: []string{"dist"}, calls: sent(),
			write: map[string]string{"dist/app.js.map": appMap, "dist/app.js": appJS, "dist/._app.js": "x", "dist/lone.js": "x", "dist/vendor.js.map": vendorMap},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asArchive(t)
				assert.Equal(t, []tarEntry{{"app.js.map", appMap}, {"app.js", appJS}, {"vendor.js.map", vendorMap}}, untgz(t, e.body))
				assert.JSONEq(t, e.mutation(`[`+bundled("app.js.map", appMap, appJS)+`,`+entry("vendor.js.map", vendorMap)+`]`,
					nativeList("skipped", "dist/._app.js", "dist/lone.js")), out)
			}},
		{name: "a warning says when no uploaded bundle contains the release", calls: sent(),
			write: map[string]string{"main.js": "var t={pay(){}};t.pay();"},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asArchive(t)
				assert.JSONEq(t, e.mutation(`[`+bundled("main.js.map", okMap, "var t={pay(){}};t.pay();")+`]`, ""), out)
				assert.Equal(t, "warn: None of the uploaded bundles contains release v1 a/b. "+
					"An event carries the release only if the app's code sets it, so frames from this build stay minified "+
					"unless the build writes the release into the bundle. Ignore this if the app sets its release at runtime.\n", e.stderr.String())
			}},
		{name: "text shows the bundle size", format: "text", calls: sent(),
			write: map[string]string{"main.js": mainJS},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				assert.Contains(t, out, "✔ Uploaded 1 source map for release v1 a/b to project Checkout API (ID 314)\n")
				assert.Contains(t, out, "BUNDLE SIZE")
				assert.Contains(t, out, strconv.Itoa(len(mainJS))+" B")
				assert.Empty(t, e.stderr.String())
			}},
		{name: "module bundles go up with their maps", files: []string{"dist"}, calls: sent(),
			write: map[string]string{"dist/app.mjs.map": appMap, "dist/app.mjs": appJS, "dist/vendor.cjs.map": vendorMap, "dist/vendor.cjs": mainJS, "dist/style.css.map": okMap, "dist/style.css": "a{}"},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asArchive(t)
				assert.Equal(t, []tarEntry{{"app.mjs.map", appMap}, {"app.mjs", appJS}, {"style.css.map", okMap}, {"vendor.cjs.map", vendorMap}, {"vendor.cjs", mainJS}}, untgz(t, e.body))
				assert.JSONEq(t, e.mutation(`[`+bundled("app.mjs.map", appMap, appJS)+`,`+entry("style.css.map", okMap)+`,`+bundled("vendor.cjs.map", vendorMap, mainJS)+`]`,
					nativeList("skipped", "dist/style.css")), out)
			}},
		{name: "React Native bundles go up with their maps", files: []string{"rn"}, calls: sent(),
			write: map[string]string{"rn/index.android.bundle.map": appMap, "rn/index.android.bundle": appJS, "rn/main.jsbundle.map": vendorMap, "rn/main.jsbundle": mainJS},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asArchive(t)
				assert.Equal(t, []tarEntry{{"index.android.bundle.map", appMap}, {"index.android.bundle", appJS}, {"main.jsbundle.map", vendorMap}, {"main.jsbundle", mainJS}}, untgz(t, e.body))
				assert.JSONEq(t, e.mutation(`[`+bundled("index.android.bundle.map", appMap, appJS)+`,`+bundled("main.jsbundle.map", vendorMap, mainJS)+`]`, ""), out)
			}},
		{name: "a map named with -f takes the bundle next to it", files: []string{"dist/app.js.map"}, calls: sent(),
			write: map[string]string{"dist/app.js.map": appMap, "dist/app.js": appJS, "app.js": "not this one"},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asArchive(t)
				assert.Equal(t, []tarEntry{{"app.js.map", appMap}, {"app.js", appJS}}, untgz(t, e.body))
				assert.JSONEq(t, e.mutation(`[`+bundled("app.js.map", appMap, appJS)+`]`, ""), out)
			}},
		{name: "maps and bundles in different directories pair by name", files: []string{"maps", "js"}, calls: sent(),
			write: map[string]string{"maps/app.js.map": appMap, "maps/vendor.js.map": vendorMap, "js/app.js": appJS, "js/vendor.js": mainJS, "js/lone.js": "x"},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asArchive(t)
				assert.Equal(t, []tarEntry{{"app.js.map", appMap}, {"app.js", appJS}, {"vendor.js.map", vendorMap}, {"vendor.js", mainJS}}, untgz(t, e.body))
				assert.JSONEq(t, e.mutation(`[`+bundled("app.js.map", appMap, appJS)+`,`+bundled("vendor.js.map", vendorMap, mainJS)+`]`,
					nativeList("skipped", "js/lone.js")), out)
			}},
		{name: "a bundle named with -f pairs with a map in another directory", files: []string{"maps/app.js.map", "js/app.js"}, calls: sent(),
			write: map[string]string{"maps/app.js.map": appMap, "js/app.js": appJS},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asArchive(t)
				assert.Equal(t, []tarEntry{{"app.js.map", appMap}, {"app.js", appJS}}, untgz(t, e.body))
				assert.JSONEq(t, e.mutation(`[`+bundled("app.js.map", appMap, appJS)+`]`, ""), out)
			}},
		{name: "a bundle named with -f and no map is skipped", files: []string{"main.js.map", "lone.js"}, calls: sent(),
			write: map[string]string{"lone.js": "x"},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asJSON(t, "main.js.map")
				assert.JSONEq(t, e.mutation(`[`+entry("main.js.map", okMap)+`]`, `,"skipped":["lone.js"]`), out)
				assert.Contains(t, e.stderr.String(), "warn: skipped 1 bundle that has no map: lone.js\n")
				assert.NotContains(t, e.stderr.String(), "not a source map")
			}},
		{name: "two bundles with the name a map needs are both skipped, and the map goes up without them", format: "text", files: []string{"maps", "a", "b"}, calls: sent(),
			write: map[string]string{"maps/app.js.map": appMap, "a/app.js": appJS, "b/app.js": appJS},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asJSON(t, "app.js.map")
				assert.JSONEq(t, appMap, string(e.body))
				assert.Contains(t, out, "✔ Uploaded 1 source map")
				assert.Equal(t, "warn: skipped 2 bundles that share a file name, so their maps went up without them: "+
					filepath.FromSlash("a/app.js")+", "+filepath.FromSlash("b/app.js")+"\n", e.stderr.String())
			}},
		{name: "two bundles of the same name that no map needs are skipped", files: []string{"main.js.map", "a", "b"}, calls: sent(),
			write: map[string]string{"a/lone.js": "x", "b/lone.js": "x"},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asJSON(t, "main.js.map")
				assert.JSONEq(t, e.mutation(`[`+entry("main.js.map", okMap)+`]`, nativeList("skipped", "a/lone.js", "b/lone.js")), out)
				assert.Contains(t, e.stderr.String(), "warn: skipped 2 bundles that have no map: "+filepath.FromSlash("a/lone.js")+", "+filepath.FromSlash("b/lone.js")+"\n")
			}},
		usageCase("only bundles", []string{"js"}, map[string]string{"js/app.js": appJS},
			"no source maps to upload: -f matched bundles but no .map files"),
		{name: "one warning counts the maps without their bundles, leaving out a map not named after a bundle", format: "text", files: []string{"dist"}, calls: sent(),
			write: map[string]string{"dist/app.js.map": appMap, "dist/app.js": appJS, "dist/main.js.map": okMap, "dist/vendor.mjs.map": vendorMap, "dist/style.css.map": okMap},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				assert.Contains(t, out, "✔ Uploaded 4 source maps")
				assert.Equal(t, "warn: Uploaded 2 maps without their bundles. Stack traces from those bundles show minified method names. "+
					"Add the bundles to the files passed with -f to see the method names from your source code. To see which maps, run: "+
					cmdio.ShellCommand([]string{"gcx", "error-tracking", "sourcemaps", "status", "--project", "314", "--release", "v1 a/b"})+"\n", e.stderr.String())
			}},
		{name: "a linked bundle next to its map goes up with it", format: "text", calls: sent(),
			write: map[string]string{"real.js": mainJS},
			setup: func(t *testing.T) {
				t.Helper()
				symlink(t, "real.js", "main.js")
			},
			check: func(t *testing.T, _ string, _ error) {
				t.Helper()
				e.asArchive(t)
				assert.Equal(t, []tarEntry{{"main.js.map", okMap}, {"main.js", mainJS}}, untgz(t, e.body))
				assert.Empty(t, e.stderr.String())
			}},
		{name: "an empty bundle is not sent, and is reported as empty, not missing", calls: sent(),
			write: map[string]string{"main.js": ""},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asJSON(t, "main.js.map")
				assert.JSONEq(t, okMap, string(e.body))
				assert.JSONEq(t, e.mutation(`[`+entry("main.js.map", okMap)+`]`, `,"skipped":["main.js"]`), out)
				assert.Equal(t, "warn: skipped 1 empty bundle: main.js\n", e.stderr.String())
			}},
		{name: "empty bundles in a directory are reported once each as empty", files: []string{"dist"}, calls: sent(),
			write: map[string]string{"dist/app.js.map": appMap, "dist/app.js": "", "dist/other.js": ""},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asJSON(t, "app.js.map")
				assert.JSONEq(t, e.mutation(`[`+entry("app.js.map", appMap)+`]`, nativeList("skipped", "dist/app.js", "dist/other.js")), out)
				assert.Equal(t, "warn: skipped 2 empty bundles: "+filepath.FromSlash("dist/app.js")+", "+filepath.FromSlash("dist/other.js")+"\n", e.stderr.String())
			}},
		{name: "a linked bundle in a directory pairs with a map in another", files: []string{"maps", "js"}, calls: sent(),
			write: map[string]string{"maps/app.js.map": appMap, "real.js": appJS},
			setup: func(t *testing.T) {
				t.Helper()
				require.NoError(t, os.Mkdir("js", 0o700))
				symlink(t, filepath.Join("..", "real.js"), filepath.Join("js", "app.js"))
			},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asArchive(t)
				assert.Equal(t, []tarEntry{{"app.js.map", appMap}, {"app.js", appJS}}, untgz(t, e.body))
				assert.JSONEq(t, e.mutation(`[`+bundled("app.js.map", appMap, appJS)+`]`, ""), out)
			}},
		{name: "a broken bundle link in a directory is skipped as a link", files: []string{"dist"}, calls: sent(),
			write: map[string]string{"dist/app.js.map": appMap},
			setup: func(t *testing.T) {
				t.Helper()
				symlink(t, "nowhere.js", filepath.Join("dist", "app.js"))
			},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asJSON(t, "app.js.map")
				assert.JSONEq(t, e.mutation(`[`+entry("app.js.map", appMap)+`]`, nativeList("skippedLinks", "dist/app.js")), out)
				assert.Equal(t, "warn: skipped 1 link, since links are not followed: "+filepath.FromSlash("dist/app.js")+"\n", e.stderr.String())
			}},
		{name: "a bundle over the limit is left out and its map still goes up", format: "text", calls: sent(),
			setup: func(t *testing.T) {
				t.Helper()
				sparse(t, "main.js", 256<<20)
			},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asJSON(t, "main.js.map")
				assert.JSONEq(t, okMap, string(e.body))
				assert.Contains(t, out, "✔ Uploaded 1 source map")
				assert.Equal(t, "warn: skipped 1 bundle that is over the 256 MiB limit; the map went up without it: main.js\n", e.stderr.String())
			}},
		{name: "a bundle never takes the room a later map needs", files: []string{"main.js.map", "vendor.js.map"}, calls: sent(),
			write: map[string]string{"vendor.js.map": vendorMap},
			setup: func(t *testing.T) {
				t.Helper()
				sparse(t, "main.js", 256<<20-int64(len(okMap)))
			},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asArchive(t)
				assert.Equal(t, []tarEntry{{"main.js.map", okMap}, {"vendor.js.map", vendorMap}}, untgz(t, e.body))
				assert.JSONEq(t, e.mutation(`[`+entry("main.js.map", okMap)+`,`+entry("vendor.js.map", vendorMap)+`]`, `,"skippedBundles":["main.js"]`), out)
			}},
		{name: "json lists a bundle left out over the limit", calls: sent(),
			setup: func(t *testing.T) {
				t.Helper()
				sparse(t, "main.js", 256<<20)
			},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				assert.JSONEq(t, e.mutation(`[`+entry("main.js.map", okMap)+`]`, `,"skippedBundles":["main.js"]`), out)
			}},
	})
}

func TestUpsertUnreadableBundles(t *testing.T) {
	e := newUpsertEnv(t)
	const (
		mainJS = `var t={release:"v1 a/b",pay(){}};t.pay();`
		appJS  = `function a(){return"v1 a/b"}a();`
	)
	e.runCases(t, []upsertCase{
		{name: "bundles that cannot be read are skipped, and the map still goes up", files: []string{"dist"}, calls: sent(),
			write: map[string]string{"dist/app.js.map": appMap, "dist/app.js": appJS, "dist/unrelated.js": mainJS},
			setup: func(t *testing.T) {
				t.Helper()
				unreadable(t, filepath.Join("dist", "app.js"))
				unreadable(t, filepath.Join("dist", "unrelated.js"))
			},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asJSON(t, "app.js.map")
				assert.JSONEq(t, e.mutation(`[`+entry("app.js.map", appMap)+`]`, nativeList("skipped", "dist/app.js", "dist/unrelated.js")), out)
				assert.Equal(t, "warn: skipped 2 unreadable bundles: "+filepath.FromSlash("dist/app.js")+", "+filepath.FromSlash("dist/unrelated.js")+"\n", e.stderr.String())
			}},
		{name: "a bundle link in a directory that cannot be followed is skipped", files: []string{"dist"}, calls: sent(),
			write: map[string]string{"dist/app.js.map": appMap, "locked/app.js": appJS},
			setup: func(t *testing.T) {
				t.Helper()
				symlink(t, filepath.Join("..", "locked", "app.js"), filepath.Join("dist", "app.js"))
				unreadable(t, "locked")
			},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asJSON(t, "app.js.map")
				assert.JSONEq(t, e.mutation(`[`+entry("app.js.map", appMap)+`]`, nativeList("skipped", "dist/app.js")), out)
				assert.Equal(t, "warn: skipped 1 unreadable bundle: "+filepath.FromSlash("dist/app.js")+"\n", e.stderr.String())
			}},
		{name: "a bundle link next to a map named with -f that cannot be followed is skipped", calls: sent(),
			write: map[string]string{"locked/main.js": mainJS},
			setup: func(t *testing.T) {
				t.Helper()
				symlink(t, filepath.Join("locked", "main.js"), "main.js")
				unreadable(t, "locked")
			},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asJSON(t, "main.js.map")
				assert.JSONEq(t, e.mutation(`[`+entry("main.js.map", okMap)+`]`, `,"skipped":["main.js"]`), out)
				assert.Equal(t, "warn: skipped 1 unreadable bundle: main.js\n", e.stderr.String())
			}},
	})
}

func TestUpsertBundleOrder(t *testing.T) {
	e := newUpsertEnv(t)
	const (
		mainJS = `var t={release:"v1 a/b",pay(){}};t.pay();`
		appJS  = `function a(){return"v1 a/b"}a();`
	)
	e.runCases(t, []upsertCase{
		{name: "a bundle whose comment names the map wins over the bundle next to the map", files: []string{"maps", "js"}, calls: sent(),
			write: map[string]string{"maps/app.js.map": appMap, "maps/app.js": mainJS, "js/app.js": appJS + "\n//# sourceMappingURL=../maps/app.js.map\n"},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asArchive(t)
				assert.Equal(t, []tarEntry{{"app.js.map", appMap}, {"app.js", appJS + "\n//# sourceMappingURL=../maps/app.js.map\n"}}, untgz(t, e.body))
				assert.JSONEq(t, e.mutation(`[`+bundled("app.js.map", appMap, appJS+"\n//# sourceMappingURL=../maps/app.js.map\n")+`]`,
					nativeList("skipped", "maps/app.js")), out)
			}},
		{name: "the first bundle whose comment names the map wins", files: []string{"maps", "a", "b"}, calls: sent(),
			write: map[string]string{"maps/app.js.map": appMap, "a/app.js": appJS + "\n//# sourceMappingURL=../maps/app.js.map\n", "b/app.js": mainJS + "\n//# sourceMappingURL=../maps/app.js.map\n"},
			check: func(t *testing.T, _ string, _ error) {
				t.Helper()
				e.asArchive(t)
				assert.Equal(t, []tarEntry{{"app.js.map", appMap}, {"app.js", appJS + "\n//# sourceMappingURL=../maps/app.js.map\n"}}, untgz(t, e.body))
			}},
		{name: "a bundle whose comment names another map goes with that map only", files: []string{"dist"}, calls: sent(),
			write: map[string]string{"dist/app.js.map": appMap, "dist/vendor.js.map": vendorMap, "dist/app.js": appJS + "\n//# sourceMappingURL=vendor.js.map\n"},
			check: func(t *testing.T, _ string, _ error) {
				t.Helper()
				e.asArchive(t)
				assert.Equal(t, []tarEntry{{"app.js.map", appMap}, {"vendor.js.map", vendorMap}, {"vendor.js", appJS + "\n//# sourceMappingURL=vendor.js.map\n"}}, untgz(t, e.body))
			}},
		{name: "a bundle next to the map that cannot be sent keeps one of the same name in another directory out", files: []string{"dist", "legacy"}, calls: sent(),
			write: map[string]string{"dist/app.js.map": appMap, "dist/app.js": "", "legacy/app.js": appJS},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asJSON(t, "app.js.map")
				assert.JSONEq(t, e.mutation(`[`+entry("app.js.map", appMap)+`]`, nativeList("skipped", "dist/app.js", "legacy/app.js")), out)
				assert.Equal(t, "warn: skipped 1 bundle that has no map: "+filepath.FromSlash("legacy/app.js")+"\n"+
					"warn: skipped 1 empty bundle: "+filepath.FromSlash("dist/app.js")+"\n", e.stderr.String())
			}},
		{name: "the bundle next to the map wins over one of the same name in another directory", files: []string{"a", "b"}, calls: sent(),
			write: map[string]string{"a/app.js.map": appMap, "a/app.js": appJS, "b/app.js": mainJS},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				e.asArchive(t)
				assert.Equal(t, []tarEntry{{"app.js.map", appMap}, {"app.js", appJS}}, untgz(t, e.body))
				assert.JSONEq(t, e.mutation(`[`+bundled("app.js.map", appMap, appJS)+`]`, nativeList("skipped", "b/app.js")), out)
			}},
		{name: "json lists the bundles of a tie with the bundles over the limit", files: []string{"maps", "a", "b", "vendor.js.map"}, calls: sent(),
			write: map[string]string{"maps/app.js.map": appMap, "a/app.js": appJS, "b/app.js": appJS, "vendor.js.map": vendorMap},
			setup: func(t *testing.T) {
				t.Helper()
				sparse(t, "vendor.js", 256<<20)
			},
			check: func(t *testing.T, out string, _ error) {
				t.Helper()
				assert.JSONEq(t, e.mutation(`[`+entry("app.js.map", appMap)+`,`+entry("vendor.js.map", vendorMap)+`]`,
					nativeList("skippedBundles", "vendor.js", "a/app.js", "b/app.js")), out)
				assert.Contains(t, e.stderr.String(), "warn: skipped 1 bundle that is over the 256 MiB limit; the map went up without it: vendor.js\n")
			}},
	})
}

func TestUpsertBundleComments(t *testing.T) {
	e := newUpsertEnv(t)
	const appJS = "function a(){return\"v1 a/b\"}a();\n"
	rows := []struct {
		name, bundle string
		taken        bool
	}{
		{"a comment that names the map", appJS + "//# sourceMappingURL=../maps/app.js.map\n", true},
		{"the deprecated //@ form", appJS + "//@ sourceMappingURL=../maps/app.js.map\n", true},
		{"spaces and a query around the URL", appJS + "//# sourceMappingURL=  ../maps/app.js.map?v=1  junk\n", true},
		{"a fragment after the URL", appJS + "//# sourceMappingURL=../maps/app.js.map#top", true},
		{"text that is not a comment after the comment", appJS + "//# sourceMappingURL=../maps/app.js.map\nvar s=\"sourceMappingURL=x\";\n", true},
		{"the last of two comments", appJS + "//# sourceMappingURL=../maps/app.js.map\n//# sourceMappingURL=other.js.map\n", false},
		{"a bundle that is not UTF-8", "\xff" + appJS + "//# sourceMappingURL=../maps/app.js.map\n", false},
	}
	cases := make([]upsertCase, 0, len(rows))
	for _, tc := range rows {
		cases = append(cases, upsertCase{name: tc.name, files: []string{"maps", "a", "b"}, calls: sent(),
			write: map[string]string{"maps/app.js.map": appMap, "a/app.js": tc.bundle, "b/app.js": appJS},
			check: func(t *testing.T, _ string, _ error) {
				t.Helper()
				if !tc.taken {
					e.asJSON(t, "app.js.map")
					return
				}
				e.asArchive(t)
				assert.Equal(t, []tarEntry{{"app.js.map", appMap}, {"app.js", tc.bundle}}, untgz(t, e.body))
			}})
	}
	e.runCases(t, cases)
}

func TestUpsertRefused(t *testing.T) {
	e := newUpsertEnv(t)
	upload := func(file string) map[string]string { return map[string]string{file: okMap} }
	e.runCases(t, []upsertCase{
		{name: "without a Cloud token nothing is sent", setup: func(t *testing.T) {
			t.Helper()
			t.Setenv("GRAFANA_CLOUD_TOKEN", "")
			os.Unsetenv("GRAFANA_CLOUD_TOKEN")
		}, exit: gcxerrors.ExitGeneralError, err: "context has no cloud auth: run `gcx cloud login`, or set GRAFANA_CLOUD_TOKEN",
			check: func(t *testing.T, _ string, err error) {
				t.Helper()
				out := rendered(t, err)
				assert.Contains(t, out, gcxerrors.SummaryInvalidConfiguration)
				assert.Contains(t, out, "Log in to Grafana Cloud: gcx cloud login")
			}},
		{name: "a plain-http Cloud API URL is named, not taken for a missing token", setup: func(t *testing.T) {
			t.Helper()
			t.Setenv("GRAFANA_CLOUD_API_URL", "http://gcom.example.com")
		}, exit: gcxerrors.ExitGeneralError, err: "base URL must use HTTPS",
			check: func(t *testing.T, _ string, err error) {
				t.Helper()
				assert.NotContains(t, rendered(t, err), "no cloud auth")
			}},
		{name: "a refused upload", files: []string{"denied.js.map"}, write: upload("denied.js.map"), calls: sent(),
			exit: gcxerrors.ExitAuthFailure, err: "The upload host refused the source maps for stack 123 (HTTP 403): The token does not cover stack 123.",
			check: func(t *testing.T, _ string, err error) {
				t.Helper()
				out := rendered(t, err)
				assert.Contains(t, out, gcxerrors.SummaryAuthorizationFailed)
				assert.Contains(t, out, "Use a Cloud token with the sourcemaps:write scope for stack 123")
				assert.NotContains(t, out, cloudToken)
			}},
		{name: "an expired token names the stack and scope", files: []string{"expired.js.map"}, write: upload("expired.js.map"), calls: sent(),
			exit: gcxerrors.ExitAuthFailure, err: "The upload host refused the source maps for stack 123 (HTTP 401): token expired",
			check: func(t *testing.T, _ string, err error) {
				t.Helper()
				out := rendered(t, err)
				assert.Contains(t, out, "Use a Cloud token with the sourcemaps:write scope for stack 123")
				assert.NotContains(t, out, cloudToken)
			}},
		{name: "an upload 404", files: []string{"gone.js.map"}, write: upload("gone.js.map"), calls: sent(),
			exit: gcxerrors.ExitGeneralError, err: gcxerrors.SummaryResourceNotFound},
		{name: "an upload 503 is not an unavailable endpoint", files: []string{"busy.js.map"}, write: upload("busy.js.map"), calls: sent(),
			exit: gcxerrors.ExitGeneralError, err: "auth service did not answer; try again",
			check: func(t *testing.T, _ string, err error) {
				t.Helper()
				assert.NotContains(t, rendered(t, err), gcxerrors.SummaryEndpointNotAvailable)
			}},
		{name: "a redirect is not followed", files: []string{"moved.js.map"}, write: upload("moved.js.map"), calls: sent(),
			exit: gcxerrors.ExitGeneralError, err: `the upload address redirects to "/else\u202ewhere" (HTTP 302)`},
		{name: "a missing project uploads nothing", project: "99", calls: []string{stackRoute, "grafana GET " + etPrefix + "projects/99"},
			exit: gcxerrors.ExitGeneralError, err: gcxerrors.SummaryResourceNotFound},
		{name: "a project name that matches nothing", project: "nope", calls: []string{stackRoute, listProject},
			exit: gcxerrors.ExitGeneralError, err: `no Error Tracking project has the ID or name "nope"`},
		{name: "an unreachable upload host", project: "315", calls: []string{stackRoute, "grafana GET " + etPrefix + "projects/315"},
			exit: gcxerrors.ExitGeneralError, err: "error tracking: upload source maps:"},
		{name: "no Grafana server to read the project from", cfg: e.noServer,
			exit: gcxerrors.ExitGeneralError, err: "uploading source maps needs the context's Grafana server to read the project",
			check: func(t *testing.T, _ string, err error) {
				t.Helper()
				assert.Contains(t, rendered(t, err), "gcx config set stacks.<name>.grafana.server <url>")
				assert.Empty(t, e.seen)
			}},
		{name: "a 200 from the upload host is a success", files: []string{"ok200.js.map"}, write: upload("ok200.js.map"), calls: sent()},
		{name: "and so is a 204", files: []string{"ok204.js.map"}, write: upload("ok204.js.map"), calls: sent()},
		{name: "a JSON error drops control characters", files: []string{"json.js.map"}, write: upload("json.js.map"), calls: sent(),
			exit: gcxerrors.ExitGeneralError, check: func(t *testing.T, _ string, err error) {
				t.Helper()
				assertPrintable(t, err, "bad]0;x mapend")
			}},
		{name: "a text error drops control characters", files: []string{"text.js.map"}, write: upload("text.js.map"), calls: sent(),
			exit: gcxerrors.ExitGeneralError, check: func(t *testing.T, _ string, err error) {
				t.Helper()
				assertPrintable(t, err, "bad[31m map")
			}},
	})
}

func fileNames(t *testing.T, out string) string {
	t.Helper()
	var m struct {
		Files []struct {
			File string `json:"file"`
		} `json:"files"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &m))
	names := make([]string, len(m.Files))
	for i, f := range m.Files {
		names[i] = f.File
	}
	slices.Sort(names)
	b, err := json.Marshal(names)
	require.NoError(t, err)
	return string(b)
}

func assertPrintable(t *testing.T, err error, want string) {
	t.Helper()
	printed := rendered(t, err)
	assert.NotContains(t, printed, "\x1b")
	assert.False(t, strings.ContainsAny(printed, "\a\u202e\u2028\u2029\u2066"), "%q", printed)
	assert.Contains(t, printed, want)
}

func TestUpsertUploadURL(t *testing.T) {
	agent.SetFlag(false)
	var uploads, grafana []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uploads = append(uploads, r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusCreated)
	}))
	defer up.Close()
	field := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bootdata" || r.URL.Path == "/apis/iam.grafana.app/v0alpha1/whoami" {
			_, _ = io.WriteString(w, `{"settings":{"namespace":"stacks-123"}}`)
			return
		}
		grafana = append(grafana, r.Method+" "+r.URL.Path)
		_, _ = io.WriteString(w, `{"id":314,"name":"web"`+field+`}`)
	}))
	defer srv.Close()

	dir := scratchEnv(t)
	file := write(t, dir, "main.js.map", okMap)
	cfg := configFor(t, dir, srv.URL)
	cloudEnv(t, srv.URL)

	const notEnabled = gcxerrors.SummaryEndpointNotAvailable + "\nThis Grafana deployment has no source map upload service set up, so source maps cannot be uploaded.\nAsk your Grafana administrator or Grafana Labs account team to set it up."
	const refused = "the project's upload address is not an https URL without a query, fragment or user info (http only for localhost)"
	for _, tc := range []struct {
		field, want string
		exit        int
		uploads     []string
	}{
		{field: `,"sourceMapUploadUrl":"` + up.URL + `"`, uploads: []string{"POST /v1"}},
		{field: `,"sourceMapUploadUrl":"` + up.URL + `/"`, uploads: []string{"POST /v1"}},
		{field: `,"sourceMapUploadUrl":"` + strings.Replace(up.URL, "127.0.0.1", "localhost", 1) + `"`, uploads: []string{"POST /v1"}},
		{field: "", exit: gcxerrors.ExitGeneralError, want: notEnabled},
		{field: `,"sourceMapUploadUrl":""`, exit: gcxerrors.ExitGeneralError, want: notEnabled},
		{field: `,"sourceMapUploadUrl":" "`, exit: gcxerrors.ExitGeneralError, want: notEnabled},
		{field: `,"sourceMapUploadUrl":"` + strings.Replace(up.URL, "127.0.0.1", "upload.localhost", 1) + `"`, exit: gcxerrors.ExitGeneralError, want: refused},
		{field: `,"sourceMapUploadUrl":"http://upload.example.com"`, exit: gcxerrors.ExitGeneralError, want: refused},
		{field: `,"sourceMapUploadUrl":"ftp://upload.example.com"`, exit: gcxerrors.ExitGeneralError, want: refused},
		{field: `,"sourceMapUploadUrl":"https://someone@upload.example.com"`, exit: gcxerrors.ExitGeneralError, want: refused},
		{field: `,"sourceMapUploadUrl":"https://upload.example.com?x=1"`, exit: gcxerrors.ExitGeneralError, want: refused},
		{field: `,"sourceMapUploadUrl":"https://upload.example.com?"`, exit: gcxerrors.ExitGeneralError, want: refused},
		{field: `,"sourceMapUploadUrl":"https://upload.example.com#frag"`, exit: gcxerrors.ExitGeneralError, want: refused},
		{field: `,"sourceMapUploadUrl":"https://"`, exit: gcxerrors.ExitGeneralError, want: refused},
		{field: `,"sourceMapUploadUrl":"https://files.other.test/secret"`, exit: gcxerrors.ExitGeneralError,
			want: "the project's upload address is on files.other.test, outside the domain of the Grafana server 127.0.0.1, so the Cloud token is not sent"},
		{field: `,"sourceMapUploadUrl":"https://127.0.0.1.other.test"`, exit: gcxerrors.ExitGeneralError, want: "is on 127.0.0.1.other.test, outside the domain of the Grafana server 127.0.0.1"},
		{field: `,"sourceMapUploadUrl":"https://ev\u202eil.test"`, exit: gcxerrors.ExitGeneralError, want: "is on evil.test, outside the domain of the Grafana server 127.0.0.1"},
	} {
		t.Run(cmp.Or(tc.field, "no field"), func(t *testing.T) {
			field = tc.field
			uploads, grafana = nil, nil
			_, err := runUpsert(t, io.Discard, "--config", cfg, "sourcemaps", "upsert", "--project", "314", "--release", "v1", "-f", file)
			assert.Equal(t, []string{"GET /api/instances/test", "GET " + etPrefix + "projects/314"}, grafana, "the stack is looked up and the project is read")
			assert.Equal(t, tc.uploads, uploads, "what reaches the upload host")
			if tc.exit == 0 {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Equal(t, tc.exit, exitCode(err), "%v", err)
			out := rendered(t, err)
			for line := range strings.SplitSeq(tc.want, "\n") {
				assert.Contains(t, out, line)
			}
			assert.NotContains(t, out, "upload.example.com")
			assert.NotContains(t, out, "secret")
			assertNoEscapes(t, "the error", out)
		})
	}
}

func TestUpsertCloudAuth(t *testing.T) {
	const known = `{"settings":{"namespace":"stacks-123"}}`
	const project = "GET /apis/error-tracking.ext.grafana.app/v0alpha1/namespaces/stacks-0/projects/314"
	for _, tc := range []struct {
		name, bootdata, token, stack, want, stderr, summary string
		noSlug, agentMode                                   bool
		exit, stackStatus                                   int
		grafana, cloud, upload                              []string
	}{
		{name: "a known stack ID is still looked up for the token", bootdata: known, token: "tok", cloud: []string{"GET /api/instances/test"},
			grafana: []string{"GET " + etPrefix + "projects/314"}, upload: []string{"POST /v1 Bearer 123:tok"}},
		{name: "an unknown stack ID is looked up", token: "tok", cloud: []string{"GET /api/instances/test"},
			grafana: []string{project}, upload: []string{"POST /v1 Bearer 123:tok"}},
		{name: "a looked-up stack at the Grafana server's host is used", token: "tok", stack: `{"id":456,"slug":"test","url":"{grafana}"}`,
			cloud: []string{"GET /api/instances/test"}, grafana: []string{project}, upload: []string{"POST /v1 Bearer 456:tok"}},
		{name: "a looked-up stack at another host, as with a custom domain, is named on stderr and used", token: "tok",
			stack: `{"id":456,"slug":"test","url":"https://other.example.com"}`,
			cloud: []string{"GET /api/instances/test"}, grafana: []string{project}, upload: []string{"POST /v1 Bearer 456:tok"},
			stderr: "uploading for the Cloud stack test (ID 456) at other.example.com, which differs from the Grafana server 127.0.0.1"},
		{name: "a stack URL with control characters is not compared, and the warning is clean", token: "tok",
			stack: `{"id":456,"slug":"te\u001b[2Jst\u202e","url":"https://other\u001b]0;x\u0007.example.com"}`,
			cloud: []string{"GET /api/instances/test"}, grafana: []string{project}, upload: []string{"POST /v1 Bearer 456:tok"},
			stderr: "uploading for the Cloud stack te[2Jst (ID 456), whose URL could not be read to compare with the Grafana server 127.0.0.1"},
		{name: "a stack URL that cannot be parsed is named and the upload goes ahead", token: "tok",
			stack: `{"id":456,"slug":"test","url":"https://[bad"}`,
			cloud: []string{"GET /api/instances/test"}, grafana: []string{project}, upload: []string{"POST /v1 Bearer 456:tok"},
			stderr: "uploading for the Cloud stack test (ID 456), whose URL could not be read to compare with the Grafana server 127.0.0.1"},
		{name: "a hostile stack slug on another host is cleaned in the warning", token: "tok",
			stack: `{"id":456,"slug":"te\u001b[2Jst\u009b","url":"https://other.example.com"}`,
			cloud: []string{"GET /api/instances/test"}, grafana: []string{project}, upload: []string{"POST /v1 Bearer 456:tok"},
			stderr: "uploading for the Cloud stack te[2Jst (ID 456) at other.example.com"},
		{name: "in agent mode the host warning is a JSON line", token: "tok", agentMode: true,
			stack: `{"id":456,"slug":"test","url":"https://other.example.com"}`,
			cloud: []string{"GET /api/instances/test"}, grafana: []string{project}, upload: []string{"POST /v1 Bearer 456:tok"},
			stderr: `{"class":"warning","summary":"uploading for the Cloud stack test (ID 456) at other.example.com, which differs from the Grafana server 127.0.0.1"}`},
		{name: "a known stack ID without a token sends nothing", bootdata: known, exit: gcxerrors.ExitGeneralError,
			want: "context has no cloud auth: run `gcx cloud login`, or set GRAFANA_CLOUD_TOKEN", summary: gcxerrors.SummaryInvalidConfiguration},
		{name: "an unknown stack ID without a token sends nothing", exit: gcxerrors.ExitGeneralError,
			want: "context has no cloud auth: run `gcx cloud login`, or set GRAFANA_CLOUD_TOKEN", summary: gcxerrors.SummaryInvalidConfiguration},
		{name: "a stack the Cloud API has no ID for is refused before the upload", token: "tok", stack: `{"id":0,"slug":"test"}`,
			cloud: []string{"GET /api/instances/test"}, exit: gcxerrors.ExitGeneralError,
			want: "the stack ID is unknown, so the upload cannot be authorized", summary: gcxerrors.SummaryInvalidConfiguration},
		{name: "a stack lookup refused with control characters in its body reports only the status", token: "tok", stackStatus: http.StatusBadRequest,
			stack: "bad \u001b]0;owned\u0007\u001b[2Jstack\u202e\u009b", cloud: []string{"GET /api/instances/test"}, exit: gcxerrors.ExitGeneralError,
			summary: gcxerrors.SummaryAPIError, want: "Grafana Cloud stack lookup failed (HTTP 400)"},
		{name: "a stack lookup refused with a JSON body reports only the status", token: "tok", stackStatus: http.StatusBadRequest,
			stack: `{"message":"bad \u001b]0;owned\u0007\u001b[2J\u0000\u009b\u202estack"}`, cloud: []string{"GET /api/instances/test"}, exit: gcxerrors.ExitGeneralError,
			summary: gcxerrors.SummaryAPIError, want: "Grafana Cloud stack lookup failed (HTTP 400)"},
		{name: "a stack lookup that fails with an HTML 502 does not print the page", token: "tok", stackStatus: http.StatusBadGateway,
			stack: "<html><body><h1>502 Bad Gateway</h1></body></html>", cloud: slices.Repeat([]string{"GET /api/instances/test"}, 4), exit: gcxerrors.ExitGeneralError,
			summary: gcxerrors.SummaryAPIError, want: "Grafana Cloud stack lookup failed (HTTP 502)"},
		{name: "a stack lookup refused with 401 is an authentication failure", token: "tok", stackStatus: http.StatusUnauthorized,
			stack: `{"message":"bad token"}`, cloud: []string{"GET /api/instances/test"}, exit: gcxerrors.ExitAuthFailure, summary: gcxerrors.SummaryAuthenticationFailed,
			want: "Grafana Cloud stack lookup failed (HTTP 401)"},
		{name: "a stack lookup refused with 403 is an authorization failure", token: "tok", stackStatus: http.StatusForbidden,
			stack: `{"message":"forbidden"}`, cloud: []string{"GET /api/instances/test"}, exit: gcxerrors.ExitAuthFailure, summary: gcxerrors.SummaryAuthorizationFailed,
			want: "Grafana Cloud stack lookup failed (HTTP 403)"},
		{name: "an unknown stack ID without a stack slug is refused", token: "tok", noSlug: true, exit: gcxerrors.ExitGeneralError,
			want: "gcx config set stacks.<name>.slug", summary: gcxerrors.SummaryInvalidConfiguration},
		{name: "a stack lookup with an unreadable answer is an API error", token: "tok", stack: "not json",
			cloud: []string{"GET /api/instances/test"}, exit: gcxerrors.ExitGeneralError,
			summary: gcxerrors.SummaryAPIError, want: `failed to get stack info for "test"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent.SetFlag(false)
			var uploads, cloud, grafana []string
			var grafanaURL string
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				uploads = append(uploads, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
				w.WriteHeader(http.StatusCreated)
			}))
			defer up.Close()
			gcom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				cloud = append(cloud, r.Method+" "+r.URL.Path)
				if tc.stackStatus != 0 {
					w.WriteHeader(tc.stackStatus)
				}
				if tc.stack != "" {
					_, _ = io.WriteString(w, strings.ReplaceAll(tc.stack, "{grafana}", grafanaURL))
					return
				}
				if !serveStack(w, r) {
					http.NotFound(w, r)
				}
			}))
			defer gcom.Close()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path != "/bootdata" && r.URL.Path != "/apis/iam.grafana.app/v0alpha1/whoami":
					grafana = append(grafana, r.Method+" "+r.URL.Path)
					_, _ = io.WriteString(w, `{"id":314,"name":"web","sourceMapUploadUrl":"`+up.URL+`"}`)
				case tc.bootdata == "":
					http.NotFound(w, r)
				default:
					_, _ = io.WriteString(w, tc.bootdata)
				}
			}))
			defer srv.Close()
			grafanaURL = srv.URL

			dir := scratchEnv(t)
			agent.SetFlag(tc.agentMode)
			t.Cleanup(func() { agent.SetFlag(false) })
			file := write(t, dir, "main.js.map", okMap)
			cfg := configFor(t, dir, srv.URL)
			t.Setenv("GRAFANA_CLOUD_API_URL", gcom.URL)
			if !tc.noSlug {
				t.Setenv("GRAFANA_CLOUD_STACK", "test")
			}
			if tc.token != "" {
				t.Setenv("GRAFANA_CLOUD_TOKEN", tc.token)
			}

			var stderr bytes.Buffer
			_, err := runUpsert(t, &stderr, "--config", cfg, "sourcemaps", "upsert", "--project", "314", "--release", "v1", "-f", file)

			assertNoEscapes(t, "stderr", stderr.String())
			if tc.stderr != "" {
				assert.Equal(t, 1, strings.Count(stderr.String(), tc.stderr), stderr.String())
			} else {
				assert.NotContains(t, stderr.String(), "differs from the Grafana server")
			}
			assert.Equal(t, tc.grafana, grafana, "what reaches Grafana besides /bootdata")
			assert.Equal(t, tc.cloud, cloud, "what reaches the Cloud API")
			assert.Equal(t, tc.upload, uploads, "what reaches the upload host")
			if tc.exit == 0 {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Equal(t, tc.exit, exitCode(err), "%v", err)
			out := rendered(t, err)
			assertNoEscapes(t, "the error", out)
			assert.Contains(t, out, tc.summary)
			assert.Contains(t, out, tc.want)
			assert.NotContains(t, out, "<html>")
			assert.NotContains(t, out, "owned")
		})
	}
}

func write(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestSourcemapsList(t *testing.T) {
	agent.SetFlag(false)
	f := newFakeET(t)
	const route = "GET projects/314/sourcemaps"
	const two = `{"sourcemaps":[{"release":"v1.2.3","file":"main.js.map","uploadedAt":"2026-11-17T10:00:00Z"},{"release":"v1.2.2","file":"main.js.map","uploadedAt":"2026-11-16T10:00:00Z"}]}`
	f.reply(route, 200, two)
	none := func(f *fakeET) { f.reply(route, 200, `{"sourcemaps":[]}`) }
	pages := func(f *fakeET) {
		f.handle(route, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Query().Get("cursor") {
			case "":
				_, _ = io.WriteString(w, `{"sourcemaps":[{"release":"v1","file":"a.js.map"}],"nextCursor":"c2"}`)
			case "c2":
				_, _ = io.WriteString(w, `{"sourcemaps":[{"release":"v1","file":"b.js.map"}],"nextCursor":"c3"}`)
			default:
				_, _ = io.WriteString(w, `{"sourcemaps":[{"release":"v1","file":"c.js.map"}]}`)
			}
		})
	}
	noStderr := func(t *testing.T, _ string, _ error, _ []etCall) {
		t.Helper()
		assert.Empty(t, f.stderr.String())
	}
	f.runCases(t, []cliCase{
		{name: "every map", args: []string{"sourcemaps", "list", "--project", "314", "-o", "json"}, calls: []string{route}, query: map[string][]string{},
			items: `[{"release":"v1.2.3","file":"main.js.map","uploadedAt":"2026-11-17T10:00:00Z"},{"release":"v1.2.2","file":"main.js.map","uploadedAt":"2026-11-16T10:00:00Z"}]`,
			check: noStderr},
		{name: "a table", args: []string{"sourcemaps", "list", "--project", "314", "-o", "table"}, calls: []string{route},
			has: []string{"RELEASE", "FILE", "v1.2.3", "v1.2.2", "main.js.map"}},
		{name: "one release is asked of the server", setup: func(f *fakeET) {
			f.reply(route, 200, `{"sourcemaps":[{"release":"v1.2.2","file":"main.js.map","uploadedAt":"2026-11-16T10:00:00Z"}]}`)
		}, args: []string{"sourcemaps", "list", "--project", "314", "--release", "v1.2.2", "-o", "json"}, calls: []string{route}, query: url.Values{"release": {"v1.2.2"}},
			items: `[{"release":"v1.2.2","file":"main.js.map","uploadedAt":"2026-11-16T10:00:00Z"}]`},
		{name: "the release is an applied filter", args: []string{"sourcemaps", "list", "--project", "314", "--release", "v1.2.2", "--jq", ".metadata.filters", "-o", "json"}, calls: []string{route},
			json: `{"applied":{"--release":"v1.2.2"},"available":["--release"]}`},
		{name: "pages are followed to the end", setup: pages, args: []string{"sourcemaps", "list", "--project", "314", "--release", "v1", "--limit", "0", "-o", "json"},
			calls: []string{route, route, route}, items: `[{"release":"v1","file":"a.js.map","uploadedAt":""},{"release":"v1","file":"b.js.map","uploadedAt":""},{"release":"v1","file":"c.js.map","uploadedAt":""}]`,
			check: func(t *testing.T, _ string, _ error, calls []etCall) {
				t.Helper()
				require.Len(t, calls, 3)
				assert.Equal(t, url.Values{"release": {"v1"}}, calls[0].Query)
				assert.Equal(t, url.Values{"release": {"v1"}, "cursor": {"c2"}}, calls[1].Query)
				assert.Equal(t, url.Values{"release": {"v1"}, "cursor": {"c3"}}, calls[2].Query)
			}},
		{name: "--limit stops paging early and claims no total", setup: pages, args: []string{"sourcemaps", "list", "--project", "314", "--release", "v1", "--limit", "1", "--jq", ".metadata | [.truncated, .counts.returned, .counts.total, .limits.requested]", "-o", "json"},
			calls: []string{route}, json: `[true,1,null,1]`},
		{name: "a page cut off at --limit says so", args: []string{"sourcemaps", "list", "--project", "314", "--limit", "1", "--jq", ".metadata | [.truncated, .counts.returned, .counts.total, .limits.requested]", "-o", "json"},
			calls: []string{route}, json: `[true,1,null,1]`},
		{name: "a release without maps says how to upload them", setup: none, args: []string{"sourcemaps", "list", "--project", "314", "--release", "v9", "-o", "json"},
			calls: []string{route}, items: `[]`,
			stderr: "hint: No source maps for release v9 in project 314; upload them: gcx error-tracking sourcemaps upsert --project 314 --release v9 -f <dir>"},
		{name: "a release with a space is quoted in the hint", setup: none, args: []string{"sourcemaps", "list", "--project", "314", "--release", "v9 beta", "-o", "json"},
			calls: []string{route}, items: `[]`,
			stderr: "upload them: " + shellWithDir("gcx", "error-tracking", "sourcemaps", "upsert", "--project", "314", "--release", "v9 beta", "-f") + "\n",
			check: func(t *testing.T, _ string, _ error, _ []etCall) {
				t.Helper()
				assert.Contains(t, f.stderr.String(), "'v9 beta'")
				assert.NotContains(t, f.stderr.String(), "& 'v9 beta'")
				assert.NotContains(t, f.stderr.String(), "'<dir>'", "a placeholder stays bare")
			}},
		{name: "an empty release", args: []string{"sourcemaps", "list", "--project", "314", "--release", " "}, exit: gcxerrors.ExitUsageError},
		{name: "a negative limit", args: []string{"sourcemaps", "list", "--project", "314", "--limit", "-1"}, exit: gcxerrors.ExitUsageError,
			err: "invalid --limit -1: must be >= 0"},
		{name: "none says how to upload some", setup: none,
			args: []string{"sourcemaps", "list", "--project", "314", "-o", "json"}, calls: []string{route}, items: `[]`,
			stderr: "hint: No source maps in project 314; upload some: gcx error-tracking sourcemaps upsert --project 314 --release <release> -f <dir>"},
		{name: "none in JSON discovery prints no hint", setup: none,
			args: []string{"sourcemaps", "list", "--project", "314", "--json", "?"}, calls: []string{route}, check: noStderr},
		{name: "none in agent mode is a JSON hint", setup: func(f *fakeET) {
			none(f)
			agent.SetFlag(true)
		}, args: []string{"sourcemaps", "list", "--project", "314", "--release", "v9"}, calls: []string{route},
			items: `[]`,
			check: func(t *testing.T, _ string, _ error, _ []etCall) {
				t.Helper()
				agent.SetFlag(false)
				assert.JSONEq(t, `{"class":"hint","summary":"No source maps for release v9 in project 314; upload them","command":"gcx error-tracking sourcemaps upsert --project 314 --release v9 -f <dir>"}`, f.stderr.String())
			}},
		{name: "a bad project", args: []string{"sourcemaps", "list", "--project", "0"}, exit: gcxerrors.ExitUsageError},
	})
}

func TestSourcemapsDelete(t *testing.T) {
	t.Setenv("GCX_AUTO_APPROVE", "")
	os.Unsetenv("GCX_AUTO_APPROVE")

	f := newFakeET(t)
	const route = "DELETE projects/314/sourcemaps"
	f.reply("GET projects/314", 200, `{"id":314,"name":"Checkout API","stats":{"dailyEvents":[]}}`)
	f.reply(route, 200, `{"deleted":3}`)
	del := func(args ...string) []string {
		return append([]string{"sourcemaps", "delete", "--project", "314"}, args...)
	}
	mutation := func(changed bool, rest string) string {
		return `{"type":"gcx.mutation","schema_version":"1","action":"deleted","changed":` + strconv.FormatBool(changed) +
			`,"target":{"kind":"SourceMap","namespace":"stacks-123"},"project":{"id":314}` + rest + `}`
	}
	f.runCases(t, []cliCase{
		{name: "a release with --force", args: del("--release", "web@1.2/3 +b&x=y", "--force", "-o", "json"),
			calls: []string{route}, query: url.Values{"release": {"web@1.2/3 +b&x=y"}},
			json: mutation(true, `,"release":"web@1.2/3 +b&x=y","deleted":3`)},
		{name: "one file of a release", setup: func(f *fakeET) { f.reply(route, 200, `{"deleted":1}`) },
			args:  del("--release", "v1", "--file", "main.3f2a1c.js.map", "--force"),
			calls: []string{route}, query: url.Values{"release": {"v1"}, "file": {"main.3f2a1c.js.map"}},
			has: []string{"Deleted 1 source map of release v1 from project 314"}},
		{name: "nothing matched is a success that says so", setup: func(f *fakeET) { f.reply(route, 200, `{"deleted":0}`) },
			args: del("--release", "v9", "--force", "-o", "json"), calls: []string{route},
			json:   mutation(false, `,"release":"v9","deleted":0`),
			stderr: "No source map matched, so nothing was deleted; see the project's maps: gcx error-tracking sourcemaps list --project 314\n"},
		{name: "a declined prompt deletes nothing", stdin: "n\n", args: del("--release", "v1", "--file", "main.js.map", "-o", "json"),
			calls: []string{"GET projects/314"}, exit: gcxerrors.ExitCancelled,
			stderr: "Delete source map main.js.map of release v1 in Error Tracking project Checkout API (ID 314)?"},
		{name: "agent mode refuses without --force", setup: asAgent, args: del("--release", "v1", "-o", "json"),
			exit: gcxerrors.ExitUsageError, err: "destructive operation in agent mode: use --force to proceed"},
		{name: "a --file with a directory", args: del("--release", "v1", "--file", "assets/main.js.map", "--force"),
			exit: gcxerrors.ExitUsageError, err: "--file assets/main.js.map: a file name, without a directory"},
		{name: "an empty --release is refused before any call", args: del("--release", " ", "--force"),
			exit: gcxerrors.ExitUsageError, err: "--release must not be empty"},
		{name: "an empty --file does not widen to the release", args: del("--release", "v1", "--file", " ", "--force"),
			exit: gcxerrors.ExitUsageError, err: "--file must not be empty"},
		{name: "a 400 shows the server's message", setup: func(f *fakeET) {
			f.reply(route, http.StatusBadRequest, `{"error":{"code":"invalid_request","message":"release must not be empty"}}`)
		}, args: del("--release", "v1", "--force"), calls: []string{route},
			exit: gcxerrors.ExitGeneralError, err: "release must not be empty (HTTP 400)"},
	})
}

const nameStatusBody = `{"files":[{"file":"bad.js.map","names":"failed","reason":"the parser crashed"},{"file":"main.SODPO45Q.js.map","names":"ready"}]}`

func TestSourcemapsStatus(t *testing.T) {
	agent.SetFlag(false)
	f := newFakeET(t)
	const project, route = "GET projects/314", "GET projects/314/sourcemaps/status"
	f.reply(project, 200, `{"id":314,"name":"Checkout API","stats":{"dailyEvents":[]}}`)
	f.reply(route, 200, `{"files":[{"file":"bad.js.map","names":"failed","reason":"the parser crashed"},{"file":"main.SODPO45Q.js.map","names":"ready"}]}`)
	status := func(release string, args ...string) []string {
		return append([]string{"sourcemaps", "status", "--project", "314", "--release", release}, args...)
	}
	f.runCases(t, []cliCase{
		{name: "json lists each map with its names", args: status(" v1 a/b ", "-o", "json"), calls: []string{project, route}, query: url.Values{"release": {"v1 a/b"}},
			json: `{"items":[{"file":"bad.js.map","names":"failed","reason":"the parser crashed"},{"file":"main.SODPO45Q.js.map","names":"ready"}]}`},
		{name: "a table shows the reason, or a dash without one", args: status("v1", "-o", "table"), calls: []string{project, route},
			check: func(t *testing.T, out string, _ error, _ []etCall) {
				t.Helper()
				lines := strings.Split(strings.TrimSpace(out), "\n")
				require.Len(t, lines, 3)
				assert.Equal(t, []string{"FILE", "NAMES", "REASON"}, strings.Fields(lines[0]))
				assert.Equal(t, []string{"bad.js.map", "failed", "the", "parser", "crashed"}, strings.Fields(lines[1]))
				assert.Equal(t, []string{"main.SODPO45Q.js.map", "ready", "-"}, strings.Fields(lines[2]))
			}},
		{name: "a release without maps", setup: func(f *fakeET) {
			f.reply(route, 404, `{"error":{"message":"no source maps for this release"}}`)
		}, args: status("v9"), calls: []string{project, route}, exit: gcxerrors.ExitGeneralError,
			err: "Error Tracking has no source maps for release v9 in project Checkout API (ID 314)"},
		{name: "a missing project is not reported as a release without maps", setup: func(f *fakeET) {
			f.reply(project, 404, `{"error":{"message":"project not found"}}`)
		}, args: status("v1"), calls: []string{project}, exit: gcxerrors.ExitGeneralError,
			err: "Error Tracking has no project 314"},
		{name: "another failure keeps the server's message", setup: func(f *fakeET) {
			f.reply(route, 400, `{"error":{"message":"release is required"}}`)
		}, args: status("v1"), calls: []string{project, route}, exit: gcxerrors.ExitGeneralError,
			err: "release is required"},
		{name: "an empty release sends nothing", args: status(" "), exit: gcxerrors.ExitUsageError, err: "--release must not be empty"},
		{name: "a waiting map is shown at once without --wait", setup: func(f *fakeET) {
			f.reply(route, 200, waitingBody)
		}, args: status("v1", "-o", "json"), calls: []string{project, route}, json: `{"items":[{"file":"main.js.map","names":"waiting"}]}`},
		{name: "--wait asks again until no map is waiting", setup: func(f *fakeET) {
			var asked atomic.Int32
			f.handle(route, func(w http.ResponseWriter, _ *http.Request) {
				body := `{"files":[{"file":"main.js.map","names":"ready"}]}`
				if asked.Add(1) == 1 {
					body = waitingBody
				}
				w.Header().Set("Content-Type", "application/json")
				_, err := io.WriteString(w, body)
				assert.NoError(f.t, err)
			})
		}, args: status("v1", "--wait", "300ms", "-o", "json"), calls: []string{project, route, route}, json: `{"items":[{"file":"main.js.map","names":"ready"}]}`},
		{name: "--wait asks once more at the end, then fails when a map is still waiting", setup: func(f *fakeET) {
			f.reply(route, 200, waitingBody)
		}, args: status("v1", "--wait", "300ms"), calls: []string{project, route, route}, exit: gcxerrors.ExitGeneralError,
			err: "Source maps of release v1 in project Checkout API (ID 314) are still waiting for their names after 300ms"},
		{name: "--wait fails when a map's names failed", setup: func(f *fakeET) {
			f.reply(route, 200, nameStatusBody)
		}, args: status("v1", "--wait", "10m"), calls: []string{project, route}, exit: gcxerrors.ExitGeneralError,
			err: "Source maps of release v1 in project Checkout API (ID 314) have no method names: bad.js.map (the parser crashed)"},
		{name: "a negative --wait sends nothing", args: status("v1", "--wait", "-1s"), exit: gcxerrors.ExitUsageError, err: "invalid --wait -1s: must be >= 0"},
	})
}

const waitingBody = `{"files":[{"file":"main.js.map","names":"waiting"}]}`
