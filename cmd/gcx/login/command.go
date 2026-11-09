package login

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"charm.land/huh/v2"
	configcmd "github.com/grafana/gcx/cmd/gcx/config"
	"github.com/grafana/gcx/internal/agent"
	internalauth "github.com/grafana/gcx/internal/auth"
	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/docs"
	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/login"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/telemetry/capture"
	"github.com/grafana/gcx/internal/terminal"
	"github.com/grafana/grafana-app-sdk/logging"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/term"
)

// LoginResult is the structured post-login summary that the output codecs
// render. It mirrors the human-facing information emitted by the legacy prose
// output, plus fields that structured consumers (agent mode, scripts) may want
// (StackSlug, HasCloudToken).
type LoginResult struct {
	ContextName    string `json:"contextName" yaml:"contextName"`
	Server         string `json:"server" yaml:"server"`
	AuthMethod     string `json:"authMethod" yaml:"authMethod"`
	Cloud          bool   `json:"cloud" yaml:"cloud"`
	GrafanaVersion string `json:"grafanaVersion,omitempty" yaml:"grafanaVersion,omitempty"`
	StackSlug      string `json:"stackSlug,omitempty" yaml:"stackSlug,omitempty"`
	HasCloudToken  bool   `json:"hasCloudToken" yaml:"hasCloudToken"`
}

type loginOpts struct {
	Config              configcmd.Options
	IO                  cmdio.Options
	Server              string
	Token               string
	CloudToken          string
	CloudAPIURL         string
	OAuth               bool
	BasicAuth           bool
	User                string
	UserSet             bool
	Cloud               bool
	Yes                 bool
	AllowServerOverride bool
	OAuthCallbackPort   int
	OAuthManual         bool
	Web                 bool
	OIDCIssuer          string
	OIDCClientID        string
	// oidcScopes carries the scopes of a stored OIDC context into re-login.
	oidcScopes []string
	OrgID      int

	// signup marks the `gcx signup` command, which shares this pipeline. It
	// is set by SignupCommand, never by a flag.
	signup bool
}

// commandPath is the command a suggestion should repeat.
func (opts *loginOpts) commandPath() string {
	if opts.signup {
		return "gcx signup"
	}
	return "gcx login"
}

// explicitOIDC reports that the OIDC identity provider was given by flag.
func (opts *loginOpts) explicitOIDC() bool {
	return opts.OIDCIssuer != "" || opts.OIDCClientID != ""
}

// web reports a browser login whose kind the target decides: Grafana Cloud
// OAuth or, for self-hosted Grafana, the OIDC login of its SSO provider.
// An explicit OIDC provider is a browser login too.
func (opts *loginOpts) web() bool {
	return opts.Web || opts.explicitOIDC()
}

// Test seams for the browser flow, connectivity validation and the terminal
// check, so command tests can take a login past the browser step without a
// browser or a network, as if run from a terminal. A nil validateConnection
// runs the real validation.
//
//nolint:gochecknoglobals // narrow test seams, like newGCOMOAuthFlow in cmd/gcx/cloud.
var (
	newAuthFlow = func(server string, ao internalauth.Options) login.AuthFlow {
		return internalauth.NewFlow(server, ao)
	}
	newOIDCFlow = func(oo internalauth.OIDCOptions) login.OIDCFlow {
		return internalauth.NewOIDCFlow(oo)
	}
	validateConnection func(ctx context.Context, opts login.Options, restCfg config.NamespacedRESTConfig) (string, error)
	stdinIsTerminal    = func() bool { return term.IsTerminal(int(os.Stdin.Fd())) }
)

// bindConfigAndOutputFlags binds the config selection and output flags that
// `gcx login` and `gcx signup` share. Each command passes its own human-text
// codec.
func (opts *loginOpts) bindConfigAndOutputFlags(flags *pflag.FlagSet, text format.Codec) {
	opts.Config.BindFlags(flags)
	// Register the human-text codec and use it as the default for interactive
	// terminals. cmdio.BindFlags overrides the default with the agents codec
	// when agent.IsAgentMode() is true, so we don't branch on agent mode here.
	opts.IO.RegisterCustomCodec("text", text)
	opts.IO.DefaultFormat("text")
	opts.IO.BindFlags(flags)
}

func (opts *loginOpts) setup(flags *pflag.FlagSet) {
	opts.bindConfigAndOutputFlags(flags, &loginTextCodec{})

	flags.StringVar(&opts.Server, "server", "", "Grafana server URL (e.g. https://my-stack.grafana.net)")
	flags.StringVar(&opts.Token, "token", "", "Grafana service account token")
	flags.StringVar(&opts.CloudToken, "cloud-token", "", "Grafana Cloud API token (enables Cloud management features)")
	flags.StringVar(&opts.CloudAPIURL, "cloud-api-url", "", "Override Grafana Cloud API URL")
	flags.BoolVar(&opts.OAuth, "oauth", false, "Authenticate via browser-based OAuth (recommended for Grafana Cloud). Works non-interactively and in agent mode: opens a browser for the user to approve.")
	flags.BoolVar(&opts.BasicAuth, "basic-auth", false, "Authenticate with a Grafana username and password (GRAFANA_USER / GRAFANA_PASSWORD, or interactive prompts)")
	flags.StringVar(&opts.User, "user", "", "Grafana username for --basic-auth (defaults to GRAFANA_USER)")
	flags.BoolVar(&opts.Cloud, "cloud", false, "Force Grafana Cloud target (skip auto-detection). With --oauth and no known server (no --server, GRAFANA_SERVER, or server in the target context), sign in to Grafana Cloud in the browser and choose a stack. To create an account, run gcx signup")
	flags.BoolVar(&opts.Yes, "yes", false, "Non-interactive: skip optional prompts and use defaults")
	flags.BoolVar(&opts.AllowServerOverride, "allow-server-override", false, "Allow re-pointing an existing context at a different server URL")
	flags.IntVar(&opts.OAuthCallbackPort, "oauth-callback-port", 0, oauthCallbackPortUsage)
	flags.BoolVar(&opts.OAuthManual, "oauth-manual", false, oauthManualUsage+". Implies --oauth")
	flags.IntVar(&opts.OrgID, "org-id", 0, "Grafana organization ID (defaults to 1 for on-prem)")
	flags.BoolVar(&opts.Web, "web", false, "Browser login. Grafana Cloud uses its OAuth login; self-hosted Grafana uses the OIDC identity provider of its SSO login (e.g. Entra ID, Keycloak, Okta), whose ID tokens Grafana must accept via [auth.jwt]")
	flags.StringVar(&opts.OIDCIssuer, "oidc-issuer", "", "OIDC issuer URL for --web on self-hosted Grafana, e.g. https://login.microsoftonline.com/<tenant-id>/v2.0. Overrides discovery; requires --oidc-client-id. Implies --web")
	flags.StringVar(&opts.OIDCClientID, "oidc-client-id", "", "Public OIDC client ID for --web on self-hosted Grafana. Overrides discovery; requires --oidc-issuer. Implies --web")
}

// Usage text for the browser OAuth flags that `gcx login` and `gcx signup`
// share.
const (
	oauthCallbackPortUsage = "Fixed local port for the OAuth callback server (default: auto-pick an ephemeral port). Useful when only specific ports are forwarded between a remote host and your browser"
	oauthManualUsage       = "Complete browser OAuth without a local callback server: gcx prints the URL, then reads the redirect URL that you copy from the browser address bar. Use this when gcx runs on a remote host and the browser runs on your own computer"
)

// Validate checks opts and args for internal consistency before runLogin executes.
// Returns an error if a positional CONTEXT_NAME argument is combined with the
// --context flag (they're mutually exclusive to prevent silent confusion).
// Also validates the output codec options (format name, --json flag shape).
func (opts *loginOpts) Validate(args []string) error {
	userProvided := opts.UserSet || opts.User != ""
	opts.User = strings.TrimSpace(opts.User)
	if userProvided && opts.User == "" {
		return gcxerrors.DetailedError{
			Summary:     "invalid username",
			Details:     "--user must not be empty",
			Suggestions: []string{"Provide a Grafana username: gcx login --basic-auth --user <username>"},
		}
	}
	if len(args) == 1 && opts.Config.Context != "" {
		return gcxerrors.DetailedError{
			Summary: "conflicting context specification",
			Details: fmt.Sprintf(
				"Positional argument %q and --context=%q both specified. Use one.",
				args[0], opts.Config.Context,
			),
			Suggestions: []string{
				"Drop --context and use the positional form: " + opts.commandPath() + " " + args[0],
			},
		}
	}
	if (opts.OAuth || opts.OAuthManual) && opts.Token != "" {
		return gcxerrors.DetailedError{
			Summary: "conflicting authentication methods",
			Details: "--oauth, --oauth-manual and --token are mutually exclusive. OAuth authenticates via browser; --token uses a service account token.",
			Suggestions: []string{
				"Use --oauth for browser-based login, or --token <token> for a service account token",
			},
		}
	}
	if err := opts.IO.Validate(); err != nil {
		return err
	}
	if opts.BasicAuth && (opts.OAuth || opts.OAuthManual || opts.Token != "") {
		return gcxerrors.DetailedError{
			Summary:     "conflicting authentication methods",
			Details:     "--basic-auth is mutually exclusive with --oauth, --oauth-manual and --token",
			Suggestions: []string{"Use --basic-auth --user <username> for password login, or remove --basic-auth to use OAuth or a service account token"},
		}
	}
	if opts.User != "" && !opts.BasicAuth {
		return gcxerrors.DetailedError{
			Summary:     "missing authentication method",
			Details:     "--user requires --basic-auth",
			Suggestions: []string{"Add --basic-auth: gcx login --basic-auth --user <username>"},
		}
	}
	if opts.OAuthCallbackPort < 0 || opts.OAuthCallbackPort > 65535 {
		return gcxerrors.DetailedError{
			Summary: "invalid --oauth-callback-port",
			Details: fmt.Sprintf("Port must be between 1 and 65535 (or 0 to auto-pick); got %d.", opts.OAuthCallbackPort),
		}
	}
	if opts.OAuthManual && opts.OAuthCallbackPort != 0 {
		return gcxerrors.DetailedError{
			Summary: "conflicting OAuth callback options",
			Details: "--oauth-manual completes the flow without a callback server, so there is no port to fix with --oauth-callback-port.",
			Suggestions: []string{
				"Use --oauth-manual alone and paste the redirect URL",
				"Or use --oauth-callback-port <port> alone and forward that port with ssh -L",
			},
		}
	}
	opts.OIDCIssuer = strings.TrimSpace(opts.OIDCIssuer)
	opts.OIDCClientID = strings.TrimSpace(opts.OIDCClientID)
	if (opts.OIDCIssuer == "") != (opts.OIDCClientID == "") {
		return gcxerrors.DetailedError{
			Summary: "incomplete OIDC options",
			Details: "--oidc-issuer and --oidc-client-id must be used together",
			Suggestions: []string{
				"Use --web alone to read both from the Grafana server's SSO login",
				"Or pass both: gcx login --server <grafana-url> --oidc-issuer <issuer-url> --oidc-client-id <client-id>",
			},
		}
	}
	if opts.web() {
		if opts.OAuth || opts.Token != "" || opts.BasicAuth || opts.signup {
			return gcxerrors.DetailedError{
				Summary: "conflicting authentication methods",
				Details: "--web is mutually exclusive with --oauth, --token and --basic-auth",
				Suggestions: []string{
					"Use --web alone for a browser login",
				},
			}
		}
		if opts.explicitOIDC() && opts.Cloud {
			return gcxerrors.DetailedError{
				Summary:     "conflicting authentication methods",
				Details:     "--oidc-issuer and --oidc-client-id apply to self-hosted Grafana; Grafana Cloud uses its own browser login",
				Suggestions: []string{"Use --cloud --web for Grafana Cloud"},
			}
		}
		if opts.Cloud {
			// The target is known: the browser login is Grafana Cloud OAuth.
			opts.Web = false
			opts.OAuth = true
		}
		// --oauth-manual and --oauth-callback-port apply to whichever
		// browser login the target selects.
		return nil
	}
	// --oauth-manual is a complete selection on its own. Fold it into OAuth
	// here, after the conflict checks above, so the opts are self-consistent for
	// every gate that reads OAuth later.
	if opts.OAuthManual {
		opts.OAuth = true
	}
	return nil
}

