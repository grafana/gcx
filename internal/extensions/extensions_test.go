package extensions_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/extensions"
	"github.com/grafana/gcx/internal/extensions/extensionpb"
	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/go-plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

// testExt is testdata/testext built against the extsdk module.
//
//nolint:gochecknoglobals
var testExt string

// The test binary stands in for gcx when an extension runs a command.
func TestMain(m *testing.M) {
	if os.Getenv("FAKE_GCX") == "1" {
		os.Exit(fakeGCX())
	}
	if code := os.Getenv("FAKE_EXTENSION_EXIT"); code != "" {
		serveRawExtension(code)
		return
	}
	dir, err := os.MkdirTemp("", "gcx-testext-")
	if err != nil {
		panic(err)
	}
	testExt = filepath.Join(dir, exe("testext"))
	cmd := exec.CommandContext(context.Background(), "go", "build", "-o", testExt, ".")
	cmd.Dir = filepath.Join("testdata", "testext")
	if out, err := cmd.CombinedOutput(); err != nil {
		panic(fmt.Sprintf("build test extension: %v\n%s", err, out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func fakeGCX() int {
	if len(os.Args) > 1 && os.Args[1] == "big" {
		// Larger than any single gRPC message gcx accepts by default.
		_, _ = os.Stdout.Write(bytes.Repeat([]byte("x"), bigOutput))
		return 3
	}
	if len(os.Args) > 1 && os.Args[1] == "stream" {
		_, _ = os.Stdout.WriteString("ready\n")
		time.Sleep(10 * time.Second)
		return 0
	}
	if len(os.Args) > 1 && os.Args[1] == "denied" {
		_, _ = os.Stderr.WriteString("Error: denied\nSuggestion: log in again\n")
		return 1
	}
	if len(os.Args) > 1 && os.Args[1] == "fail" {
		_, _ = os.Stdout.WriteString(`{"error":{"summary":"boom","details":"it broke"}}`)
		return 4
	}
	out, err := json.Marshal(map[string]any{
		"args":    os.Args[1:],
		"context": os.Getenv("GCX_CONTEXT"),
		"config":  os.Getenv("GCX_CONFIG"),
		"agent":   os.Getenv("GCX_AGENT_MODE"),
	})
	if err != nil {
		return 1
	}
	_, _ = os.Stdout.Write(append(out, '\n'))
	return 0
}

const bigOutput = 70 << 20

// serveRawExtension serves the extension protocol without the SDK, as an
// extension in another language would, and reports code from Run.
func serveRawExtension(code string) {
	n, err := strconv.Atoi(code)
	if err != nil {
		panic(err)
	}
	plugin.Serve(&plugin.ServeConfig{
		HandshakeConfig: plugin.HandshakeConfig{ProtocolVersion: 1, MagicCookieKey: "GCX_EXTENSION", MagicCookieValue: "gcx-extension"},
		Plugins:         map[string]plugin.Plugin{"extension": rawExtension{code: int32(n)}}, //nolint:gosec // test-controlled codes
		GRPCServer:      plugin.DefaultGRPCServer,
		Logger:          hclog.NewNullLogger(),
	})
}

type rawExtension struct {
	plugin.NetRPCUnsupportedPlugin
	extensionpb.UnimplementedExtensionServer

	code int32
}

func (r rawExtension) GRPCServer(_ *plugin.GRPCBroker, s *grpc.Server) error {
	extensionpb.RegisterExtensionServer(s, r)
	return nil
}

func (rawExtension) GRPCClient(context.Context, *plugin.GRPCBroker, *grpc.ClientConn) (any, error) {
	return nil, errors.New("not a host")
}

func (r rawExtension) Run(context.Context, *extensionpb.RunRequest) (*extensionpb.RunResponse, error) {
	return &extensionpb.RunResponse{ExitCode: r.code}, nil
}

func exe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

func writeManifest(t *testing.T, dir, body string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, extensions.ManifestFile), []byte(body), 0o600))
}

func newStore(t *testing.T) *extensions.Store {
	t.Helper()
	return &extensions.Store{Dir: filepath.Join(t.TempDir(), "extensions"), GCXVersion: "1.0.0", HTTPClient: http.DefaultClient}
}

// localExtension creates a source directory whose manifest points at the
// built test extension.
func localExtension(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	data, err := os.ReadFile(testExt)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, exe("testext")), data, 0o755)) //nolint:gosec // test executable
	writeManifest(t, dir, fmt.Sprintf(`name: %s
version: 0.1.0
description: test extension
platforms:
  - os: "*"
    arch: "*"
    path: %s
`, name, exe("testext")))
	return dir
}

