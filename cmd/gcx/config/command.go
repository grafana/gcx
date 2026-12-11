package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"

	"charm.land/huh/v2"
	"github.com/grafana/gcx/cmd/gcx/fail"
	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/grafana"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/resources/discovery"
	"github.com/grafana/gcx/internal/secrets"
	"github.com/grafana/gcx/internal/shared"
	"github.com/grafana/gcx/internal/style"
	"github.com/grafana/gcx/internal/terminal"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/sync/errgroup"
)

type Options struct {
	ConfigFile string
	Context    string

	mutationResolved bool
	mutationTarget   config.ConfigSource
	mutationErr      error
}

func (opts *Options) BindFlags(flags *pflag.FlagSet) {
	flags.StringVar(&opts.ConfigFile, "config", "", "Path to the configuration file to use")
	flags.StringVar(&opts.Context, "context", "", "Name of the context to use")

	_ = cobra.MarkFlagFilename(flags, "config", "yaml", "yml")
}

// EffectiveContext returns the context selection for this invocation: an
// explicit --context flag wins, falling back to the GCX_CONTEXT environment
// variable when the flag is unset.
func (opts *Options) EffectiveContext() string {
	if opts.Context != "" {
		return opts.Context
	}
	return os.Getenv(config.ContextEnvVar)
}

// LoadConfigTolerant loads the configuration file (default, or explicitly set via flags)
// and returns it without validation.
// This function should only be used by config-related commands, to allow the
// user to iterate on the configuration until it becomes valid.
func (opts *Options) LoadConfigTolerant(ctx context.Context, extraOverrides ...config.Override) (config.Config, error) {
	var overrides []config.Override

	// Select the target context before applying context-scoped environment
	// variables. Otherwise --context switches only after env values have already
	// been written into the context named by current-context.
	if contextName := opts.EffectiveContext(); contextName != "" {
		overrides = append(overrides, func(cfg *config.Config) error {
			if !cfg.HasContext(contextName) {
				return config.ContextNotFound(contextName, cfg.ContextNames())
			}

			cfg.CurrentContext = contextName
			return nil
		})
	}

	overrides = append(overrides,
		// If Grafana-related env variables are set, use them to configure the
		// current context and Grafana config.
		func(cfg *config.Config) error {
			if cfg.CurrentContext == "" {
				cfg.CurrentContext = config.DefaultContextName
			}

			if !cfg.HasContext(cfg.CurrentContext) {
				cfg.SetContext(cfg.CurrentContext, true, config.Context{})
			}

			curCtx := cfg.Contexts[cfg.CurrentContext]

			if err := config.ParseEnvIntoContext(curCtx); err != nil {
				return err
			}

			// Resolve GRAFANA_PROVIDER_{NAME}_{KEY} environment variables
			// into the current context's Providers map.
			const providerEnvPrefix = "GRAFANA_PROVIDER_"
			for _, envVar := range os.Environ() {
				parts := strings.SplitN(envVar, "=", 2)
				if len(parts) != 2 {
					continue
				}

				key, val := parts[0], parts[1]
				if !strings.HasPrefix(key, providerEnvPrefix) {
					continue
				}
				if providers.IsBlankProviderCredentialEnvironmentOverride(key, val) {
					continue
				}

				suffix := key[len(providerEnvPrefix):]
				nameParts := strings.SplitN(suffix, "_", 2)
				if len(nameParts) != 2 || nameParts[0] == "" || nameParts[1] == "" {
					continue
				}

				providerName := strings.ToLower(nameParts[0])
				// Normalize underscores to dashes to match kebab-case YAML keys
				// (e.g. GRAFANA_PROVIDER_SLO_ORG_ID → provider=slo, key=org-id)
				configKey := strings.ReplaceAll(strings.ToLower(nameParts[1]), "_", "-")

				if curCtx.Providers == nil {
					curCtx.Providers = make(map[string]map[string]string)
				}
				if curCtx.Providers[providerName] == nil {
					curCtx.Providers[providerName] = make(map[string]string)
				}
				curCtx.Providers[providerName][configKey] = val
			}

			return nil
		},
	)
	overrides = append(overrides, extraOverrides...)

	return config.LoadLayered(ctx, opts.ConfigFile, overrides...)
}

// LoadConfig loads the configuration file (default, or explicitly set via flags) and validates it.
func (opts *Options) LoadConfig(ctx context.Context) (config.Config, error) {
	validator := func(cfg *config.Config) error {
		// Ensure that the current context actually exists.
		if !cfg.HasContext(cfg.CurrentContext) {
			return config.ContextNotFound(cfg.CurrentContext, cfg.ContextNames())
		}

		return cfg.GetCurrentContext().Validate(ctx)
	}

	return opts.LoadConfigTolerant(ctx, validator)
}

// LoadGrafanaConfig loads the configuration file and constructs a REST config from it.
// When OAuth proxy mode is active, it wires the OnRefresh callback to persist
// refreshed tokens back to the config file.
func (opts *Options) LoadGrafanaConfig(ctx context.Context) (config.NamespacedRESTConfig, error) {
	restCfg, _, err := opts.LoadGrafanaConfigWithContext(ctx)
	return restCfg, err
}

// LoadGrafanaConfigWithContext is like LoadGrafanaConfig but also returns the current
// Context, so callers can read its per-context settings.
func (opts *Options) LoadGrafanaConfigWithContext(ctx context.Context) (config.NamespacedRESTConfig, *config.Context, error) {
	cfg, err := opts.LoadConfig(ctx)
	if err != nil {
		return config.NamespacedRESTConfig{}, nil, err
	}

	current := cfg.GetCurrentContext()
	restCfg, err := current.ToRESTConfig(ctx)
	if err != nil {
		return config.NamespacedRESTConfig{}, nil, err
	}
	restCfg.WireTokenPersistence(ctx, opts.ConfigSource(), cfg.CurrentContext, current.Stack, cfg.Sources)

	return restCfg, current, nil
}

// loadConfigTolerantLayered loads the configuration using the layered discovery
// mechanism (system → user → local), without validation.
// This function should only be used by config-related commands, to allow the
// user to iterate on the configuration until it becomes valid.
func (opts *Options) loadConfigTolerantLayered(ctx context.Context) (config.Config, error) {
	return config.LoadLayered(ctx, opts.ConfigFile)
}

