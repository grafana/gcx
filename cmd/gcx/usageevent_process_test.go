//go:build !windows

// Signals drive these tests, and os.Interrupt cannot be sent to another
// process on Windows. The outcome classification itself is covered portably by
// the buildUsageEvent tests in telemetry_internal_test.go.

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/telemetry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	usageEventProcessHelper = "GCX_USAGE_EVENT_PROCESS_HELPER"
	usageEventConfigEnv     = "GCX_USAGE_EVENT_CONFIG"
	usageEventArgsEnv       = "GCX_USAGE_EVENT_ARGS"

	// helperRequestPath is the path the helper command asks for, and the only
	// path these tests treat as the command's own request.
	helperRequestPath = "/api/health"
)

// handshakeTimeout bounds each wait for the child to reach the next step. Every
// wait is released by an event (a request arriving), never by a sleep, so this
// only ever fires when the behaviour under test is broken.
const handshakeTimeout = 30 * time.Second

// interruptSpacing separates repeated interrupts sent during one export. It is
// the one wait in this file that is not released by an event, because nothing
// observable says the watcher goroutine has run; it only has to outlast a
// goroutine wake-up, and the export it runs inside lasts a second.
const interruptSpacing = 5 * time.Millisecond

// TestUsageEventProcessHelper is the child process for the tests in this file.
// It runs the real main(), so the signal handling, the exit-code
// classification, and the synchronous usage export are the shipped ones rather
// than a re-creation of them here.
func TestUsageEventProcessHelper(_ *testing.T) {
	if os.Getenv(usageEventProcessHelper) != "1" {
		return
	}

	agent.ResetForTesting()
	os.Args = append([]string{"gcx"}, helperArgs()...)
	main()
}

// helperArgs is the command the child runs: the API call most of these tests
// use, or whatever the parent asked for. The parent passes it as JSON because an
// environment variable cannot carry a NUL, and a separator that can appear in an
// argument is a trap. --config is appended either way, since every test needs
// the child pointed at its own synthetic stack.
func helperArgs() []string {
	command := []string{"api", helperRequestPath}
	if requested := os.Getenv(usageEventArgsEnv); requested != "" {
		if err := json.Unmarshal([]byte(requested), &command); err != nil {
			// The child cannot fail a test; a wrong command would show up as a
			// wrong event, so name the reason in its output instead.
			fmt.Fprintf(os.Stderr, "helper: undecodable %s: %v\n", usageEventArgsEnv, err)
			os.Exit(1)
		}
	}

	args := make([]string, 0, len(command)+2)
	args = append(args, command...)

	return append(args, "--config", os.Getenv(usageEventConfigEnv))
}

// A local preparation must not send a usage event, including on the parse-error
// and help paths that run without PersistentPreRun. Keep a sibling control so
// a disabled collector or global opt-out cannot make this test pass.
func TestPrepareSourcemapsStaysOffline(t *testing.T) {
	var requests atomic.Int32
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { requests.Add(1); w.WriteHeader(http.StatusOK) }))
	t.Cleanup(sink.Close)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "app.js"), []byte("function pay(){}"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "app.js.map"), []byte(`{"version":3,"sources":[],"mappings":""}`), 0o600))
	defaults := []string{"GCX_TELEMETRY=", "DO_NOT_TRACK=", "GCX_NO_UPDATE_NOTIFIER="}
	for _, tc := range []struct {
		name     string
		args     []string
		exit     int
		requests int32
	}{
		{"canonical", []string{"error-tracking", "sourcemaps", "prepare", dir}, 0, 0},
		{"alias", []string{"et", "sourcemaps", "prepare", dir}, 0, 0},
		{"missing path", []string{"et", "sourcemaps", "prepare"}, 2, 0},
		{"unknown flag", []string{"et", "sourcemaps", "prepare", "--invalid"}, 2, 0},
		{"help", []string{"et", "sourcemaps", "prepare", "--help"}, 0, 0},
		{"sibling still sends telemetry", []string{"et", "sourcemaps", "upsert", "--help"}, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests.Store(0)
			h := startUsageEventHelperEnv(t, sink.URL, sink.URL, defaults, tc.args...)
			err := h.cmd.Wait()
			if tc.exit == 0 {
				require.NoError(t, err, "%s", h.stderr.String())
			} else {
				var exitErr *exec.ExitError
				require.ErrorAs(t, err, &exitErr)
				require.Equal(t, tc.exit, exitErr.ExitCode())
			}
			require.Equal(t, tc.requests, requests.Load())
		})
	}
}

