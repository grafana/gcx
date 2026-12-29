// Package assistant provides the assistant command group for interacting with Grafana Assistant.
package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/assistant"
	"github.com/grafana/gcx/internal/assistant/investigations"
	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/docs"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/httputils"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	changereviewcmd "github.com/grafana/gcx/internal/providers/assistant/changereview"
	githubaccountcmd "github.com/grafana/gcx/internal/providers/assistant/githubaccount"
	mcpserverscmd "github.com/grafana/gcx/internal/providers/assistant/mcpservers"
	watcherscmd "github.com/grafana/gcx/internal/providers/assistant/watchers"
	"github.com/spf13/cobra"
	"k8s.io/client-go/rest"
)

func requireGrafanaCloud(ctx *config.Context) error {
	if ctx.Grafana == nil || ctx.Grafana.Server == "" {
		return nil
	}
	if !ctx.IsCloud() {
		return gcxerrors.DetailedError{
			Summary: "Unsupported command",
			Details: "Due to technical limitations of how gcx interacts with Grafana Assistant, " +
				"`gcx assistant` commands do not currently work with self-hosted Grafana instances.",
		}
	}
	return nil
}

// Command returns the assistant command group.
func Command() *cobra.Command {
	// A single ConfigLoader is shared across every subcommand (prompt,
	// conversation, investigations, mcp-servers). --config is bound
	// on the group's persistent flags; --context is the root command's global
	// flag, threaded into context.Context and read back via
	// config.ContextNameFromCtx — so no per-subcommand flag-copying is needed.
	loader := &providers.ConfigLoader{}

	cmd := &cobra.Command{
		Use:   "assistant",
		Short: "Interact with Grafana Assistant",
		Long: `Send prompts to Grafana Assistant and stream the responses.

Requires Grafana Cloud. Conversational commands use OAuth authentication
(gcx login with browser flow). Management reads use the selected context
identity and its permissions.

Note: Grafana Assistant is billed based on tokens consumed, including requests
made through gcx. See ` + docs.AssistantPricing + `.`,
	}
	// We need a "before each run" hook to block assistant commands on self-hosted
	// instances. Defining one here replaces the root command's hook (cobra doesn't
	// stack them), so we call the root's hook manually first. The root != cmd
	// guard avoids self-recursion when there's no parent (in tests). Running the
	// root hook first also threads --context into c.Context() before the loader
	// resolves it.
	cmd.PersistentPreRunE = func(c *cobra.Command, args []string) error {
		if root := c.Root(); root != cmd {
			if root.PersistentPreRunE != nil {
				if err := root.PersistentPreRunE(c, args); err != nil {
					return err
				}
			} else if root.PersistentPreRun != nil {
				root.PersistentPreRun(c, args)
			}
		}
		cfg, err := loader.LoadConfigTolerant(c.Context())
		if err != nil {
			return err
		}
		if curCtx := cfg.Contexts[cfg.CurrentContext]; curCtx != nil {
			return requireGrafanaCloud(curCtx)
		}
		return nil
	}

	loader.BindFlags(cmd.PersistentFlags())
	cmd.AddCommand(promptCommand(loader))
	cmd.AddCommand(conversationCommand(loader))
	cmd.AddCommand(usageCommand(loader))
	cmd.AddCommand(investigations.Commands(loader))
	cmd.AddCommand(mcpserverscmd.Commands(loader))
	cmd.AddCommand(watcherscmd.Commands(loader))
	cmd.AddCommand(changereviewcmd.Commands(loader))
	cmd.AddCommand(githubaccountcmd.Commands(loader))
	return cmd
}

// promptOpts holds options for the prompt subcommand.
type promptOpts struct {
	timeout   int
	contextID string
	cont      bool // --continue
	jsonOut   bool
	noStream  bool
	agentID   string
}

// setup binds the shared streaming flags, including --agent-id for selecting
// which A2A agent to target.
func (o *promptOpts) setup(cmd *cobra.Command) {
	cmd.Flags().IntVar(&o.timeout, "timeout", 300, "Total seconds for discovery, submission and response")
	cmd.Flags().StringVar(&o.contextID, "context-id", "", "Context ID for conversation threading")
	cmd.Flags().BoolVar(&o.cont, "continue", false, "Continue the previous chat session")
	cmd.Flags().BoolVar(&o.jsonOut, "json", false, "Output as JSON (streams NDJSON events by default)")
	cmd.Flags().BoolVar(&o.noStream, "no-stream", false, "With --json, emit a single JSON object instead of streaming events")
	cmd.Flags().StringVar(&o.agentID, "agent-id", assistant.DefaultAgentID, "Agent ID to target")
}

