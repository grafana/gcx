package root_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// Agent output contract conformance smoke test (docs/design/output.md#declare-the-output-protocol):
// runs a freshly built gcx binary against offline-runnable commands and
// asserts, per protocol class:
//
//   - finite: stdout parses as EXACTLY ONE JSON value followed by EOF —
//     on success and on failure (in-band error), with the exit code
//     agreeing with the outcome;
//   - explicit -o overrides win over the agent-mode default;
//   - stdin is closed for every invocation, so any surviving interactive
//     prompt hangs and fails the test by timeout rather than passing
//     silently.
//
// Backend-dependent commands are covered by per-package tests with fakes;
// this suite pins the end-to-end wiring (BindFlags override, reportError,
// EmittedError suppression) that unit tests cannot see.

var (
	buildOnce sync.Once //nolint:gochecknoglobals // shared across subtests
	buildPath string    //nolint:gochecknoglobals
	errBuild  error     //nolint:gochecknoglobals
)

// TestMain removes the shared conformance binary after the package's tests
// finish — sync.Once keeps it alive across subtests, so t.TempDir cleanup
// cannot own it (see buildGcx), and without this every test run would leak
// a full gcx binary in TMPDIR.
func TestMain(m *testing.M) {
	code := m.Run()
	if buildPath != "" {
		_ = os.RemoveAll(filepath.Dir(buildPath))
	}
	os.Exit(code)
}

// buildGcx builds the gcx binary once per test run — always fresh, never
// trusting a stale bin/gcx.
func buildGcx(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		// Not t.TempDir(): that directory is deleted when the first test to
		// build finishes, while sync.Once keeps serving the path to later
		// tests — they would run a vanished binary.
		dir, err := os.MkdirTemp("", "gcx-conformance-*") //nolint:usetesting // see above
		if err != nil {
			errBuild = err
			return
		}
		bin := filepath.Join(dir, "gcx")
		if runtime.GOOS == "windows" {
			bin += ".exe"
		}
		// Repo root is two levels up from cmd/gcx/root.
		cmd := exec.CommandContext(context.Background(), "go", "build", "-buildvcs=false", "-o", bin, "../../../cmd/gcx/")
		out, err := cmd.CombinedOutput()
		if err != nil {
			errBuild = errors.New("building gcx: " + err.Error() + "\n" + string(out))
			return
		}
		buildPath = bin
	})
	if errBuild != nil {
		t.Fatalf("%v", errBuild)
	}
	return buildPath
}

func conformanceEnv(home string) []string {
	return []string{
		"HOME=" + home,
		"USERPROFILE=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".state"),
		// swept commands run for real: agent prune deletes from os.TempDir(),
		// so the host temp dir must not leak in
		"TMPDIR=" + home,
		"TEMP=" + home,
		"TMP=" + home,
		"PATH=" + os.Getenv("PATH"),
		// This is a production binary. The Go test Keychain guard does not apply.
		"GCX_KEYCHAIN=off",
		"GCX_AGENT_MODE=1",
		"GCX_TELEMETRY=off",
		"DO_NOT_TRACK=1",
	}
}

// runGcx runs the built binary with agent mode enabled, an isolated HOME and
// XDG environment, telemetry off, and stdin closed. It returns stdout and the
// exit code; stderr is captured only to keep it out of stdout.
func runGcx(t *testing.T, args ...string) (string, int) {
	t.Helper()
	stdout, _, code := runGcxStreams(t, args...)
	return stdout, code
}

// runGcxStreams runs runGcx's isolated binary and returns stdout and stderr
// separately along with the exit code.
func runGcxStreams(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	bin := buildGcx(t)

	cmd := exec.CommandContext(context.Background(), bin, args...)
	cmd.Env = conformanceEnv(t.TempDir())
	cmd.Stdin = nil // exec: /dev/null — a surviving prompt reads EOF, never blocks on us

	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	code := 0
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		code = exitErr.ExitCode()
	} else if err != nil {
		t.Fatalf("running gcx %v: %v", args, err)
	}
	return outBuf.String(), errBuf.String(), code
}

// assertOneJSONValue decodes stdout and fails unless it holds exactly one
// JSON value followed by EOF.
func assertOneJSONValue(t *testing.T, stdout string) any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(stdout))
	var first any
	if err := dec.Decode(&first); err != nil {
		t.Fatalf("stdout is not a JSON value: %v\nstdout:\n%s", err, stdout)
	}
	var second any
	if err := dec.Decode(&second); !errors.Is(err, io.EOF) {
		t.Fatalf("stdout must contain exactly one JSON value; second decode = %v\nstdout:\n%s", err, stdout)
	}
	return first
}