// TestCanceledInvocationIsReportedAndSecondSignalTerminates proves both halves
// of the cancellation contract against a real process: the first Ctrl-C reports
// the invocation as canceled — exit code 5, a real duration, error_kind present
// but empty — and writes no result document, and a second Ctrl-C sent while the
// synchronous export is in flight terminates the process instead of being
// swallowed until the export times out. Both waits are handshakes on a request
// arriving, so neither signal is sent on a timer.
func TestCanceledInvocationIsReportedAndSecondSignalTerminates(t *testing.T) {
	// Deliberately not parallel: it changes this process's signal handling and
	// sends signals to a child.
	hold := make(chan struct{})
	reached := make(chan struct{}, 1)

	// A Grafana that hangs on the command's own request and answers anything
	// else immediately.
	//
	// The config pins a stack-id so that request is the only one in flight:
	// without one gcx asks the server for /bootdata first
	// (internal/config/stack_id.go), and discovery swallows a cancellation and
	// falls back, so which request lost the race would decide the error. The
	// hanging path never answers even once the client context is canceled — a
	// response that races the cancellation surfaces as a plain error rather
	// than a cancellation.
	grafana := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != helperRequestPath {
			http.NotFound(w, r)
			return
		}
		select {
		case reached <- struct{}{}:
		default:
		}
		<-hold
	}))
	t.Cleanup(grafana.Close)

	// A usage-stats receiver that captures the event, sends the second signal
	// from inside the handler, and holds the response open while it lands.
	held := newHeldExport(t, hold)

	// Registered last so it runs first: releasing the handlers before the
	// servers close keeps Close from blocking on the held connection.
	t.Cleanup(func() { close(hold) })

	helper := startUsageEventHelper(t, grafana.URL, held.server.URL)
	held.interrupts(helper.cmd.Process)

	recvWithin(t, reached, "the command's own request to reach the Grafana API")
	helper.interrupt(t)

	require.NoError(t, recvWithin(t, held.signals, "the second interrupt to be sent during the export"))
	err := helper.cmd.Wait()

	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr,
		"the process should have been terminated by the second signal, got %v", err)
	status, ok := exitErr.Sys().(syscall.WaitStatus)
	require.True(t, ok)
	require.True(t, status.Signaled(),
		"process exited with code %d instead of being terminated: the second SIGINT was swallowed and the export ran to its timeout; stderr=%q",
		exitErr.ExitCode(), helper.stderr.String())
	assert.Equal(t, syscall.SIGINT, status.Signal())

	// A cancellation reports no error on either stream: no fused document on
	// stdout, and no rendered error on stderr either. Without the stderr half,
	// a change that let the converter chain print "Operation cancelled" would
	// keep this test green.
	assert.Empty(t, helper.stdout.String(),
		"a canceled command writes no result document; stderr=%q", helper.stderr.String())
	assert.Empty(t, helper.stderr.String(),
		"a canceled command reports no error")

	fields := decodeEvent(t, recvWithin(t, held.events, "the usage event to be exported"))
	assert.Equal(t, telemetry.OutcomeCanceled, fields["outcome"],
		"a Ctrl-C must be reported as a cancellation, not as a failure; event=%v child stderr=%q",
		fields, helper.stderr.String())
	assert.InDelta(t, float64(gcxerrors.ExitCancelled), fields["exit_code"], 0)
	require.Contains(t, fields, "error_kind",
		"error_kind must stay on the wire for a canceled invocation")
	assert.Empty(t, fields["error_kind"])
	duration, ok := fields["duration_ms"].(float64)
	require.True(t, ok, "duration_ms missing from %v", fields)
	assert.Positive(t, duration, "a canceled invocation must report the time it really ran")

	// A canceled run is not a failure: whatever a probe captured before the
	// interrupt landed, neither failure-depth field may travel. The auth
	// category is not a failure fact and stays — the context was resolved
	// before the hanging request was ever sent.
	assert.NotContains(t, fields, "http_status")
	assert.NotContains(t, fields, "k8s_reason")
	assert.Equal(t, "token", fields["grafana_auth_method"],
		"cancellation must not suppress the auth category")
}