func (opts *Options) ConfigSource() config.Source {
	if opts.ConfigFile != "" {
		return config.ExplicitConfigFile(opts.ConfigFile)
	}

	return config.StandardLocation()
}

// MutationConfigSource resolves the single raw config document a mutating
// command may safely rewrite. Layered reads can combine several documents, but
// writing that merged view to an arbitrary user file can be shadowed by a local
// layer or flatten unrelated layers. Explicit --config and GCX_CONFIG remain
// authoritative; otherwise a sole discovered source is used and ambiguity is
// rejected with guidance to choose one.
func (opts *Options) MutationConfigSource() config.Source {
	return func() (string, error) {
		target, err := opts.resolveMutationConfigTarget()
		return target.Path, err
	}
}

// MutationConfigTarget returns the exact raw config document selected for a
// mutation together with its discovery provenance. Credential-accepting
// commands use the provenance to require an explicit --config/GCX_CONFIG trust
// decision before handing a fresh secret to an auto-discovered repository
// config.
func (opts *Options) MutationConfigTarget() (config.ConfigSource, error) {
	return opts.resolveMutationConfigTarget()
}

func (opts *Options) resolveMutationConfigTarget() (config.ConfigSource, error) {
	if !opts.mutationResolved {
		opts.mutationResolved = true
		switch {
		case opts.ConfigFile != "":
			opts.mutationTarget = config.ConfigSource{Path: opts.ConfigFile, Type: "explicit"}
			return opts.mutationTarget, nil
		case os.Getenv(config.ConfigFileEnvVar) != "":
			opts.mutationTarget = config.ConfigSource{Path: os.Getenv(config.ConfigFileEnvVar), Type: "explicit"}
			return opts.mutationTarget, nil
		}

		sources, err := config.DiscoverSources()
		if err != nil {
			opts.mutationErr = fmt.Errorf("discover config write target: %w", err)
			return opts.mutationTarget, opts.mutationErr
		}
		switch len(sources) {
		case 0:
			path, err := config.StandardLocation()()
			if err != nil {
				opts.mutationErr = err
				return opts.mutationTarget, opts.mutationErr
			}
			opts.mutationTarget = config.ConfigSource{Path: path, Type: "user"}
		case 1:
			opts.mutationTarget = sources[0]
		default:
			paths := make([]string, 0, len(sources))
			for _, source := range sources {
				paths = append(paths, source.Path)
			}
			opts.mutationErr = gcxerrors.DetailedError{
				Summary: "Configuration write target is ambiguous",
				Details: "This command reads a layered configuration from multiple files and cannot safely choose one to update: " +
					strings.Join(paths, ", "),
				Suggestions: []string{
					"Re-run with --config <path> to choose the file that should own the updated credentials",
				},
			}
		}
	}
	return opts.mutationTarget, opts.mutationErr
}

func Command() *cobra.Command {
	configOpts := &Options{}

	cmd := &cobra.Command{
		Use:   "config",
		Short: "View or manipulate configuration settings",
		Long: fmt.Sprintf(`View or manipulate configuration settings.

--config or $%[3]s selects one explicit file and bypasses layering.
Otherwise gcx merges every existing source from lowest to highest priority:

1. System configuration: $XDG_CONFIG_DIRS/%[1]s/%[2]s (for example, /etc/xdg/%[1]s/%[2]s).
2. User configuration: $HOME/.config/%[1]s/%[2]s, then the platform $XDG_CONFIG_HOME fallback.
3. Repository configuration: .gcx.yaml in the current directory.

Credential-bearing stack and Cloud entries are atomic across layers; contexts
merge only their references and datasource defaults.
`, config.StandardConfigFolder, config.StandardConfigFileName, config.ConfigFileEnvVar),
	}

	configOpts.BindFlags(cmd.PersistentFlags())

	cmd.AddCommand(checkCmd(configOpts))
	cmd.AddCommand(currentContextCmd(configOpts))
	cmd.AddCommand(editCmd(configOpts))
	cmd.AddCommand(pathCmd(configOpts))
	cmd.AddCommand(setCmd(configOpts))
	cmd.AddCommand(unsetCmd(configOpts))
	cmd.AddCommand(useContextCmd(configOpts))
	cmd.AddCommand(viewCmd(configOpts))
	cmd.AddCommand(listContextsCmd(configOpts))

	return cmd
}

type viewOpts struct {
	IO cmdio.Options

	Minify bool
	Raw    bool
}

func (opts *viewOpts) BindFlags(flags *pflag.FlagSet) {
	opts.IO.DefaultFormat("yaml")
	opts.IO.BindFlags(flags)

	// Override the default yaml codec to enable bytes ↔ base64 conversion
	opts.IO.RegisterCustomCodec("yaml", &format.YAMLCodec{
		BytesAsBase64: true,
	})

	flags.BoolVar(&opts.Minify, "minify", opts.Minify, "Remove all information not used by current-context from the output")
	flags.BoolVar(&opts.Raw, "raw", opts.Raw, "Display sensitive information")
}

func (opts *viewOpts) Validate() error {
	if err := opts.IO.Validate(); err != nil {
		return err
	}

	return nil
}

func viewCmd(configOpts *Options) *cobra.Command {
	opts := &viewOpts{}

	cmd := &cobra.Command{
		Use:     "view",
		Args:    cobra.NoArgs,
		Short:   "Display the current configuration",
		Example: "\n\tgcx config view",
		Annotations: map[string]string{
			agent.AnnotationTokenCost: "medium",
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}

			cfg, err := configOpts.LoadConfigTolerant(cmd.Context())
			if err != nil {
				return err
			}

			if opts.Minify {
				cfg, err = config.Minify(cfg)
				if err != nil {
					return err
				}
			}

			if !opts.Raw {
				if err := secrets.Redact(&cfg); err != nil {
					return fmt.Errorf("could not redact secrets from configuration: %w", err)
				}

				registered := providers.All()
				for _, stack := range cfg.Stacks {
					if stack != nil && stack.Providers != nil {
						providers.RedactSecrets(stack.Providers, registered)
					}
				}
			}

			return opts.IO.Encode(cmd.OutOrStdout(), cfg)
		},
	}

	opts.BindFlags(cmd.Flags())

	return cmd
}

