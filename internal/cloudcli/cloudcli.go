// Package cloudcli provides a thin, testable wrapper around native cloud
// provider CLIs (az, aws, gcloud). gcx shells out to these tools to reuse the
// user's local cloud login when onboarding datasources, rather than embedding
// cloud SDKs or handling credentials directly.
package cloudcli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/grafana-app-sdk/logging"
)

// Runner abstracts process execution so tests can inject a fake CLI.
type Runner interface {
	// LookPath reports whether the named binary is resolvable on PATH.
	LookPath(bin string) error
	// Run executes bin with args and returns stdout, stderr and the run error.
	Run(ctx context.Context, bin string, args ...string) (stdout, stderr []byte, err error)
}

// Tool describes a required cloud CLI binary and how to run it.
type Tool struct {
	Bin      string // "az", "aws", "gcloud"
	Name     string // human name, e.g. "Azure CLI"
	LoginCmd string // full sign-in command suggested to the user, e.g. "az login" or "gcloud auth login"; no sign-in hint when empty
	DocsURL  string // install docs surfaced when the binary is missing

	runner Runner
}

// New constructs a Tool backed by the real os/exec runner. loginCmd is the
// complete command a user runs to sign in (it differs per CLI, e.g. "az login"
// but "gcloud auth login"), so it is supplied rather than derived from bin.
func New(bin, name, loginCmd, docsURL string) Tool {
	return Tool{Bin: bin, Name: name, LoginCmd: loginCmd, DocsURL: docsURL, runner: execRunner{}}
}

// WithRunner returns a copy of the Tool using the supplied runner. Intended
// for tests that inject a fake CLI.
func (t Tool) WithRunner(r Runner) Tool {
	t.runner = r
	return t
}

func (t Tool) r() Runner {
	if t.runner == nil {
		return execRunner{}
	}
	return t.runner
}

// Ensure returns an actionable error when the CLI binary is not on PATH.
// A missing CLI means the user's cloud credentials are unavailable to gcx.
func (t Tool) Ensure() error {
	if err := t.r().LookPath(t.Bin); err != nil {
		suggestions := []string{fmt.Sprintf("Install the %s: %s", t.Name, t.DocsURL)}
		if t.LoginCmd != "" {
			suggestions = append(suggestions, fmt.Sprintf("Sign in with `%s`, then re-run this command", t.LoginCmd))
		}
		return gcxerrors.DetailedError{
			Summary:     fmt.Sprintf("%s (%q) was not found on your PATH", t.Name, t.Bin),
			Details:     "gcx uses your local cloud CLI session to obtain credentials. Without it, gcx cannot authenticate to your cloud provider.",
			Suggestions: suggestions,
		}
	}
	return nil
}

// Run executes the CLI, returning stdout, stderr, and the run error. Every
// invocation is traced to the context logger at Debug level (enabled with -vvv),
// recording the (redacted) command, its duration, and any stderr on failure.
// stdout is never logged because some commands (e.g. credential reset) return
// secrets there.
func (t Tool) Run(ctx context.Context, args ...string) ([]byte, []byte, error) {
	if err := rejectShortFlags(args); err != nil {
		return nil, nil, err
	}

	log := logging.FromContext(ctx)
	cmdline := t.Bin + " " + strings.Join(redactArgs(args), " ")
	log.Debug("running cloud CLI command", "command", cmdline)

	start := time.Now()
	stdout, stderr, err := t.r().Run(ctx, t.Bin, args...)
	dur := time.Since(start)

	if err != nil {
		log.Debug("cloud CLI command failed",
			"command", cmdline,
			"duration", dur.String(),
			"error", err.Error(),
			"stderr", string(bytes.TrimSpace(stderr)),
		)
	} else {
		log.Debug("cloud CLI command succeeded", "command", cmdline, "duration", dur.String())
	}
	return stdout, stderr, err
}

