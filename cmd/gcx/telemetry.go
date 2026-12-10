package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/grafana/gcx/cmd/gcx/root"
	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/agentlog"
	internalconfig "github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/telemetry"
	"github.com/grafana/gcx/internal/telemetry/capture"
	"github.com/grafana/gcx/internal/terminal"
	appversion "github.com/grafana/gcx/internal/version"
	"github.com/spf13/cobra"
)

// diagnosticsConfig memoizes the layered config read shared by agentlog setup
// at startup and telemetry mode resolution at exit.
//
//nolint:gochecknoglobals
var diagnosticsConfig = sync.OnceValue(func() *internalconfig.DiagnosticsConfig {
	return internalconfig.LoadDiagnostics(context.Background())
})

// emitUsageEvent builds and emits the anonymous usage event for this
// invocation. It must never affect the command's exit code or prompt the user.
// It must only be called once per invocation.
func emitUsageEvent(cmd *cobra.Command, start time.Time, err error, exitCode int) {
	info := root.CurrentTelemetryInfo()
	if info == nil {
		info = root.FallbackTelemetryInfo(cmd, os.Args[1:], err, exitCode)
	}
	if info.Suppress {
		return
	}

	mode := telemetry.ResolveMode(diagnosticsTelemetryValue)

	// One-time opt-out notice for interactive users; the command's own output
	// has already been written by this point. Gated on stderr's TTY state
	// because that is where the notice goes: piped stdout must not hide it,
	// and discarded stderr must not consume the one-shot flag.
	_, isCI := telemetry.DetectCI()
	telemetry.MaybeShowFirstRunNotice(os.Stderr, mode, terminal.StderrIsTerminal(), isCI, agent.IsAgentMode())

	switch mode {
	case telemetry.ModeLog:
		if data, err := json.Marshal(buildUsageEvent(info, start, exitCode)); err == nil {
			fmt.Fprintln(os.Stderr, string(data))
		}
	case telemetry.ModeEnabled:
		// WithoutCancel: keep the invocation's values (--insecure-log-http-payload)
		// but not its cancellation, which may already have fired.
		ctx := context.Background()
		if c := cmd.Context(); c != nil {
			ctx = context.WithoutCancel(c)
		}
		telemetry.Export(ctx, buildUsageEvent(info, start, exitCode))
	}
}

func buildUsageEvent(info *root.TelemetryInfo, start time.Time, exitCode int) telemetry.Event {
	event := telemetry.Event{
		Service: telemetry.ServiceName,
		Version: appversion.Get(),
		OS:      runtime.GOOS,
		Arch:    runtime.GOARCH,

		Command:      info.Command,
		Flags:        info.Flags,
		ExitCode:     exitCode,
		DurationMS:   time.Since(start).Milliseconds(),
		OutputFormat: info.OutputFormat,

		IsTTY:      terminal.StdoutIsTerminal(),
		IsAgent:    agent.IsAgentMode(),
		Agent:      agent.Name(),
		TargetKind: internalconfig.CapturedTargetKind(),
	}

	if event.Agent == "" && event.IsAgent {
		event.Agent = "generic"
	}

	// The provider is the top-level command, the first segment of the path.
	if fields := strings.Fields(info.Command); len(fields) > 0 {
		event.Provider = fields[0]
	}

	// Batch volume, present only when a resource operation ran to a finalized
	// count. It is deliberately not conditional on the result document having
	// been emitted: the work happened either way. Counts become bucket labels
	// here rather than at capture time, so the wire vocabulary stays in this
	// package alongside the rest of the privacy filtering.
	if b := capture.CurrentBatch(); b != nil {
		succeeded := telemetry.Bucket(b.Succeeded)
		failed := telemetry.Bucket(b.Failed)
		skipped := telemetry.Bucket(b.Skipped)
		dryRun := b.DryRun
		event.BatchSucceededBucket = &succeeded
		event.BatchFailedBucket = &failed
		event.BatchSkippedBucket = &skipped
		event.DryRun = &dryRun
	}

	event.DeviceID, event.DeviceIDPersisted = telemetry.DeviceID()
	event.CIProvider, event.IsCI = telemetry.DetectCI()

	// Sanitized api-command detail, recorded by the api command itself and
	// already reduced to closed vocabularies (see telemetry.RecordAPIRequest).
	if r := telemetry.CurrentAPIRequest(); r != nil {
		event.APIMethod = r.Method
		event.APIRoute = r.Route
		event.APIDatasourceTypes = r.DatasourceTypes
	}

	switch {
	case info.ParseError != nil:
		pe := info.ParseError
		event.Outcome = telemetry.OutcomeParseError
		event.ErrorKind = agentlog.KindFromExitCode(exitCode)
		event.ParseErrorKind = pe.Kind
		event.ParseErrorParent = pe.Parent
		event.ParseErrorToken = pe.Token
		event.AttemptedCommand = pe.Attempted
		event.ParseErrorFlags = pe.Flags
		event.ParseErrorNearest = pe.Nearest
		event.ParseErrorDistance = pe.Distance
	case info.Help && exitCode == 0:
		event.Outcome = telemetry.OutcomeHelp
	case exitCode == 0:
		event.Outcome = telemetry.OutcomeOK
	case exitCode == gcxerrors.ExitCancelled:
		// Classified on the final exit code, not on how it was reached: the
		// event records that the invocation stopped early, never what stopped
		// it. See OutcomeCanceled.
		event.Outcome = telemetry.OutcomeCanceled
	default:
		event.Outcome = telemetry.OutcomeRuntimeError
		event.ErrorKind = agentlog.KindFromExitCode(exitCode)
	}

	// Failure depth, captured from the surfaced error. The guard wraps only
	// these two fields — never the batch block or error_kind, both pinned by
	// tests to survive exit 4. The wire filters live here rather than at
	// capture time: only 400–599 is a transport failure status worth sending,
	// and K8sReasonLabel is the allowlist that keeps a server-controlled
	// reason string off the wire.
	if exitCode != gcxerrors.ExitPartialFailure && exitCode != gcxerrors.ExitCancelled {
		if status := capture.CurrentHTTPStatus(); status >= 400 && status <= 599 {
			event.HTTPStatus = status
		}
		event.K8sReason = telemetry.K8sReasonLabel(capture.CurrentK8sReason())
	}

	// Outside the failure guard on purpose: the method describes the
	// invocation, not the failure, and is as interesting for a partial failure
	// or a canceled run as for any other outcome.
	event.GrafanaAuthMethod = telemetry.GrafanaAuthMethodLabel(capture.CurrentGrafanaAuthMethod())

	// Signup reports how far its login pipeline got. gcx login runs the same
	// probes but does not report them. Like the auth method, the stage is as
	// interesting for a canceled run as for a failed one.
	if info.Command == "signup" {
		event.SignupStage = telemetry.SignupStageLabel(capture.CurrentLoginStage())
	}

	return event
}

func diagnosticsTelemetryValue() string {
	if d := diagnosticsConfig(); d != nil {
		return d.Telemetry
	}
	return ""
}