// ioOpts is the shared options struct for config subcommands whose only
// output concern is the shared codec flags (-o/--json/--jq). The default
// format is a custom codec reproducing the command's historical human
// rendering byte-for-byte; agent mode and explicit -o json/yaml get the
// structured value through the same Encode call. `config check` is the
// exception: it keeps its prose report in agent mode unless an output flag is
// passed explicitly.
type ioOpts struct {
	IO cmdio.Options
}

func (opts *ioOpts) setup(flags *pflag.FlagSet, defaultFormat string, codec format.Codec) {
	opts.IO.RegisterCustomCodec(defaultFormat, codec)
	opts.IO.DefaultFormat(defaultFormat)
	opts.IO.BindFlags(flags)
}

func (opts *ioOpts) Validate() error {
	return opts.IO.Validate()
}

// currentContextResult is the structured result of `config current-context`.
// The key matches the config-file field so agents see the same name in
// `config view` and here.
type currentContextResult struct {
	CurrentContext string `json:"current-context" yaml:"current-context"`
}

// currentContextTextCodec renders the historical kubectl-style bare context
// name, byte-identical to the pre-codec output.
type currentContextTextCodec struct{}

func (c *currentContextTextCodec) Format() format.Format { return "text" }

func (c *currentContextTextCodec) Decode(io.Reader, any) error {
	return errors.New("text codec does not support decoding")
}

func (c *currentContextTextCodec) Encode(w io.Writer, value any) error {
	result, ok := value.(currentContextResult)
	if !ok {
		return errors.New("invalid data type for current-context text codec: expected currentContextResult")
	}
	_, err := fmt.Fprintln(w, result.CurrentContext)
	return err
}

func currentContextCmd(configOpts *Options) *cobra.Command {
	opts := &ioOpts{}

	cmd := &cobra.Command{
		Use:     "current-context",
		Args:    cobra.NoArgs,
		Short:   "Display the current context name",
		Long:    "Display the current context name.",
		Example: "\n\tgcx config current-context",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}

			cfg, err := configOpts.LoadConfigTolerant(cmd.Context())
			if err != nil {
				return err
			}

			return opts.IO.Encode(cmd.OutOrStdout(), currentContextResult{CurrentContext: cfg.CurrentContext})
		},
	}

	opts.setup(cmd.Flags(), "text", &currentContextTextCodec{})

	return cmd
}

// contextListEntry is one context row in the `config list-contexts` result.
type contextListEntry struct {
	Current bool   `json:"current" yaml:"current"`
	Name    string `json:"name" yaml:"name"`
	Server  string `json:"server,omitempty" yaml:"server,omitempty"`
}

// contextListResult is the single shape passed to every codec for
// `config list-contexts` (Pattern 13: format-agnostic data).
type contextListResult struct {
	Contexts []contextListEntry `json:"contexts" yaml:"contexts"`
}

// contextsTableCodec renders the historical CURRENT/NAME/GRAFANA SERVER
// table, byte-identical to the pre-codec output.
type contextsTableCodec struct{}

func (c *contextsTableCodec) Format() format.Format { return "table" }

func (c *contextsTableCodec) Decode(io.Reader, any) error {
	return errors.New("table codec does not support decoding")
}

func (c *contextsTableCodec) Encode(w io.Writer, value any) error {
	result, ok := value.(contextListResult)
	if !ok {
		return errors.New("invalid data type for contexts table codec: expected contextListResult")
	}

	t := style.NewTable("CURRENT", "NAME", "GRAFANA SERVER")
	for _, entry := range result.Contexts {
		server := entry.Server
		if server == "" {
			server = " "
		}

		current := " "
		if entry.Current {
			current = "*"
		}

		t.Row(current, entry.Name, server)
	}

	return t.Render(w)
}

func listContextsCmd(configOpts *Options) *cobra.Command {
	opts := &ioOpts{}

	cmd := &cobra.Command{
		Use:     "list-contexts",
		Args:    cobra.NoArgs,
		Short:   "List the contexts defined in the configuration",
		Long:    "List the contexts defined in the configuration.",
		Example: "\n\tgcx config list-contexts",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}

			cfg, err := configOpts.LoadConfigTolerant(cmd.Context())
			if err != nil {
				return err
			}

			// Sorted by name for determinism — Contexts is a map, and the
			// historical row order was whatever map iteration produced.
			names := slices.Sorted(maps.Keys(cfg.Contexts))
			entries := make([]contextListEntry, 0, len(names))
			for _, name := range names {
				server := ""
				if gCtx := cfg.Contexts[name]; gCtx.Grafana != nil {
					server = gCtx.Grafana.Server
				}

				entries = append(entries, contextListEntry{
					Current: cfg.CurrentContext == name,
					Name:    name,
					Server:  server,
				})
			}

			return opts.IO.Encode(cmd.OutOrStdout(), contextListResult{Contexts: entries})
		},
	}

	opts.setup(cmd.Flags(), "table", &contextsTableCodec{})

	return cmd
}

// Statuses reported for each step of a `config check` context.
const (
	checkStatusOK      = "ok"
	checkStatusError   = "error"
	checkStatusWarning = "warning"
	checkStatusSkipped = "skipped"
)

// Values of checkContextResult.AuthMethodSource and ContextType.
const (
	authSourceConfig      = "config"
	authSourceInferred    = "inferred"
	authSourceEnvironment = "environment"

	contextTypeCloud  = "cloud"
	contextTypeOnPrem = "on-prem"
)

// checkStep is the outcome of one check (configuration, connectivity, version).
// Message is human-readable detail; data lives in its own field (Name for the
// current context, Version for the Grafana version).
type checkStep struct {
	Status  string `json:"status" yaml:"status"`
	Name    string `json:"name,omitempty" yaml:"name,omitempty"`
	Version string `json:"version,omitempty" yaml:"version,omitempty"`
	Message string `json:"message,omitempty" yaml:"message,omitempty"`
}

