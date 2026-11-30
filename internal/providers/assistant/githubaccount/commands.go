// Package githubaccount exposes commands that link the caller's Grafana user
// to their GitHub account in Grafana Assistant.
package githubaccount

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/assistant/assistanthttp"
	client "github.com/grafana/gcx/internal/assistant/githubaccount"
	"github.com/grafana/gcx/internal/deeplink"
	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const (
	// linkTimeout matches how long the Assistant accepts a started link.
	linkTimeout  = 10 * time.Minute
	pollInterval = 2 * time.Second

	targetKind = "github-account"
)

// Commands returns the github-account command group.
func Commands(loader *providers.ConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "github-account",
		Short: "Manage the GitHub account linked to your Grafana user.",
		Long: `Link your GitHub account to your Grafana user so Grafana Assistant can author
pull requests and answer @grafana mentions with your GitHub permissions.

Linking signs you in to GitHub in the browser, so it needs your own Grafana
sign-in (gcx login); service account tokens cannot link an account.`,
		Example: `  gcx assistant github-account link
  gcx assistant github-account status`,
	}
	agent.MarkExperimental(cmd)
	cmd.AddCommand(newLinkCommand(loader), newStatusCommand(loader), newUnlinkCommand(loader))
	return cmd
}

// newClient refuses service account contexts before any request: a link
// belongs to a Grafana user, which a service account does not have, so the
// Assistant would reject every call.
func newClient(cmd *cobra.Command, loader *providers.ConfigLoader) (*client.Client, error) {
	cfg, err := loader.LoadConfigTolerant(cmd.Context())
	if err != nil {
		return nil, err
	}
	if curCtx := cfg.Contexts[cfg.CurrentContext]; curCtx != nil {
		if method, err := curCtx.EffectiveGrafanaAuthMethod(); err == nil && method == "token" {
			server := ""
			if curCtx.Grafana != nil {
				server = curCtx.Grafana.Server
			}
			return nil, serviceAccountError(cfg.CurrentContext, server)
		}
	}
	restCfg, err := loader.LoadGrafanaConfig(cmd.Context())
	if err != nil {
		return nil, err
	}
	base, err := assistanthttp.NewClient(restCfg)
	if err != nil {
		return nil, err
	}
	return client.NewClient(base), nil
}

func serviceAccountError(contextName, server string) error {
	exitAuth := gcxerrors.ExitAuthFailure
	suggestions := []string{"Sign in as yourself: gcx login " + contextName + " --oauth"}
	if server != "" {
		suggestions = append(suggestions, "Or link it in Grafana: "+server+"/a/grafana-assistant-app/github-link")
	}
	return &gcxerrors.DetailedError{
		Summary:     "GitHub account commands need your own Grafana sign-in",
		Details:     fmt.Sprintf("Context %q uses a service account token. A GitHub account links to a Grafana user, and a service account has none.", contextName),
		Suggestions: suggestions,
		ExitCode:    &exitAuth,
	}
}

var errUnavailable = &gcxerrors.DetailedError{
	Summary: "GitHub account linking is not available on this stack",
	Details: "The stack's Grafana Assistant has no GitHub sign-in configured.",
}

type ioOpts struct {
	IO cmdio.Options
}

func (o *ioOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec(cmdio.FormatText, textCodec{})
	o.IO.DefaultFormat(cmdio.FormatText)
	o.IO.BindFlags(flags)
}

// ---- status ----

func newStatusCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &ioOpts{}
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show the GitHub account linked to your Grafana user.",
		Long: `Show whether your Grafana user is linked to a GitHub account, and which one.

An account shows as not linked when its GitHub authorization was revoked; link
it again with gcx assistant github-account link.`,
		Example: `  # Show the linked account
  gcx assistant github-account status

  # Show it as JSON
  gcx assistant github-account status -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			c, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			status, err := c.Status(cmd.Context())
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), *status)
		},
	}
	agent.MarkExperimental(cmd)
	opts.setup(cmd.Flags())
	return cmd
}

// ---- link ----

func newLinkCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &ioOpts{}
	cmd := &cobra.Command{
		Use:   "link",
		Short: "Link a GitHub account to your Grafana user.",
		Long: `Link a GitHub account to your Grafana user by approving access on GitHub in the