// secretFlagWords are the substrings that mark a long flag's value as a
// credential (--client-secret, --password, --sas-token, --account-key, ...).
// Matching is deliberately broad: masking a harmless value in a debug line
// costs far less than leaking a real one, so "key" also masks e.g.
// --key-vault-name.
//
//nolint:gochecknoglobals // constant-like lookup table
var secretFlagWords = []string{"secret", "password", "token", "key"}

// shortFlagRe matches a single-dash flag such as -p, -o or -o=json. Values that
// merely start with a dash, like negative numbers (-1), do not match.
var shortFlagRe = regexp.MustCompile(`^-[A-Za-z]`)

// allowedShortFlags are the only short flags callers may pass. Short flags
// are rejected because their meaning differs per CLI (-p is a password for
// `az login` but a different option elsewhere), so redactArgs cannot tell
// whether the next argument is a credential. Use the long form instead.
//
//nolint:gochecknoglobals // constant-like lookup table
var allowedShortFlags = map[string]bool{
	"-o": true, // output format; never carries a credential
}

// rejectShortFlags returns an error for the first argument that is a short
// flag outside allowedShortFlags. This is a programming error in the caller, so
// it fails before the CLI runs rather than risk an unredacted credential.
func rejectShortFlags(args []string) error {
	for _, a := range args {
		if !shortFlagRe.MatchString(a) {
			continue
		}
		name, _, _ := strings.Cut(a, "=")
		if !allowedShortFlags[name] {
			return fmt.Errorf("cloudcli: short flag %q is not allowed because its value cannot be redacted reliably; use the long form", name)
		}
	}
	return nil
}

// isSecretFlag reports whether a long flag name (without any "=value") looks
// like it carries a credential.
func isSecretFlag(name string) bool {
	if !strings.HasPrefix(name, "--") {
		return false
	}
	lower := strings.ToLower(name)
	for _, w := range secretFlagWords {
		if strings.Contains(lower, w) {
			return true
		}
	}
	return false
}

// redactArgs masks the value following any long flag whose name suggests a
// secret (see secretFlagWords), so command tracing never leaks credentials
// passed as arguments. Both "--flag value" and "--flag=value" forms are
// handled. Only the flag name is matched, never the value, so a harmless value
// containing "secret" is left readable. Short flags never reach here: Run
// rejects them first (see rejectShortFlags).
//
// This relies on secrets only ever reaching the CLI through such a flag. gcx
// today never passes a credential as a positional argument or embeds one in a
// --body/--uri payload, and secret-bearing command *output* (e.g.
// `az ad app credential reset`) is protected separately: Run never logs
// stdout. If a future caller passes a secret via --body, --uri, or a
// positional argument, this redaction will NOT catch it — add explicit
// handling at that call site (or extend this matcher) before it ships.
func redactArgs(args []string) []string {
	out := make([]string, len(args))
	redactNext := false
	for i, a := range args {
		if redactNext {
			out[i] = "***"
			redactNext = false
			continue
		}
		out[i] = a
		name, _, hasValue := strings.Cut(a, "=")
		if !isSecretFlag(name) {
			continue
		}
		if hasValue {
			out[i] = name + "=***"
		} else {
			redactNext = true
		}
	}
	return out
}

// RunJSON executes the CLI and decodes stdout JSON into out. When out is nil
// the call is run for its side effects and output is discarded.
func (t Tool) RunJSON(ctx context.Context, out any, args ...string) error {
	stdout, stderr, err := t.Run(ctx, args...)
	if err != nil {
		// Redact args here too: this error wraps into %w chains that reach logs,
		// telemetry, and user-facing stderr, so a raw --secret value would leak.
		return fmt.Errorf("%s %s failed: %w: %s", t.Bin, strings.Join(redactArgs(args), " "), err, bytes.TrimSpace(stderr))
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(stdout, out); err != nil {
		return fmt.Errorf("failed to parse %s output: %w", t.Bin, err)
	}
	return nil
}

// execRunner is the default Runner backed by os/exec.
type execRunner struct{}

func (execRunner) LookPath(bin string) error {
	_, err := exec.LookPath(bin)
	return err
}

func (execRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, []byte, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}