// checkContextResult is the structured outcome of checking one context.
// AuthMethodSource says where AuthMethod came from (config, inferred or
// environment); ContextType is "cloud" or "on-prem".
type checkContextResult struct {
	Name             string    `json:"name" yaml:"name"`
	Status           string    `json:"status" yaml:"status"`
	AuthMethod       string    `json:"auth-method,omitempty" yaml:"auth-method,omitempty"`
	AuthMethodSource string    `json:"auth-method-source,omitempty" yaml:"auth-method-source,omitempty"`
	ContextType      string    `json:"context-type,omitempty" yaml:"context-type,omitempty"`
	Configuration    checkStep `json:"configuration" yaml:"configuration"`
	Connectivity     checkStep `json:"connectivity" yaml:"connectivity"`
	GrafanaVersion   checkStep `json:"grafana-version" yaml:"grafana-version"`
	Suggestions      []string  `json:"suggestions,omitempty" yaml:"suggestions,omitempty"`
}

// checkResult is the single shape passed to every codec for `config check`
// (Pattern 13: format-agnostic data). It carries diagnostics only: no
// credentials or tokens are ever included.
type checkResult struct {
	ConfigFile     string               `json:"config-file" yaml:"config-file"`
	CurrentContext checkStep            `json:"current-context" yaml:"current-context"`
	Contexts       []checkContextResult `json:"contexts" yaml:"contexts"`
	Failed         int                  `json:"failed" yaml:"failed"`
}

// checkTextCodec is the default codec for `config check`. The human report is
// written while the checks run, so Encode is only reached for the structured
// formats and never for the default text output.
type checkTextCodec struct{}

func (c *checkTextCodec) Format() format.Format { return "text" }

func (c *checkTextCodec) Decode(io.Reader, any) error {
	return errors.New("text codec does not support decoding")
}

func (c *checkTextCodec) Encode(io.Writer, any) error {
	return errors.New("text codec renders the report while the checks run")
}

func checkCmd(configOpts *Options) *cobra.Command {
	opts := &ioOpts{}

	cmd := &cobra.Command{
		Use:   "check",
		Args:  cobra.NoArgs,
		Short: "Check configuration contexts for issues",
		Long: `Check configured contexts for issues.

Without --context, checks every configured context. With --context, checks only the selected context.`,
		Example: `
	gcx config check
	gcx config check --context production

	# Structured output for scripts and agents; failed checks still exit non-zero
	gcx config check -o json`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}

			cfg, err := configOpts.LoadConfigTolerant(cmd.Context())
			if err != nil {
				return err
			}

			// Any format other than the default text report renders the
			// collected results once, after every context has been checked.
			// Agent mode keeps its prose report unless an output flag was
			// passed explicitly.
			explicitFormat := cmd.Flags().Changed("output") || cmd.Flags().Changed("json") || cmd.Flags().Changed("jq")
			structured := opts.IO.OutputFormat != "text" && (explicitFormat || !agent.IsAgentMode())
			result := checkResult{ConfigFile: cfg.Source, Contexts: []checkContextResult{}}

			stdout := cmd.OutOrStdout()
			reportWriter := stdout
			var agentReport bytes.Buffer
			switch {
			case structured:
				reportWriter = io.Discard
			case agent.IsAgentMode():
				reportWriter = &agentReport
			}

			cmdio.Success(reportWriter, "Configuration file: %s", cmdio.Green(cfg.Source))

			failedChecks := 0
			failureExitCodes := make(map[int]struct{})
			recordFailure := func(err error) {
				failedChecks++
				exitCode := gcxerrors.ExitGeneralError
				if err != nil {
					detailedErr := fail.ErrorToDetailedError(err)
					if detailedErr != nil && detailedErr.ExitCode != nil {
						exitCode = *detailedErr.ExitCode
					}
				}
				failureExitCodes[exitCode] = struct{}{}
			}
			switch {
			case cfg.CurrentContext == "":
				cmdio.Error(reportWriter, "Current context: %s", cmdio.Red("<undefined>"))
				result.CurrentContext = checkStep{Status: checkStatusError, Message: "<undefined>"}
				recordFailure(nil)
			case !cfg.HasContext(cfg.CurrentContext):
				notFound := config.ContextNotFound(cfg.CurrentContext, nil).Error()
				cmdio.Error(reportWriter, "Current context: %s", cmdio.Red(notFound))
				result.CurrentContext = checkStep{Status: checkStatusError, Message: notFound}
				recordFailure(nil)
			default:
				cmdio.Success(reportWriter, "Current context: %s", cmdio.Green(cfg.CurrentContext))
				result.CurrentContext = checkStep{Status: checkStatusOK, Name: cfg.CurrentContext}
			}

			fmt.Fprintln(reportWriter)

			// Check contexts concurrently, each into its own buffer. Goroutines
			// return nil and stash real errors per-index so one failing context
			// never cancels the others (matches the prior serial semantics).
			// Without --context, names are sorted and buffers flushed in that
			// order, so output is deterministic (the prior serial loop ranged a
			// map, so ordering was previously non-deterministic). An explicit
			// --context scopes the diagnostic to the selected context.
			names := []string{cfg.CurrentContext}
			if configOpts.EffectiveContext() == "" {
				names = make([]string, 0, len(cfg.Contexts))
				for name := range cfg.Contexts {
					names = append(names, name)
				}
				sort.Strings(names)
			}

			// Load resolves only the selected context eagerly. Resolve the
			// remaining contexts that this invocation will validate up front:
			// this mutates cfg's keychain bookkeeping and so cannot run inside
			// the concurrent checks below. Missing or foreign references become
			// typed rejection evidence and are therefore reported with
			// connectivity skipped instead of being sent upstream.
			for _, name := range names {
				cfg.ResolveContext(name)
			}

			bufs := make([]bytes.Buffer, len(names))
			errs := make([]error, len(names))
			results := make([]checkContextResult, len(names))
			source := configOpts.ConfigSource()

			g, gctx := errgroup.WithContext(cmd.Context())
			g.SetLimit(shared.DefaultMaxConcurrency)
			for i, name := range names {
				g.Go(func() error {
					errs[i] = checkContext(gctx, &cfg, cfg.Contexts[name], source, &bufs[i], &results[i])
					return nil
				})
			}
			_ = g.Wait()

			for i := range names {
				_, _ = io.Copy(reportWriter, &bufs[i])
				result.Contexts = append(result.Contexts, results[i])
				if errs[i] == nil {
					continue
				}
				if ctxErr := cmd.Context().Err(); ctxErr != nil {
					return ctxErr
				}
				if errors.Is(errs[i], context.Canceled) {
					return context.Canceled
				}
				recordFailure(errs[i])
			}

			result.Failed = failedChecks

			exitCode := checkExitCode(failureExitCodes)

			if structured {
				return encodeCheckResult(&opts.IO, stdout, result, exitCode, errs)
			}

			if failedChecks != 0 {
				if agent.IsAgentMode() {
					if _, err := cmd.ErrOrStderr().Write(agentReport.Bytes()); err != nil {
						return fmt.Errorf("write configuration check report: %w", err)
					}
					return gcxerrors.DetailedError{
						Summary:  "Configuration check failed",
						Details:  strings.TrimSpace(agentReport.String()),
						ExitCode: &exitCode,
						Suggestions: []string{
							"Review the failed contexts in the diagnostic report",
							"Resolve the reported issues, then rerun: gcx config check",
						},
					}
				}
				return fmt.Errorf("%d configuration check(s) failed: %w", failedChecks, gcxerrors.NewAlreadyReportedError(exitCode))
			}

			if agent.IsAgentMode() {
				if _, err := stdout.Write(agentReport.Bytes()); err != nil {
					return fmt.Errorf("write configuration check report: %w", err)
				}
			}
			return nil
		},
	}

	opts.setup(cmd.Flags(), "text", &checkTextCodec{})

	return cmd
}

