package investigations

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/grafana/gcx/internal/assistant/assistanthttp"
	"github.com/grafana/gcx/internal/deeplink"
	"github.com/grafana/gcx/internal/docs"
	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func newClient(cmd *cobra.Command, loader *providers.ConfigLoader) (*Client, error) {
	cfg, err := loader.LoadGrafanaConfig(cmd.Context())
	if err != nil {
		return nil, err
	}
	base, err := assistanthttp.NewClient(cfg)
	if err != nil {
		return nil, err
	}
	return NewClient(base), nil
}

// loadClientAndAPIMode returns a client configured for the detected API mode.
// Used by the auto-dispatching commands (list, get, create).
func loadClientAndAPIMode(cmd *cobra.Command, loader *providers.ConfigLoader) (*Client, APIMode, error) {
	cfg, err := loader.LoadGrafanaConfig(cmd.Context())
	if err != nil {
		return nil, "", err
	}
	base, err := assistanthttp.NewClient(cfg)
	if err != nil {
		return nil, "", err
	}
	mode, err := DetectAPIMode(cmd.Context(), loader, base)
	if err != nil {
		return nil, "", err
	}
	return NewClient(base), mode, nil
}

// Commands returns the investigations command group.
func Commands(loader *providers.ConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "investigations",
		Short: "Manage Grafana Assistant investigations.",
	}

	cmd.AddCommand(
		newListCommand(loader),
		newGetCommand(loader),
		newCreateCommand(loader),
		newCancelCommand(loader),
		// v2-only commands. Each probes capability at run time and returns
		// a friendly error when run against a v1-only stack.
		newPauseCommand(loader),
		newResumeCommand(loader),
		newModeCommand(loader),
		newShareCommand(loader),
		newEvidenceCommand(loader),
		newChatCommand(loader),
		newNarrativeCommand(loader),
		newToolsCommand(loader),
		newCallbacksCommand(loader),
	)
	return cmd
}

// --- list ---

type listOpts struct {
	IO     cmdio.Options
	State  string
	Limit  int
	Offset int

	// v2-only filters. Setting any of these on a v1 stack is rejected.
	Scope         string
	Team          string
	Q             string
	From          string
	To            string
	Sort          string
	Order         string
	View          string
	Label         string
	IncludeLegacy bool

	// Flags actually present on the command line, used to detect v2-only
	// filters set against a v1 stack so we can reject with a clear error.
	setFlags map[string]bool
}

func (o *listOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("table", &ListTableCodec{})
	o.IO.RegisterCustomCodec("wide", &ListTableCodec{Wide: true})
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
	flags.StringVar(&o.State, "state", "", "Filter by investigation state (comma-separated, or \"all\")")
	flags.IntVar(&o.Limit, "limit", 50, "Maximum number of investigations to return")
	flags.IntVar(&o.Offset, "offset", 0, "Number of investigations to skip (for pagination)")
	flags.StringVar(&o.Scope, "scope", "", "Visibility scope: all|mine|teams|system (v2 only)")
	flags.StringVar(&o.Team, "team", "", "Filter to a specific team (v2 only)")
	flags.StringVar(&o.Q, "q", "", "Search text across title, description, chat name (v2 only)")
	flags.StringVar(&o.From, "from", "", "Lower bound on creation time, RFC3339 (v2 only)")
	flags.StringVar(&o.To, "to", "", "Upper bound on creation time, RFC3339 (v2 only)")
	flags.StringVar(&o.Sort, "sort", "", "Sort field: createdAt|updatedAt|title|state (v2 only)")
	flags.StringVar(&o.Order, "order", "", "Sort order: asc|desc (v2 only)")
	flags.StringVar(&o.View, "view", "", "Result detail level: full|lite (v2 only)")
	flags.StringVar(&o.Label, "label", "", "Filter by label, key:value format (v2 only)")
	flags.BoolVar(&o.IncludeLegacy, "include-legacy", true, "Include legacy (pre-v2) investigations (v2 only)")
}

// captureSetFlags records which flags the user actually set, so v2-only flags
// surfaced on a v1 stack can be rejected without flagging defaults.
func (o *listOpts) captureSetFlags(flags *pflag.FlagSet) {
	o.setFlags = map[string]bool{}
	flags.Visit(func(f *pflag.Flag) { o.setFlags[f.Name] = true })
}

