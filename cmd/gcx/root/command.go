package root

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/fatih/color"
	"github.com/go-logr/logr"
	agentcmd "github.com/grafana/gcx/cmd/gcx/agent"
	"github.com/grafana/gcx/cmd/gcx/api"
	cloudcmd "github.com/grafana/gcx/cmd/gcx/cloud"
	"github.com/grafana/gcx/cmd/gcx/commands"
	"github.com/grafana/gcx/cmd/gcx/config"
	"github.com/grafana/gcx/cmd/gcx/datasources"
	docscmd "github.com/grafana/gcx/cmd/gcx/docs"
	"github.com/grafana/gcx/cmd/gcx/helptree"
	instrumentationcmd "github.com/grafana/gcx/cmd/gcx/instrumentation"
	logincmd "github.com/grafana/gcx/cmd/gcx/login"
	cmdproviders "github.com/grafana/gcx/cmd/gcx/providers"
	"github.com/grafana/gcx/cmd/gcx/resources"
	"github.com/grafana/gcx/cmd/gcx/setup"
	versioncmd "github.com/grafana/gcx/cmd/gcx/version"
	"github.com/grafana/gcx/internal/agent"
	internalconfig "github.com/grafana/gcx/internal/config"
	_ "github.com/grafana/gcx/internal/datasources/providers" // DatasourceProvider registrations — blank imports trigger init() self-registration.
	"github.com/grafana/gcx/internal/httputils"
	"github.com/grafana/gcx/internal/logs"
	"github.com/grafana/gcx/internal/notifier"
	"github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	_ "github.com/grafana/gcx/internal/providers/agento11y"       // Provider registrations — blank imports trigger init() self-registration.
	_ "github.com/grafana/gcx/internal/providers/alert"           // Provider registrations — blank imports trigger init() self-registration.
	_ "github.com/grafana/gcx/internal/providers/annotations"     // Provider registrations — blank imports trigger init() self-registration.
	_ "github.com/grafana/gcx/internal/providers/appo11y"         // Provider registrations — blank imports trigger init() self-registration.
	_ "github.com/grafana/gcx/internal/providers/assistant"       // Provider registrations — blank imports trigger init() self-registration.
	_ "github.com/grafana/gcx/internal/providers/dashboards"      // Provider registrations — blank imports trigger init() self-registration.
	_ "github.com/grafana/gcx/internal/providers/datasources"     // Provider registrations — blank imports trigger init() self-registration.
	_ "github.com/grafana/gcx/internal/providers/dbo11y"          // Provider registrations — blank imports trigger init() self-registration.
	_ "github.com/grafana/gcx/internal/providers/errortracking"   // Provider registrations — blank imports trigger init() self-registration.
	_ "github.com/grafana/gcx/internal/providers/faro"            // Provider registrations — blank imports trigger init() self-registration.
	_ "github.com/grafana/gcx/internal/providers/fleet"           // Provider registrations — blank imports trigger init() self-registration.
	_ "github.com/grafana/gcx/internal/providers/instrumentation" // Provider registrations — blank imports trigger init() self-registration.
	_ "github.com/grafana/gcx/internal/providers/irm"             // Provider registrations — blank imports trigger init() self-registration.
	_ "github.com/grafana/gcx/internal/providers/k6"              // Provider registrations — blank imports trigger init() self-registration.
	_ "github.com/grafana/gcx/internal/providers/kg"              // Provider registrations — blank imports trigger init() self-registration.
	_ "github.com/grafana/gcx/internal/providers/logs"            // Provider registrations — blank imports trigger init() self-registration.
	_ "github.com/grafana/gcx/internal/providers/metrics"         // Provider registrations — blank imports trigger init() self-registration.
	_ "github.com/grafana/gcx/internal/providers/ml"              // Provider registrations — blank imports trigger init() self-registration.
	_ "github.com/grafana/gcx/internal/providers/pages"           // Provider registrations — blank imports trigger init() self-registration.
	_ "github.com/grafana/gcx/internal/providers/profiles"        // Provider registrations — blank imports trigger init() self-registration.
	_ "github.com/grafana/gcx/internal/providers/scim"            // Provider registrations — blank imports trigger init() self-registration.
	_ "github.com/grafana/gcx/internal/providers/slo"             // Provider registrations — blank imports trigger init() self-registration.
	_ "github.com/grafana/gcx/internal/providers/stacks"          // Provider registrations — blank imports trigger init() self-registration.
	_ "github.com/grafana/gcx/internal/providers/synth"           // Provider registrations — blank imports trigger init() self-registration.
	_ "github.com/grafana/gcx/internal/providers/traces"          // Provider registrations — blank imports trigger init() self-registration.
	"github.com/grafana/gcx/internal/style"
	"github.com/grafana/gcx/internal/terminal"
	appversion "github.com/grafana/gcx/internal/version"
	"github.com/grafana/grafana-app-sdk/logging"
	"github.com/spf13/cobra"
	"k8s.io/klog/v2"
)