// TestFinishedRunSurvivesInterruptsDuringExport pins the other half of the
// signal contract: the escape hatch belongs to an invocation the user is
// abandoning, and must not let a stray interrupt kill one that already
// succeeded. The command writes its result, then waits out the export against a
// receiver that never answers; interrupts arriving in that window are absorbed,
// so the process still exits 0. Disarming on every exit path instead makes it
// die by SIGINT with status 130.
//
// Several, spaced, because one is not enough: the first is absorbed but also
// cancels the context, and main's watcher then restores the default terminate
// action, so the second kills unless exitWith has taken the disposition back —
// which a bool sampled before the export cannot do.
func TestFinishedRunSurvivesInterruptsDuringExport(t *testing.T) {
	hold := make(chan struct{})

	grafana := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != helperRequestPath {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"database":"ok"}`))
	}))
	t.Cleanup(grafana.Close)

	held := newHeldExport(t, hold)
	held.extraInterrupts = 4
	t.Cleanup(func() { close(hold) })

	helper := startUsageEventHelper(t, grafana.URL, held.server.URL)
	held.interrupts(helper.cmd.Process)

	require.NoError(t, recvWithin(t, held.signals, "the interrupts to be sent during the export"))
	err := helper.cmd.Wait()

	assert.Equal(t, gcxerrors.ExitSuccess, helper.cmd.ProcessState.ExitCode(),
		"interrupts during the export must not overwrite the outcome of a command that already succeeded: wait err=%v stdout=%q stderr=%q",
		err, helper.stdout.String(), helper.stderr.String())
	assert.Contains(t, helper.stdout.String(), "database",
		"the result the command already wrote must survive")

	fields := decodeEvent(t, recvWithin(t, held.events, "the usage event to be exported"))
	assert.Equal(t, telemetry.OutcomeOK, fields["outcome"])
}

// TestAbsorbedInterruptSurvivesSecondSignalDuringExport pins the third row of
// the abandonsExport matrix against a real process: an invocation that was
// interrupted and finished anyway keeps the exit code agreeing with the result
// it wrote, even when a second Ctrl-C arrives during the export. `gcx dev
// serve` is the command that reaches it — it shuts its HTTP server down on
// ctx.Done and returns nil. Without the re-hold in exitWith the second signal
// kills this process with status 130, and `gcx dev serve && next` skips next
// for a run with nothing wrong with it.
func TestAbsorbedInterruptSurvivesSecondSignalDuringExport(t *testing.T) {
	// Deliberately not parallel: it changes this process's signal handling and
	// sends signals to a child.
	hold := make(chan struct{})

	// serve makes no request of its own before it listens; anything it does ask
	// for is not this test's subject.
	grafana := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(grafana.Close)

	held := newHeldExport(t, hold)
	t.Cleanup(func() { close(hold) })

	// Port 0 lets the kernel pick, so a busy port cannot make this flake.
	helper := startUsageEventHelper(t, grafana.URL, held.server.URL,
		"dev", "serve", "--no-watch", "--port", "0")
	held.interrupts(helper.cmd.Process)

	// The first interrupt has to land after serve has taken over the process:
	// interrupting the startup instead is the abandoned case, which returns a
	// cancellation and exits 5. The child announcing its address is that
	// evidence — read from the child's own output, not waited out on a timer.
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.Contains(c, helper.stdout.String(), "Server will be available on")
	}, handshakeTimeout, 10*time.Millisecond, "serve never reported that it had started")
	helper.interrupt(t)

	require.NoError(t, recvWithin(t, held.signals, "the second interrupt to be sent during the export"))
	err := helper.cmd.Wait()

	assert.Equal(t, gcxerrors.ExitSuccess, helper.cmd.ProcessState.ExitCode(),
		"a second interrupt during the export must not overwrite the outcome of a command that absorbed the first one: wait err=%v stdout=%q stderr=%q",
		err, helper.stdout.String(), helper.stderr.String())

	fields := decodeEvent(t, recvWithin(t, held.events, "the usage event to be exported"))
	assert.Equal(t, telemetry.OutcomeOK, fields["outcome"],
		"a command that shut down cleanly reports ok, not canceled; event=%v", fields)
	assert.InDelta(t, float64(gcxerrors.ExitSuccess), fields["exit_code"], 0)
}