browser. The command waits up to 10 minutes for the approval.

The browser must be signed in to Grafana as the same user as the gcx context,
and links whichever GitHub account approves. When an account is already
linked, nothing changes; to link a different one, unlink it first.`,
		Example: `  # Link your GitHub account
  gcx assistant github-account link

  # Link it on another stack
  gcx assistant github-account link --context prod`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			c, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			l := linker{client: c, out: cmd.ErrOrStderr(), open: deeplink.OpenWithStatus, interval: pollInterval, timeout: linkTimeout}
			result, err := l.link(cmd.Context())
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	agent.MarkExperimental(cmd)
	opts.setup(cmd.Flags())
	return cmd
}

type linkClient interface {
	Status(ctx context.Context) (*client.Status, error)
	AuthorizationURL(ctx context.Context) (string, error)
}

type linker struct {
	client   linkClient
	out      io.Writer
	open     func(string) (bool, error)
	interval time.Duration
	timeout  time.Duration
}

func (l linker) link(ctx context.Context) (cmdio.SingleMutation, error) {
	status, err := l.client.Status(ctx)
	if err != nil {
		return cmdio.SingleMutation{}, err
	}
	// available covers only linking from here; an account connected on Git
	// hosts can be linked without it.
	if status.Linked && status.Identity != nil {
		return linkResult(status.Identity.GitHubLogin, false), nil
	}
	if !status.Available {
		return cmdio.SingleMutation{}, errUnavailable
	}

	authURL, err := l.client.AuthorizationURL(ctx)
	if err != nil {
		return cmdio.SingleMutation{}, err
	}
	fmt.Fprintln(l.out, "Opening your browser to link a GitHub account...")
	fmt.Fprintf(l.out, "If it doesn't open, visit:\n  %s\n\n", authURL)
	if opened, err := l.open(authURL); err != nil {
		fmt.Fprintln(l.out, "(Could not open browser automatically)")
	} else if !opened {
		fmt.Fprintln(l.out, "(Browser launch skipped in agent mode; open the URL above manually)")
	}
	fmt.Fprintln(l.out, "Waiting for you to approve access on GitHub. Press Ctrl-C to cancel.")

	ctx, cancel := context.WithTimeout(ctx, l.timeout)
	defer cancel()
	identity, err := l.wait(ctx)
	// gcx can't see a link the browser failed to complete, so the timeout
	// names every way that happens.
	if errors.Is(err, context.DeadlineExceeded) {
		return cmdio.SingleMutation{}, &gcxerrors.DetailedError{
			Summary: "GitHub account was not linked in time",
			Details: "No link completed within 10 minutes. Check the browser tab: access may have been declined on GitHub, the browser may be signed in to Grafana as a different user than the gcx context, or your Grafana user may still have an old link to a different GitHub account.",
			Parent:  err,
			Suggestions: []string{
				"For an old link to a different account, run: gcx assistant github-account unlink",
				"Then re-run: gcx assistant github-account link",
			},
		}
	}
	if err != nil {
		return cmdio.SingleMutation{}, err
	}
	fmt.Fprintln(l.out, "You can close the browser tab.")
	return linkResult(identity.GitHubLogin, true), nil
}

// wait polls until the browser completes the link, because the completion
// happens in the Grafana page GitHub returns to, not in gcx.
func (l linker) wait(ctx context.Context) (*client.Identity, error) {
	ticker := time.NewTicker(l.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
		status, err := l.client.Status(ctx)
		if err != nil {
			return nil, err
		}
		if status.Linked && status.Identity != nil {
			return status.Identity, nil
		}
	}
}

func linkResult(login string, changed bool) cmdio.SingleMutation {
	result := cmdio.NewSingleMutation("linked", cmdio.MutationTarget{Kind: targetKind, Name: login})
	result.Changed = &changed
	return result
}

// ---- unlink ----

type unlinkOpts struct {
	ioOpts

	Force bool
}

func newUnlinkCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &unlinkOpts{}
	cmd := &cobra.Command{
		Use:   "unlink",
		Short: "Unlink the GitHub account from your Grafana user.",
		Long: `Unlink the GitHub account from your Grafana user and revoke the Assistant's
