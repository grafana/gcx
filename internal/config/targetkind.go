package config

import "github.com/grafana/gcx/internal/telemetry/capture"

// TargetKind classifies the Grafana instance a command targeted. The values are
// the ones sent in the usage-stats event.
type TargetKind string

const (
	// TargetKindUnknown means no Grafana target could be determined.
	TargetKindUnknown    TargetKind = ""
	TargetKindCloud      TargetKind = "cloud"
	TargetKindSelfHosted TargetKind = "self-hosted"
)

// captureTargetKind records the effective context after LoadLayered applies its
// overrides. The last load wins, including a load that resolves no target.
func captureTargetKind(cfg *Config) {
	capture.SetTargetKind(string(targetKindForContext(cfg.GetCurrentContext())))
}

// CaptureTargetKind records a target kind the caller determined for itself.
// gcx login resolves its target by probing the server and by honouring --cloud,
// both of which outrank the hostname guess in CaptureTargetKindForServer, so it
// reports the resolved value through here.
//
// TargetKindUnknown is ignored rather than stored: a detection that came back
// undecided is no reason to erase a kind already established for this
// invocation.
func CaptureTargetKind(kind TargetKind) {
	if kind == TargetKindUnknown {
		return
	}
	capture.SetTargetKind(string(kind))
}

// CaptureTargetKindForServer records the target kind implied by a Grafana server
// URL, for the point in gcx login before target detection has run and where no
// configured context describes the requested server. Without it the value
// captured by the preceding config load would describe whichever context
// happened to be current, mislabelling the login target in either direction.
//
// This is a hostname guess and nothing more; a custom domain fronting a Cloud
// stack looks self-hosted here. Callers that later learn the real target must
// report it through CaptureTargetKind. An empty server carries no signal and
// leaves any kind already captured in place.
func CaptureTargetKindForServer(server string) {
	if server == "" {
		return
	}
	CaptureTargetKind(targetKindForContext(&Context{Grafana: &GrafanaConfig{Server: server}}))
}

// targetKindForContext classifies a context as cloud or self-hosted for
// telemetry. It reports TargetKindUnknown when no Grafana target can be
// determined.
//
// A context holding only a cloud entry (an org-wide GCOM credential, no stack
// slug and no Grafana server) is deliberately unknown rather than cloud:
// target_kind describes the Grafana instance a command talked to, and such a
// context names no instance. Commands against the Cloud control plane alone are
// therefore unclassified by design.
func targetKindForContext(context *Context) TargetKind {
	switch {
	case context == nil:
		return TargetKindUnknown
	case context.IsCloud():
		return TargetKindCloud
	case context.Grafana == nil || context.Grafana.Server == "":
		return TargetKindUnknown
	}
	return TargetKindSelfHosted
}