func TestLocalInstallListUninstall(t *testing.T) {
	store := newStore(t)
	src := localExtension(t, "hello")

	ext, err := store.Install(t.Context(), src)
	require.NoError(t, err)
	assert.Equal(t, "hello", ext.Name)
	assert.True(t, ext.Local)
	assert.Equal(t, filepath.Join(src, exe("testext")), ext.Executable)

	_, err = store.Install(t.Context(), src)
	require.ErrorContains(t, err, "already installed")

	list, err := store.List()
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, *ext, list[0])

	results, err := store.Update(t.Context(), nil)
	require.NoError(t, err)
	assert.Equal(t, []extensions.UpdateResult{{Name: "hello", From: "0.1.0", To: "0.1.0", Status: extensions.StatusSkipped}}, results)

	require.NoError(t, os.Mkdir(filepath.Join(store.Dir, "not-an-extension"), 0o755))
	list, err = store.List()
	require.NoError(t, err)
	assert.Len(t, list, 1, "directories without a record are skipped")

	_, err = store.Uninstall("hello")
	require.NoError(t, err)
	assert.FileExists(t, ext.Executable, "a local install's source is left untouched")
	_, err = store.Get("hello")
	require.ErrorIs(t, err, extensions.ErrNotInstalled)
}

func TestInstallReplacesDirectoryWithoutRecord(t *testing.T) {
	store := newStore(t)
	src := localExtension(t, "hello")
	require.NoError(t, os.MkdirAll(filepath.Join(store.Dir, "hello"), 0o755))

	ext, err := store.Install(t.Context(), src)
	require.NoError(t, err)
	got, err := store.Get("hello")
	require.NoError(t, err)
	assert.Equal(t, ext, got)
}

func TestInstallRejectsInvalidManifests(t *testing.T) {
	sum := strings.Repeat("a", 64)
	tests := []struct {
		name     string
		manifest string
		err      string
	}{
		{"unknown field", "name: x\nversion: 1.0.0\nplatform: []\n", "unknown field"},
		{"bad name", "name: Hello\nversion: 1.0.0\nplatforms: [{os: '*', arch: '*', path: x}]\n", "must start with a lowercase letter"},
		{"reserved name", "name: list\nversion: 1.0.0\nplatforms: [{os: '*', arch: '*', path: x}]\n", "reserved"},
		{"name reserved for a future verb", "name: search\nversion: 1.0.0\nplatforms: [{os: '*', arch: '*', path: x}]\n", "reserved"},
		{"bad version", "name: x\nversion: latest\nplatforms: [{os: '*', arch: '*', path: x}]\n", "not a semantic version"},
		{"no platforms", "name: x\nversion: 1.0.0\n", "at least one platform"},
		{"url and path", "name: x\nversion: 1.0.0\nplatforms: [{os: linux, arch: amd64, path: x, url: 'https://e/x', sha256: " + sum + "}]\n", "exactly one of url and path"},
		{"http url", "name: x\nversion: 1.0.0\nplatforms: [{os: linux, arch: amd64, url: 'http://e/x', sha256: " + sum + "}]\n", "https"},
		{"malformed checksum", "name: x\nversion: 1.0.0\nplatforms: [{os: linux, arch: amd64, url: 'https://e/x', sha256: abc}]\n", "sha256"},
		{"archive without bin", "name: x\nversion: 1.0.0\nplatforms: [{os: linux, arch: amd64, url: 'https://e/x.tar.gz', sha256: " + sum + "}]\n", "bin is required"},
		{"bin named like the record", "name: x\nversion: 1.0.0\nplatforms: [{os: linux, arch: amd64, url: 'https://e/x.zip', sha256: " + sum + ", bin: dir/extension.json}]\n", "bin cannot be named"},
		{"bin named like the record in another case", "name: x\nversion: 1.0.0\nplatforms: [{os: linux, arch: amd64, url: 'https://e/x.zip', sha256: " + sum + ", bin: Extension.JSON}]\n", "bin cannot be named"},
		{"bin with a backslash", "name: x\nversion: 1.0.0\nplatforms: [{os: windows, arch: amd64, url: 'https://e/x', sha256: " + sum + ", bin: '..\\..\\x.exe'}]\n", "bin must use /"},
		{"wildcard release", "name: x\nversion: 1.0.0\nplatforms: [{os: '*', arch: '*', url: 'https://e/x', sha256: " + sum + "}]\n", "must name an os and arch"},
		{"newer gcx", "name: x\nversion: 1.0.0\nminGCXVersion: 2.0.0\nplatforms: [{os: '*', arch: '*', path: x}]\n", "requires gcx 2.0.0"},
		{"newer gcx with a field it doesn't know", "name: x\nversion: 1.0.0\nminGCXVersion: 2.0.0\nsignature: abc\nplatforms: [{os: '*', arch: '*', path: x}]\n", "requires gcx 2.0.0"},
		{"no local path", "name: x\nversion: 1.0.0\nplatforms: [{os: plan9, arch: amd64, path: x}]\n", "no local path"},
		{"missing executable", "name: x\nversion: 1.0.0\nplatforms: [{os: '*', arch: '*', path: x}]\n", "build it first"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeManifest(t, dir, tt.manifest)
			_, err := newStore(t).Install(t.Context(), dir)
			require.ErrorContains(t, err, tt.err)
		})
	}
}