func (o *promptOpts) Validate() error {
	if o.contextID != "" && o.cont {
		return errors.New("cannot use both --context-id and --continue flags")
	}
	if o.timeout <= 0 {
		return errors.New("--timeout must be positive")
	}
	return nil
}

// promptResult represents the result for JSON output.
type promptResult struct {
	TaskID    string `json:"taskId,omitempty"`
	ContextID string `json:"contextId,omitempty"`
	Status    string `json:"status"`
	Response  string `json:"response,omitempty"`
	Timeout   int    `json:"timeout,omitempty"`
	Error     string `json:"error,omitempty"`
}

func promptCommand(configOpts *providers.ConfigLoader) *cobra.Command {
	opts := &promptOpts{}

	cmd := &cobra.Command{
		Use:   "prompt <message>",
		Short: "Send a single message to Grafana Assistant",
		Long: `Send a single message to Grafana Assistant and stream the response.

Use --continue to resume the last conversation with the same agent.
An explicit --agent-id overrides the saved agent.
Use --context-id to select a conversation. If it cannot be resumed here, open it in Grafana.
Supported chats stream tool progress and show reply text once it settles.
In scripts, check for completed before using the answer. An input-required
reply exits nonzero. Read the question and answer with --continue.
A timeout stops waiting and work may continue. If a stop is unconfirmed
or a stream ends early, check the conversation in Grafana before retrying.
Review tool actions interactively. Machine output modes decline them.
If the full action cannot be displayed, review it in Grafana.

Use it when the user requests Grafana Assistant or continues an authorized
Assistant workflow. Discovery, queries, and resource operations have direct gcx
commands that return data without starting Assistant work; run
'gcx help-tree --depth 1' to find them.

Note: each prompt consumes billable Grafana Assistant tokens, including requests
made through gcx. See ` + docs.AssistantPricing + `.`,
		Args: cobra.ExactArgs(1),
		Example: `  # Delegate a question to Grafana Assistant
  gcx assistant prompt "Why is checkout-latency firing?"

  # Emit the response as a JSON event stream for agents and scripts
  gcx assistant prompt "Why is checkout-latency spiking?" --json

  # Continue the previous conversation
  gcx assistant prompt "Follow up" --continue`,
		Annotations: map[string]string{
			agent.AnnotationTokenCost: "large",
			agent.AnnotationLLMHint:   "Delegates a question to Grafana Assistant and consumes billable Assistant tokens (" + docs.AssistantPricing + "). Use when the user requests Grafana Assistant or continues an authorized Assistant workflow; skip it when the user or project rules Assistant out. Discovery, queries, and resource operations have direct commands (gcx metrics list-names, gcx metrics query, gcx alert instances list; see gcx help-tree --depth 1). Example: \"Why is checkout-latency spiking?\" --json",
		},
		RunE: promptRunE(opts, configOpts),
	}

	opts.setup(cmd)
	return cmd
}

// promptRunE returns the RunE used by the prompt subcommand.
func promptRunE(opts *promptOpts, configOpts *providers.ConfigLoader) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		if err := opts.Validate(); err != nil {
			return err
		}
		return runPrompt(cmd, args[0], *opts, configOpts)
	}
}