// checkExitCode picks the exit code for failed checks: the shared code when
// every failure agrees, the general error code otherwise.
func checkExitCode(failureExitCodes map[int]struct{}) int {
	if len(failureExitCodes) == 1 {
		for code := range failureExitCodes {
			return code
		}
	}
	return gcxerrors.ExitGeneralError
}

// encodeCheckResult writes the structured report. It is the complete output,
// so a failed check only carries the exit status.
func encodeCheckResult(outOpts *cmdio.Options, w io.Writer, result checkResult, exitCode int, contextErrs []error) error {
	if err := outOpts.Encode(w, result); err != nil {
		return err
	}
	if result.Failed == 0 {
		return nil
	}
	// The complete result is already on stdout, so return an EmittedError. It
	// keeps the exit code and carries the per-context errors for the reporter.
	causes := append([]error{fmt.Errorf("%d configuration check(s) failed", result.Failed)}, contextErrs...)
	return gcxerrors.NewEmittedError(exitCode, errors.Join(causes...))
}

func checkContext(ctx context.Context, cfg *config.Config, gCtx *config.Context, source config.Source, stdout io.Writer, res *checkContextResult) error {
	*res = checkContextResult{
		Name:           gCtx.Name,
		Status:         checkStatusError,
		Configuration:  checkStep{Status: checkStatusSkipped},
		Connectivity:   checkStep{Status: checkStatusSkipped},
		GrafanaVersion: checkStep{Status: checkStatusSkipped},
	}

	title := "Context: "
	titleLen := len(title) + len(gCtx.Name)
	title += cmdio.Bold(gCtx.Name)

	summarizeError := func(err error) string {
		// ErrorToDetailedError returns nil for chains carrying an
		// EmittedError (result already on stdout — nothing to render).
		detailedErr := fail.ErrorToDetailedError(err)
		if detailedErr == nil {
			return err.Error()
		}

		return fmt.Sprintf("%s: %s", detailedErr.Summary, err.Error())
	}

	printSuggestions := func(err error) {
		detailedErr := fail.ErrorToDetailedError(err)
		if detailedErr != nil && len(detailedErr.Suggestions) != 0 {
			res.Suggestions = append(res.Suggestions, detailedErr.Suggestions...)
			cmdio.Info(stdout, "Suggestions:\n")
			for _, suggestion := range detailedErr.Suggestions {
				fmt.Fprintf(stdout, "  • %s\n", suggestion)
			}
			fmt.Fprintln(stdout)
		}
	}

	fmt.Fprintln(stdout, cmdio.Yellow(title))
	fmt.Fprintln(stdout, cmdio.Yellow(strings.Repeat("=", titleLen)))

	if err := gCtx.Validate(ctx); err != nil {
		res.Configuration = checkStep{Status: checkStatusError, Message: summarizeError(err)}
		cmdio.Error(stdout, "Configuration: %s", cmdio.Red(summarizeError(err)))
		cmdio.Warning(stdout, "Connectivity: %s", cmdio.Yellow("skipped"))
		cmdio.Warning(stdout, "Grafana version: %s", cmdio.Yellow("skipped")+"\n")

		printSuggestions(err)
		return err
	}

	res.Configuration = checkStep{Status: checkStatusOK, Message: "valid"}
	cmdio.Success(stdout, "Configuration: %s", cmdio.Green("valid"))

	authMethod, err := gCtx.EffectiveGrafanaAuthMethod()
	if err != nil {
		// Validate above uses the same selector, so this is defensive against a
		// future validation/transport drift rather than an expected branch.
		res.Configuration = checkStep{Status: checkStatusError, Message: err.Error()}
		cmdio.Error(stdout, "Configuration: %s", cmdio.Red(err.Error()))
		cmdio.Warning(stdout, "Connectivity: %s", cmdio.Yellow("skipped"))
		cmdio.Warning(stdout, "Grafana version: %s", cmdio.Yellow("skipped")+"\n")
		return err
	}
	res.AuthMethod = authMethod
	res.AuthMethodSource = authSourceConfig
	switch {
	case gCtx.Grafana.AuthMethod == "":
		authMethod += " (inferred)"
		res.AuthMethodSource = authSourceInferred
	case !strings.EqualFold(authMethod, gCtx.Grafana.AuthMethod):
		authMethod += " (environment override)"
		res.AuthMethodSource = authSourceEnvironment
	}
	cmdio.Info(stdout, "Auth method: %s", authMethod)

	isCloud := gCtx.IsCloud()
	contextType := "On-prem"
	res.ContextType = contextTypeOnPrem
	if isCloud {
		contextType = "Grafana Cloud"
		res.ContextType = contextTypeCloud
	}
	cmdio.Info(stdout, "Context type: %s", contextType)

	restCfg, err := gCtx.ToRESTConfig(ctx)
	if err != nil {
		res.Configuration = checkStep{Status: checkStatusError, Message: err.Error()}
		cmdio.Error(stdout, "Configuration: %s", cmdio.Red(err.Error()))
		cmdio.Warning(stdout, "Connectivity: %s", cmdio.Yellow("skipped"))
		cmdio.Warning(stdout, "Grafana version: %s", cmdio.Yellow("skipped")+"\n")
		return err
	}
	restCfg.WireTokenPersistence(ctx, source, gCtx.Name, gCtx.Stack, cfg.Sources)

	if _, err := discovery.NewDefaultRegistry(ctx, restCfg); err != nil {
		res.Connectivity = checkStep{Status: checkStatusError, Message: summarizeError(err)}
		cmdio.Error(stdout, "Connectivity: %s", cmdio.Red(summarizeError(err)))
		cmdio.Warning(stdout, "Grafana version: %s", cmdio.Yellow("skipped")+"\n")
		printSuggestions(err)
		return err
	}

	res.Connectivity = checkStep{Status: checkStatusOK, Message: "online"}
	cmdio.Success(stdout, "Connectivity: %s", cmdio.Green("online"))

	version, raw, err := grafana.GetVersion(ctx, gCtx)
	if err != nil {
		res.GrafanaVersion = checkStep{Status: checkStatusError, Message: summarizeError(err)}
		cmdio.Error(stdout, "Grafana version: %s", cmdio.Red(summarizeError(err))+"\n")
		printSuggestions(err)
		return err
	}

	switch {
	case version == nil && raw == "" && isCloud:
		// Grafana Cloud (dev/ops) environments don't expose the version
		// field via /api/health. Report the platform instead of a cryptic
		// "hidden by server" line.
		res.GrafanaVersion = checkStep{Status: checkStatusOK, Message: "version is not reported by Grafana Cloud"}
		res.Status = checkStatusOK
		cmdio.Success(stdout, "Grafana version: %s", cmdio.Green("Grafana Cloud")+"\n")
	case version == nil && raw == "":
		res.GrafanaVersion = checkStep{Status: checkStatusWarning, Message: "hidden by server (anonymous /api/health)"}
		res.Status = checkStatusOK
		cmdio.Warning(stdout, "Grafana version: %s\n", cmdio.Yellow("hidden by server (anonymous /api/health)"))
	case version == nil:
		res.GrafanaVersion = checkStep{Status: checkStatusWarning, Message: "unparseable: " + raw}
		res.Status = checkStatusOK
		cmdio.Warning(stdout, "Grafana version: %s\n", cmdio.Yellow("unparseable: "+raw))
	case version.Major() < 12:
		err := &grafana.VersionIncompatibleError{Version: version}
		res.GrafanaVersion = checkStep{Status: checkStatusError, Message: err.Error()}
		cmdio.Error(stdout, "Grafana version: %s", cmdio.Red(err.Error())+"\n")
		printSuggestions(err)
		return err
	default:
		res.GrafanaVersion = checkStep{Status: checkStatusOK, Version: version.String()}
		res.Status = checkStatusOK
		cmdio.Success(stdout, "Grafana version: %s", cmdio.Green(version.String())+"\n")
	}

	return nil
}