// Command returns the `login` Cobra command.
func Command() *cobra.Command {
	opts := &loginOpts{}

	cmd := &cobra.Command{
		Use:   "login [CONTEXT_NAME]",
		Args:  cobra.MaximumNArgs(1),
		Short: "Log in to a Grafana instance",
		Long: `Authenticate to a Grafana instance (Cloud or on-premises) and save the
credentials to the selected config context.

Pass CONTEXT_NAME to target a specific context:
  - If the context exists, re-authenticate it (server and other fields preserved).
  - If it does not exist, create a new context with that name.

Without CONTEXT_NAME, re-authenticates the current context, or starts a
first-time setup if no current context is configured.

First-time setup asks for the Grafana server URL. Leave it empty to sign in
to Grafana Cloud in the browser and choose a stack. When no server is known,
--cloud --oauth starts that browser sign-in without prompting. To create a
Grafana Cloud account, run gcx signup.

Auth sources (for non-interactive use):
  --oauth        Browser-based OAuth (recommended for Grafana Cloud). Opens a browser for the user to approve; works in agent mode.
  --web          Browser login. Grafana Cloud uses its OAuth login. Self-hosted Grafana uses
                 the identity provider of its SSO login (e.g. Entra ID); Grafana must accept
                 the provider's ID tokens via [auth.jwt]. --oidc-issuer and --oidc-client-id
                 set the provider when gcx cannot find it.
  --basic-auth   Grafana username/password. Use --user or GRAFANA_USER, and GRAFANA_PASSWORD.
  --token        Grafana service-account token (created inside the Grafana instance).
                 See: ` + docs.ServiceAccounts + `
  --cloud-token  Grafana Cloud access-policy token (created at grafana.com).
                 See: ` + docs.AccessPolicies,
		Example: `  gcx login
  gcx login --cloud --oauth
  gcx login prod
  gcx login prod --server https://prod.grafana.net
  gcx login prod --server https://prod.grafana.net --oauth
  gcx login local --server https://grafana.example.com --basic-auth --user admin
  gcx login onprem --server https://grafana.example.com --web
  gcx login --yes prod --token glsa_xxx
  gcx login --yes --server https://localhost:3000 --token glsa_xxx`,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.UserSet = cmd.Flags().Changed("user")
			opts.Token = strings.TrimSpace(opts.Token)
			opts.CloudToken = strings.TrimSpace(opts.CloudToken)
			if err := opts.Validate(args); err != nil {
				return err
			}
			return runLogin(cmd, opts, args)
		},
	}

	opts.setup(cmd.Flags())

	return cmd
}

//nolint:gocyclo,maintidx // Login deliberately keeps trust preflight, auth selection, and retry setup in one auditable flow.
func runLogin(cmd *cobra.Command, flags *loginOpts, args []string) error {
	capture.SetLoginStage("preflight")
	// Checked before anything else because later gates and context-name
	// inference echo the server value in their errors.
	if login.LooksLikeToken(requestedLoginServer(flags.Server, nil)) {
		source := "The --server value"
		if flags.Server == "" {
			source = "The GRAFANA_SERVER value"
		}
		return tokenAsServerError(source)
	}
	ctx := cmd.Context()
	// The auto-discovered-config credential rejection below is the earliest gate
	// that can end a login, and it runs before any config is read — so there is
	// nothing but the flags to go on. Record what they ask for here; the
	// context-derived capture after the load refines it for logins that get that
	// far, and login.Run's detection overrides both.
	captureRequestedLoginTargetKind(flags, nil)
	preflightTarget, targetIsDeterministic, err := flags.Config.PreflightLoginMutationTarget()
	if err != nil {
		return err
	}
	if targetIsDeterministic && preflightTarget.Type == "local" &&
		(flags.OAuth || flags.web() || flags.BasicAuth || credentialProvided(flags.Token, "GRAFANA_TOKEN") ||
			credentialProvided(flags.CloudToken, "GRAFANA_CLOUD_TOKEN")) {
		return autoLocalFreshCredentialError(preflightTarget)
	}
	if flags.signup {
		if err := refuseSignupDestinationEnvironment(); err != nil {
			return err
		}
	}

	// Positional arg takes precedence; --context flag is compat.
	// Mutual exclusion is enforced earlier in loginOpts.Validate.
	var contextName string
	switch {
	case len(args) == 1:
		contextName = args[0]
	default:
		contextName = flags.Config.Context
	}
	// Canonicalize an explicit --server before it participates in context-name
	// inference. A bare host means HTTPS, so it must select the same context as
	// the equivalent persisted https:// URL.
	flags.Server = login.NormalizeServerURL(flags.Server)

	cfg, sourceCtx, contextName, err := loadLoginSourceContext(ctx, flags, contextName)
	if err != nil {
		return err
	}
	if flags.signup {
		if contextName == "" {
			// No name and no current context. A first login leaves the name to
			// the stack URL, which signup learns only after the browser step,
			// too late to check what the save would touch. Fix the name now.
			// The preflight below admits only a new or empty context, so there
			// is nothing to reload for it.
			contextName = config.DefaultContextName
			sourceCtx = cfg.Contexts[contextName]
		}
		if err := signupTargetConflict(cfg, contextName); err != nil {
			return err
		}
	}
	// Every gate between here and login.Run — mutation planning, auto-local
	// credential policy, binding verification, the server-override preflight —
	// can reject the login before detection ever runs. Record what the
	// invocation asked for now, so those refusals report the target the user
	// aimed at instead of the one the current context happens to hold.
	captureRequestedLoginTargetKind(flags, sourceCtx)
	mutationTarget, err := flags.Config.PlanLoginMutation(cfg, contextName, config.LoginMutationUnified)
	if err != nil {
		return err
	}
	var autoLocalTarget *config.ConfigSource
	if mutationTarget.Type == "local" {
		target := mutationTarget
		autoLocalTarget = &target
		if flags.OAuth || flags.web() || flags.BasicAuth || credentialProvided(flags.Token, "GRAFANA_TOKEN") ||
			credentialProvided(flags.CloudToken, "GRAFANA_CLOUD_TOKEN") {
			return autoLocalFreshCredentialError(target)
		}
	}
	flags.Server = requestedLoginServer(flags.Server, sourceCtx)
	if login.LooksLikeToken(flags.Server) {
		return tokenAsServerError(fmt.Sprintf("The server saved in context %q", login.DisplayServer(contextName)))
	}
	mutationSource := config.ExplicitConfigFile(mutationTarget.Path)
	ctx = flags.Config.LoginMutationContext(ctx, mutationTarget)
	cmd.SetContext(ctx)
	persistedSourceConfig, persistedSourceCtx, err := loadPersistedLoginSource(ctx, mutationSource, contextName, cfg)
	if err != nil {
		return err
	}
	if flags.signup {
		// The save reloads and writes this file alone, so it must pass too: an
		// entry here can be shadowed in the effective view checked above.
		if err := signupTargetConflict(persistedSourceConfig, contextName); err != nil {
			return err
		}
	}
	if len(cfg.Sources) > 1 {
		if err := config.VerifyLoginMutationBindings(
			mutationTarget,
			contextName,
			sourceCtx,
			persistedSourceCtx,
			config.LoginMutationUnified,
		); err != nil {
			return err
		}
	}
	credentialSourceCtx := persistedSourceCtx
	if credentialSourceCtx == nil {
		credentialSourceCtx = sourceCtx
	}
	cloudMutationSafety, err := cfg.LoginCloudMutationSafety(contextName, mutationTarget)
	if err != nil {
		return err
	}
	loginMutationGuard := persistedSourceConfig.NewLoginMutationGuard(contextName, config.LoginMutationUnified)
	if mutationTarget.Type != "explicit" {
		loginMutationGuard, err = loginMutationGuard.WithDiscoverySnapshot(&cfg)
		if err != nil {
			return err
		}
	}

	if flags.signup {
		printSignupHeader(cmd, contextName)
	} else {
		printModeHeader(cmd, cfg, contextName, sourceCtx)
	}

	isInteractive := stdinIsTerminal() &&
		!flags.Yes &&
		!agent.IsAgentMode()
	grafanaTokenExplicit := credentialProvided(flags.Token, "GRAFANA_TOKEN")
	cloudTokenExplicit := credentialProvided(flags.CloudToken, "GRAFANA_CLOUD_TOKEN")

	// Re-auth default: a context that last logged in with OIDC keeps its
	// identity provider unless this invocation names another auth method.
	if !flags.web() && !flags.OAuth && !flags.BasicAuth && !grafanaTokenExplicit {
		defaultOIDCFromContext(flags, persistedSourceCtx)
	}

	// Non-interactive callers (agent mode, --yes, piped stdin, CI) can't answer
	// the auth prompt, so fall back to credentials resolved from the selected
	// raw owner. resolveNonInteractiveTokens reads GRAFANA_TOKEN /
	// GRAFANA_CLOUD_TOKEN directly before considering that stored context, so a
	// headless login still consumes explicit runtime credentials without ever
	// copying a resolved credential out of the merged layered view. Interactive
	// callers keep the prompt flow — which offers "keep existing token" and
	// auth-method switching — so we leave their flags untouched.
	flags.Token, flags.CloudToken = resolveNonInteractiveTokens(
		flags.Token,
		flags.CloudToken,
		credentialSourceCtx,
		isInteractive,
		flags.OAuth || flags.web() || flags.BasicAuth,
	)
	if flags.signup {
		// Signup saves the new stack connection only. A Cloud Access Policy
		// token in the environment or a stored context belongs to some other
		// organization, never to the account the browser is about to create.
		// Cloud management login stays with gcx cloud login.
		flags.CloudToken = ""
	}
	storedGrafanaTokenBlocked := storedGrafanaTokenDestinationChanged(
		flags.Server,
		persistedSourceCtx,
		sourceCtx,
		isInteractive,
		grafanaTokenExplicit,
	)
	if flags.BasicAuth {
		storedGrafanaTokenBlocked = false
	}
	if storedGrafanaTokenBlocked {
		// Never present a credential loaded for one server to another server. A
		// later write-time binding check is too late: validation sends the token.
		flags.Token = ""
	}

	// Re-auth default: a non-interactive `gcx login <ctx>` on a context that
	// previously authenticated via OAuth defaults to OAuth instead of failing
	// for missing grafana-auth. Runs after token resolution so a stored token
	// still takes precedence.
	if !flags.BasicAuth && !flags.web() {
		flags.OAuth = defaultOAuthFromContext(flags.OAuth, flags.Token, persistedSourceCtx, isInteractive)
	}
	if autoLocalTarget != nil && (flags.OAuth || flags.web()) {
		return autoLocalFreshCredentialError(*autoLocalTarget)
	}
	if storedGrafanaTokenBlocked && !flags.OAuth && !flags.web() {
		return grafanaDestinationChangeAuthError(persistedSourceCtx.Grafana.Server, flags.Server)
	}

	// Carry existing TLS settings into the login flow so that mTLS keeps
	// working on re-auth without requiring the user to re-specify certs.
	var storedTLS *config.TLS
	if persistedSourceCtx != nil && persistedSourceCtx.Grafana != nil && persistedSourceCtx.Grafana.TLS != nil &&
		!persistedSourceCtx.Grafana.TLS.IsEmpty() {
		storedTLS = persistedSourceCtx.Grafana.TLS
		// Advisory: when --allow-server-override re-points the context at a
		// different server, the existing TLS client cert will be presented to
		// the new server. This is gated by explicit user opt-in.
		if flags.AllowServerOverride && flags.Server != "" &&
			persistedSourceCtx.Grafana.Server != "" &&
			flags.Server != persistedSourceCtx.Grafana.Server {
			logging.FromContext(cmd.Context()).Warn("reusing existing TLS client certificate for a different server",
				"previous_server", login.DisplayServer(persistedSourceCtx.Grafana.Server),
				"new_server", flags.Server,
			)
		}
	}
	envTLS := loginTLSFromEnvironment()
	runtimeTLS := storedTLS
	if sourceCtx != nil && sourceCtx.Grafana != nil {
		runtimeTLS = sourceCtx.Grafana.TLS
	} else if envTLS != nil {
		runtimeTLS = envTLS
	}
	runtimeTLSFromEnvironment := grafanaTLSEnvironmentOverridePresent() &&
		!config.GrafanaBearerCredentialDestinationMatches(
			&config.GrafanaConfig{TLS: storedTLS},
			&config.GrafanaConfig{TLS: runtimeTLS},
		)
	runtimeProxyEndpoint := runtimeGrafanaProxyEndpoint(sourceCtx)
	storedProxyEndpoint := storedGrafanaProxyEndpoint(persistedSourceCtx)
	runtimeProxyFromEnvironment := grafanaProxyEnvironmentOverridePresent() &&
		!config.GrafanaBearerCredentialDestinationMatches(
			&config.GrafanaConfig{ProxyEndpoint: storedProxyEndpoint},
			&config.GrafanaConfig{ProxyEndpoint: runtimeProxyEndpoint},
		)
	runtimeDestinationFromEnvironment := runtimeTLSFromEnvironment || runtimeProxyFromEnvironment

	cloudAPIURL, cloudOAuthURL, err := cloudLoginEndpoints(flags, persistedSourceCtx, cmd.Flags().Changed("cloud-api-url"))
	if err != nil {
		return err
	}
	var existingGrafanaAuthMethod string
	if credentialSourceCtx != nil && credentialSourceCtx.Grafana != nil {
		// This is only a pre-auth transport safety hint. Interactive login may
		// select a different final method later, but target detection must not
		// present a stale client certificate merely because the prompt has not
		// run yet. Persisted explicit mTLS remains the sole method that keeps the
		// existing client identity on that probe.
		existingGrafanaAuthMethod = credentialSourceCtx.Grafana.AuthMethod
	}

	opts := login.Options{
		Inputs: login.Inputs{
			Server:                      flags.Server,
			ContextName:                 contextName,
			GrafanaToken:                flags.Token,
			ExistingGrafanaAuthMethod:   existingGrafanaAuthMethod,
			CloudToken:                  flags.CloudToken,
			CloudAPIURL:                 cloudAPIURL,
			CloudOAuthURL:               cloudOAuthURL,
			UseOAuth:                    flags.OAuth,
			UseBasicAuth:                flags.BasicAuth,
			GrafanaUser:                 flags.User,
			OAuthCallbackPort:           flags.OAuthCallbackPort,
			OAuthManual:                 flags.OAuthManual,
			UseWeb:                      flags.Web,
			UseOIDC:                     flags.explicitOIDC(),
			OIDCIssuer:                  flags.OIDCIssuer,
			OIDCClientID:                flags.OIDCClientID,
			OIDCScopes:                  flags.oidcScopes,
			Reader:                      cmd.InOrStdin(),
			Yes:                         flags.Yes,
			Interactive:                 isInteractive,
			CloudSignup:                 flags.signup,
			OrgID:                       flags.OrgID,
			Writer:                      cmd.ErrOrStderr(),
			TLS:                         runtimeTLS,
			PreserveStoredTLS:           true,
			StoredTLS:                   storedTLS,
			PreserveStoredProxyEndpoint: grafanaProxyEnvironmentOverridePresent(),
			RuntimeProxyEndpoint:        runtimeProxyEndpoint,
			StoredProxyEndpoint:         storedProxyEndpoint,
		},
		Hooks: login.Hooks{
			ConfigSource:               mutationSource,
			CloudMutationSafety:        cloudMutationSafety,
			LoginMutationGuard:         loginMutationGuard,
			CheckCredentialPersistence: cfg.CheckOAuthCredentialPersistence,
			NewAuthFlow:                newAuthFlow,
			NewOIDCFlow:                newOIDCFlow,
			ValidateFn:                 validateConnection,
		},
		RetryState: login.RetryState{
			StagedContext: &config.Context{}, // enables Run() to cache across sentinel retries
		},
	}
	if opts.UseBasicAuth {
		readBasicAuthEnvironment(&opts, isInteractive)
	}
	if !flags.signup {
		if err := reuseNonInteractiveCloudCredential(&opts, cloudTokenExplicit, credentialSourceCtx, isInteractive); err != nil {
			return err
		}
	}

	if flags.Cloud {
		opts.Target = login.TargetCloud
		// --cloud --oauth with no known server is the non-interactive way into
		// the Grafana Cloud browser handoff: the browser signs the user in,
		// picks a stack, and returns to gcx. Agents rely on it; an empty answer
		// to the server prompt offers the same handoff to people.
		if flags.OAuth && opts.Server == "" {
			opts.UseCloudInstanceSelector = true
		}
	}
	// Probe for Pathfinder only for an interactive human (never an agent) whose
	// target context has not already cached a positive detection. This replaces
	// the earlier output-format proxy with the dedicated agent detector and
	// avoids an unnecessary request on consecutive logins.
	opts.ProbePathfinder = pathfinderProbeWanted(persistedSourceCtx)
	if flags.AllowServerOverride {
		opts.AllowOverride = true
	}
	if err := preflightServerOverride(&opts, persistedSourceCtx, isInteractive); err != nil {
		if errors.Is(err, huh.ErrUserAborted) {
			fmt.Fprintln(cmd.ErrOrStderr(), "Aborted.")
			return nil
		}
		return err
	}

	// Signup asks nothing: its questions would come after the browser step,
	// from a person who just created an account. login.Run already returns no
	// question for CloudSignup (the target is Cloud, and the save anyway and
	// Cloud token steps are skipped); this keeps a future one from prompting
	// too, and turns it into an error that says how to finish with gcx login.
	// opts.Interactive keeps the terminal state, which the Enter-to-reopen
	// shortcut needs.
	promptable := isInteractive && !flags.signup
	// Once the browser step has started, a signup may already have created the
	// account, so every later failure needs the gcx login recovery. Record the
	// start where login.Run constructs the flow.
	browserStarted := false
	startFlow := opts.NewAuthFlow
	opts.NewAuthFlow = func(server string, ao internalauth.Options) login.AuthFlow {
		browserStarted = true
		return startFlow(server, ao)
	}
	if flags.signup {
		opts.ManualRetryCommand = signupManualRetryCommand(flags, contextName)
	}
	result, err := runLoginLoop(
		cmd,
		&opts,
		credentialSourceCtx,
		sourceCtx,
		promptable,
		autoLocalTarget,
		runtimeDestinationFromEnvironment,
	)
	if errors.Is(err, errLoginAborted) {
		return nil
	}
	if runtimeOnlyDestination, ok := errors.AsType[*login.RuntimeOnlyBearerDestinationError](err); ok {
		err = runtimeOnlyBearerDestinationError(mutationTarget, persistedSourceCtx, &opts, runtimeOnlyDestination)
	}
	if err != nil {
		if flags.signup && browserStarted {
			return signupIncompleteError(err, flags, contextName, opts.Server)
		}
		return err
	}
	// The connection is saved. An error from here on is about printing the
	// result, so it is returned as is, never as an unfinished signup. Use
	// opts.Server (the canonical runtime value mutated by interactive prompts
	// and retries) rather than flags.Server, which can be empty on first-time
	// setup when the user typed the URL into the huh form.
	if flags.signup {
		return printSignupResult(cmd, flags, opts.Server, result)
	}
	return printResult(cmd, &flags.IO, opts.Server, result)
}