func TestInstallRejectsUnencryptedSources(t *testing.T) {
	for _, source := range []string{"http://example.com/ext.git", "git://example.com/ext.git", "./does-not-exist"} {
		_, err := newStore(t).Install(t.Context(), source)
		require.ErrorContains(t, err, "neither a local directory nor a git URL", source)
	}
}

func TestDefaultDir(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "/data")
	dir, err := extensions.DefaultDir()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join("/data", "gcx", "extensions"), dir)

	// Without a data home, a relative directory would make gcx run whatever
	// extension the working directory holds.
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	_, err = extensions.DefaultDir()
	require.ErrorContains(t, err, "cannot determine the data directory")
}

func TestInstallRejectsCredentialsInSource(t *testing.T) {
	for _, source := range []string{
		"https://alice:s3cr3t@git.example.com/team/ext.git",
		"https://s3cr3t@github.com/example/ext.git",
		"ssh://git:s3cr3t@git.example.com/team/ext.git",
	} {
		_, err := newStore(t).Install(t.Context(), source)
		require.ErrorIs(t, err, extensions.ErrInvalidSource, source)
		require.ErrorContains(t, err, "must not contain credentials", source)
		assert.NotContains(t, err.Error(), "s3cr3t", source)
	}
}

// releaseRepo is a git repository whose tags publish the test extension
// through a TLS server.
type releaseRepo struct {
	t      *testing.T
	dir    string
	server *httptest.Server
	files  map[string][]byte
	// base prefixes artifact URLs in the manifest; it defaults to server's URL.
	base string
}

func newReleaseRepo(t *testing.T) *releaseRepo {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	// Keep the developer's git config (signing, hooks) out of the test.
	empty := filepath.Join(t.TempDir(), "gitconfig")
	require.NoError(t, os.WriteFile(empty, nil, 0o600))
	t.Setenv("GIT_CONFIG_GLOBAL", empty)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	r := &releaseRepo{t: t, dir: t.TempDir(), files: map[string][]byte{}}
	r.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		data, ok := r.files[req.URL.Path]
		if !ok {
			http.NotFound(w, req)
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(r.server.Close)
	r.base = r.server.URL
	r.git("init", "--quiet")
	return r
}

func (r *releaseRepo) url() string {
	path := filepath.ToSlash(r.dir)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path // file:///C:/...
	}
	return "file://" + path
}

func (r *releaseRepo) git(args ...string) {
	r.t.Helper()
	cmd := exec.CommandContext(r.t.Context(), "git", append([]string{"-c", "user.name=test", "-c", "user.email=test@example.com"}, args...)...) //nolint:gosec // test-controlled arguments
	cmd.Dir = r.dir
	out, err := cmd.CombinedOutput()
	require.NoError(r.t, err, string(out))
}

// noChecksum makes release leave sha256 out of the manifest.
const noChecksum = "none"