// jsonFlagActive is set to true in PersistentPreRun when the resolved command
// has a --json flag that was explicitly changed by the user. This ensures
// reportError() in main.go emits JSON errors only for commands that actually
// support --json, avoiding false positives from naive os.Args pre-scanning.
//
//nolint:gochecknoglobals
var jsonFlagActive atomic.Bool

// IsJSONFlagActive reports whether the --json flag was actively set by the user
// on the command that was actually executed. Safe for concurrent use.
func IsJSONFlagActive() bool {
	return jsonFlagActive.Load()
}

// humanOutputFlagActive is set to true in PersistentPreRun when the user
// explicitly asked for a human-oriented output format (-o text, wide, yaml, ...)
// on the resolved command. reportError() in main.go uses it to let the explicit
// format override agent mode for errors, as it already does for results.
//
//nolint:gochecknoglobals
var humanOutputFlagActive atomic.Bool

// IsHumanOutputFlagActive reports whether the user explicitly selected a
// non-JSON output format with -o on the command that was actually executed.
// Always false when --json or --jq is set: those keep JSON error documents.
// Safe for concurrent use.
func IsHumanOutputFlagActive() bool {
	return humanOutputFlagActive.Load()
}

func shouldNotifySkills(cmd *cobra.Command) bool {
	if cliOpts, err := internalconfig.LoadCLIOptions(); err == nil && cliOpts.DisableUpdateNotifier != "" {
		return false
	}
	if agent.IsAgentMode() || IsJSONFlagActive() || terminal.IsPiped() {
		return false
	}
	if cmd == nil {
		return false
	}
	if isNonInteractiveCommand(cmd) {
		return false
	}
	if !hasInteractiveTextOutput(cmd) {
		return false
	}
	return true
}

func isNonInteractiveCommand(cmd *cobra.Command) bool {
	if cmd.Name() == "help" || isShellPlumbingCommand(cmd.Name()) {
		return true
	}

	return boolFlagSet(cmd, "help") || boolFlagSet(cmd, "version")
}

func hasInteractiveTextOutput(cmd *cobra.Command) bool {
	flag := cmd.Flags().Lookup("output")
	if flag == nil {
		return true
	}

	switch strings.ToLower(flag.Value.String()) {
	case "text", "table", "wide", "graph", "pretty", "compact":
		return true
	default:
		return false
	}
}

// renamedFlag is a pflag.Value that errors immediately when set, directing users
// to use the new flag name. Used to give a better error than "unknown flag".
type renamedFlag struct{ newName string }

func (r *renamedFlag) String() string { return "" }
func (r *renamedFlag) Type() string   { return "bool" }
func (r *renamedFlag) Set(_ string) error {
	return fmt.Errorf("flag has been renamed; use --%s instead", r.newName)
}
func (r *renamedFlag) IsBoolFlag() bool { return true }

// Command builds the root cobra command for the given version using the
// compile-time registered provider list.
func Command(version string) *cobra.Command {
	return newCommand(version, providers.All())
}