// TestUsageEventUnchangedForSuccessAndFailure guards the paths that now share
// the cancellation exit funnel: an ordinary success and an ordinary runtime
// error must keep their exit code, their stream ownership, and their outcome.
func TestUsageEventUnchangedForSuccessAndFailure(t *testing.T) {
	for _, tc := range []struct {
		name          string
		status        int
		body          string
		wantExitCode  int
		wantOutcome   string
		wantErrorKind string
	}{
		{
			name: "success", status: http.StatusOK, body: `{"database":"ok"}`,
			wantExitCode: gcxerrors.ExitSuccess, wantOutcome: telemetry.OutcomeOK,
		},
		{
			name: "runtime error", status: http.StatusInternalServerError, body: `{"message":"boom"}`,
			wantExitCode: gcxerrors.ExitGeneralError, wantOutcome: telemetry.OutcomeRuntimeError,
			wantErrorKind: "error",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := make(chan []byte, 1)

			// Only the command's own path gets the case's response, so the
			// asserted outcome can only come from the command's own request.
			grafana := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != helperRequestPath {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(grafana.Close)

			receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					return
				}
				select {
				case events <- body:
				default:
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(receiver.Close)

			helper := startUsageEventHelper(t, grafana.URL, receiver.URL)
			err := helper.cmd.Wait()

			assert.Equal(t, tc.wantExitCode, helper.cmd.ProcessState.ExitCode(),
				"wait err=%v stdout=%q stderr=%q", err, helper.stdout.String(), helper.stderr.String())

			fields := decodeEvent(t, recvWithin(t, events, "the usage event to be exported"))
			assert.Equal(t, tc.wantOutcome, fields["outcome"])
			assert.Equal(t, tc.wantErrorKind, fields["error_kind"])
			assert.InDelta(t, float64(tc.wantExitCode), fields["exit_code"], 0)

			// The child's config selects auth-method token (with GRAFANA_TOKEN
			// set), so the auth category rides every outcome; gcx api talks
			// plain HTTP, so no Kubernetes reason can appear on either.
			assert.Equal(t, "token", fields["grafana_auth_method"],
				"a resolved Grafana context reports its auth category on any outcome")
			assert.NotContains(t, fields, "k8s_reason")

			if tc.wantExitCode == gcxerrors.ExitSuccess {
				assert.NotContains(t, fields, "http_status",
					"a successful request carries no failure status")
				assert.Contains(t, helper.stdout.String(), "database",
					"the response belongs on stdout")
				return
			}
			assert.InDelta(t, float64(tc.status), fields["http_status"], 0,
				"the failing request's transport status must reach the event")
			assert.Empty(t, helper.stdout.String(),
				"a failed command writes no result document in human mode")
			assert.NotEmpty(t, helper.stderr.String(),
				"a human consumer needs the error on stderr")
		})
	}
}