// release tags version with a manifest whose artifact is a tar.gz holding
// the test extension. sum overrides the artifact's checksum when set.
func (r *releaseRepo) release(version, sum string) {
	r.t.Helper()
	r.releaseArtifact(version, "hello.tar.gz", tarGz(r.t, archiveBin), archiveBin, sum)
}

// archiveBin is the test extension's path inside release archives.
var archiveBin = "bin/" + exe("hello") //nolint:gochecknoglobals

// releaseArtifact tags version with a manifest whose release for this
// platform is data, served as file. bin is the executable's path inside an
// archive, or "" for a bare executable.
func (r *releaseRepo) releaseArtifact(version, file string, data []byte, bin, sum string) {
	r.t.Helper()
	path := "/" + version + "/" + file
	r.files[path] = data
	checksum := ""
	switch sum {
	case "":
		digest := sha256.Sum256(data)
		checksum = fmt.Sprintf("    sha256: %q\n", hex.EncodeToString(digest[:]))
	case noChecksum:
	default:
		checksum = fmt.Sprintf("    sha256: %q\n", sum)
	}
	if bin != "" {
		bin = "    bin: " + bin + "\n"
	}
	writeManifest(r.t, r.dir, fmt.Sprintf(`name: hello
version: %s
platforms:
  - os: %s
    arch: %s
    url: %s%s
%s%s`, strings.TrimPrefix(version, "v"), runtime.GOOS, runtime.GOARCH, r.base, path, checksum, bin))
	r.git("add", ".")
	r.git("commit", "--quiet", "-m", version)
	r.git("tag", version)
}

func testExtBytes(t *testing.T) []byte {
	t.Helper()
	bin, err := os.ReadFile(testExt)
	require.NoError(t, err)
	return bin
}

func tarGz(t *testing.T, name string) []byte {
	t.Helper()
	bin := testExtBytes(t)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(bin)), Typeflag: tar.TypeReg}))
	_, err := tw.Write(bin)
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return buf.Bytes()
}

func zipArchive(t *testing.T, name string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	hdr := &zip.FileHeader{Name: name, Method: zip.Deflate}
	hdr.SetMode(0o755)
	w, err := zw.CreateHeader(hdr)
	require.NoError(t, err)
	_, err = w.Write(testExtBytes(t))
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func TestGitInstallReleaseFormats(t *testing.T) {
	tests := []struct {
		name, file, bin string
		data            func(*testing.T) []byte
	}{
		{"tar.gz", "hello.tar.gz", archiveBin, func(t *testing.T) []byte { t.Helper(); return tarGz(t, archiveBin) }},
		{"zip", "hello.zip", archiveBin, func(t *testing.T) []byte { t.Helper(); return zipArchive(t, archiveBin) }},
		{"bare executable", exe("hello"), "", testExtBytes},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := newReleaseRepo(t)
			repo.releaseArtifact("v0.1.0", tt.file, tt.data(t), tt.bin, noChecksum)
			store := newStore(t)
			store.HTTPClient = repo.server.Client()

			ext, err := store.Install(t.Context(), repo.url())
			require.NoError(t, err)
			assertRuns(t, ext)
		})
	}
}

func TestGitInstallRejectsCorruptTarGz(t *testing.T) {
	data := tarGz(t, archiveBin)
	data[len(data)-8] ^= 0xff // the CRC-32 in gzip's trailer, checked only at the end of the stream
	repo := newReleaseRepo(t)
	repo.releaseArtifact("v0.1.0", "hello.tar.gz", data, archiveBin, noChecksum)
	store := newStore(t)
	store.HTTPClient = repo.server.Client()

	_, err := store.Install(t.Context(), repo.url())
	require.ErrorContains(t, err, "gzip: invalid checksum")
	list, err := store.List()
	require.NoError(t, err)
	assert.Empty(t, list, "a failed install leaves nothing behind")
}