// errLoginAborted reports that the user left an interactive prompt. The
// command then exits cleanly after saying so.
var errLoginAborted = errors.New("login aborted at a prompt")

func autoLocalFreshCredentialError(target config.ConfigSource) error {
	return gcxerrors.DetailedError{
		Summary: "Refusing fresh credentials for an auto-discovered repository config",
		Details: fmt.Sprintf(
			"The repository config %s was discovered automatically. Its server, proxy, TLS, Cloud endpoints, and routing are repository-controlled, so gcx will only reuse credentials already bound to that unchanged config.",
			target.Path,
		),
		Suggestions: []string{
			fmt.Sprintf("Review the file, then rerun with --config %s to supply a fresh credential", target.Path),
			fmt.Sprintf("Or set %s=%s after reviewing the file", config.ConfigFileEnvVar, target.Path),
		},
	}
}

func enforceAutoLocalCredentialPolicy(opts *login.Options, sourceCtx *config.Context, target config.ConfigSource) error {
	if opts.UseOAuth || opts.UseOIDC || opts.UseWeb || opts.UseBasicAuth || opts.UseCloudInstanceSelector || opts.CloudSignup {
		return autoLocalFreshCredentialError(target)
	}
	if opts.GrafanaToken != "" {
		if sourceCtx == nil || sourceCtx.Grafana == nil || sourceCtx.Grafana.APIToken == "" ||
			opts.GrafanaToken != sourceCtx.Grafana.APIToken ||
			login.NormalizeServerURL(opts.Server) != login.NormalizeServerURL(sourceCtx.Grafana.Server) {
			return autoLocalFreshCredentialError(target)
		}
	}
	if opts.CloudToken != "" {
		if sourceCtx == nil || sourceCtx.CloudEntry == nil {
			return autoLocalFreshCredentialError(target)
		}
		kind, ok := cloudCredentialKind(sourceCtx.CloudEntry)
		var token string
		if ok {
			token, _ = sourceCtx.CloudEntry.ResolveToken()
		}
		if !ok || token == "" || token != opts.CloudToken || kind != opts.CloudCredentialKind ||
			cloudEndpointRequestDiffers(opts, sourceCtx.CloudEntry, sourceContextServer(sourceCtx)) {
			return autoLocalFreshCredentialError(target)
		}
	}
	return nil
}

// captureRequestedLoginTargetKind records the target the invocation asked for,
// before any gate that could reject the login. --cloud and --server name a
// target explicitly and outrank the context the preceding config load
// classified; with neither, that context is the target and its classification
// stands.
func captureRequestedLoginTargetKind(flags *loginOpts, sourceCtx *config.Context) {
	if flags.Cloud {
		config.CaptureTargetKind(config.TargetKindCloud)
		return
	}
	config.CaptureTargetKindForServer(login.NormalizeServerURL(requestedLoginServer(flags.Server, sourceCtx)))
}

// captureLoginTargetKind records the telemetry target kind for this login.
// A resolved target — forced by --cloud or established by detection inside
// login.Run — is authoritative. Until one exists the requested server's
// hostname is the only signal available, normalized the same way Run
// normalizes it so a schemeless cloud URL is not read as self-hosted.
func captureLoginTargetKind(opts *login.Options) {
	switch opts.Target {
	case login.TargetCloud:
		config.CaptureTargetKind(config.TargetKindCloud)
	case login.TargetOnPrem:
		config.CaptureTargetKind(config.TargetKindSelfHosted)
	case login.TargetUnknown:
		config.CaptureTargetKindForServer(login.NormalizeServerURL(opts.Server))
	}
}

// captureLoginGrafanaAuthMethod records the Grafana auth method this login
// actually resolved. Login authenticates by probing rather than by selecting
// from config, so its answer outranks whatever a load captured on the way —
// including a conflict from a re-auth that switched methods mid-loop, which is
// why this forces instead of setting.
//
// On success the result carries the method; on failure the staged context does
// whenever the run got past auth resolution, since resolveGrafanaAuth fills
// StagedContext.Grafana before the destination-validation and cloud-auth
// gates. A run that failed earlier leaves both empty and forces nothing.
func captureLoginGrafanaAuthMethod(result login.Result, opts *login.Options) {
	method := result.AuthMethod
	if method == "" && opts.StagedContext != nil && opts.StagedContext.Grafana != nil {
		method = opts.StagedContext.Grafana.AuthMethod
	}
	capture.ForceGrafanaAuthMethod(method)
}