// A parse failure must reach the wire through the real exit path: losing the
// flag-error wrapper inside commandUsageError would report every unknown flag
// as invalid_args, and no argument value may be sent.
func TestUsageEventReportsParseFailures(t *testing.T) {
	for _, tc := range []struct {
		name  string
		args  []string
		value string
		want  map[string]any
	}{
		{
			name: "unknown command", args: []string{"dashboards", "serch", "my-value"}, value: "my-value",
			want: map[string]any{
				"parse_error_kind": "unknown_command", "parse_error_parent": "dashboards", "parse_error_token": "serch",
				"attempted_command": "dashboards serch", "parse_error_nearest": "search", "parse_error_distance": float64(1),
			},
		},
		{
			name: "unknown flag", args: []string{"resources", "get", "--frmat", "x"}, value: "x",
			want: map[string]any{
				"parse_error_kind": "unknown_flag", "parse_error_parent": "resources get",
				"attempted_command": "resources get", "parse_error_flags": "frmat", "parse_error_distance": float64(-1),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := make(chan []byte, 1)
			grafana := httptest.NewServer(http.NotFoundHandler())
			t.Cleanup(grafana.Close)
			receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					return
				}
				select {
				case events <- body:
				default:
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(receiver.Close)

			helper := startUsageEventHelper(t, grafana.URL, receiver.URL, tc.args...)
			err := helper.cmd.Wait()
			assert.Equal(t, gcxerrors.ExitUsageError, helper.cmd.ProcessState.ExitCode(),
				"wait err=%v stderr=%q", err, helper.stderr.String())

			payload := recvWithin(t, events, "the usage event to be exported")
			fields := decodeEvent(t, payload)
			assert.Equal(t, telemetry.OutcomeParseError, fields["outcome"])
			for key, want := range tc.want {
				assert.Equal(t, want, fields[key], key)
			}
			for key, got := range fields {
				assert.NotEqual(t, tc.value, got, "argument value reached the wire in %s", key)
			}
			assert.NotContains(t, string(payload), tc.value+" ", "argument value reached attempted_command")
		})
	}
}

// heldExport is a usage-stats receiver that captures the event, interrupts the
// child while the response is still open, and holds that response until the
// test releases it — so the interrupt provably lands inside the export.
//
// It signals from the handler rather than from the test goroutine because the
// export gives up after one second (internal/telemetry/export.go) and that
// clock starts when the request arrives: a descheduled test goroutine would
// signal a child that had already exited cleanly, and read that as a swallowed
// signal. From inside the handler there is no such window.
type heldExport struct {
	server  *httptest.Server
	events  chan []byte
	signals chan error

	// child is closed once the process to interrupt is known. The handler waits
	// for it rather than reading the pointer opportunistically, so an export
	// arriving before the test stored the process still gets signalled.
	child   chan struct{}
	process atomic.Pointer[os.Process]

	// extraInterrupts is how many further signals to send after the first,
	// spaced by interruptSpacing. "The watcher goroutine in main has run" is
	// not observable from here, so a signal that must land after the watcher
	// touched the disposition can only be reached by sending more than one.
	extraInterrupts int
}

// interrupts releases the handler to signal the given process. It must be
// called once, immediately after the child is started.
func (h *heldExport) interrupts(process *os.Process) {
	h.process.Store(process)
	close(h.child)
}

func newHeldExport(t *testing.T, hold <-chan struct{}) *heldExport {
	t.Helper()

	held := &heldExport{
		events:  make(chan []byte, 1),
		signals: make(chan error, 1),
		child:   make(chan struct{}),
	}
	held.server = httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		select {
		case held.events <- body:
		default:
		}
		// Wait for the process, then interrupt it. Reported through a channel
		// rather than asserted: this is not the test goroutine. The hold case
		// keeps a handler from outliving a test that failed before starting a
		// child.
		select {
		case <-held.child:
		case <-hold:
			return
		}
		process := held.process.Load()
		if process == nil {
			// interrupts stores the pointer before closing child, so this is
			// unreachable. Report it anyway: skipping silently would strand the
			// test on its handshake timeout instead of failing with a reason.
			select {
			case held.signals <- errors.New("no child process to interrupt"):
			default:
			}
			<-hold
			return
		}
		sigErr := process.Signal(os.Interrupt)
		select {
		case held.signals <- sigErr:
		default:
		}
		// Only the first send is reported. A later one failing means the child
		// is already gone, which the exit-status assertion covers.
		for i := 0; sigErr == nil && i < held.extraInterrupts; i++ {
			time.Sleep(interruptSpacing)
			_ = process.Signal(os.Interrupt)
		}
		<-hold
	}))
	t.Cleanup(held.server.Close)
	return held
}

// usageEventHelper is a started child process plus its captured streams.
type usageEventHelper struct {
	cmd            *exec.Cmd
	stdout, stderr *syncBuffer
}

func (h *usageEventHelper) interrupt(t *testing.T) {
	t.Helper()
	require.NoError(t, h.cmd.Process.Signal(os.Interrupt))
}