func TestGitInstallAndUpdate(t *testing.T) {
	repo := newReleaseRepo(t)
	repo.release("v0.1.0", "")
	repo.release("v0.2.0-rc.1", "")
	store := newStore(t)
	store.HTTPClient = repo.server.Client()

	ext, err := store.Install(t.Context(), repo.url())
	require.NoError(t, err)
	assert.Equal(t, "0.1.0", ext.Version, "pre-releases are not installed")
	assert.Equal(t, "v0.1.0", ext.Tag)
	assert.Len(t, ext.Commit, 40)
	assert.Equal(t, filepath.Join(store.Dir, "hello", exe("hello")), ext.Executable)
	assertRuns(t, ext)

	results, err := store.Update(t.Context(), []string{"hello"})
	require.NoError(t, err)
	assert.Equal(t, extensions.StatusUpToDate, results[0].Status)

	repo.release("v0.2.0", "")
	results, err = store.Update(t.Context(), nil)
	require.NoError(t, err)
	assert.Equal(t, []extensions.UpdateResult{{Name: "hello", From: "0.1.0", To: "0.2.0", Status: extensions.StatusUpdated}}, results)
	ext, err = store.Get("hello")
	require.NoError(t, err)
	assert.Equal(t, "v0.2.0", ext.Tag)
	assertRuns(t, ext)

	repo.git("tag", "-d", "v0.2.0")
	results, err = store.Update(t.Context(), nil)
	require.NoError(t, err)
	assert.Equal(t, extensions.StatusUpToDate, results[0].Status, "a deleted tag does not downgrade")
}

func TestUpdateContinuesAfterFailure(t *testing.T) {
	store := newStore(t)
	repo := newReleaseRepo(t)
	repo.release("v0.1.0", "")
	store.HTTPClient = repo.server.Client()
	_, err := store.Install(t.Context(), repo.url())
	require.NoError(t, err)
	_, err = store.Install(t.Context(), localExtension(t, "local"))
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(repo.dir))

	results, err := store.Update(t.Context(), nil)
	require.NoError(t, err)
	require.Len(t, results, 2)
	assert.Equal(t, extensions.StatusFailed, results[0].Status)
	assert.NotEmpty(t, results[0].Error)
	assert.Equal(t, extensions.StatusSkipped, results[1].Status)
	ext, err := store.Get("hello")
	require.NoError(t, err)
	assertRuns(t, ext)
}

func TestGitInstallVerifiesChecksum(t *testing.T) {
	repo := newReleaseRepo(t)
	repo.release("v0.1.0", strings.Repeat("0", 64))
	store := newStore(t)
	store.HTTPClient = repo.server.Client()

	_, err := store.Install(t.Context(), repo.url())
	require.ErrorContains(t, err, "checksum mismatch")
	list, err := store.List()
	require.NoError(t, err)
	assert.Empty(t, list, "a failed install leaves nothing behind")
}

func TestGitInstallWithoutChecksum(t *testing.T) {
	repo := newReleaseRepo(t)
	repo.release("v0.1.0", noChecksum)
	store := newStore(t)
	store.HTTPClient = repo.server.Client()

	ext, err := store.Install(t.Context(), repo.url())
	require.NoError(t, err)
	assertRuns(t, ext)
}

// githubServer stands in for github.com, api.github.com and GitHub's asset
// host, serving data as a private release asset of example/hello.
func githubServer(t *testing.T, data []byte) *http.Client {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		switch r.Host + r.URL.Path {
		case "api.github.com/repos/example/hello/releases/tags/v0.1.0":
			switch auth {
			case "Bearer test-token":
			case "Bearer expired-token":
				http.Error(w, "Bad credentials", http.StatusUnauthorized)
				return
			default:
				http.NotFound(w, r)
				return
			}
			_, _ = io.WriteString(w, `{"assets":[{"name":"hello.tar.gz","url":"https://api.github.com/repos/example/hello/releases/assets/1"}]}`)
		case "api.github.com/repos/example/hello/releases/assets/1":
			if auth != "Bearer test-token" || r.Header.Get("Accept") != "application/octet-stream" {
				http.NotFound(w, r)
				return
			}
			http.Redirect(w, r, "https://assets.example.com/signed", http.StatusFound)
		case "assets.example.com/signed":
			if auth != "" {
				http.Error(w, "token sent to the asset host", http.StatusBadRequest)
				return
			}
			_, _ = w.Write(data)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	client := srv.Client()
	inner := client.Transport
	client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		req = req.Clone(req.Context())
		req.Host = req.URL.Host
		req.URL.Host = srv.Listener.Addr().String()
		return inner.RoundTrip(req)
	})
	return client
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestGitInstallPrivateGitHubRelease(t *testing.T) {
	tests := []struct {
		name, token, err string
		is               error
	}{
		{name: "with token", token: "test-token"},
		{name: "without token", err: "example/hello may be private", is: extensions.ErrNoGitHubToken},
		{name: "token without access", token: "other-token", err: "find release v0.1.0 of example/hello: 404 Not Found", is: extensions.ErrDownload},
		{name: "rejected token", token: "expired-token", err: "401 Unauthorized", is: extensions.ErrGitHubAuth},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := newReleaseRepo(t)
			repo.base = "https://github.com/example/hello/releases/download"
			repo.releaseArtifact("v0.1.0", "hello.tar.gz", tarGz(t, archiveBin), archiveBin, "")
			t.Setenv("GH_TOKEN", tt.token)
			t.Setenv("GITHUB_TOKEN", "")
			store := newStore(t)
			store.HTTPClient = githubServer(t, tarGz(t, archiveBin))

			ext, err := store.Install(t.Context(), repo.url())
			if tt.err != "" {
				require.ErrorIs(t, err, extensions.ErrDownload)
				require.ErrorIs(t, err, tt.is)
				require.ErrorContains(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			assertRuns(t, ext)
		})
	}
}