// newCommand builds the root cobra command with an explicit provider list.
// Callers that need to inject providers (e.g. tests) should use this directly.
// Nil entries in pp are silently skipped.
func newCommand(version string, pp []providers.Provider) *cobra.Command {
	noColors := false
	noTruncate := false
	agentFlag := false
	verbosity := 0
	contextName := ""
	insecureLogHTTPPayload := false

	rootCmd := &cobra.Command{
		Use:           path.Base(os.Args[0]),
		Short:         "Control plane for Grafana Cloud operations",
		Long:          "gcx is a unified CLI for managing Grafana resources, dashboards, datasources, alerting, and Cloud product APIs (SLO, IRM, Synthetic Monitoring, Fleet, k6, and more).\n\nRun 'gcx agent skills list' to see bundled Agent Skills with task-specific guidance.",
		SilenceUsage:  true,
		SilenceErrors: true, // We want to print errors ourselves
		Version:       version,
		PersistentPreRun: func(cmd *cobra.Command, args []string) {
			jsonFlagActive.Store(output.IsJSONFlagActive(cmd))
			humanOutputFlagActive.Store(output.IsHumanOutputFlagActive(cmd))

			// Detect TTY state first so all downstream decisions can use it.
			terminal.Detect()

			// Agent mode implies all pipe-aware behaviors regardless of actual TTY state.
			if agent.IsAgentMode() {
				terminal.SetPiped(true)
				terminal.SetNoTruncate(true)
				color.NoColor = true
				style.SetEnabled(false)
			}

			// Explicit --no-truncate flag overrides auto-detection.
			if noTruncate {
				terminal.SetNoTruncate(true)
			}

			// Explicit --no-color flag, NO_COLOR env var, or piped stdout disable color.
			if noColors || os.Getenv("NO_COLOR") != "" || terminal.IsPiped() {
				color.NoColor = true // globally disables colorized output
				style.SetEnabled(false)
			}

			logLevel := new(slog.LevelVar)
			logLevel.Set(slog.LevelError)
			// Multiplying the number of occurrences of the `-v` flag by 4 (gap between log levels in slog)
			// allows us to increase the logger's verbosity.
			logLevel.Set(logLevel.Level() - slog.Level(min(verbosity, 3)*4))

			// A gateway can echo a credential in a response or redirect. Keep
			// ordinary diagnostics available but redact any such log attributes.
			envHeaders, _ := internalconfig.GrafanaHeadersFromEnv()
			logHandler := logs.NewHandler(os.Stderr, &logs.Options{
				Level:       logLevel,
				ReplaceAttr: redactEnvironmentHeaderValues(envHeaders),
			})
			logger := logging.NewSLogLogger(logHandler)

			// Also set klog logger (used by k8s/client-go).
			klog.SetLoggerWithOptions(
				logr.FromSlogHandler(logHandler),
				klog.ContextualLogger(true),
			)

			ctx := logging.Context(cmd.Context(), logger)
			ctx = internalconfig.ContextWithWarningWriter(ctx, cmd.ErrOrStderr())

			// Thread --context into Go context so provider config loaders
			// can discover it via config.ContextNameFromCtx(). GCX_CONTEXT is
			// the flag's environment equivalent and applies when it is unset.
			if contextName == "" {
				contextName = os.Getenv(internalconfig.ContextEnvVar)
			}
			if contextName != "" {
				ctx = internalconfig.ContextWithName(ctx, contextName)
			}

			if insecureLogHTTPPayload && !internalconfig.IsBlankCredentialEnvironmentOverride(internalconfig.GrafanaHeadersEnvVar, os.Getenv(internalconfig.GrafanaHeadersEnvVar)) {
				fmt.Fprintln(cmd.ErrOrStderr(), "WARNING: HTTP payload logging is disabled while GRAFANA_HEADERS is set.")
			} else if insecureLogHTTPPayload {
				fmt.Fprintln(cmd.ErrOrStderr(), "WARNING: --insecure-log-http-payload is set. Authorization tokens, cookies, OAuth refresh tokens, and request bodies will be written to debug logs when using -vvv. Do not share or ship these logs.")
				ctx = httputils.WithPayloadLogging(ctx, true)
			}

			cmd.SetContext(ctx)

			recordTelemetryInfo(cmd, args)
		},
		PersistentPostRun: func(cmd *cobra.Command, _ []string) {
			if !shouldNotifySkills(cmd) {
				return
			}
			_ = notifier.MaybeNotifySkills(cmd.ErrOrStderr())
			_ = notifier.MaybeNotifyVersion(cmd.Context(), cmd.ErrOrStderr(), appversion.Get())
		},
		Annotations: map[string]string{
			cobra.CommandDisplayNameAnnotation: "gcx",
		},
	}

	rootCmd.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		if strings.Contains(err.Error(), "--log-http-payload") && strings.Contains(err.Error(), "flag has been renamed") {
			err = errors.New("--log-http-payload has been renamed; use --insecure-log-http-payload instead")
		}
		return commandUsageError(cmd, err)
	})

	rootCmd.SetOut(os.Stdout)
	rootCmd.SetErr(os.Stderr)
	rootCmd.SetIn(os.Stdin)

	rootCmd.AddCommand(agentcmd.Command())
	rootCmd.AddCommand(api.Command())
	rootCmd.AddCommand(cloudcmd.Command())
	rootCmd.AddCommand(logincmd.Command())
	rootCmd.AddCommand(logincmd.SignupCommand())
	rootCmd.AddCommand(config.Command())
	addDevCommand(rootCmd)
	rootCmd.AddCommand(setup.Command())
	rootCmd.AddCommand(versioncmd.Command())
	rootCmd.AddCommand(docscmd.Command())
	rootCmd.AddCommand(instrumentationcmd.Command())
	rootCmd.AddCommand(datasources.Command())
	rootCmd.AddCommand(resources.Command())

	rootCmd.AddCommand(cmdproviders.Command(pp))
	for _, p := range pp {
		if p == nil {
			continue
		}
		rootCmd.AddCommand(p.Commands()...)
	}

	// Commands introspection — registered last so it sees the full command tree.
	// Pass configOpts so --validate can connect to a live Grafana instance.
	commandsConfigOpts := &config.Options{}
	commandsCmd := commands.Command(rootCmd, commandsConfigOpts)
	commandsConfigOpts.BindFlags(commandsCmd.Flags())
	rootCmd.AddCommand(commandsCmd)

	// Help-tree — compact text tree for agent context injection.
	// Also registered last to see the full command tree.
	rootCmd.AddCommand(helptree.Command(rootCmd))

	// Note: Provider adapter factories are registered by providers.Register()
	// in each provider's init(), which consumes Provider.TypedRegistrations()
	// (no separate adapter.Register() calls exist outside it — see
	// CONSTITUTION.md § Architecture Invariants). The discovery.Registry picks
	// them up via adapter.RegisterAll() when resource commands create a
	// registry instance.

	rootCmd.PersistentFlags().BoolVar(&noColors, "no-color", noColors, "Disable color output")
	rootCmd.PersistentFlags().BoolVar(&noTruncate, "no-truncate", false, "Disable table column truncation (auto-enabled when stdout is piped)")
	rootCmd.PersistentFlags().BoolVar(&agentFlag, "agent", false, "Enable agent mode (JSON output, no color). Auto-detected from known agent identity variables. Set GCX_AGENT_NAME to identify a supported harness, or GCX_AGENT_MODE to control the mode.")
	rootCmd.PersistentFlags().CountVarP(&verbosity, "verbose", "v", "Verbose mode. Multiple -v options increase the verbosity (maximum: 3).")
	rootCmd.PersistentFlags().StringVar(&contextName, "context", "", "Name of the context to use (overrides current-context in config)")
	rootCmd.PersistentFlags().BoolVar(&insecureLogHTTPPayload, "insecure-log-http-payload", false,
		"Log full HTTP request/response bodies including raw credentials, authorization tokens, cookies, and OAuth refresh tokens. Requires -vvv. Do not ship these logs.")
	// Hard error on the old flag name so engineers see the migration message.
	rootCmd.PersistentFlags().Var(&renamedFlag{newName: "insecure-log-http-payload"}, "log-http-payload", "")
	if err := rootCmd.PersistentFlags().MarkHidden("log-http-payload"); err != nil {
		panic(err)
	}

	// Initialize Cobra's built-in help/completion commands here so any code
	// traversing the command tree before ExecuteContext() sees the same shape
	// that Cobra will execute.
	rootCmd.InitDefaultHelpCmd()
	topics := registerHelpTopics(rootCmd)
	rootCmd.SetHelpFunc(style.HelpFunc(rootCmd.HelpFunc(), topics...))
	rootCmd.InitDefaultCompletionCmd()

	wrapArgumentErrors(rootCmd)

	// Apply centralized agent annotations (token_cost, llm_hint) to the
	// full command tree. Must run after all commands are registered.
	agent.ApplyAnnotations(rootCmd)
	return rootCmd
}

// redactEnvironmentHeaderValues masks runtime header values in structured logs,
// including request errors and server-controlled text.
func redactEnvironmentHeaderValues(headers map[string]string) func([]string, slog.Attr) slog.Attr {
	values := make([]string, 0, len(headers))
	for _, value := range headers {
		if value != "" {
			values = append(values, value)
		}
	}
	if len(values) == 0 {
		return nil
	}
	slices.SortFunc(values, func(left, right string) int { return len(right) - len(left) })
	pairs := make([]string, 0, 2*len(values))
	for _, value := range values {
		pairs = append(pairs, value, "[REDACTED]")
	}
	replacer := strings.NewReplacer(pairs...)
	return func(_ []string, attr slog.Attr) slog.Attr {
		if attr.Value.Kind() == slog.KindString || attr.Value.Kind() == slog.KindAny {
			rendered := attr.Value.String()
			if redacted := replacer.Replace(rendered); redacted != rendered {
				attr.Value = slog.StringValue(redacted)
			}
		}
		return attr
	}
}