GitHub authorization for it. An account connected on Git hosts has to be
disconnected there.

The command prompts for confirmation by default. Use --force to bypass the
prompt. GCX_AUTO_APPROVE also bypasses the prompt for non-interactive workflows.
In agent mode, unlinking requires --force or an enabled GCX_AUTO_APPROVE.`,
		Example: `  # Unlink your GitHub account
  gcx assistant github-account unlink

  # Unlink without a prompt
  gcx assistant github-account unlink --force`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			c, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			status, err := c.Status(cmd.Context())
			if err != nil {
				return err
			}
			// Unlink even when status reports nothing linked: a link whose GitHub
			// authorization was revoked reports as not linked but still blocks
			// linking a different account until it is removed.
			login := ""
			prompt := "Remove any GitHub account link from your Grafana user?"
			if status.Linked && status.Identity != nil {
				login = status.Identity.GitHubLogin
				prompt = fmt.Sprintf("Unlink GitHub account @%s from your Grafana user?", login)
			}
			proceed, err := providers.ConfirmDestructive(cmd.InOrStdin(), cmd.ErrOrStderr(), opts.Force, prompt)
			if err != nil {
				return err
			}
			if !proceed {
				exitCancelled := gcxerrors.ExitCancelled
				return &gcxerrors.DetailedError{
					Summary:  "unlink cancelled",
					Details:  "Confirmation prompt was declined; nothing was unlinked.",
					ExitCode: &exitCancelled,
				}
			}
			if err := c.Unlink(cmd.Context()); err != nil {
				return err
			}
			// Unlinking removes only a link made here. An account connected on
			// Git hosts still reports as linked and has to be disconnected there.
			after, err := c.Status(cmd.Context())
			if err != nil {
				return err
			}
			if after.Linked && after.Identity != nil {
				return &gcxerrors.DetailedError{
					Summary:     fmt.Sprintf("GitHub account @%s is still linked", after.Identity.GitHubLogin),
					Details:     "The account is connected on Git hosts, which this command cannot change.",
					Suggestions: []string{"Disconnect it in Grafana Assistant settings under Git hosts"},
				}
			}
			// changed reports only a link status showed: the server does not say
			// whether it removed a stale one.
			changed := login != ""
			result := cmdio.NewSingleMutation("unlinked", cmdio.MutationTarget{Kind: targetKind, Name: login})
			result.Changed = &changed
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	agent.MarkExperimental(cmd)
	opts.setup(cmd.Flags())
	cmd.Flags().BoolVar(&opts.Force, "force", false, "Unlink without confirmation")
	return cmd
}

// ---- text output ----

type textCodec struct{}

func (textCodec) Format() format.Format { return cmdio.FormatText }

func (textCodec) Decode(io.Reader, any) error {
	return errors.New("github-account text codec does not support decoding")
}

func (textCodec) Encode(w io.Writer, value any) error {
	var line string
	switch v := value.(type) {
	case client.Status:
		switch {
		case v.Linked && v.Identity != nil:
			line = fmt.Sprintf("Linked to GitHub as @%s.", v.Identity.GitHubLogin)
		case !v.Available:
			line = "GitHub account linking is not available on this stack."
		default:
			line = "No GitHub account linked. Link one with: gcx assistant github-account link"
		}
	case cmdio.SingleMutation:
		changed := v.Changed == nil || *v.Changed
		switch {
		case v.Action == "linked" && changed:
			line = fmt.Sprintf("Linked to GitHub as @%s.", v.Target.Name)
		case v.Action == "linked":
			line = fmt.Sprintf("Already linked to GitHub as @%s. To link a different account, run gcx assistant github-account unlink first.", v.Target.Name)
		case v.Action == "unlinked" && changed:
			line = fmt.Sprintf("Unlinked GitHub account @%s.", v.Target.Name)
		case v.Action == "unlinked":
			line = "No GitHub account linked."
		default:
			return fmt.Errorf("github-account text codec: unexpected action %q", v.Action)
		}
	default:
		return fmt.Errorf("github-account text codec: unexpected value %T", value)
	}
	_, err := fmt.Fprintln(w, line)
	return err
}