func runLoginLoop(
	cmd *cobra.Command,
	opts *login.Options,
	credentialSourceCtx *config.Context,
	runtimeSourceCtx *config.Context,
	isInteractive bool,
	autoLocalTarget *config.ConfigSource,
	runtimeDestinationFromEnvironment bool,
) (login.Result, error) {
	for {
		if autoLocalTarget != nil {
			if err := enforceAutoLocalCredentialPolicy(opts, credentialSourceCtx, *autoLocalTarget); err != nil {
				return login.Result{}, err
			}
		}
		result, err := login.Run(cmd.Context(), opts)
		// Run resolves opts.Target by detection when it was not forced, and the
		// resolution survives the sentinel retries below. It outranks anything
		// derived from the URL: a custom domain fronting a Cloud stack is only
		// recognisable once detection has run.
		captureLoginTargetKind(opts)
		captureLoginGrafanaAuthMethod(result, opts)
		if err == nil {
			if shouldWarnRuntimeOnlyDestination(runtimeDestinationFromEnvironment, result) {
				warnRuntimeOnlyDestination(cmd.ErrOrStderr())
			}
			return result, nil
		}

		var needInput *login.ErrNeedInput
		var needClarification *login.ErrNeedClarification

		switch {
		case errors.As(err, &needInput):
			if !isInteractive {
				return login.Result{}, structuredMissingFieldsError(needInput, opts.GrafanaToken != "" || opts.UseBasicAuth)
			}
			if formErr := askForInput(cmd.Context(), needInput, opts, credentialSourceCtx, runtimeSourceCtx, autoLocalTarget); formErr != nil {
				if errors.Is(formErr, huh.ErrUserAborted) {
					// Route advisory to stderr so stdout remains parseable
					// for -o json / -o yaml consumers.
					fmt.Fprintln(cmd.ErrOrStderr(), "Aborted.")
					return login.Result{}, errLoginAborted
				}
				return login.Result{}, formErr
			}

		case errors.As(err, &needClarification):
			if !isInteractive {
				return login.Result{}, structuredClarificationError(needClarification)
			}
			if formErr := askForClarification(needClarification, opts); formErr != nil {
				if errors.Is(formErr, huh.ErrUserAborted) {
					// Route advisory to stderr so stdout remains parseable
					// for -o json / -o yaml consumers.
					fmt.Fprintln(cmd.ErrOrStderr(), "Aborted.")
					return login.Result{}, errLoginAborted
				}
				return login.Result{}, formErr
			}

		default:
			return login.Result{}, err
		}
	}
}

func warnRuntimeOnlyDestination(w io.Writer) {
	fmt.Fprintln(w, "Warning: destination settings from GRAFANA_PROXY_ENDPOINT or GRAFANA_TLS_* were applied only to this login and were not written to config. Persist those settings before using this context without the environment overrides.")
}

func shouldWarnRuntimeOnlyDestination(changed bool, result login.Result) bool {
	return changed && result.AuthMethod == "mtls"
}

type destinationRecoveryCommand struct {
	ConfigFile string
	Path       string
	Value      string
}

func (command destinationRecoveryCommand) args() []string {
	return []string{"set", "--config", command.ConfigFile, command.Path, command.Value}
}

func (command destinationRecoveryCommand) String() string {
	return cmdio.ShellCommand([]string{"gcx", "config", "set", "--config", command.ConfigFile, command.Path, command.Value})
}

func runtimeOnlyBearerDestinationError(
	target config.ConfigSource,
	persisted *config.Context,
	opts *login.Options,
	cause *login.RuntimeOnlyBearerDestinationError,
) error {
	if cause.OAuthIssuerProxyMismatch {
		return gcxerrors.DetailedError{
			Summary: "GRAFANA_PROXY_ENDPOINT conflicts with the OAuth login destination",
			Details: fmt.Sprintf(
				"The OAuth issuer selected proxy endpoint %q, but this process forced %q through GRAFANA_PROXY_ENDPOINT. Persisting the environment value would not resolve that conflict, so gcx stopped before presenting or saving the OAuth credential.",
				cause.OAuthIssuerProxyEndpoint, cause.RuntimeProxyEndpoint,
			),
			Parent: cause,
			Suggestions: []string{
				"Unset the conflicting override: unset GRAFANA_PROXY_ENDPOINT",
				"Then rerun the same gcx login --oauth command",
			},
		}
	}
	commands, environmentKeys := runtimeOnlyDestinationRecoveryCommands(target.Path, persisted, opts)
	if runtimeOnlyDestinationRecoveryNeedsEditor(persisted, opts) {
		return runtimeOnlyDestinationEditorRecoveryError(target.Path, persisted, opts, environmentKeys, cause)
	}
	suggestions := make([]string, 0, len(commands)+2)
	for _, command := range commands {
		suggestions = append(suggestions, command.String())
	}
	suggestions = append(suggestions,
		"Then rerun the same gcx login command",
		"Or unset the listed GRAFANA_* overrides and retry if they were not intended for this context",
	)

	contextName := opts.ContextName
	if contextName == "" {
		contextName = config.ContextNameFromServerURL(opts.Server)
	}
	return gcxerrors.DetailedError{
		Summary: "Login destination settings must be persisted before saving this credential",
		Details: fmt.Sprintf(
			"Context %q uses runtime-only destination settings from %s. gcx stopped before presenting or saving the token because the next process would reject a credential bound to settings that are absent from config. Run these commands to persist the exact server, proxy/TLS settings, and context binding, then retry login.",
			contextName, strings.Join(environmentKeys, ", "),
		),
		Parent:      cause,
		Suggestions: suggestions,
	}
}

func runtimeOnlyDestinationRecoveryCommands(
	configFile string,
	persisted *config.Context,
	opts *login.Options,
) ([]destinationRecoveryCommand, []string) {
	contextName, stackName, needsContextBinding := runtimeOnlyDestinationRecoveryNames(persisted, opts)

	prefix := "stacks." + stackName + ".grafana."
	commands := []destinationRecoveryCommand{{
		ConfigFile: configFile,
		Path:       prefix + "server",
		Value:      opts.Server,
	}}
	environmentKeys := make([]string, 0, 4)
	if _, ok := os.LookupEnv("GRAFANA_PROXY_ENDPOINT"); ok {
		environmentKeys = append(environmentKeys, "GRAFANA_PROXY_ENDPOINT")
		commands = append(commands, destinationRecoveryCommand{
			ConfigFile: configFile,
			Path:       prefix + "proxy-endpoint",
			Value:      opts.RuntimeProxyEndpoint,
		})
	}

	tlsValues := map[string]string{}
	if opts.TLS != nil {
		tlsValues = map[string]string{
			"GRAFANA_TLS_CERT_FILE": opts.TLS.CertFile,
			"GRAFANA_TLS_KEY_FILE":  opts.TLS.KeyFile,
			"GRAFANA_TLS_CA_FILE":   opts.TLS.CAFile,
		}
	}
	for _, field := range []struct {
		EnvKey string
		Path   string
	}{
		{EnvKey: "GRAFANA_TLS_CERT_FILE", Path: "tls.cert-file"},
		{EnvKey: "GRAFANA_TLS_KEY_FILE", Path: "tls.key-file"},
		{EnvKey: "GRAFANA_TLS_CA_FILE", Path: "tls.ca-file"},
	} {
		if _, ok := os.LookupEnv(field.EnvKey); !ok {
			continue
		}
		environmentKeys = append(environmentKeys, field.EnvKey)
		commands = append(commands, destinationRecoveryCommand{
			ConfigFile: configFile,
			Path:       prefix + field.Path,
			Value:      tlsValues[field.EnvKey],
		})
	}
	if needsContextBinding {
		commands = append(commands, destinationRecoveryCommand{
			ConfigFile: configFile,
			Path:       "contexts." + contextName + ".stack",
			Value:      stackName,
		})
	}
	return commands, environmentKeys
}

func runtimeOnlyDestinationRecoveryNames(persisted *config.Context, opts *login.Options) (string, string, bool) {
	contextName := opts.ContextName
	if contextName == "" {
		contextName = config.ContextNameFromServerURL(opts.Server)
	}
	stackName := contextName
	if persisted != nil && persisted.Stack != "" {
		stackName = persisted.Stack
	}
	needsContextBinding := persisted == nil || persisted.Stack == ""
	return contextName, stackName, needsContextBinding
}

func runtimeOnlyDestinationRecoveryNeedsEditor(persisted *config.Context, opts *login.Options) bool {
	contextName, stackName, needsContextBinding := runtimeOnlyDestinationRecoveryNames(persisted, opts)
	return strings.Contains(stackName, ".") || (needsContextBinding && strings.Contains(contextName, "."))
}

func runtimeOnlyDestinationEditorRecoveryError(
	configFile string,
	persisted *config.Context,
	opts *login.Options,
	environmentKeys []string,
	cause *login.RuntimeOnlyBearerDestinationError,
) error {
	contextName, stackName, needsContextBinding := runtimeOnlyDestinationRecoveryNames(persisted, opts)
	fields := []string{fmt.Sprintf("stack key %q: grafana.server=%q", stackName, opts.Server)}
	if _, ok := os.LookupEnv("GRAFANA_PROXY_ENDPOINT"); ok {
		fields = append(fields, fmt.Sprintf("grafana.proxy-endpoint=%q", opts.RuntimeProxyEndpoint))
	}
	if opts.TLS != nil {
		for _, field := range []struct {
			EnvKey string
			Name   string
			Value  string
		}{
			{EnvKey: "GRAFANA_TLS_CERT_FILE", Name: "grafana.tls.cert-file", Value: opts.TLS.CertFile},
			{EnvKey: "GRAFANA_TLS_KEY_FILE", Name: "grafana.tls.key-file", Value: opts.TLS.KeyFile},
			{EnvKey: "GRAFANA_TLS_CA_FILE", Name: "grafana.tls.ca-file", Value: opts.TLS.CAFile},
		} {
			if _, ok := os.LookupEnv(field.EnvKey); ok {
				fields = append(fields, fmt.Sprintf("%s=%q", field.Name, field.Value))
			}
		}
	}
	if needsContextBinding {
		fields = append(fields, fmt.Sprintf("context key %q: stack=%q", contextName, stackName))
	}

	return gcxerrors.DetailedError{
		Summary: "Login destination settings require editor-based recovery",
		Details: fmt.Sprintf(
			"Context or stack names containing dots cannot be addressed by gcx config set's literal dot-path grammar. Runtime-only settings from %s were not persisted. In the selected config, persist these values: %s.",
			strings.Join(environmentKeys, ", "), strings.Join(fields, "; "),
		),
		Parent: cause,
		Suggestions: []string{
			"If the explicit config does not exist yet, initialize it: " + editorRecoveryInitCommand(configFile),
			"Open the selected config: " + editorRecoveryEditCommand(configFile),
			"Then rerun the same gcx login command",
			"Or unset the listed GRAFANA_* overrides and retry if they were not intended for this context",
		},
	}
}

func editorRecoveryInitCommand(configFile string) string {
	return cmdio.ShellCommand([]string{"gcx", "config", "set", "--config", configFile, "version", "1"})
}

func editorRecoveryEditCommand(configFile string) string {
	return cmdio.ShellCommand([]string{"gcx", "config", "edit", "--config", configFile})
}