func runPrompt(cmd *cobra.Command, message string, opts promptOpts, configOpts *providers.ConfigLoader) error {
	ctx := cmd.Context()
	errW := cmd.ErrOrStderr()

	if opts.cont {
		state, err := assistant.LoadState()
		if err != nil {
			return err
		}
		if state.LastContextID == "" {
			return errors.New("no previous chat session found")
		}
		opts.contextID = state.LastContextID
		if state.LastAgentID != "" && !cmd.Flags().Changed("agent-id") {
			opts.agentID = state.LastAgentID
		}
	}

	// The emitter owns every stdout/stderr rendering decision for the four
	// consumer modes (human, agent JSONL, --json NDJSON, --json --no-stream).
	// See stream_emitter.go.
	//
	// Errors before the stream starts are returned bare: stdout is still
	// untouched, so the top-level reporter renders the single, properly
	// classified error (JSON document on stdout for machine consumers, prose
	// on stderr for humans). The command no longer pre-emits its own JSON
	// error here — doing so produced two error documents on stdout for
	// machine consumers.
	em := newStreamEmitter(cmd.OutOrStdout(), errW, &opts)

	// The emitter cancels this context on the first stdout write failure
	// (broken pipe): the SSE stream loop stops instead of draining events
	// nobody can read, and em.finish returns the write error.
	ctx, cancelStream := context.WithCancelCause(ctx)
	defer cancelStream(nil)
	em.cancel = func() { cancelStream(io.ErrClosedPipe) }

	clientOpts, err := ResolveClientOptions(ctx, configOpts, opts.timeout, opts.agentID)
	if err != nil {
		return err
	}
	c := assistant.New(clientOpts)

	// Human mode gets prose progress logging on stderr; the machine modes
	// keep stderr for typed diagnostics emitted by the emitter itself.
	if em.mode == modeHuman {
		c.SetLogger(&sseLogger{w: errW})
	}

	streamOpts := assistant.StreamOptions{
		Timeout:   opts.timeout,
		ContextID: opts.contextID,
		OnEvent:   em.onEvent(),
	}

	result, err := c.Prompt(ctx, message, streamOpts, em.approvalHandler(cmd.InOrStdin()), em.notice)
	if errors.Is(err, context.DeadlineExceeded) {
		return em.finish(assistant.StreamResult{TimedOut: true, ContextID: opts.contextID}, opts.timeout)
	}
	if engineErr, ok := errors.AsType[*assistant.UnsupportedEngineError](err); ok {
		return gcxerrors.DetailedError{
			Summary:     "Unsupported conversation",
			Details:     fmt.Sprintf("Conversation %s uses the %q engine and cannot be continued with this agent or connection.", engineErr.ContextID, engineErr.Engine),
			Suggestions: []string{"Continue in Grafana or start a new conversation without --continue or --context-id."},
		}
	}
	if err != nil {
		return err
	}

	return em.finish(result, opts.timeout)
}

// ResolveClientOptions loads the gcx config and returns assistant
// ClientOptions for assistant prompt, including an HTTP client whose Timeout
// matches streamTimeoutSeconds (see --timeout and SSE body reads).
func ResolveClientOptions(ctx context.Context, configOpts *providers.ConfigLoader, streamTimeoutSeconds int, agentID string) (assistant.ClientOptions, error) {
	// Select the effective auth method before full context validation so an
	// explicitly selected Basic or mTLS mode fails as unsupported without a
	// namespace-discovery request. Supported bearer modes are validated below.
	cfg, err := configOpts.LoadConfigTolerant(ctx)
	if err != nil {
		return assistant.ClientOptions{}, err
	}

	curCtx := cfg.Contexts[cfg.CurrentContext]
	if curCtx == nil {
		return assistant.ClientOptions{}, fmt.Errorf("no context %q found in config; run 'gcx config use-context'", cfg.CurrentContext)
	}

	grafana := curCtx.Grafana
	if grafana == nil {
		return assistant.ClientOptions{}, fmt.Errorf("no grafana config in context %q", cfg.CurrentContext)
	}
	authMethod, err := curCtx.EffectiveGrafanaAuthMethod()
	if err != nil {
		return assistant.ClientOptions{}, err
	}

	switch authMethod {
	case "oauth":
		// OAuth path: direct API via ProxyEndpoint. Reuse the canonical REST
		// refresh lifecycle so A2A requests get the same cross-process lock,
		// owning-layer reload, keychain handling, and fail-closed persistence as
		// every other OAuth consumer.
		if err := curCtx.Validate(ctx); err != nil {
			return assistant.ClientOptions{}, err
		}
		restCfg, err := curCtx.ToRESTConfig(ctx)
		if err != nil {
			return assistant.ClientOptions{}, err
		}
		restCfg.WireTokenPersistence(ctx, configOpts.ConfigSource(ctx), cfg.CurrentContext, curCtx.Stack, cfg.Sources)
		httpClient, err := newAssistantStreamingHTTPClientForRESTConfig(&restCfg.Config, streamTimeoutSeconds)
		if err != nil {
			return assistant.ClientOptions{}, fmt.Errorf("create assistant HTTP client: %w", err)
		}
		return assistant.ClientOptions{
			GrafanaURL:     grafana.Server,
			Token:          grafana.OAuthToken,
			APIEndpoint:    grafana.ProxyEndpoint,
			AgentID:        agentID,
			TokenRefresher: restCfg.FreshOAuthToken,
			HTTPClient:     httpClient,
		}, nil

	case "token", "exec":
		// Plugin proxy through Grafana. A static SA token is passed as is; for
		// exec the HTTP client's transport mints and attaches the bearer token,
		// so no static token is passed.
		if err := curCtx.Validate(ctx); err != nil {
			return assistant.ClientOptions{}, err
		}
		restCfg, err := curCtx.ToRESTConfig(ctx)
		if err != nil {
			return assistant.ClientOptions{}, err
		}
		httpClient, err := newAssistantStreamingHTTPClientForRESTConfig(&restCfg.Config, streamTimeoutSeconds)
		if err != nil {
			return assistant.ClientOptions{}, fmt.Errorf("create assistant HTTP client: %w", err)
		}
		token := ""
		if authMethod == "token" {
			token = grafana.APIToken
		}
		return assistant.ClientOptions{
			GrafanaURL: grafana.Server,
			Token:      token,
			AgentID:    agentID,
			HTTPClient: httpClient,
		}, nil

	case "basic", "mtls":
		return assistant.ClientOptions{}, fmt.Errorf(
			"gcx assistant requires OAuth or token bearer authentication; selected auth-method %q is not supported",
			authMethod,
		)
	default:
		return assistant.ClientOptions{}, errors.New("no authentication configured; run 'gcx login' or set grafana.token in config")
	}
}