// useContextTextCodec renders the historical confirmation line for the
// use-context SingleMutation result, byte-identical to the pre-codec output.
type useContextTextCodec struct{}

func (c *useContextTextCodec) Format() format.Format { return "text" }

func (c *useContextTextCodec) Decode(io.Reader, any) error {
	return errors.New("text codec does not support decoding")
}

func (c *useContextTextCodec) Encode(w io.Writer, value any) error {
	result, ok := value.(cmdio.SingleMutation)
	if !ok {
		return errors.New("invalid data type for use-context text codec: expected SingleMutation")
	}
	if result.Changed != nil && !*result.Changed {
		cmdio.Success(w, "Context already set to \"%s\"", result.Target.Name)
		return nil
	}
	cmdio.Success(w, "Context set to \"%s\"", result.Target.Name)
	return nil
}

func useContextCmd(configOpts *Options) *cobra.Command {
	var fileType string
	opts := &ioOpts{}

	cmd := &cobra.Command{
		Use:     "use-context [CONTEXT_NAME]",
		Args:    cobra.MaximumNArgs(1),
		Aliases: []string{"use"},
		Short:   "Set the current context",
		Long: `Set the current context and update the configuration file.

Run without arguments to pick a context interactively, or pass "-" to switch
back to the previously active context.

In agent mode or when stdout is not a TTY, a context name is required.

When multiple config files are loaded (e.g. a local .gcx.yaml alongside the
user config), use --file to choose which layer to update.`,
		Example: `
	gcx config use-context dev-instance
	gcx config use                 # interactive picker
	gcx config use -               # previous context

	# Update the local .gcx.yaml when both user and local configs exist
	gcx config use-context --file local dev-instance`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}

			// Cross-layer load: a context defined only in the user layer is
			// still a valid target when --file local is specified, and the
			// interactive picker needs the merged view.
			layered, err := config.LoadLayered(cmd.Context(), configOpts.ConfigFile)
			if err != nil {
				return err
			}

			target, err := resolveUseContextTarget(layered, args)
			if err != nil {
				if errors.Is(err, huh.ErrUserAborted) {
					// Interactive-only path (the picker requires a TTY and is
					// disabled in agent mode), so the note stays on stdout.
					cmdio.Info(cmd.OutOrStdout(), "Aborted.")
					return nil
				}
				return err
			}

			if !layered.HasContext(target) {
				return config.ContextNotFound(target, layered.ContextNames())
			}

			// Load only the target layer so we don't write cross-layer entries.
			cfg, src, err := config.LoadForWrite(cmd.Context(), configOpts.ConfigFile, fileType)
			if err != nil {
				return err
			}

			result := cmdio.NewSingleMutation("use-context", cmdio.MutationTarget{Kind: "context", Name: target})

			prev := cfg.CurrentContext
			if prev == target {
				changed := false
				result.Changed = &changed
				return opts.IO.Encode(cmd.OutOrStdout(), result)
			}

			cfg.CurrentContext = target
			if err := config.Write(cmd.Context(), src, cfg); err != nil {
				return err
			}

			if prev != "" {
				if err := config.WritePreviousContext(cmd.Context(), prev); err != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: could not record previous context at %s: %v\n", config.PreviousContextPath(), err)
				}
			}

			changed := true
			result.Changed = &changed
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}

	cmd.Flags().StringVar(&fileType, "file", "", "Config layer to write to (system, user, local)")
	opts.setup(cmd.Flags(), "text", &useContextTextCodec{})

	return cmd
}