func loadLoginSourceContext(ctx context.Context, flags *loginOpts, contextName string) (config.Config, *config.Context, string, error) {
	// Select from the persisted view before applying GRAFANA_* overlays. Applying
	// an unnamed GRAFANA_SERVER to the current context first can reject that
	// context's stored credential (or make it appear to be the mutation target)
	// before we have inferred the server-derived context the user actually chose.
	cfg, err := config.LoadLayered(ctx, flags.Config.ConfigFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return config.Config{}, nil, contextName, err
	}
	selectionServer := requestedLoginServer(flags.Server, nil)
	sourceCtx, resolvedName := resolveSourceContext(cfg, contextName, selectionServer)
	if sourceCtx == nil {
		// No configured context describes the requested server, so the reload
		// below is skipped and the telemetry kind captured by the load above
		// still describes whichever context was current.
		if selectionServer == "" {
			// A new context with no server yet: nothing about the target is
			// known, and an unrelated context must not stand in for it.
			config.ClearCapturedTargetKind()
		} else {
			config.CaptureTargetKindForServer(selectionServer)
		}
		return cfg, sourceCtx, resolvedName, nil
	}

	// Reload with the inferred context selected before environment overrides so
	// deferred keychain resolution and runtime credentials apply to the actual
	// target, not whichever context happened to be current in the file.
	selected := flags.Config
	selected.Context = resolvedName
	cfg, err = selected.LoadConfigTolerant(ctx)
	if err != nil {
		return config.Config{}, nil, resolvedName, err
	}
	return cfg, cfg.Contexts[resolvedName], resolvedName, nil
}

// effective is the layered config the command already resolved. Reloading the
// single mutation target must not re-derive the credential-storage policy from
// that one file: the policy may be declared in another trusted layer.
func loadPersistedLoginSource(ctx context.Context, source config.Source, contextName string, effective config.Config) (config.Config, *config.Context, error) {
	cfg, err := config.LoadUnderResolvedPolicy(ctx, source, effective)
	if errors.Is(err, os.ErrNotExist) {
		// A new explicit --config path is a valid login target; persistContext
		// creates it after authentication succeeds.
		return cfg, nil, nil // nil context intentionally means no persisted context yet.
	}
	if err != nil {
		return config.Config{}, nil, err
	}
	// LoadLayered resolves only its effective current context. Resolve the
	// selected target explicitly before reading credentials so a non-current
	// context never exposes a deferred keychain reference to the login flow.
	cfg.ResolveContext(contextName)
	return cfg, cfg.Contexts[contextName], nil
}

func loadPersistedLoginSourceContext(ctx context.Context, source config.Source, contextName string, effective config.Config) (*config.Context, error) {
	_, persisted, err := loadPersistedLoginSource(ctx, source, contextName, effective)
	return persisted, err
}

func credentialProvided(flagValue, envKey string) bool {
	if strings.TrimSpace(flagValue) != "" {
		return true
	}
	envValue, ok := os.LookupEnv(envKey)
	return ok && !config.IsBlankCredentialEnvironmentOverride(envKey, envValue)
}

func requestedLoginServer(flagServer string, sourceCtx *config.Context) string {
	if flagServer != "" {
		return login.NormalizeServerURL(flagServer)
	}
	if envServer := strings.TrimSpace(os.Getenv("GRAFANA_SERVER")); envServer != "" {
		return login.NormalizeServerURL(envServer)
	}
	if sourceCtx != nil && sourceCtx.Grafana != nil {
		return login.NormalizeServerURL(sourceCtx.Grafana.Server)
	}
	return ""
}

func loginTLSFromEnvironment() *config.TLS {
	tlsConfig := &config.TLS{
		CertFile: strings.TrimSpace(os.Getenv("GRAFANA_TLS_CERT_FILE")),
		KeyFile:  strings.TrimSpace(os.Getenv("GRAFANA_TLS_KEY_FILE")),
		CAFile:   strings.TrimSpace(os.Getenv("GRAFANA_TLS_CA_FILE")),
	}
	if tlsConfig.IsEmpty() {
		return nil
	}
	return tlsConfig
}

func grafanaTLSEnvironmentOverridePresent() bool {
	for _, key := range []string{"GRAFANA_TLS_CERT_FILE", "GRAFANA_TLS_KEY_FILE", "GRAFANA_TLS_CA_FILE"} {
		if _, ok := os.LookupEnv(key); ok {
			return true
		}
	}
	return false
}

func grafanaProxyEnvironmentOverridePresent() bool {
	_, ok := os.LookupEnv("GRAFANA_PROXY_ENDPOINT")
	return ok
}

func runtimeGrafanaProxyEndpoint(sourceCtx *config.Context) string {
	if sourceCtx != nil && sourceCtx.Grafana != nil {
		return sourceCtx.Grafana.ProxyEndpoint
	}
	return os.Getenv("GRAFANA_PROXY_ENDPOINT")
}

func storedGrafanaProxyEndpoint(sourceCtx *config.Context) string {
	if sourceCtx == nil || sourceCtx.Grafana == nil {
		return ""
	}
	return sourceCtx.Grafana.ProxyEndpoint
}

func preflightServerOverride(opts *login.Options, sourceCtx *config.Context, interactive bool) error {
	requestedServer := login.NormalizeServerURL(opts.Server)
	persistedServer := ""
	if sourceCtx != nil && sourceCtx.Grafana != nil {
		persistedServer = login.NormalizeServerURL(sourceCtx.Grafana.Server)
	}
	if opts.AllowOverride || sourceCtx == nil || sourceCtx.Grafana == nil ||
		requestedServer == "" || persistedServer == "" || requestedServer == persistedServer {
		return nil
	}
	need := &login.ErrNeedClarification{
		Field: "allow-override",
		Question: fmt.Sprintf(
			"Context %q already exists with server %s.\nOverride with %s?",
			opts.ContextName, login.DisplayServer(sourceCtx.Grafana.Server), requestedServer,
		),
		Choices: []string{"yes", "no"},
	}
	if !interactive {
		return structuredClarificationError(need)
	}
	return askForClarification(need, opts)
}

func storedGrafanaTokenDestinationChanged(
	server string,
	stored, effective *config.Context,
	interactive, tokenExplicit bool,
) bool {
	return !interactive && !tokenExplicit && stored != nil && stored.Grafana != nil &&
		stored.Grafana.APIToken != "" &&
		!config.GrafanaTokenBindingMatches(stored, effective, server)
}

func grafanaDestinationChangeAuthError(previousServer, requestedServer string) error {
	return gcxerrors.DetailedError{
		Summary: "Stored Grafana token cannot be reused for a different destination",
		Details: fmt.Sprintf(
			"The selected context's token is bound to server %s and its persisted proxy/TLS identity, but this login targets server %s with a different destination binding. Validation would disclose the stored token outside its credential binding.",
			login.DisplayServer(previousServer), requestedServer,
		),
		Suggestions: []string{
			"Supply a new credential explicitly with --token",
			"Or use --oauth to authenticate to the new server",
		},
	}
}

func tokenAsServerError(source string) error {
	return gcxerrors.DetailedError{
		Summary:  "Server URL looks like a Grafana token",
		Details:  source + " starts with a Grafana token prefix, so it is a token rather than a URL. gcx did not contact it or print it.",
		ExitCode: new(gcxerrors.ExitUsageError),
		Suggestions: []string{
			"Pass the Grafana URL with --server, for example --server https://my-stack.grafana.net",
			"Pass the token with --token instead",
			"If the token was shared or saved anywhere, revoke it and create a new one",
		},
	}
}

func cloudLoginEndpoints(flags *loginOpts, sourceCtx *config.Context, apiURLExplicit bool) (string, string, error) {
	if apiURLExplicit {
		// Unified login exposes one Cloud environment override. Use it for both
		// the OAuth origin and subsequent API calls so a token is never minted in
		// one environment and silently persisted against another.
		return coherentCloudLoginEndpoints(flags.Server, flags.CloudAPIURL, flags.CloudAPIURL)
	}
	envAPIURL := strings.TrimSpace(os.Getenv("GRAFANA_CLOUD_API_URL"))
	envOAuthURL := strings.TrimSpace(os.Getenv("GRAFANA_CLOUD_OAUTH_URL"))
	if envAPIURL != "" || envOAuthURL != "" {
		switch {
		case envAPIURL == "":
			envAPIURL = envOAuthURL
		case envOAuthURL == "":
			envOAuthURL = envAPIURL
		}
		return coherentCloudLoginEndpoints(flags.Server, envAPIURL, envOAuthURL)
	}
	if sourceCtx != nil && sourceCtx.CloudEntry != nil {
		// Endpoint settings are sticky across re-auth, matching gcx cloud login.
		return coherentCloudLoginEndpoints(flags.Server, sourceCtx.CloudEntry.APIUrl, sourceCtx.CloudEntry.OAuthUrl)
	}
	return coherentCloudLoginEndpoints(flags.Server, flags.CloudAPIURL, "")
}

func coherentCloudLoginEndpoints(server, apiURL, oauthURL string) (string, string, error) {
	resolvedOAuth, resolvedAPI := login.ResolveCloudEndpoints(login.Options{Inputs: login.Inputs{
		Server:        server,
		CloudAPIURL:   apiURL,
		CloudOAuthURL: oauthURL,
	}})
	return resolvedAPI, resolvedOAuth, nil
}

func reuseNonInteractiveCloudCredential(opts *login.Options, tokenExplicit bool, sourceCtx *config.Context, interactive bool) error {
	if interactive || tokenExplicit || sourceCtx == nil || sourceCtx.CloudEntry == nil {
		return nil
	}
	// resolveNonInteractiveTokens may have copied a stored CAP. Clear it before
	// evaluating the destination; a rejected reuse must leave no token for
	// validation to send.
	opts.CloudToken = ""
	sourceServer := sourceContextServer(sourceCtx)
	if cloudEndpointRequestDiffers(opts, sourceCtx.CloudEntry, sourceServer) {
		return cloudDestinationChangeAuthError(opts, sourceCtx.CloudEntry, sourceServer)
	}
	envToken, tokenFromEnv := os.LookupEnv("GRAFANA_CLOUD_TOKEN")
	tokenFromEnv = tokenFromEnv && !config.IsBlankCredentialEnvironmentOverride("GRAFANA_CLOUD_TOKEN", envToken)
	useExistingCloudEntry(opts, sourceCtx.CloudEntry, !tokenFromEnv, sourceServer)
	return nil
}

func cloudDestinationChangeAuthError(opts *login.Options, entry *config.CloudEntry, sourceServer string) error {
	requestedOAuth, requestedAPI := login.ResolveCloudEndpoints(*opts)
	existingOAuth, existingAPI := login.ResolveCloudEndpoints(login.Options{Inputs: login.Inputs{
		Server:        sourceServer,
		CloudOAuthURL: entry.OAuthUrl,
		CloudAPIURL:   entry.APIUrl,
	}})
	return gcxerrors.DetailedError{
		Summary: "Stored Grafana Cloud credential cannot be reused for different endpoints",
		Details: fmt.Sprintf(
			"The credential is bound to OAuth/API endpoints %s / %s, but this login requests %s / %s.",
			existingOAuth, existingAPI, requestedOAuth, requestedAPI,
		),
		Suggestions: []string{
			"Supply a new Cloud Access Policy credential explicitly with --cloud-token",
			"Or run interactively and choose OAuth for the Grafana Cloud step",
		},
	}
}

func sourceContextServer(sourceCtx *config.Context) string {
	if sourceCtx == nil || sourceCtx.Grafana == nil {
		return ""
	}
	return sourceCtx.Grafana.Server
}