// Both subprocess helpers must keep test credentials out of the host Keychain.
func TestAgentConformance_CredentialWritesStayInTemporaryConfig(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the gcx binary; skipped with -short")
	}

	for _, tc := range []struct {
		name     string
		isolated bool
	}{
		{name: "runGcx"},
		{name: "runGcxIsolated", isolated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			contents := []byte("version: 1\nstacks:\n  test:\n    grafana:\n      server: https://example.invalid\n")
			if err := os.WriteFile(path, contents, 0o600); err != nil {
				t.Fatal(err)
			}
			const token = "synthetic-conformance-token"
			args := []string{"config", "set", "--config", path, "stacks.test.grafana.token", token}
			var stdout string
			var code int
			if tc.isolated {
				var timedOut bool
				stdout, code, timedOut = runGcxIsolated(t, buildGcx(t), args)
				if timedOut {
					t.Fatal("credential write timed out")
				}
			} else {
				stdout, code = runGcx(t, args...)
			}
			if code != 0 {
				t.Fatalf("credential write failed: exit %d; stdout: %s", code, stdout)
			}
			assertOneJSONValue(t, stdout)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(raw, []byte(token)) {
				t.Fatal("test credential must stay in the temporary config as plaintext")
			}
			if bytes.Contains(raw, []byte("keychain:gcx:")) {
				t.Fatal("test credential must not reach the credential store")
			}
		})
	}
}

func TestAgentConformance_FiniteCommandsEmitOneJSONValue(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the gcx binary; skipped with -short")
	}

	// Offline-runnable finite commands: success paths.
	successCases := []struct {
		name string
		args []string
	}{
		{name: "providers list", args: []string{"providers", "list"}},
		{name: "commands catalog", args: []string{"commands"}},
		{name: "command search", args: []string{"commands", "search", "query metrics"}},
		{name: "empty command search", args: []string{"commands", "search", "zzzxxyyqq"}},
		{name: "skills list", args: []string{"agent", "skills", "list"}},
		{name: "dev lint list-rules", args: []string{"dev", "lint", "list-rules"}},
	}
	for _, tc := range successCases {
		t.Run(tc.name, func(t *testing.T) {
			stdout, code := runGcx(t, tc.args...)
			if code != 0 {
				t.Fatalf("exit code = %d, want 0\nstdout:\n%s", code, stdout)
			}
			assertOneJSONValue(t, stdout)
		})
	}
}

func TestAgentConformance_FailuresAreOneInBandErrorDocument(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the gcx binary; skipped with -short")
	}

	// A command that fails without a backend: no config context exists in
	// the isolated HOME, so a server-dependent command fails fast. The
	// contract: stdout still carries exactly one JSON value (the in-band
	// error document with discriminators) and the exit code is non-zero.
	stdout, code := runGcx(t, "datasources", "list")
	if code == 0 {
		t.Fatalf("expected non-zero exit code without a configured context\nstdout:\n%s", stdout)
	}
	doc := assertOneJSONValue(t, stdout)
	obj, ok := doc.(map[string]any)
	if !ok {
		t.Fatalf("error document is %T, want object", doc)
	}
	if obj["type"] != "gcx.error" {
		t.Fatalf("error document type = %v, want gcx.error", obj["type"])
	}
	errField, ok := obj["error"].(map[string]any)
	if !ok {
		t.Fatal("error document missing error object")
	}
	exitCode, ok := errField["exitCode"].(float64)
	if !ok {
		t.Fatalf("in-band exitCode = %v (%T), want number", errField["exitCode"], errField["exitCode"])
	}
	if int(exitCode) != code {
		t.Fatalf("in-band exitCode %v disagrees with process exit code %d", errField["exitCode"], code)
	}
}

// Late jq errors must emit only the error document, even after spilling.
func TestAgentConformance_JQAgentsRuntimeError(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the gcx binary; skipped with -short")
	}
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(configFile, []byte("version: 1\ncontexts: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{`1, error("boom")`, `("x" * 102400), error("boom")`} {
		t.Run(query, func(t *testing.T) {
			stdout, code := runGcx(t, "config", "list-contexts", "--config", configFile,
				"--jq", query, "-o", "agents")
			if code == 0 {
				t.Fatalf("expected runtime failure, got success:\n%s", stdout)
			}
			obj, ok := assertOneJSONValue(t, stdout).(map[string]any)
			if !ok || obj["type"] != "gcx.error" {
				t.Fatalf("expected gcx.error, got:\n%s", stdout)
			}
			errField, ok := obj["error"].(map[string]any)
			if !ok || errField["exitCode"] != float64(code) {
				t.Fatalf("error exit code disagrees with process code %d:\n%s", code, stdout)
			}
			if !strings.Contains(stdout, "boom") {
				t.Fatalf("runtime error was lost:\n%s", stdout)
			}
		})
	}
}

