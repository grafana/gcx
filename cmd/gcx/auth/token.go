package auth

import (
	"context"
	"fmt"
	"net/url"
	"time"

	cmdconfig "github.com/grafana/gcx/cmd/gcx/config"
	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/terminal"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"k8s.io/client-go/rest"
)

type tokenOpts struct {
	IO     cmdio.Options
	Config cmdconfig.Options
}

func (opts *tokenOpts) setup(flags *pflag.FlagSet) {
	opts.IO.PinDefaultFormat("json")
	opts.IO.HideFormat("yaml")
	opts.IO.HideFormat("agents")
	opts.IO.BindFlags(flags)
}

func (opts *tokenOpts) Validate(args []string) error {
	if len(args) == 1 && opts.Config.Context != "" {
		return &gcxerrors.UsageError{
			Message: fmt.Sprintf(
				"positional argument %q and --context=%q both specified: use one", args[0], opts.Config.Context,
			),
			Suggestions: []string{"Name the context once: gcx auth token " + args[0]},
		}
	}
	if opts.IO.OutputFormat != "json" {
		return &gcxerrors.UsageError{
			Message: fmt.Sprintf(
				"output format %q cannot be used with auth token: the only format is json", opts.IO.OutputFormat,
			),
			Suggestions: []string{"Run 'gcx auth token --help' for full usage and examples"},
		}
	}
	return opts.IO.Validate()
}

type tokenResult struct {
	AuthMethod string  `json:"auth_method"`
	BaseURL    string  `json:"base_url"`
	Token      string  `json:"token"`
	ExpiresAt  *string `json:"expires_at"`
}

func tokenCommand() *cobra.Command {
	opts := &tokenOpts{}
	cmd := &cobra.Command{
		Use:   "token [CONTEXT_NAME]",
		Short: "Print a fresh bearer token and base URL for a context",
		Long: `Print one JSON object with auth_method, base_url, token and expires_at for a context, so that a local tool can call the Grafana API of the context with your gcx login.

The output holds a secret. Do not paste it into logs or tickets.

For an OAuth context, the command first refreshes a token that expires within 5 minutes, through the same lifecycle as other gcx commands. The token works only through the CLI proxy at base_url, not against the server of the context. expires_at is null when gcx does not know the expiry, which is always the case for a token context.

Basic, mTLS and unauthenticated contexts have no bearer token, so the command fails for them.`,
		Example: `  # Print the token of the current context
  gcx auth token

  # Print the token of a named context
  gcx auth token prod

  # Call an API path with the token
  creds=$(gcx auth token prod) || exit 1
  curl -fsS -H "Authorization: Bearer $(jq -r .token <<<"$creds")" "$(jq -r .base_url <<<"$creds")/api/health"`,
		Args: cobra.MaximumNArgs(1),
		Annotations: map[string]string{
			agent.AnnotationTokenCost: "small",
			agent.AnnotationLLMHint:   "prints a live bearer token: pipe stdout into the tool that needs it, and never echo, log or summarize the output",
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(args); err != nil {
				return err
			}
			if len(args) == 1 {
				opts.Config.Context = args[0]
			}

			result, err := opts.credential(cmd.Context())
			if err != nil {
				return err
			}

			if !terminal.IsPiped() {
				cmdio.Warning(cmd.ErrOrStderr(), "printing a token to the terminal. Use `gcx auth token | ...` in scripts.")
			}
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.Config.BindFlags(cmd.PersistentFlags())
	opts.setup(cmd.Flags())
	return cmd
}

func (opts *tokenOpts) credential(ctx context.Context) (tokenResult, error) {
	cfg, err := opts.Config.LoadConfigTolerant(ctx)
	if err != nil {
		return tokenResult{}, err
	}
	contextName := cfg.CurrentContext
	current := cfg.GetCurrentContext()

	if err := current.ValidateWithoutNamespace(ctx); err != nil {
		return tokenResult{}, err
	}
	method, err := current.EffectiveGrafanaAuthMethod()
	if err != nil {
		return tokenResult{}, err
	}
	if method != "oauth" && method != "token" {
		return tokenResult{}, noBearerError(contextName, method)
	}
	restCfg, err := current.ToRESTConfigWithoutNamespace(ctx)
	if err != nil {
		return tokenResult{}, err
	}
	if base, err := url.Parse(restCfg.Host); err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
		return tokenResult{}, gcxerrors.DetailedError{
			Summary:     gcxerrors.SummaryInvalidConfiguration,
			Details:     fmt.Sprintf("Context %q has the base URL %q, which is not an absolute http:// or https:// URL.", contextName, restCfg.Host),
			Suggestions: []string{"Set the server of the context to an absolute URL, for example https://grafana.example.com"},
		}
	}
	if method == "token" {
		return tokenResult{AuthMethod: method, BaseURL: restCfg.Host, Token: restCfg.BearerToken}, nil
	}

	restCfg.WireTokenPersistence(ctx, opts.Config.ConfigSource(), contextName, current.Stack, cfg.Sources)
	// Building the client gives the refresh transport the TLS settings of the context.
	if _, err := rest.HTTPClientFor(&restCfg.Config); err != nil {
		return tokenResult{}, err
	}
	cred, err := restCfg.FreshOAuthCredential(ctx)
	if err != nil {
		return tokenResult{}, err
	}
	result := tokenResult{AuthMethod: method, BaseURL: restCfg.Host, Token: cred.Token}
	if !cred.ExpiresAt.IsZero() {
		expiresAt := cred.ExpiresAt.UTC().Format(time.RFC3339)
		result.ExpiresAt = &expiresAt
	}
	return result, nil
}

func noBearerError(contextName, method string) error {
	details := fmt.Sprintf("Context %q has no authentication.", contextName)
	suggestion := "Log in: gcx login " + contextName
	switch method {
	case "basic":
		details = fmt.Sprintf("Context %q uses basic authentication.", contextName)
		suggestion = "Log in with OAuth: gcx login " + contextName + " --oauth"
	case "mtls":
		details = fmt.Sprintf("Context %q uses mTLS.", contextName)
		suggestion = "Log in with OAuth: gcx login " + contextName + " --oauth"
	}
	return gcxerrors.DetailedError{
		Summary:     gcxerrors.SummaryAuthenticationFailed,
		Details:     details + " gcx auth token needs an OAuth login or a token.",
		Suggestions: []string{suggestion},
		ExitCode:    new(gcxerrors.ExitAuthFailure),
	}
}