// validateForV1 errors out when the user set a v2-only filter on a v1 stack.
func (o *listOpts) validateForV1() error {
	v2Only := []string{"scope", "team", "q", "from", "to", "sort", "order", "view", "label"}
	for _, name := range v2Only {
		if o.setFlags[name] {
			return fmt.Errorf("--%s is only supported on stacks with the v2 investigations API enabled", name)
		}
	}
	return nil
}

// validateForV2 errors out when v2 flag values don't match the allowed enum.
func (o *listOpts) validateForV2() error {
	validScopes := []string{"all", "mine", "teams", "system"}
	validViews := []string{"full", "lite"}
	validOrders := []string{"asc", "desc"}
	validSorts := []string{"createdAt", "updatedAt", "title", "state"}
	if o.Scope != "" && !slices.Contains(validScopes, o.Scope) {
		return fmt.Errorf("invalid --scope %q: must be one of %s", o.Scope, strings.Join(validScopes, ", "))
	}
	if o.View != "" && !slices.Contains(validViews, o.View) {
		return fmt.Errorf("invalid --view %q: must be one of %s", o.View, strings.Join(validViews, ", "))
	}
	if o.Order != "" && !slices.Contains(validOrders, o.Order) {
		return fmt.Errorf("invalid --order %q: must be one of %s", o.Order, strings.Join(validOrders, ", "))
	}
	if o.Sort != "" && !slices.Contains(validSorts, o.Sort) {
		return fmt.Errorf("invalid --sort %q: must be one of %s", o.Sort, strings.Join(validSorts, ", "))
	}
	return nil
}

func newListCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &listOpts{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List investigations.",
		Long:  "List investigations. Auto-detects whether the stack supports the v2 investigations API and uses the richer endpoint when available.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			opts.captureSetFlags(cmd.Flags())
			client, mode, err := loadClientAndAPIMode(cmd, loader)
			if err != nil {
				return err
			}
			if !mode.SupportsV2() {
				if err := opts.validateForV1(); err != nil {
					return err
				}
				summaries, err := client.List(cmd.Context(), ListOptions{
					State:  opts.State,
					Limit:  opts.Limit,
					Offset: opts.Offset,
				})
				if err != nil {
					return err
				}
				return opts.IO.Encode(cmd.OutOrStdout(), summaries)
			}
			if err := opts.validateForV2(); err != nil {
				return err
			}
			list, err := client.ListLodestone(cmd.Context(), ListLodestoneOptions{
				State:         opts.State,
				Q:             opts.Q,
				Scope:         opts.Scope,
				TeamName:      opts.Team,
				From:          opts.From,
				To:            opts.To,
				Sort:          opts.Sort,
				Order:         opts.Order,
				View:          opts.View,
				Label:         opts.Label,
				Limit:         opts.Limit,
				Offset:        opts.Offset,
				IncludeLegacy: opts.IncludeLegacy,
			})
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), list)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// --- get ---

type getOpts struct {
	IO   cmdio.Options
	Open bool
}

func (o *getOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
	flags.BoolVar(&o.Open, "open", false, "Open the investigation in the default browser")
}

func newGetCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &getOpts{}
	cmd := &cobra.Command{
		Use:   "get <id>",
		Short: "Get investigation detail.",
		Long:  "Get investigation detail. On v2-enabled stacks, returns the full session state when the ID is a v2 investigation, and falls back to legacy detail otherwise. v2 output includes both identifiers: investigationId, and the backing chatId that the chat, narrative, and tools subcommands key on.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			if opts.Open {
				cfg, err := loader.LoadGrafanaConfig(cmd.Context())
				if err != nil {
					return err
				}
				url := deeplink.Resolve(cfg.GrafanaURL, deeplink.InvestigationGVK(), args[0])
				if url == "" {
					return fmt.Errorf("no deep link URL available for investigation %s", args[0])
				}
				cmdio.Info(cmd.ErrOrStderr(), "Opening %s", url)
				return deeplink.Open(url)
			}
			client, mode, err := loadClientAndAPIMode(cmd, loader)
			if err != nil {
				return err
			}
			if mode.SupportsV2() {
				state, ok, err := getV2State(cmd, client, args[0])
				if err != nil {
					return err
				}
				if ok {
					return opts.IO.Encode(cmd.OutOrStdout(), state)
				}
				// Not a v2 investigation; fall through to legacy detail.
			}
			inv, err := client.Get(cmd.Context(), args[0])
			if err != nil {
				var statusErr *gcxerrors.HTTPStatusError
				if mode.SupportsV2() && errors.As(err, &statusErr) &&
					(statusErr.Status == http.StatusNotFound || statusErr.Status == http.StatusInternalServerError) {
					// Neither a v2 nor a legacy investigation. The legacy
					// endpoint answers an unknown ID with a bare 500, so say
					// what was probably passed.
					return gcxerrors.DetailedError{
						Summary: gcxerrors.SummaryResourceNotFound,
						Details: fmt.Sprintf("No investigation %q: %s.", args[0], idKindsHint),
						Parent:  err,
						Suggestions: []string{
							"List investigations and use the `id` field: gcx assistant investigations list -o json",
						},
					}
				}
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), inv)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// getV2State resolves id and fetches the full v2 session state. Returns
// ok=false when the id does not resolve to a v2 investigation (resolve 404),
// signalling the caller to fall back to legacy detail.
func getV2State(cmd *cobra.Command, client *Client, id string) (LodestoneState, bool, error) {
	resp, status, err := client.ResolveByID(cmd.Context(), id)
	if err != nil {
		return nil, false, err
	}
	if status != http.StatusOK {
		return nil, false, nil
	}
	state, err := client.GetState(cmd.Context(), resp.InvestigationID)
	if err != nil {
		return nil, false, err
	}
	// The snapshot carries investigationId but not the backing chatId, which
	// the chat/narrative/tools subcommands key on — surface the resolved one.
	// Only set when absent so a future server-provided chatId wins over the
	// injection. A 200 with an empty envelope decodes to a nil map — allocate
	// so the injection can't panic.
	if state == nil {
		state = LodestoneState{}
	}
	if _, ok := state["chatId"]; !ok {
		state["chatId"] = resp.ChatID
	}
	return state, true, nil
}

// --- create ---

type createOpts struct {
	IO          cmdio.Options
	Title       string
	Instruction string
	Description string
	Teams       []string
	ProfileID   string

	// Per-request completion callback (v2 only).
	Callback               endpointFlags
	CallbackNotify         string
	CallbackIncludeSummary bool

	setFlags map[string]bool
}

func (o *createOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
	flags.StringVar(&o.Title, "title", "", "Investigation title")
	flags.StringVar(&o.Instruction, "instruction", "", "Investigation instruction (required on v2-enabled stacks)")
	flags.StringVar(&o.Description, "description", "", "Investigation description (legacy alias of --instruction)")
	flags.StringSliceVar(&o.Teams, "team", nil, "Team name to scope the investigation to (repeatable, v2 only)")
	flags.StringVar(&o.ProfileID, "profile-id", "", "Runner profile ID (v2 only)")
	// Callbacks are public preview, but create is stable: mark each flag so
	// it stays outside the v1.x compatibility promise.
	const experimental = "[experimental] "
	o.Callback = newEndpointFlags("callback-", false)
	for _, in := range o.Callback.inputs() {
		in.usagePrefix = experimental
	}
	o.Callback.URL.bind(flags, "HTTPS endpoint that receives this investigation's result when a run finishes (write-only, public preview, v2 only). "+
		"If the URL embeds a credential, use --callback-url-file or --callback-url-env instead")
	o.Callback.Secret.bind(flags, "")
	o.Callback.Token.bind(flags, "")
	flags.StringVar(&o.CallbackNotify, "callback-notify", "", experimental+"When to send to the callback: firstCompletion (server default) or everyFinish")
	flags.BoolVar(&o.CallbackIncludeSummary, "callback-include-summary", true, experimental+"Include the model-written report (status, summary and scope labels) in completed callback deliveries")
}