func TestGitInstallReportsMissingArtifact(t *testing.T) {
	repo := newReleaseRepo(t)
	repo.release("v0.1.0", "")
	delete(repo.files, "/v0.1.0/hello.tar.gz")
	store := newStore(t)
	store.HTTPClient = repo.server.Client()

	_, err := store.Install(t.Context(), repo.url())
	require.ErrorIs(t, err, extensions.ErrDownload)
	require.ErrorContains(t, err, "/v0.1.0/hello.tar.gz: 404 Not Found")
	assert.NotContains(t, err.Error(), "credentials", "a missing artifact is not an auth problem")
}

func TestGitInstallRequiresReleaseTag(t *testing.T) {
	repo := newReleaseRepo(t)
	writeManifest(t, repo.dir, "name: hello\n")
	repo.git("add", ".")
	repo.git("commit", "--quiet", "-m", "init")

	_, err := newStore(t).Install(t.Context(), repo.url())
	require.ErrorContains(t, err, "no release tags")
}

func assertRuns(t *testing.T, ext *extensions.Extension) {
	t.Helper()
	var stdout bytes.Buffer
	code, err := ext.Run(t.Context(), extensions.RunOptions{Args: []string{"echo", "hi"}, Stdout: &stdout, Stderr: &bytes.Buffer{}})
	require.NoError(t, err)
	assert.Equal(t, 0, code)
	assert.Equal(t, "[hi]\n", stdout.String())
}