// askForInput shows an interactive huh prompt for each field in ErrNeedInput.
// For "cloud-token" the optional Grafana Cloud login step is delegated to
// askCloudAuth (browser OAuth, pasted token, or skip). When sourceCtx carries
// an existing stored token (re-auth), the prompts offer a "keep existing token"
// affordance instead of skipping or erroring.
func askForInput(
	ctx context.Context,
	e *login.ErrNeedInput,
	opts *login.Options,
	sourceCtx *config.Context,
	runtimeSourceCtx *config.Context,
	autoLocalTarget *config.ConfigSource,
) error {
	existingGrafanaToken := existingGrafanaTokenForDestination(opts.Server, sourceCtx, runtimeSourceCtx)
	var existingCloudEntry *config.CloudEntry
	existingServer := sourceContextServer(sourceCtx)
	if sourceCtx != nil {
		if sourceCtx.CloudEntry != nil {
			existingCloudEntry = sourceCtx.CloudEntry
		}
	}

	for _, field := range e.Fields {
		switch field {
		case "server":
			form := huh.NewForm(huh.NewGroup(
				huh.NewInput().
					Title("Grafana server URL").
					Description(serverPromptDescription(opts)).
					Validate(func(s string) error {
						if (opts.GrafanaToken != "" || opts.UseBasicAuth) && strings.TrimSpace(s) == "" {
							return errors.New("server URL is required")
						}
						if login.LooksLikeToken(s) {
							return errors.New("this looks like a Grafana token, not a server URL")
						}
						return nil
					}).
					Value(&opts.Server),
			))
			if err := form.Run(); err != nil {
				return err
			}
			// An answer of only spaces means empty too, as the hint promises.
			opts.Server = strings.TrimSpace(opts.Server)
			if opts.Server == "" {
				opts.UseCloudInstanceSelector = true
				return nil
			}

		case "grafana-auth":
			if autoLocalTarget != nil {
				if existingGrafanaToken == "" {
					return autoLocalFreshCredentialError(*autoLocalTarget)
				}
				opts.GrafanaToken = existingGrafanaToken
				opts.UseOAuth = false
				continue
			}
			if err := askGrafanaAuth(ctx, opts, existingGrafanaToken); err != nil {
				return err
			}

		case "basic-credentials":
			if autoLocalTarget != nil {
				return autoLocalFreshCredentialError(*autoLocalTarget)
			}
			if err := askBasicAuth(opts); err != nil {
				return err
			}

		case "cloud-token":
			if autoLocalTarget != nil {
				if existingCloudEntry == nil || !useExistingCloudEntry(opts, existingCloudEntry, true, existingServer) {
					return autoLocalFreshCredentialError(*autoLocalTarget)
				}
				continue
			}
			if err := askCloudAuth(ctx, e, opts, existingCloudEntry, existingServer); err != nil {
				return err
			}
		}
	}
	return nil
}

// serverPromptDescription explains the server prompt. Without a credential
// that belongs to one server, an empty answer signs in to Grafana Cloud in the
// browser, and a person with no account yet is pointed at gcx signup.
func serverPromptDescription(opts *login.Options) string {
	description := "e.g. https://my-stack.grafana.net"
	if opts.GrafanaToken == "" && !opts.UseBasicAuth {
		description += "\nLeave empty to select your Grafana Cloud instance interactively" +
			"\nNo Grafana Cloud account yet? Cancel and run: gcx signup"
	}
	return description
}

func existingGrafanaTokenForDestination(server string, stored, effective *config.Context) string {
	if stored == nil || stored.Grafana == nil || stored.Grafana.APIToken == "" ||
		!config.GrafanaTokenBindingMatches(stored, effective, server) {
		return ""
	}
	return stored.Grafana.APIToken
}

// askCloudAuth handles the optional Grafana Cloud (grafana.com) login shown
// after stack auth completes. It offers browser OAuth — the same GCOM PKCE flow
// as `gcx cloud login` — alongside pasting a Cloud Access Policy token and
// skipping. On re-auth, keeping the existing token is offered first.
//
// The resolved credential is written to opts.CloudToken, consumed by the next
// Run() as the Cloud API token. Skipping sets opts.Yes so the next Run()
// bypasses this sentinel instead of re-prompting.
func askCloudAuth(ctx context.Context, e *login.ErrNeedInput, opts *login.Options, existingEntry *config.CloudEntry, existingServer string) error {
	const (
		choiceKeep  = "keep"
		choiceOAuth = "oauth"
		choiceToken = "token"
		choiceSkip  = "skip"
	)

	// "recommended" marks the default (first) option: keeping a still-valid
	// token on re-auth, or browser login when there's no token yet.
	var options []huh.Option[string]
	existingKind, hasUsableExisting := cloudCredentialKind(existingEntry)
	if hasUsableExisting && cloudEndpointRequestDiffers(opts, existingEntry, existingServer) {
		// Both OAuth and CAP bearer tokens are destination-bound. An endpoint
		// change requires a freshly supplied credential, never a keep choice.
		hasUsableExisting = false
	}
	// The Cloud step reuses the manual choice made for the stack step, so the
	// label states where the browser runs instead of adding a fifth entry.
	oauthLabel := "OAuth (browser)"
	if opts.OAuthManual {
		oauthLabel = "OAuth (browser on another computer)"
	}
	if hasUsableExisting {
		label := "Keep the existing Cloud Access Policy token (recommended)"
		if existingKind == login.CloudCredentialOAuth {
			label = "Keep the existing Cloud OAuth token (recommended)"
		}
		options = append(options,
			huh.NewOption(label, choiceKeep),
			huh.NewOption(oauthLabel, choiceOAuth),
		)
	} else {
		options = append(options, huh.NewOption(oauthLabel+" (recommended)", choiceOAuth))
	}
	options = append(options,
		huh.NewOption("Paste a Cloud Access Policy token", choiceToken),
		huh.NewOption("Skip — Cloud management features will be unavailable", choiceSkip),
	)

	choice := options[0].Value
	form := huh.NewForm(huh.NewGroup(
		huh.NewSelect[string]().
			Title("Also log in to Grafana Cloud (grafana.com)?").
			Description("Enables managing Cloud resources like stacks and access policies.").
			Options(options...).
			Value(&choice),
	))
	if err := form.Run(); err != nil {
		return err
	}

	switch choice {
	case choiceKeep:
		if !useExistingCloudEntry(opts, existingEntry, true, existingServer) {
			return errors.New("existing Cloud credential cannot be reused; choose OAuth to re-authenticate")
		}
		return nil
	case choiceOAuth:
		return runCloudOAuth(ctx, opts)
	case choiceSkip:
		// Set Yes=true so the next Run() call bypasses this sentinel instead
		// of re-prompting.
		opts.Yes = true
		return nil
	}

	// choiceToken: prompt for a pasted Cloud Access Policy token.
	opts.CloudCredentialKind = login.CloudCredentialCAP
	opts.CloudTokenTrusted = false
	opts.CloudOAuthTokenExpiresAt = ""
	opts.CloudOAuthScopes = nil
	hint := e.Hint
	if hint == "" {
		hint = "Press Enter to skip (Cloud management features will be unavailable)"
	}
	tokenForm := huh.NewForm(huh.NewGroup(
		huh.NewInput().
			Title("Grafana Cloud API token").
			Description(hint).
			EchoMode(huh.EchoModePassword).
			Value(&opts.CloudToken),
	))
	if err := tokenForm.Run(); err != nil {
		return err
	}
	if opts.CloudToken == "" {
		opts.Yes = true
	}
	return nil
}

// runCloudOAuth runs the GCOM OAuth2 PKCE browser flow (the same flow used by
// `gcx cloud login`) and stores the resulting access token in opts.CloudToken so
// the next Run() persists it as the Cloud API token. The OAuth origin and API
// destination are resolved as one environment choice: explicit/sticky values
// win, then dev/ops stack origins are derived, then production is the fallback.
func runCloudOAuth(ctx context.Context, opts *login.Options) error {
	oauthURL, apiURL := login.ResolveCloudEndpoints(*opts)
	flowOpts := internalauth.GCOMOptions{
		ClientID: internalauth.DefaultGCOMClientID,
		GCOMURL:  oauthURL,
		Scopes:   internalauth.DefaultGCOMScopes(),
		Writer:   opts.Writer,
		// One manual choice covers both the stack step and the Cloud step:
		// the browser is on another computer for both.
		Manual: opts.OAuthManual,
		Reader: opts.Reader,
	}
	var flow login.CloudAuthFlow = internalauth.NewGCOMFlow(flowOpts)
	if opts.NewCloudAuthFlow != nil {
		flow = opts.NewCloudAuthFlow(flowOpts)
	}
	result, err := flow.Run(ctx)
	if err != nil {
		// A Cancel on the consent page is not a failure. Return it unwrapped so
		// the error converter maps it to "Operation cancelled" (exit 5); a
		// DetailedError here would be returned as-is and exit 1.
		if errors.Is(err, internalauth.ErrBrowserCancelled) {
			return err
		}
		return gcxerrors.DetailedError{
			Summary: "Grafana Cloud authentication failed",
			Parent:  err,
			Suggestions: []string{
				"Ensure you are logged in to Grafana Cloud in your browser",
				"Re-run and choose \"Skip\" to finish without Cloud management features",
				"Or add a token later with: gcx cloud login",
			},
		}
	}
	opts.CloudToken = result.AccessToken
	opts.CloudCredentialKind = login.CloudCredentialOAuth
	opts.CloudTokenTrusted = true
	opts.CloudOAuthTokenExpiresAt = result.ExpiresAt
	opts.CloudOAuthScopes = strings.Fields(result.Scope)
	opts.CloudOAuthURL = oauthURL
	opts.CloudAPIURL = apiURL
	return nil
}

// cloudCredentialKind reports the usable credential stored in entry. CAP wins
// when malformed legacy data contains both fields, matching ResolveToken.
func cloudCredentialKind(entry *config.CloudEntry) (login.CloudCredentialKind, bool) {
	if entry == nil {
		return "", false
	}
	if entry.Token != "" {
		return login.CloudCredentialCAP, true
	}
	if entry.OAuthToken == "" {
		return "", false
	}
	if _, err := entry.ResolveToken(); err != nil {
		return "", false
	}
	return login.CloudCredentialOAuth, true
}

// useExistingCloudEntry copies a usable entry into login.Options without
// changing its credential kind or losing OAuth metadata/endpoints.
func useExistingCloudEntry(opts *login.Options, entry *config.CloudEntry, trusted bool, sourceServer string) bool {
	kind, ok := cloudCredentialKind(entry)
	if !ok {
		return false
	}
	if cloudEndpointRequestDiffers(opts, entry, sourceServer) {
		return false
	}
	token, err := entry.ResolveToken()
	if err != nil || token == "" {
		return false
	}
	opts.CloudToken = token
	opts.CloudCredentialKind = kind
	opts.CloudTokenTrusted = trusted
	opts.CloudOAuthTokenExpiresAt = entry.OAuthTokenExpiresAt
	opts.CloudOAuthScopes = append([]string(nil), entry.OAuthScopes...)
	opts.CloudOAuthURL = entry.OAuthUrl
	opts.CloudAPIURL = entry.APIUrl
	return true
}

// cloudEndpointRequestDiffers reports whether opts carries an endpoint intent
// different from the entry's effective OAuth/API pair. Empty opts endpoints
// mean no override, so legacy entries without endpoint metadata remain usable.
func cloudEndpointRequestDiffers(opts *login.Options, entry *config.CloudEntry, sourceServer string) bool {
	if entry == nil {
		return false
	}
	if sourceServer == "" && opts.CloudOAuthURL == "" && opts.CloudAPIURL == "" {
		// No prior server or explicit endpoint intent is available to compare.
		return false
	}
	if sourceServer == "" {
		sourceServer = opts.Server
	}
	requestedOAuth, requestedAPI := login.ResolveCloudEndpoints(*opts)
	existingOAuth, existingAPI := login.ResolveCloudEndpoints(login.Options{Inputs: login.Inputs{
		Server:        sourceServer,
		CloudOAuthURL: entry.OAuthUrl,
		CloudAPIURL:   entry.APIUrl,
	}})
	return requestedOAuth != existingOAuth || requestedAPI != existingAPI
}