func resolveUseContextTarget(cfg config.Config, args []string) (string, error) {
	if len(args) == 0 {
		return pickContextInteractively(cfg)
	}
	name := args[0]
	if name == "-" {
		prev, err := config.ReadPreviousContext()
		if err != nil {
			return "", err
		}
		if prev == "" {
			return "", errors.New("no previous context recorded — switch contexts at least once with 'gcx config use-context <name>' to enable '-'")
		}
		return prev, nil
	}
	return name, nil
}

func pickContextInteractively(cfg config.Config) (string, error) {
	// Agent mode is an intentional non-interactive contract: never prompt, and
	// hand back a structured error the agent can act on.
	if agent.IsAgentMode() {
		return "", gcxerrors.DetailedError{
			Summary:     "interactive picker disabled in agent mode",
			Suggestions: []string{"Pass a context name, e.g. gcx config use-context dev-instance"},
		}
	}
	// The picker reads from and writes to the controlling terminal directly —
	// huh does not honor cobra's writers — so the TTY check must consult the
	// process stdout via terminal.StdoutIsTerminal(), not cmd.OutOrStdout(). A
	// piped invocation (e.g. `gcx config use | cat`) has no terminal to drive.
	if !terminal.StdoutIsTerminal() {
		return "", gcxerrors.DetailedError{
			Summary:     "interactive picker requires a TTY",
			Suggestions: []string{"Pass a context name, e.g. gcx config use-context dev-instance"},
		}
	}
	if len(cfg.Contexts) == 0 {
		return "", gcxerrors.DetailedError{
			Summary:     "no contexts defined",
			Suggestions: []string{"Create one with 'gcx login' or 'gcx config set'"},
		}
	}

	names := make([]string, 0, len(cfg.Contexts))
	for name := range cfg.Contexts {
		names = append(names, name)
	}
	sort.Strings(names)

	// Surface the current context first (kubectx-style) and pre-select it: the
	// common case is toggling away from and back to it, so it should be the
	// default highlight rather than buried in alphabetical order.
	if cur := cfg.CurrentContext; cur != "" {
		if _, ok := cfg.Contexts[cur]; ok {
			reordered := make([]string, 0, len(names))
			reordered = append(reordered, cur)
			for _, name := range names {
				if name != cur {
					reordered = append(reordered, name)
				}
			}
			names = reordered
		}
	}

	options := make([]huh.Option[string], 0, len(names))
	for _, name := range names {
		label := name
		if cfg.CurrentContext == name {
			label = name + " (current)"
		}
		options = append(options, huh.NewOption(label, name))
	}

	selected := cfg.CurrentContext // pre-select the current context, if any
	form := huh.NewForm(huh.NewGroup(
		huh.NewSelect[string]().
			Title("Select a context").
			Options(options...).
			Value(&selected),
	))
	if err := form.Run(); err != nil {
		return "", err
	}
	return selected, nil
}

// configMutation is the structured result of `config set` / `config unset`.
// The shared cmdio mutation family targets kind/name/uid objects; a config
// mutation acts on a dot-path property within a layered config file, so this
// bespoke shape carries the discriminators (type, schema_version) required of
// result-family documents plus the fields the domain actually has.
type configMutation struct {
	Type          string `json:"type" yaml:"type"`
	SchemaVersion string `json:"schema_version" yaml:"schema_version"`
	Action        string `json:"action" yaml:"action"`
	// Property is the fully resolved dot-path (bare paths are resolved
	// against the current context before the write).
	Property string `json:"property" yaml:"property"`
	// File is the config file the mutation was written to.
	File string `json:"file,omitempty" yaml:"file,omitempty"`
}

// newConfigMutation builds the result document for a completed config write.
// The file path is resolved best-effort from the write target: the write
// already succeeded, so a resolution error only omits the field.
func newConfigMutation(action, property string, target config.Source) configMutation {
	result := configMutation{
		Type:          "gcx.config.mutation",
		SchemaVersion: "1",
		Action:        action,
		Property:      property,
	}
	if target != nil {
		if path, err := target(); err == nil {
			result.File = path
		}
	}
	return result
}

// silentTextCodec reproduces the historical human output of `config set` and
// `config unset`: nothing on success. The structured result exists for agent
// mode and explicit -o json/yaml only.
type silentTextCodec struct{}

func (c *silentTextCodec) Format() format.Format { return "text" }

func (c *silentTextCodec) Decode(io.Reader, any) error {
	return errors.New("text codec does not support decoding")
}

func (c *silentTextCodec) Encode(io.Writer, any) error { return nil }