func TestRun(t *testing.T) {
	t.Setenv("FAKE_GCX", "1")
	defer agent.SetFlag(agent.IsAgentMode())
	agent.SetFlag(true) // as with --agent, which children cannot see
	gcx, err := os.Executable()
	require.NoError(t, err)
	store := newStore(t)
	ext, err := store.Install(t.Context(), localExtension(t, "hello"))
	require.NoError(t, err)

	tests := []struct {
		name   string
		args   []string
		code   int
		stdout string
		stderr string
	}{
		{name: "output", args: []string{"echo", "a", "--b"}, stdout: "[a --b]\n", stderr: "to stderr\n"},
		{name: "exit code", args: []string{"exit", "3"}, code: 3},
		{name: "agent mode", args: []string{"agent"}, stdout: "true\n"},
		{name: "session", args: []string{"session"}, stdout: "true prod https://example.grafana.net\n"},
		{name: "exit code out of range", args: []string{"exit", "300"}, code: 1},
		{
			name:   "gcx command",
			args:   []string{"gcx", "resources", "get", "dashboards"},
			stdout: `{"agent":"true","args":["resources","get","dashboards","--output","json"],"config":"/tmp/gcx.yaml","context":"prod"}` + "\n",
		},
		{name: "gcx command fails", args: []string{"gcx", "fail"}, code: 4, stderr: "Error: boom: it broke\n"},
		{name: "large gcx output", args: []string{"size", "big"}, stdout: fmt.Sprintf("%d 3\n", bigOutput)},
		{name: "streamed gcx output", args: []string{"stream", "stream"}, stdout: "streamed\n"},
		{name: "streamed gcx failure", args: []string{"stream-fail", "denied"}, code: 1, stderr: "Error: denied\nSuggestion: log in again\nError: denied\n"},
		{name: "output before returning", args: []string{"flood"}, code: 1, stdout: strings.Repeat("x", 2<<20) + "END\n", stderr: "Error: after output\n"},
		{name: "stack request", args: []string{"http", "", "/api/health", ""}, stdout: "200 -1 GET  yes \n"},
		{name: "stack request with a body", args: []string{"http", "post", "/api/health", `{"x":1}`}, stdout: "200 -1 POST application/json yes {\"x\":1}\n"},
		{name: "stack request body defaults to POST", args: []string{"http", "", "/api/health", "{}"}, stdout: "200 -1 POST application/json yes {}\n"},
		{name: "stack redirect", args: []string{"http", "", "/moved", ""}, stdout: "200 -1 GET  yes \n"},
		{name: "stack redirect to another host", args: []string{"http", "", "/elsewhere", ""}, stdout: "302 -1 \n"},
		{name: "stack error status", args: []string{"http", "", "/missing", ""}, stdout: "404 -1 {\"message\":\"not found\"}\n"},
		{name: "stack stream", args: []string{"http-stream", "/events"}, stdout: "streamed data: 1\nhttp: invalid Read on closed Body\n"},
		{name: "stack request method", args: []string{"http", "FETCH", "/api/health", ""}, code: 1, stderr: "Error: method \"FETCH\" is not one of GET, POST, PUT, PATCH, DELETE, HEAD, OPTIONS, TRACE\n"},
		{name: "empty stack path", args: []string{"http", "", "", ""}, code: 1, stderr: "Error: path is empty\n"},
		{name: "absolute stack URL", args: []string{"http", "", "https://example.com/api/health", ""}, code: 1, stderr: "Error: path \"https://example.com/api/health\" is not relative to the stack\n"},
	}
	stack := fakeStack(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code, err := ext.Run(t.Context(), extensions.RunOptions{
				Args: tt.args, GCX: gcx, Context: "prod", ConfigFile: "/tmp/gcx.yaml",
				Interactive: true, ContextName: "prod", Server: "https://example.grafana.net",
				Stdout: &stdout, Stderr: &stderr, GrafanaConfig: stack,
			})
			require.NoError(t, err)
			assert.Equal(t, tt.code, code)
			assert.Equal(t, tt.stdout, stdout.String())
			assert.Equal(t, tt.stderr, stderr.String())
		})
	}
}

// fakeStack serves a Grafana stack that requires a bearer token, and returns
// a loader for its config.
func fakeStack(t *testing.T) func(context.Context) (config.NamespacedRESTConfig, error) {
	t.Helper()
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("a redirect reached another host")
	}))
	t.Cleanup(other.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/health":
			body, _ := io.ReadAll(r.Body)
			_, _ = fmt.Fprintf(w, "%s %s %s %s", r.Method, r.Header.Get("Content-Type"), r.Header.Get("X-Test"), body)
		case "/moved":
			http.Redirect(w, r, "/api/health", http.StatusFound)
		case "/elsewhere":
			w.Header().Set("Location", other.URL)
			w.WriteHeader(http.StatusFound)
		case "/events":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: 1\n\n"))
			_ = http.NewResponseController(w).Flush()
			<-r.Context().Done()
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"not found"}`))
		}
	}))
	t.Cleanup(srv.Close)
	return func(context.Context) (config.NamespacedRESTConfig, error) {
		cfg := config.NamespacedRESTConfig{}
		cfg.Host = srv.URL
		cfg.BearerToken = "test-token"
		return cfg, nil
	}
}

func TestRunClampsExitCodes(t *testing.T) {
	self, err := os.Executable()
	require.NoError(t, err)
	ext := &extensions.Extension{Name: "raw", Executable: self}
	for reported, want := range map[int]int{3: 3, 255: 255, 256: 1, 512: 1, -1: 1} {
		t.Run(strconv.Itoa(reported), func(t *testing.T) {
			t.Setenv("FAKE_EXTENSION_EXIT", strconv.Itoa(reported))
			code, err := ext.Run(t.Context(), extensions.RunOptions{Stdout: io.Discard, Stderr: io.Discard})
			require.NoError(t, err)
			assert.Equal(t, want, code)
		})
	}
}

func TestRunCancellation(t *testing.T) {
	ext, err := newStore(t).Install(t.Context(), localExtension(t, "hello"))
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = ext.Run(ctx, extensions.RunOptions{Args: []string{"wait"}, Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(start), 5*time.Second)
}