// syncBuffer collects a child stream so the test can read it while the child is
// still running — a failing assertion mid-run wants the error the child printed.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// startUsageEventHelper starts the helper process against the given Grafana and
// usage-stats endpoints, with telemetry enabled and every ambient credential,
// config, and state path pointed somewhere harmless.
func startUsageEventHelper(t *testing.T, grafanaURL, endpoint string, args ...string) *usageEventHelper {
	t.Helper()
	return startUsageEventHelperEnv(t, grafanaURL, endpoint, nil, args...)
}

// startUsageEventHelperEnv adds invocation-specific environment controls.
func startUsageEventHelperEnv(t *testing.T, grafanaURL, endpoint string, extraEnv []string, args ...string) *usageEventHelper {
	t.Helper()

	// exec resets a caught signal to SIG_DFL in the child but preserves an
	// inherited SIG_IGN, and a background job of a non-interactive shell
	// inherits SIGINT as SIG_IGN. Catching it here therefore gives the child
	// the SIGINT disposition a foreground process in a terminal has, whatever
	// the shell that started `go test` did.
	parent := make(chan os.Signal, 1)
	signal.Notify(parent, os.Interrupt)
	t.Cleanup(func() { signal.Stop(parent) })

	helper := &usageEventHelper{stdout: &syncBuffer{}, stderr: &syncBuffer{}}
	// Re-exec the trusted current test binary so the child runs the real main().
	helper.cmd = exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestUsageEventProcessHelper$") //nolint:gosec
	helper.cmd.Stdout = helper.stdout
	helper.cmd.Stderr = helper.stderr
	helper.cmd.Env = append(os.Environ(),
		usageEventProcessHelper+"=1",
		usageEventConfigEnv+"="+writeUsageEventConfig(t, grafanaURL),
		"GCX_TELEMETRY=enabled",
		"GCX_TELEMETRY_ENDPOINT="+endpoint,
		"GCX_AGENT_MODE=false",
		"GCX_NO_UPDATE_NOTIFIER=1",
		"NO_COLOR=1",
		"HOME="+t.TempDir(),
		"XDG_CONFIG_HOME="+t.TempDir(),
		"XDG_CONFIG_DIRS="+t.TempDir(),
		"XDG_CACHE_HOME="+t.TempDir(),
		"XDG_STATE_HOME="+t.TempDir(),
		"GCX_CONFIG=",
		"GRAFANA_SERVER="+grafanaURL,
		"GRAFANA_TOKEN=synthetic-usage-event-token",
		"GRAFANA_USER=",
		"GRAFANA_PASSWORD=",
		"GRAFANA_PROXY_ENDPOINT=",
		"GRAFANA_ORG_ID=",
		"GRAFANA_STACK_ID=",
		usageEventArgsEnv+"="+encodeHelperArgs(t, args),
	)
	helper.cmd.Env = append(helper.cmd.Env, extraEnv...)
	require.NoError(t, helper.cmd.Start())
	return helper
}

// encodeHelperArgs encodes the child's command for the environment. An empty
// list stays empty, so the child falls back to its default command.
func encodeHelperArgs(t *testing.T, args []string) string {
	t.Helper()
	if len(args) == 0 {
		return ""
	}
	encoded, err := json.Marshal(args)
	require.NoError(t, err)

	return string(encoded)
}

// writeUsageEventConfig writes the child's config. stack-id is pinned so the
// child makes exactly one request — its own — rather than resolving its
// namespace over the network first; see the comment in the cancellation test.
func writeUsageEventConfig(t *testing.T, grafanaURL string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	contents := fmt.Sprintf(`version: 1
stacks:
  usage:
    grafana:
      server: %q
      org-id: 1
      stack-id: 12345
      auth-method: token
contexts:
  usage:
    stack: usage
current-context: usage
`, grafanaURL)
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
	return path
}

func decodeEvent(t *testing.T, payload []byte) map[string]any {
	t.Helper()
	var fields map[string]any
	require.NoError(t, json.Unmarshal(payload, &fields), "payload=%q", payload)
	return fields
}

// recvWithin waits for one value, failing with what was expected rather than
// letting the whole test binary time out.
func recvWithin[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(handshakeTimeout):
		t.Fatalf("timed out after %v waiting for %s", handshakeTimeout, what)
		var zero T
		return zero
	}
}