// callbackFlagNames are every per-request callback flag, for v1 rejection and
// for requiring a URL when another callback flag is set.
func (o *createOpts) callbackFlagNames() []string {
	names := []string{"callback-notify", "callback-include-summary"}
	for _, in := range o.Callback.inputs() {
		names = append(names, in.flagNames()...)
	}
	return names
}

func (o *createOpts) captureSetFlags(flags *pflag.FlagSet) {
	o.setFlags = map[string]bool{}
	flags.Visit(func(f *pflag.Flag) { o.setFlags[f.Name] = true })
}

// Validate runs checks shared by both v1 and v2 paths. Call before the
// capability-conditional validateForV1 / validateForV2 helpers.
func (o *createOpts) Validate(flags *pflag.FlagSet) error {
	if o.setFlags["instruction"] && o.setFlags["description"] {
		return errors.New("--instruction and --description are mutually exclusive")
	}
	if err := o.Callback.validate(flags); err != nil {
		return err
	}
	if !o.Callback.URL.set(flags) {
		for _, name := range o.callbackFlagNames() {
			if o.setFlags[name] {
				return fmt.Errorf("--%s needs a callback URL: pass --callback-url, --callback-url-file or --callback-url-env", name)
			}
		}
	}
	if o.setFlags["callback-notify"] {
		notify, err := normalizeNotify("callback-notify", o.CallbackNotify)
		if err != nil {
			return err
		}
		o.CallbackNotify = notify
	}
	return nil
}

// requestCallback reads the per-request callback. Call it only when a
// callback URL flag is set and after the v2 checks, so nothing is read on v1.
func (o *createOpts) requestCallback(flags *pflag.FlagSet, stdin io.Reader) (*RequestCallback, error) {
	endpoint, err := o.Callback.resolve(flags, stdin)
	if err != nil {
		return nil, err
	}
	if endpoint.URL == nil {
		return nil, errors.New("a callback URL is required")
	}
	cb := &RequestCallback{URL: *endpoint.URL, Notify: o.CallbackNotify}
	if endpoint.Secret != nil {
		cb.SigningSecret = *endpoint.Secret
	}
	if endpoint.Token != nil {
		cb.Authorization = *endpoint.Token
	}
	if o.setFlags["callback-include-summary"] {
		cb.IncludeSummary = &o.CallbackIncludeSummary
	}
	return cb, nil
}

func (o *createOpts) validateForV1() error {
	for _, name := range append([]string{"team", "profile-id"}, o.callbackFlagNames()...) {
		if o.setFlags[name] {
			return fmt.Errorf("--%s is only supported on stacks with the v2 investigations API enabled", name)
		}
	}
	if o.Title == "" {
		return errors.New("--title is required")
	}
	return nil
}

func (o *createOpts) validateForV2() error {
	if o.Instruction == "" && o.Description == "" {
		return errors.New("--instruction is required")
	}
	return nil
}

// investigationBillingNote ends the Long of every command that starts
// investigation work, so --help readers see the cost before invoking it.
const investigationBillingNote = "Note: investigations run Grafana Assistant agents and consume Assistant tokens; see " + docs.AssistantPricing + " for billing."

func newCreateCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &createOpts{}
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a new investigation.",
		Long: `Create a Grafana Assistant investigation. v2-enabled stacks require
--instruction and legacy stacks require --title, so pass both to cover either.

Use it when the user requests a Grafana Assistant investigation or continues an
authorized Assistant workflow; handle an ordinary request to investigate or
root-cause with direct gcx signal queries.

On v2 stacks, --callback-url (public preview) attaches a completion callback that
receives only this investigation's result. Assistant accepts it only when you can
read the investigation you create. The signing secret and bearer token come only
from a file, standard input or an environment variable. For stack-wide callbacks,
use gcx assistant investigations callbacks.

` + investigationBillingNote,
		Example: `  # Create an investigation on any stack
  gcx assistant investigations create --title="API latency" --instruction="Debug API latency spike"

  # v2 stacks only: --title is optional
  gcx assistant investigations create --instruction="Debug API latency spike"

  # v2 stacks only: scope the investigation to a team
  gcx assistant investigations create --instruction="Debug API latency spike" --team=sre

  # v2 stacks only: send the result to an endpoint when it finishes, signed with a secret from a file
  gcx assistant investigations create --instruction="Debug API latency spike" \
    --callback-url=https://hooks.example.com/assistant --callback-signing-secret-file=./secret.txt`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			opts.captureSetFlags(cmd.Flags())
			if err := opts.Validate(cmd.Flags()); err != nil {
				return err
			}
			client, mode, err := loadClientAndAPIMode(cmd, loader)
			if err != nil {
				return err
			}
			if !mode.SupportsV2() {
				if err := opts.validateForV1(); err != nil {
					return err
				}
				description := opts.Description
				if description == "" {
					description = opts.Instruction
				}
				resp, err := client.Create(cmd.Context(), CreateRequest{
					Title:       opts.Title,
					Description: description,
				})
				if err != nil {
					return err
				}
				return opts.IO.Encode(cmd.OutOrStdout(), resp)
			}
			if err := opts.validateForV2(); err != nil {
				return err
			}
			instruction := opts.Instruction
			if instruction == "" {
				instruction = opts.Description
			}
			var callback *RequestCallback
			if opts.Callback.URL.set(cmd.Flags()) {
				if err := client.CheckCallbacksSupported(cmd.Context()); err != nil {
					return callbacksUnavailable(err)
				}
				if callback, err = opts.requestCallback(cmd.Flags(), cmd.InOrStdin()); err != nil {
					return err
				}
			}
			resp, err := client.CreateLodestone(cmd.Context(), CreateLodestoneRequest{
				Instruction:    instruction,
				Title:          opts.Title,
				TeamNames:      opts.Teams,
				AgentProfileID: opts.ProfileID,
				Callback:       callback,
			})
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), resp)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// --- cancel ---

type cancelOpts struct {
	IO cmdio.Options
}

func (o *cancelOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
}

func newCancelCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &cancelOpts{}
	cmd := &cobra.Command{
		Use:   "cancel <id>",
		Short: "Cancel a running investigation.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			resp, err := client.Cancel(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), resp)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// --- table codecs ---

// ListTableCodec renders []InvestigationSummary (v1) or *LodestoneList (v2)
// as a table with the same columns for both API versions.
type ListTableCodec struct {
	Wide bool
}

func (c *ListTableCodec) Format() format.Format {
	if c.Wide {
		return "wide"
	}
	return "table"
}

func (c *ListTableCodec) Encode(w io.Writer, v any) error {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	if c.Wide {
		fmt.Fprintln(tw, "ID\tTITLE\tSTATUS\tCREATED BY\tCREATED\tUPDATED")
	} else {
		fmt.Fprintln(tw, "ID\tTITLE\tSTATUS\tUPDATED")
	}

	switch list := v.(type) {
	case []InvestigationSummary:
		for _, s := range list {
			createdBy := "-"
			if s.Source != nil && s.Source.UserID != "" {
				createdBy = s.Source.UserID
			}
			c.writeRow(tw, s.ID, s.Title, s.State, createdBy, s.CreatedAt, s.UpdatedAt)
		}
	case *LodestoneList:
		for _, s := range list.Investigations {
			createdBy := s.OwnerUserID
			if s.Source != nil && s.Source.UserID != "" {
				createdBy = s.Source.UserID
			}
			if createdBy == "" {
				createdBy = "-"
			}
			c.writeRow(tw, s.ID, s.Title, s.State, createdBy, s.CreatedAt, s.UpdatedAt)
		}
	default:
		return errors.New("invalid data type for table codec: expected []InvestigationSummary or *LodestoneList")
	}
	return tw.Flush()
}

func (c *ListTableCodec) writeRow(w io.Writer, id, title, state, createdBy string, createdAt, updatedAt time.Time) {
	title = truncate(title, 40)
	updated := assistanthttp.FormatTime(updatedAt)
	if c.Wide {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n",
			id, title, state, createdBy, assistanthttp.FormatTime(createdAt), updated)
	} else {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", id, title, state, updated)
	}
}

func (c *ListTableCodec) Decode(_ io.Reader, _ any) error {
	return errors.New("table format does not support decoding")
}

func truncate(s string, maxLen int) string {
	if s == "" {
		return "-"
	}
	r := []rune(s)
	if len(r) > maxLen {
		return string(r[:maxLen-3]) + "..."
	}
	return s
}