// newAssistantStreamingHTTPClient returns an HTTP client suitable for assistant
// A2A streaming: Timeout spans the full response body read and must align with
// internal/assistant StreamOptions.Timeout (see --timeout on assistant prompt).
func newAssistantStreamingHTTPClient(ctx context.Context, streamTimeoutSeconds int) *http.Client {
	if streamTimeoutSeconds <= 0 {
		streamTimeoutSeconds = 300
	}
	d := time.Duration(streamTimeoutSeconds) * time.Second
	return httputils.NewClient(ctx, httputils.ClientOpts{Timeout: d})
}

// newAssistantStreamingHTTPClientForRESTConfig materializes the configured
// REST transport so OAuth refreshes and A2A requests share its TLS settings.
// Materializing WrapTransport also gives RefreshTransport the TLS-aware base
// transport it needs for the refresh endpoint instead of http.DefaultTransport.
func newAssistantStreamingHTTPClientForRESTConfig(cfg *rest.Config, streamTimeoutSeconds int) (*http.Client, error) {
	client, err := rest.HTTPClientFor(cfg)
	if err != nil {
		return nil, err
	}
	if streamTimeoutSeconds <= 0 {
		streamTimeoutSeconds = 300
	}
	client.Timeout = time.Duration(streamTimeoutSeconds) * time.Second
	return client, nil
}

// Output helpers

// jsonLine writes data as one NDJSON line. Both the marshal and the write
// error are returned: a stream line that never reached stdout must surface as
// the command error instead of being swallowed (a swallowed terminal write
// would let a failed gcx.stream_end still exit 0 or claim EmittedError).
func jsonLine(w io.Writer, data any) error {
	output, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("encoding JSON line: %w", err)
	}
	_, err = fmt.Fprintln(w, string(output))
	return err
}

// jsonPretty writes data as one indented JSON document, returning marshal and
// write errors for the same reason as jsonLine.
func jsonPretty(w io.Writer, data any) error {
	output, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding JSON document: %w", err)
	}
	_, err = fmt.Fprintln(w, string(output))
	return err
}

// sseLogger implements assistant.Logger using stderr.
type sseLogger struct {
	w io.Writer
}

func (l *sseLogger) Info(msg string)    { cmdio.Info(l.w, "%s", msg) }
func (l *sseLogger) Debug(msg string)   {} // Silent by default; enable with -v flags
func (l *sseLogger) Warning(msg string) { cmdio.Warning(l.w, "%s", msg) }