// askGrafanaAuth prompts for an authentication method and its credentials. When existingToken is non-empty (re-auth),
// the token prompt allows empty input to reuse the stored token.
//
// The auth-method menu is tailored to the resolved target:
//   - On-prem: OAuth is not offered (the Grafana instance cannot issue the
//     tokens our OAuth flow relies on). Basic auth is offered alongside tokens.
//   - Cloud: OAuth is offered first as the recommended path, with token as
//     the fallback.
//   - Unknown (target still ambiguous): all methods are offered, token
//     first to match the historical default.
//
// grafanaAuthOptions builds the auth-method menu. The caller highlights the
// first option as the default, so a remote session promotes manual OAuth: the
// browser there runs on another computer and cannot reach the local callback
// address.
// oidcMenuPrefix marks an auth menu value that selects a Grafana SSO login.
const oidcMenuPrefix = "oidc:"

func grafanaAuthOptions(target login.Target, hasMTLS, remote bool, ssoLogins []internalauth.GrafanaSSOLogin) []huh.Option[string] {
	tokenOption := huh.NewOption("Service account token (requires permissions for managing service accounts)", "token")
	oauthOption := huh.NewOption("OAuth (browser) — recommended for cloud stacks; experimental on some configurations, fall back to a service account token if you hit issues", "oauth")
	oauthManualOption := huh.NewOption("OAuth (browser on another computer) — gcx prints a URL; you paste the redirect URL back. Use this over SSH", "oauth-manual")
	basicOption := huh.NewOption("Basic auth (username/password)", "basic")
	mtlsOption := huh.NewOption("Client certificate (mTLS) — authenticate via TLS client cert (e.g. Teleport)", "mtls")

	// The SSO logins Grafana itself offers, under the names of its login
	// buttons. Grafana must also accept the provider's ID tokens via
	// [auth.jwt]; the login reports it clearly when it does not.
	// Like gh, glab and the JFrog CLI, the entry says only that the login
	// happens in the browser; several SSO logins are told apart by Grafana's
	// button names.
	var ssoOptions []huh.Option[string]
	if target != login.TargetCloud {
		for _, sso := range ssoLogins {
			label := "Web login (browser)"
			if len(ssoLogins) > 1 {
				label += " – " + sso.Name
			}
			ssoOptions = append(ssoOptions, huh.NewOption(label, oidcMenuPrefix+sso.ID))
		}
	}

	switch target {
	case login.TargetOnPrem:
		if hasMTLS {
			return slices.Concat([]huh.Option[string]{mtlsOption}, ssoOptions, []huh.Option[string]{tokenOption, basicOption})
		}
		return slices.Concat(ssoOptions, []huh.Option[string]{tokenOption, basicOption})
	case login.TargetCloud:
		if remote {
			return []huh.Option[string]{oauthManualOption, oauthOption, tokenOption}
		}
		return []huh.Option[string]{oauthOption, oauthManualOption, tokenOption}
	default: // TargetUnknown
		if hasMTLS {
			return slices.Concat([]huh.Option[string]{mtlsOption}, ssoOptions, []huh.Option[string]{tokenOption, basicOption, oauthOption, oauthManualOption})
		}
		return slices.Concat(ssoOptions, []huh.Option[string]{tokenOption, basicOption, oauthOption, oauthManualOption})
	}
}

// ssoProbeTimeout bounds the SSO login lookup before the auth menu is shown.
const ssoProbeTimeout = 5 * time.Second

// grafanaSSOLogins is a test seam for the SSO login lookup behind the auth menu.
//
//nolint:gochecknoglobals // narrow test seam, like newAuthFlow.
var grafanaSSOLogins = login.GrafanaSSOLogins

func askGrafanaAuth(ctx context.Context, opts *login.Options, existingToken string) error {
	// When TLS client certs are configured, mTLS is a valid standalone auth
	// method (e.g. Teleport proxy). Offer it as the default choice.
	hasMTLS := opts.TLS != nil && !opts.TLS.IsEmpty() &&
		(len(opts.TLS.CertData) > 0 || opts.TLS.CertFile != "")
	if hasMTLS && opts.Yes {
		// Non-interactive with certs configured: default to mTLS.
		return nil // resolveGrafanaAuth will pick up the TLS case.
	}

	// A failed or slow lookup only means no SSO option is offered.
	var ssoLogins []internalauth.GrafanaSSOLogin
	if opts.Target != login.TargetCloud && opts.Server != "" {
		probeCtx, cancel := context.WithTimeout(ctx, ssoProbeTimeout)
		ssoLogins, _ = grafanaSSOLogins(probeCtx, *opts)
		cancel()
	}

	options := grafanaAuthOptions(opts.Target, hasMTLS, terminal.IsRemoteSession(), ssoLogins)

	// Default to the first option in the menu: OAuth for Cloud, mTLS when certs
	// are present (non-Cloud), token otherwise. Deriving from options[0] keeps
	// the highlighted default in sync with the per-target menu order above.
	authMethod := options[0].Value
	// Single option: skip the menu and fall through directly.
	if len(options) > 1 {
		methodForm := huh.NewForm(huh.NewGroup(
			huh.NewSelect[string]().
				Title("Authentication method").
				Options(options...).
				Value(&authMethod),
		))
		if err := methodForm.Run(); err != nil {
			return err
		}
	}
	if authMethod == "basic" {
		opts.UseBasicAuth = true
		readBasicAuthEnvironment(opts, true)
		return askBasicAuth(opts)
	}
	if provider, ok := strings.CutPrefix(authMethod, oidcMenuPrefix); ok {
		// The provider's issuer and client ID are discovered for this login
		// only once it is chosen.
		opts.UseOIDC = true
		opts.OIDCProvider = provider
		return nil
	}
	if authMethod == "oauth-manual" {
		opts.UseOAuth = true
		opts.OAuthManual = true
		return nil
	}
	if authMethod == "oauth" {
		opts.UseOAuth = true
		return nil
	}
	if authMethod == "mtls" {
		// mTLS needs no additional input — the certs are already in opts.TLS.
		return nil
	}

	description := "Grafana service account token"
	validate := func(s string) error {
		if s == "" {
			return errors.New("token is required")
		}
		return nil
	}
	if existingToken != "" {
		description = "Press Enter to keep existing token"
		validate = func(string) error { return nil }
	}
	tokenForm := huh.NewForm(huh.NewGroup(
		huh.NewInput().
			Title("Service account token").
			Description(description).
			EchoMode(huh.EchoModePassword).
			Validate(validate).
			Value(&opts.GrafanaToken),
	))
	if err := tokenForm.Run(); err != nil {
		return err
	}
	if opts.GrafanaToken == "" && existingToken != "" {
		opts.GrafanaToken = existingToken
	}
	return nil
}

func readBasicAuthEnvironment(opts *login.Options, interactive bool) {
	if opts.GrafanaUser == "" {
		opts.GrafanaUser = strings.TrimSpace(os.Getenv("GRAFANA_USER"))
	}
	if !interactive {
		opts.GrafanaPassword = os.Getenv("GRAFANA_PASSWORD")
	}
}

func askBasicAuth(opts *login.Options) error {
	var fields []huh.Field
	if strings.TrimSpace(opts.GrafanaUser) == "" {
		fields = append(fields, huh.NewInput().Title("Grafana username").Value(&opts.GrafanaUser).
			Validate(func(value string) error {
				if strings.TrimSpace(value) == "" {
					return errors.New("username is required")
				}
				return nil
			}))
	}
	if strings.TrimSpace(opts.GrafanaPassword) == "" {
		fields = append(fields, huh.NewInput().Title("Grafana password").EchoMode(huh.EchoModePassword).
			Value(&opts.GrafanaPassword).Validate(func(value string) error {
			if strings.TrimSpace(value) == "" {
				return errors.New("password is required")
			}
			return nil
		}))
	}
	if len(fields) == 0 {
		return nil
	}
	if err := huh.NewForm(huh.NewGroup(fields...)).Run(); err != nil {
		return err
	}
	opts.GrafanaUser = strings.TrimSpace(opts.GrafanaUser)
	return nil
}

// askForClarification shows a huh select for ErrNeedClarification (e.g. cloud vs on-prem).
func askForClarification(e *login.ErrNeedClarification, opts *login.Options) error {
	// Unvalidated-save confirmation: yes/no dialog; sets ForceSave so the
	// next Run() invocation skips validation and persists anyway. This is
	// an interactive-only debug escape hatch.
	if e.Field == "save-unvalidated" {
		confirmed := false
		form := huh.NewForm(huh.NewGroup(
			huh.NewConfirm().
				Title("Save context despite validation failure?").
				Description(e.Question).
				Affirmative("Yes, save anyway").
				Negative("Cancel").
				Value(&confirmed),
		))
		if err := form.Run(); err != nil {
			return err
		}
		if !confirmed {
			return huh.ErrUserAborted
		}
		opts.ForceSave = true
		return nil
	}

	// Server-override confirmation: yes/no dialog; sets AllowOverride
	// for the next Run() invocation.
	if e.Field == "allow-override" {
		confirmed := false
		form := huh.NewForm(huh.NewGroup(
			huh.NewConfirm().
				Title("Override existing context?").
				Description(e.Question).
				Affirmative("Yes, override").
				Negative("Cancel").
				Value(&confirmed),
		))
		if err := form.Run(); err != nil {
			return err
		}
		if !confirmed {
			// User chose Cancel; propagate a "user aborted" sentinel so the
			// caller returns cleanly.
			return huh.ErrUserAborted
		}
		opts.AllowOverride = true
		return nil
	}

	var choice string

	options := make([]huh.Option[string], len(e.Choices))
	for i, c := range e.Choices {
		options[i] = huh.NewOption(c, c)
	}

	form := huh.NewForm(huh.NewGroup(
		huh.NewSelect[string]().
			Title(e.Question).
			Options(options...).
			Value(&choice),
	))
	if err := form.Run(); err != nil {
		return err
	}

	if e.Field == "target" {
		switch choice {
		case "cloud":
			opts.Target = login.TargetCloud
		default:
			opts.Target = login.TargetOnPrem
		}
	}

	return nil
}

// structuredMissingFieldsError converts ErrNeedInput to a gcxerrors.DetailedError for non-interactive callers.
// serverBoundCredential (--token, or --basic-auth) drops the --cloud --oauth
// route, which conflicts with both.
func structuredMissingFieldsError(e *login.ErrNeedInput, serverBoundCredential bool) error {
	suggestions := make([]string, 0, len(e.Fields))
	for _, f := range e.Fields {
		switch f {
		case "server":
			suggestions = append(suggestions, "Pass --server <url> or set GRAFANA_SERVER")
			if !serverBoundCredential {
				suggestions = append(suggestions,
					"Or pass --cloud --oauth to sign in to Grafana Cloud in the browser and choose a stack; no stack URL is needed",
					"No Grafana Cloud account yet? Run gcx signup")
			}
		case "grafana-auth":
			suggestions = append(suggestions,
				"Pass --basic-auth --user <username> and set GRAFANA_PASSWORD for Basic authentication",
				"Pass --oauth to authenticate via browser (recommended for Grafana Cloud; opens a browser for the user to approve, works in agent mode)",
				"Pass --token <token> (or set the GRAFANA_TOKEN env var) for a service account token, or configure TLS client certs for mTLS auth (GRAFANA_TLS_CERT_FILE / GRAFANA_TLS_KEY_FILE env vars, or gcx config set stacks.<name>.grafana.tls.cert-file ...)")
		case "basic-credentials":
			suggestions = append(suggestions, "Pass --basic-auth --user <username> (or set GRAFANA_USER) and set GRAFANA_PASSWORD, or run interactively")
		case "cloud-token":
			suggestions = append(suggestions, "Pass --cloud-token <token> (or set the GRAFANA_CLOUD_TOKEN env var) to enable Cloud features, or --yes to skip")
		default:
			suggestions = append(suggestions, "Provide --"+strings.ReplaceAll(f, "_", "-"))
		}
	}

	details := "Missing required fields: " + strings.Join(e.Fields, ", ")
	if e.Hint != "" {
		details += "\n" + e.Hint
	}

	return gcxerrors.DetailedError{
		Summary:     "Login requires additional input",
		Details:     details,
		Suggestions: suggestions,
	}
}