func setCmd(configOpts *Options) *cobra.Command {
	var fileType string
	opts := &ioOpts{}

	cmd := &cobra.Command{
		Use:   "set PROPERTY_NAME PROPERTY_VALUE",
		Args:  cobra.ExactArgs(2),
		Short: "Set a single value in a configuration file",
		Long: `Set a single value in a configuration file.

PROPERTY_NAME is a dot-delimited reference to the value to set. It can either represent a field or a map entry.

Paths are literal: they name the exact location in the configuration file, starting from a top-level section ("stacks.<name>.", "cloud.<entry>.", "contexts.<name>.", "resources.", "current-context"). Nothing is resolved against the current context - the path you type is the path you see in "gcx config view".

PROPERTY_VALUE is the new value to set.`,
		Example: `
	# Set the "server" field on the "dev-instance" stack
	gcx config set stacks.dev-instance.grafana.server https://grafana-dev.example

	# Disable the validation of the server's SSL certificate on a stack
	gcx config set stacks.dev-instance.grafana.tls.insecure-skip-verify true

	# Set the default prometheus datasource for a context
	gcx config set contexts.dev.datasources.prometheus my-prom-uid

	# Set a cloud entry's token in the local config layer
	gcx config set --file local cloud.grafana-com.token my-token`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}
			// credentials.keychain decides which credential store the write
			// itself uses, so it cannot be applied by the generic
			// load-mutate-write path: that path resolves the store from the
			// pre-mutation config. MutateKeychainPolicy runs the whole
			// transaction under the intended policy and one held lock.
			if args[0] == "credentials.keychain" {
				target, err := config.MutateKeychainPolicy(cmd.Context(), configOpts.ConfigFile, fileType, &args[1])
				if err != nil {
					return err
				}
				return opts.IO.Encode(cmd.OutOrStdout(), newConfigMutation("set", args[0], target))
			}

			cfg, target, err := config.LoadForWrite(cmd.Context(), configOpts.ConfigFile, fileType)
			if err != nil && (configOpts.ConfigFile == "" || !config.CanInitializeMissingSource(cfg, err)) {
				return err
			}
			// A missing explicit --config path is a deliberate new write target.
			// LoadForWrite's returned Config retains its absent-source revision,
			// so Write atomically installs the first document without replacing a
			// file created concurrently. Other mutators keep treating ENOENT as an
			// error; only `config set` has constructive intent.

			path, err := config.ValidateConfigPath(cfg, args[0])
			if err != nil {
				return err
			}

			if err := setConfigValue(&cfg, path, args[1]); err != nil {
				return err
			}

			if err := config.Write(cmd.Context(), target, cfg); err != nil {
				return err
			}

			return opts.IO.Encode(cmd.OutOrStdout(), newConfigMutation("set", path, target))
		},
	}

	cmd.Flags().StringVar(&fileType, "file", "", "Config layer to write to (system, user, local)")
	opts.setup(cmd.Flags(), "text", &silentTextCodec{})

	return cmd
}

func setConfigValue(cfg *config.Config, path, value string) error {
	mutationPaths := []string{path}
	clearPaths := []string{}
	parts := strings.Split(path, ".")
	if value != "" && len(parts) == 3 && parts[0] == "cloud" {
		prefix := strings.Join(parts[:2], ".") + "."
		switch parts[2] {
		case "token":
			mutationPaths = append(mutationPaths, prefix+"oauth-token")
			clearPaths = append(clearPaths,
				prefix+"oauth-token",
				prefix+"oauth-token-expires-at",
				prefix+"oauth-scopes",
			)
		case "oauth-token":
			mutationPaths = append(mutationPaths, prefix+"token")
			clearPaths = append(clearPaths,
				prefix+"token",
				prefix+"oauth-token-expires-at",
				prefix+"oauth-scopes",
			)
		}
	}

	completeMutations := make([]func() error, 0, len(mutationPaths))
	for _, mutationPath := range mutationPaths {
		completeMutations = append(completeMutations, cfg.PrepareSecretPathMutation(mutationPath))
	}
	if err := config.SetValue(cfg, path, value); err != nil {
		return err
	}
	for _, clearPath := range clearPaths {
		if err := config.UnsetValue(cfg, clearPath); err != nil {
			return err
		}
	}
	for _, completeMutation := range completeMutations {
		if err := completeMutation(); err != nil {
			return err
		}
	}
	return nil
}

func unsetCmd(configOpts *Options) *cobra.Command {
	var fileType string
	opts := &ioOpts{}

	cmd := &cobra.Command{
		Use:   "unset PROPERTY_NAME",
		Args:  cobra.ExactArgs(1),
		Short: "Unset a single value in a configuration file",
		Long: `Unset a single value in a configuration file.

PROPERTY_NAME is a dot-delimited reference to the value to unset. It can either represent a field or a map entry.

Paths are literal: they name the exact location in the configuration file, starting from a top-level section ("stacks.<name>.", "cloud.<entry>.", "contexts.<name>.", "resources.", "current-context"). Nothing is resolved against the current context - the path you type is the path you see in "gcx config view".`,
		Example: `
	# Unset the "foo" context
	gcx config unset contexts.foo

	# Unset the "insecure-skip-verify" TLS setting on the "dev-instance" stack
	gcx config unset stacks.dev-instance.grafana.tls.insecure-skip-verify

	# Unset a cloud entry's token in the local config layer
	gcx config unset --file local cloud.grafana-com.token`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}

			// Same reason as `config set`: clearing the field changes the
			// policy the write must run under, so it takes the locked
			// keychain-policy transaction rather than the generic path.
			if args[0] == "credentials.keychain" || args[0] == "credentials" {
				target, err := config.MutateKeychainPolicy(cmd.Context(), configOpts.ConfigFile, fileType, nil)
				if err != nil {
					return err
				}
				return opts.IO.Encode(cmd.OutOrStdout(), newConfigMutation("unset", args[0], target))
			}

			cfg, target, err := config.LoadForWrite(cmd.Context(), configOpts.ConfigFile, fileType)
			if err != nil {
				return err
			}

			path, err := config.ValidateConfigPath(cfg, args[0])
			if err != nil {
				return err
			}

			completeSecretMutation := cfg.PrepareSecretPathMutation(path)
			if err := config.UnsetValue(&cfg, path); err != nil {
				return err
			}
			if err := completeSecretMutation(); err != nil {
				return err
			}

			if err := config.Write(cmd.Context(), target, cfg); err != nil {
				return err
			}

			return opts.IO.Encode(cmd.OutOrStdout(), newConfigMutation("unset", path, target))
		},
	}

	cmd.Flags().StringVar(&fileType, "file", "", "Config layer to write to (system, user, local)")
	opts.setup(cmd.Flags(), "text", &silentTextCodec{})

	return cmd
}