// TestAgentConformance_InvalidStackSlugIsUsageError pins the client-side slug
// validation added for issue #950: an invalid slug fails before the dry-run
// preview with a single gcx.error document and a usage exit code, in both the
// process status and the in-band payload.
func TestAgentConformance_InvalidStackSlugIsUsageError(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the gcx binary; skipped with -short")
	}

	stdout, code := runGcx(t, "cloud", "stacks", "create", "--org", "example-org",
		"--name", "t", "--slug", "my-gcx-eval", "--dry-run")
	if code != 2 {
		t.Fatalf("exit code = %d, want 2 (usage error)\nstdout:\n%s", code, stdout)
	}
	doc := assertOneJSONValue(t, stdout)
	obj, ok := doc.(map[string]any)
	if !ok {
		t.Fatalf("error document is %T, want object", doc)
	}
	if obj["type"] != "gcx.error" {
		t.Fatalf("document type = %v, want gcx.error (no dry-run preview may render)", obj["type"])
	}
	if obj["schema_version"] != "1" {
		t.Fatalf("schema_version = %v, want %q", obj["schema_version"], "1")
	}
	errField, ok := obj["error"].(map[string]any)
	if !ok {
		t.Fatal("error document missing error object")
	}
	if exitCode, _ := errField["exitCode"].(float64); int(exitCode) != 2 {
		t.Fatalf("in-band exitCode = %v, want 2", errField["exitCode"])
	}
	if details, _ := errField["details"].(string); !strings.Contains(details, "lowercase") {
		t.Fatalf("details should state the slug rule, got %q", details)
	}
}

// TestAgentConformance_EveryFiniteLeafEmitsOneJSONValue sweeps EVERY leaf
// command classified finite, artifact or stream in
// testdata/output_classes.json: each is executed with no arguments in a
// fully isolated environment (no config, empty working directory, stdin
// closed, 20s timeout). Whether the command succeeds offline or fails —
// missing config, missing required args, usage error — the agent contract
// demands finite/artifact stdout hold exactly one JSON value, and stream
// stdout hold only JSON values (typed JSONL events or, pre-stream, one
// fused error document) — never prose. Any in-band exitCode (gcx.error,
// gcx.stream_end) must agree with the process exit code. This is the
// all-commands empirical check: a command that prints cobra usage text,
// prose, a second document, or a disagreeing exit code on any of these
// paths fails here by name.
func TestAgentConformance_EveryFiniteLeafEmitsOneJSONValue(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("builds the gcx binary and executes every finite leaf; skipped with -short")
	}

	raw, err := os.ReadFile("testdata/output_classes.json")
	if err != nil {
		t.Fatalf("reading output class fixture: %v", err)
	}
	classes := map[string]string{}
	if err := json.Unmarshal(raw, &classes); err != nil {
		t.Fatalf("parsing output class fixture: %v", err)
	}

	bin := buildGcx(t)
	for _, cmdPath := range sortedKeys(classes) {
		class := classes[cmdPath]
		if class != "finite" && class != "artifact" && class != "stream" {
			continue
		}
		args := strings.Fields(cmdPath)[1:] // drop the "gcx" prefix
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			t.Parallel()
			stdout, code, timedOut := runGcxIsolated(t, bin, args)
			if timedOut {
				t.Fatal("command did not exit within the timeout — a prompt or editor survived agent mode")
			}
			if class == "stream" {
				assertExitCodeAgreement(t, assertOnlyJSONValues(t, stdout), code)
				return
			}
			if strings.TrimSpace(stdout) == "" {
				t.Fatalf("stdout empty — finite commands must emit exactly one JSON value even on failure paths")
			}
			doc := assertOneJSONValue(t, stdout)
			assertExitCodeAgreement(t, []any{doc}, code)
		})
	}
}

// assertOnlyJSONValues decodes stdout as a sequence of JSON values and fails
// on anything that is not JSON. Empty stdout is allowed — a stream command
// may legitimately write nothing before failing (the error document goes
// through reportError only on non-emitted paths).
func assertOnlyJSONValues(t *testing.T, stdout string) []any {
	t.Helper()
	var docs []any
	dec := json.NewDecoder(strings.NewReader(stdout))
	for {
		var v any
		err := dec.Decode(&v)
		if errors.Is(err, io.EOF) {
			return docs
		}
		if err != nil {
			t.Fatalf("stdout holds a non-JSON value: %v\nstdout:\n%s", err, stdout)
		}
		docs = append(docs, v)
	}
}