// structuredClarificationError converts ErrNeedClarification to a gcxerrors.DetailedError.
func structuredClarificationError(e *login.ErrNeedClarification) error {
	switch e.Field {
	case "allow-override":
		return gcxerrors.DetailedError{
			Summary: "Login would overwrite an existing context",
			Details: e.Question,
			Suggestions: []string{
				"Pass --allow-server-override to confirm the server change non-interactively",
				"Pick a different positional context name to create a new one",
			},
		}
	case "save-unvalidated":
		return gcxerrors.DetailedError{
			Summary: "Connectivity validation failed",
			Details: e.Question,
			Suggestions: []string{
				"Re-run interactively to confirm saving without validation",
				"Check server URL, network, and credentials",
			},
		}
	default:
		return gcxerrors.DetailedError{
			Summary: "Login requires clarification",
			Details: fmt.Sprintf("%s\nChoices: %s", e.Question, strings.Join(e.Choices, ", ")),
			Suggestions: []string{
				"Pass --cloud to force Grafana Cloud target",
				"Pass --yes to default to on-premises",
			},
		}
	}
}

// resolveSourceContext picks which context this login targets, returning it
// alongside its (possibly-derived) name. A nil context signals new-context
// creation to downstream code.
//
// When no name is given, the name is derived from --server so that
// `gcx login --server <new>` doesn't clobber the unrelated current context.
// With neither name nor server, falls back to the current context.
func resolveSourceContext(cfg config.Config, contextName, server string) (*config.Context, string) {
	server = login.NormalizeServerURL(server)
	switch {
	case contextName != "":
		return cfg.Contexts[contextName], contextName
	case server != "":
		name := config.ContextNameFromServerURL(server)
		return cfg.Contexts[name], name
	default:
		return cfg.GetCurrentContext(), cfg.CurrentContext
	}
}

// resolveNonInteractiveTokens fills empty token flags from the (already
// env-overridden) source context when the login is non-interactive, so that
// `gcx login` honours GRAFANA_TOKEN / GRAFANA_CLOUD_TOKEN — and reuses a stored
// token on re-auth — without an interactive prompt. Interactive logins are
// returned unchanged: their prompt flow owns auth-method selection and already
// offers a "keep existing token" affordance, so pre-filling here would skip the
// menu. Explicitly-passed flags always win over the context value, and an
// explicit OAuth selection suppresses every Grafana token fallback while
// leaving Cloud-token resolution unchanged.
func resolveNonInteractiveTokens(
	grafanaToken, cloudToken string,
	sourceCtx *config.Context,
	interactive, explicitMethod bool,
) (string, string) {
	grafanaToken = strings.TrimSpace(grafanaToken)
	cloudToken = strings.TrimSpace(cloudToken)
	if interactive {
		return grafanaToken, cloudToken
	}
	// Explicit OAuth or Basic authentication is authoritative. Do not
	// silently replace it with GRAFANA_TOKEN or a stored service-account token
	// merely because this invocation cannot prompt.
	if explicitMethod {
		grafanaToken = ""
	} else if grafanaToken == "" {
		if envToken, ok := os.LookupEnv("GRAFANA_TOKEN"); ok && !config.IsBlankCredentialEnvironmentOverride("GRAFANA_TOKEN", envToken) {
			grafanaToken = strings.TrimSpace(envToken)
		} else if sourceCtx != nil && sourceCtx.Grafana != nil {
			grafanaToken = sourceCtx.Grafana.APIToken
		}
	}
	if cloudToken == "" {
		if envToken, ok := os.LookupEnv("GRAFANA_CLOUD_TOKEN"); ok && !config.IsBlankCredentialEnvironmentOverride("GRAFANA_CLOUD_TOKEN", envToken) {
			cloudToken = strings.TrimSpace(envToken)
		} else if sourceCtx != nil && sourceCtx.CloudEntry != nil {
			cloudToken = sourceCtx.CloudEntry.Token
		}
	}
	return grafanaToken, cloudToken
}

// defaultOAuthFromContext decides whether to default to OAuth when re-authing
// an existing context that previously used OAuth. Like resolveNonInteractiveTokens,
// it only applies to non-interactive logins: a bare `gcx login <oauth-ctx>` in
// agent mode / CI would otherwise fail with a "missing grafana-auth" error, since
// OAuth credentials aren't reusable as a token. Interactive logins keep their
// auth-method menu (where OAuth is already the default for Cloud), and an
// explicit --oauth/--token always wins.
func defaultOAuthFromContext(useOAuth bool, grafanaToken string, sourceCtx *config.Context, interactive bool) bool {
	if useOAuth || interactive || grafanaToken != "" ||
		sourceCtx == nil || sourceCtx.Grafana == nil {
		return useOAuth
	}
	return sourceCtx.Grafana.AuthMethod == "oauth"
}

// defaultOIDCFromContext fills the OIDC issuer and client ID from a context
// that last logged in with OIDC, so `gcx login <ctx>` repeats that login.
func defaultOIDCFromContext(flags *loginOpts, sourceCtx *config.Context) {
	if sourceCtx == nil || sourceCtx.Grafana == nil || sourceCtx.Grafana.AuthMethod != "oidc" {
		return
	}
	flags.OIDCIssuer = sourceCtx.Grafana.OIDCIssuer
	flags.OIDCClientID = sourceCtx.Grafana.OIDCClientID
	flags.oidcScopes = strings.Fields(sourceCtx.Grafana.OIDCScopes)
	// A context without a stored provider still selects the browser login;
	// the login then discovers the provider again.
	flags.Web = true
}

// printModeHeader writes a one- or two-line status banner so the user
// can see what the upcoming login will do before any prompts appear.
// It routes to stderr so that `-o json`/`-o yaml` leave stdout clean for
// downstream parsing; terminal users still see the banner alongside normal
// output because stderr is typically merged into the visible stream.
func printModeHeader(cmd *cobra.Command, cfg config.Config, contextName string, sourceCtx *config.Context) {
	w := cmd.ErrOrStderr()
	switch {
	case sourceCtx != nil && sourceCtx.Grafana != nil && sourceCtx.Grafana.Server != "":
		// Re-auth path. Guard on non-empty Server so the synthetic default
		// context injected by LoadConfigTolerant (empty Server) doesn't print
		// a misleading "Refreshing context \"default\" (server: )" banner on
		// first-time setup — that case falls through to the new-context arm.
		name := contextName
		if name == "" {
			name = cfg.CurrentContext
		}
		fmt.Fprintf(w, "Refreshing context %q (server: %s)\n\n",
			login.DisplayServer(name), login.DisplayServer(sourceCtx.Grafana.Server))
	case contextName != "":
		// Creating a new named context.
		fmt.Fprintf(w, "Creating new context %q\n", login.DisplayServer(contextName))
		if names := existingContextNames(cfg); len(names) > 0 {
			fmt.Fprintf(w, "Existing contexts: %s\n", strings.Join(names, ", "))
		}
		fmt.Fprintln(w)
	default:
		// First-time setup: no name yet, no current context.
		fmt.Fprintln(w, "First-time setup: no existing context configured.")
		fmt.Fprintln(w)
	}
}

// existingContextNames returns a sorted list of context names in the config.
func existingContextNames(cfg config.Config) []string {
	names := make([]string, 0, len(cfg.Contexts))
	for name := range cfg.Contexts {
		names = append(names, login.DisplayServer(name))
	}
	sort.Strings(names)
	return names
}

// pathfinderProbeWanted reports whether `gcx login` should probe the target
// Grafana instance for the Pathfinder plugin. It probes only for an interactive
// human (never an agent) and only when the target context has no cached
// positive detection, since the plugin is not uninstalled in practice.
func pathfinderProbeWanted(existing *config.Context) bool {
	if agent.IsAgentMode() {
		return false
	}
	return existing == nil || existing.Grafana == nil || !existing.Grafana.PathfinderInstalled
}

// printResult converts the login.Result into a LoginResult and writes it to
// stdout using the configured output codec. Advisory prose (next-step and
// CAP-token guidance) is routed to stderr so that JSON/YAML consumers receive
// clean, parseable output on stdout.
func printResult(cmd *cobra.Command, ioOpts *cmdio.Options, server string, result login.Result) error {
	if err := ioOpts.Encode(cmd.OutOrStdout(), newLoginResult(server, result)); err != nil {
		return err
	}

	// Route advisory prose to stderr. This keeps stdout parseable for
	// json/yaml consumers while still surfacing guidance to humans
	// (terminals typically merge stderr into the visible stream).
	ew := cmd.ErrOrStderr()
	if ioOpts.OutputFormat == "text" {
		fmt.Fprintln(ew)
		fmt.Fprintln(ew, "Verify access anytime with: gcx config check")
	}
	if result.IsCloud && !result.HasCloudToken {
		fmt.Fprintln(ew)
		fmt.Fprintln(ew, "You're authenticated for the Grafana API (dashboards, datasources, queries, alerts, folders).")
		fmt.Fprintln(ew, "Grafana Cloud product management (SLOs, Synthetic Monitoring, Fleet, k6, IRM, Adaptive telemetry)")
		fmt.Fprintln(ew, "additionally requires a Cloud Access Policy (CAP) token.")
		fmt.Fprintln(ew, "See: "+docs.HumanURL(docs.AccessPolicies))
		fmt.Fprintf(ew, "Add one with: gcx login --context %s --cloud-token <token>\n", result.ContextName)
	}
	// The probe only runs for an interactive human and only once per context, so
	// a positive result here means the one-time guide hint is wanted. Routed to
	// stderr, keeping any structured stdout clean. Works the same on Cloud and
	// on-prem.
	if result.PathfinderInstalled && server != "" {
		fmt.Fprintln(ew)
		fmt.Fprintln(ew, "Interactive guides can help you get started:")
		fmt.Fprintln(ew, "  "+login.PathfinderURL(server))
	}
	return nil
}

// newLoginResult converts the login.Result into the LoginResult that the
// output codecs render. server is the canonical runtime value (opts.Server);
// when it is empty the context name stands in for it.
func newLoginResult(server string, result login.Result) LoginResult {
	if server == "" {
		server = result.ContextName
	}
	return LoginResult{
		ContextName:    result.ContextName,
		Server:         server,
		AuthMethod:     result.AuthMethod,
		Cloud:          result.IsCloud,
		GrafanaVersion: result.GrafanaVersion,
		StackSlug:      result.StackSlug,
		HasCloudToken:  result.HasCloudToken,
	}
}

// loginTextCodec renders LoginResult as the human-friendly multi-line summary
// that was previously printed inline. It's registered as the "text" codec and
// is the default for interactive terminals.
type loginTextCodec struct{}

func (c *loginTextCodec) Format() format.Format { return "text" }

func (c *loginTextCodec) Encode(w io.Writer, value any) error {
	lr, ok := value.(LoginResult)
	if !ok {
		return fmt.Errorf("login text codec: unsupported type %T", value)
	}
	fmt.Fprintf(w, "Logged in to %s\n", lr.Server)
	fmt.Fprintf(w, "  Context:     %s\n", lr.ContextName)
	fmt.Fprintf(w, "  Auth method: %s\n", lr.AuthMethod)
	if lr.GrafanaVersion != "" {
		fmt.Fprintf(w, "  Version:     %s\n", lr.GrafanaVersion)
	}
	if lr.Cloud {
		fmt.Fprintln(w, "  Grafana Cloud: yes")
		if lr.StackSlug != "" {
			fmt.Fprintf(w, "  Stack:       %s\n", lr.StackSlug)
		}
	} else {
		fmt.Fprintln(w, "  Grafana Cloud: no")
	}
	return nil
}

func (c *loginTextCodec) Decode(_ io.Reader, _ any) error {
	return errors.New("login text codec does not support decoding")
}