// assertExitCodeAgreement checks every in-band exit code (gcx.error and
// gcx.stream_end documents) against the process exit code — the contract's
// "the exit code agrees with the outcome" leg, per leaf.
func assertExitCodeAgreement(t *testing.T, docs []any, code int) {
	t.Helper()
	for _, d := range docs {
		obj, ok := d.(map[string]any)
		if !ok {
			continue
		}
		if obj["type"] != "gcx.error" && obj["type"] != "gcx.stream_end" {
			continue
		}
		errObj, ok := obj["error"].(map[string]any)
		if !ok {
			continue
		}
		inBand, ok := errObj["exitCode"].(float64)
		if !ok {
			continue
		}
		if int(inBand) != code {
			t.Fatalf("in-band exitCode %v disagrees with process exit code %d\ndocument: %v", inBand, code, obj)
		}
	}
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// runGcxIsolated executes the binary with agent mode on, no configuration,
// an empty working directory, and a hard timeout. Returns stdout, the exit
// code, and whether the run timed out.
func runGcxIsolated(t *testing.T, bin string, args []string) (string, int, bool) {
	t.Helper()
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = t.TempDir() // no ./resources or other cwd pickups
	cmd.Env = conformanceEnv(home)
	cmd.Stdin = nil
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	if ctx.Err() != nil {
		return outBuf.String(), -1, true
	}
	code := 0
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		code = exitErr.ExitCode()
	} else if err != nil {
		t.Fatalf("running gcx %v: %v", args, err)
	}
	return outBuf.String(), code, false
}

func TestAgentConformance_ExplicitOverrideWins(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the gcx binary; skipped with -short")
	}

	// Explicit -o yaml must override the agent-mode agents default: the
	// output must NOT parse as JSON (YAML mappings start with a key, not a
	// brace) — pinning "explicit flags are authoritative".
	stdout, code := runGcx(t, "providers", "list", "-o", "yaml")
	if code != 0 {
		t.Fatalf("exit code = %d, want 0\nstdout:\n%s", code, stdout)
	}
	trimmed := strings.TrimSpace(stdout)
	if trimmed == "" {
		t.Fatal("stdout empty, want YAML output")
	}
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		t.Fatalf("explicit -o yaml produced JSON-shaped output — override not honored:\n%s", stdout)
	}
}

// An explicit human-format -o overrides agent mode for errors too: the
// failure is rendered on stderr and stdout carries no error document. JSON
// selections keep the in-band gcx.error document.
func TestAgentConformance_ExplicitOutputOverridesErrors(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the gcx binary; skipped with -short")
	}

	// Each command registers the format codec it is given, and fails before
	// producing a result: a missing config context, or a missing flag.
	for _, args := range [][]string{
		{"datasources", "get", "some-uid", "-o", "text"},
		{"instrumentation", "check", "-o", "wide"},
		{"resources", "get", "folders", "-o", "yaml"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			stdout, stderr, code := runGcxStreams(t, args...)
			if code == 0 {
				t.Fatalf("expected a non-zero exit code\nstdout:\n%s", stdout)
			}
			if strings.TrimSpace(stdout) != "" {
				t.Fatalf("an explicit human -o must not write an error document to stdout:\n%s", stdout)
			}
			if !strings.HasPrefix(stderr, "Error:") || strings.Contains(stderr, "gcx.error") {
				t.Fatalf("expected the human-formatted error on stderr, got:\n%s", stderr)
			}
		})
	}

	// -o json, --json and --jq select JSON. For the artifact class -o does not
	// choose the stdout format: it is the file format (resources pull, -o pprof)
	// or not a format at all (dev lint new -o <dir>), so stdout stays JSON.
	for _, args := range [][]string{
		{"datasources", "list", "-o", "json"},
		{"datasources", "list", "--json", "name"},
		{"datasources", "list", "--jq", "."},
		{"resources", "pull", "-o", "yaml"},
		{"datasources", "pyroscope", "query", "-o", "pprof"},
		{"dev", "lint", "new", "dashboard", "BAD_NAME", "-o", "custom-rules"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			stdout, stderr, code := runGcxStreams(t, args...)
			if code == 0 {
				t.Fatalf("expected a non-zero exit code\nstdout:\n%s", stdout)
			}
			obj, ok := assertOneJSONValue(t, stdout).(map[string]any)
			if !ok || obj["type"] != "gcx.error" {
				t.Fatalf("expected in-band gcx.error on stdout, got:\n%s", stdout)
			}
			if strings.TrimSpace(stderr) != "" {
				t.Fatalf("in-band error must not duplicate on stderr:\n%s", stderr)
			}
		})
	}
}
