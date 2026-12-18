package investigations

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/assistant/assistanthttp"
	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/style"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// callbackKind names a stack-wide callback in mutation results.
const callbackKind = "InvestigationCallback"

//nolint:gochecknoglobals // constant-like lookup tables for flag validation
var (
	callbackSources = []string{CallbackSourceAlert, CallbackSourceIncident, CallbackSourceWatcher, CallbackSourceAgent, CallbackSourceAPI}
	callbackNotify  = []string{CallbackNotifyFirstCompletion, CallbackNotifyEveryFinish}
)

const callbackPermissionNote = `Listing and reading callbacks needs grafana-assistant-app.settings.investigations:read.
Every other callback command needs grafana-assistant-app.settings.investigations:write
and grafana-assistant-app.investigations.all:read.`

func newCallbacksCommand(loader *providers.ConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "callbacks",
		Short: "Manage stack-wide investigation completion callbacks.",
		Long: `Manage the stack-wide callbacks that receive an investigation's result when it
finishes. Assistant POSTs a versioned JSON body to each callback's HTTPS
endpoint, signed when the callback has a signing secret. A callback chooses
investigations by what started them: alerts, incidents, watchers, team Grots
(agent) or other service accounts calling the API (api). Investigations people
start themselves, including with gcx under a user login or with their private
Grot, are never sent; attach a per-request callback to those instead.

Source label rules narrow a callback further. An investigation's sources are
what started it and any alert groups that joined it later; a callback checks
them one source at a time, and one source must have every rule label. Labels
from different sources are never combined. Each source's labels are copied
when it starts or joins, so editing the investigation's labels doesn't change
matching. Investigations started through the API or by a team Grot keep the
labels they were created with. Older investigations have no copy and match on
the investigation's own labels.

Callback URLs, signing secrets and bearer tokens are write-only: the server
returns only the URL's scheme and host and whether each credential is saved.
Supply credentials with --*-file (- for standard input) or --*-env so they stay
out of shell history. To attach a callback to one investigation instead, use
gcx assistant investigations create --callback-url.

` + callbackPermissionNote,
		Example: `  # List stack-wide callbacks
  gcx assistant investigations callbacks list

  # Send alert and incident investigations to an endpoint, signed with a secret from a file
  gcx assistant investigations callbacks create --name "Pager bridge" \
    --source alert,incident --url https://hooks.example.com/assistant \
    --signing-secret-file ./secret.txt

  # Send a test delivery to a saved callback
  gcx assistant investigations callbacks test "Pager bridge"`,
	}
	cmd.AddCommand(
		newCallbacksListCommand(loader),
		newCallbacksGetCommand(loader),
		newCallbacksCreateCommand(loader),
		newCallbacksUpdateCommand(loader),
		newCallbacksDeleteCommand(loader),
		newCallbacksSetEnabledCommand(loader, true),
		newCallbacksSetEnabledCommand(loader, false),
		newCallbacksTestCommand(loader),
		newCallbacksPreviewCommand(loader),
	)
	agent.MarkExperimental(cmd)
	return cmd
}

// --- shared helpers ---

// callbacksUnavailable explains a 404 or 503 from a route that has no
// callback ID: the stack's Assistant doesn't serve callbacks, or has them
// turned off.
func callbacksUnavailable(err error) error {
	statusErr, ok := errors.AsType[*gcxerrors.HTTPStatusError](err)
	if !ok || (statusErr.Status != http.StatusNotFound && statusErr.Status != http.StatusServiceUnavailable) {
		return err
	}
	return gcxerrors.DetailedError{
		Summary: "Investigation completion callbacks are not available",
		Details: "This stack's Grafana Assistant does not serve completion callbacks. They are in public preview and are turned on per stack.",
		Suggestions: []string{
			"Ask your Grafana administrator or Grafana Cloud contact whether investigation completion callbacks can be turned on for this stack",
		},
		Parent: err,
	}
}

func callbackNotFoundError(ref string) error {
	return gcxerrors.DetailedError{
		Summary:     gcxerrors.SummaryResourceNotFound,
		Details:     fmt.Sprintf("No investigation callback has ID or name %q.", ref),
		Suggestions: []string{"List callbacks: gcx assistant investigations callbacks list"},
	}
}

// resolveCallback finds the callback whose ID, or else exact name, is ref.
// The settings API has no single-callback read, so this lists them all; a
// stack has at most a few.
func resolveCallback(cmd *cobra.Command, client *Client, ref string) (InvestigationCallback, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return InvestigationCallback{}, gcxerrors.NewCommandUsageError(cmd, "CALLBACK must be a nonempty callback ID or name", nil)
	}
	list, err := client.ListCallbacks(cmd.Context())
	if err != nil {
		return InvestigationCallback{}, callbacksUnavailable(err)
	}
	for _, cb := range list.Callbacks {
		if cb.ID == ref {
			return cb, nil
		}
	}
	var named []InvestigationCallback
	for _, cb := range list.Callbacks {
		if cb.Name == ref {
			named = append(named, cb)
		}
	}
	switch len(named) {
	case 0:
		return InvestigationCallback{}, callbackNotFoundError(ref)
	case 1:
		return named[0], nil
	}
	ids := make([]string, 0, len(named))
	for _, cb := range named {
		ids = append(ids, cb.ID)
	}
	return InvestigationCallback{}, gcxerrors.DetailedError{
		Summary:     "Ambiguous callback name",
		Details:     fmt.Sprintf("%d callbacks are named %q: %s.", len(named), ref, strings.Join(ids, ", ")),
		Suggestions: []string{"Pass the callback ID instead of its name"},
	}
}

// normalizeSources lowercases, deduplicates and checks --source values.
func normalizeSources(flag string, values []string) ([]string, error) {
	out := make([]string, 0, len(values))
	for _, raw := range values {
		source := strings.ToLower(strings.TrimSpace(raw))
		if source == "" {
			continue
		}
		if !slices.Contains(callbackSources, source) {
			return nil, fmt.Errorf("invalid --%s %q: must be one of %s", flag, raw, strings.Join(callbackSources, ", "))
		}
		if !slices.Contains(out, source) {
			out = append(out, source)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("--%s needs at least one of %s", flag, strings.Join(callbackSources, ", "))
	}
	return out, nil
}

// normalizeNotify maps a --notify value to the API's spelling.
func normalizeNotify(flag, raw string) (string, error) {
	for _, mode := range callbackNotify {
		if strings.EqualFold(strings.TrimSpace(raw), mode) {
			return mode, nil
		}
	}
	return "", fmt.Errorf("invalid --%s %q: must be one of %s", flag, raw, strings.Join(callbackNotify, ", "))
}

// includeReportUsage describes --include-summary. The report fields arrive
// under investigation.report in each completed delivery.
const includeReportUsage = "Include the model-written report (status, summary and scope labels) in completed deliveries"

// sourceLabelUsage describes the repeatable --source-label flag.
const sourceLabelUsage = "Source label rule as NAME=VALUE, for example team=payments (repeatable). Repeat a name to accept several values; one source must match every name"

// sourceUsage describes --source on create, update and preview.
const sourceUsage = "Launch source to match: alert, incident, watcher, agent (team Grots) or api (other service accounts); repeatable or comma-separated"

// notifyUsage describes --notify on create and update.
const notifyUsage = "When to send: firstCompletion (server default: failed or canceled runs this callback matches until the first completion it matches, then that one) or everyFinish (every finished run it matches)"

// parseSourceLabels turns --source-label NAME=VALUE values into rules: a
// name repeated with other values accepts any of them. Names and values are
// sent as given; the server checks them against what a label can hold.
func parseSourceLabels(flag string, values []string) (map[string][]string, error) {
	rules := map[string][]string{}
	for _, raw := range values {
		name, value, ok := strings.Cut(raw, "=")
		name = strings.TrimSpace(name)
		if !ok || name == "" || value == "" {
			return nil, fmt.Errorf("invalid --%s %q: use NAME=VALUE, for example team=payments", flag, raw)
		}
		if !slices.Contains(rules[name], value) {
			rules[name] = append(rules[name], value)
		}
	}
	return rules, nil
}

// formatSourceLabels renders rules as name=value|value, sorted by name.
func formatSourceLabels(rules map[string][]string) string {
	if len(rules) == 0 {
		return "-"
	}
	parts := make([]string, 0, len(rules))
	for _, name := range slices.Sorted(maps.Keys(rules)) {
		parts = append(parts, name+"="+strings.Join(rules[name], "|"))
	}
	return strings.Join(parts, " ")
}

// sourceLabelsUnsupported explains a stack whose Assistant predates source
// label rules: it ignores them, so a callback saved there would receive every
// investigation from its sources.
func sourceLabelsUnsupported() gcxerrors.DetailedError {
	return gcxerrors.DetailedError{
		Summary: "Source label rules are not available on this stack",
		Details: "This stack's Grafana Assistant does not support source label rules on investigation callbacks yet, and would ignore them.",
		Suggestions: []string{
			"Match on --source only, or try again after this stack's Grafana Assistant is updated",
		},
	}
}

// endpointFlags supplies a callback's write-only URL and credentials. The URL
// may be inline, since it is often not a credential; secrets and tokens come
// only from a file, standard input or an environment variable.
type endpointFlags struct {
	URL    secretInput
	Secret secretInput
	Token  secretInput
}

func newEndpointFlags(prefix string, clearable bool) endpointFlags {
	return endpointFlags{
		URL:    secretInput{name: prefix + "url", label: "callback URL", inline: true},
		Secret: secretInput{name: prefix + "signing-secret", label: "signing secret", clearable: clearable},
		Token:  secretInput{name: prefix + "bearer-token", label: "bearer token", clearable: clearable},
	}
}

func (e *endpointFlags) bind(flags *pflag.FlagSet) {
	e.URL.bind(flags, "HTTPS endpoint URL (write-only). If it embeds a credential, use --"+e.URL.name+"-file or --"+e.URL.name+"-env instead")
	e.Secret.bind(flags, "")
	e.Token.bind(flags, "")
}

func (e *endpointFlags) inputs() []*secretInput { return []*secretInput{&e.URL, &e.Secret, &e.Token} }

func (e *endpointFlags) validate(flags *pflag.FlagSet) error {
	return validateSecretInputs(flags, e.inputs()...)
}

func (e *endpointFlags) set(flags *pflag.FlagSet) bool {
	return slices.ContainsFunc(e.inputs(), func(in *secretInput) bool { return in.set(flags) })
}

// endpointValues holds what endpointFlags read. Nil means the flag was not
// given, which keeps a saved value; "" removes one.
type endpointValues struct {
	URL, Secret, Token *string
}

// resolve reads every given value.
func (e *endpointFlags) resolve(flags *pflag.FlagSet, stdin io.Reader) (endpointValues, error) {
	var (
		out endpointValues
		err error
	)
	if out.URL, err = e.URL.resolvePtr(flags, stdin); err != nil {
		return endpointValues{}, err
	}
	if out.Secret, err = e.Secret.resolvePtr(flags, stdin); err != nil {
		return endpointValues{}, err
	}
	if out.Token, err = e.Token.resolvePtr(flags, stdin); err != nil {
		return endpointValues{}, err
	}
	return out, nil
}

// callbackMutation is the shared gcx.mutation result with the saved callback.
type callbackMutation struct {
	cmdio.SingleMutation

	Callback InvestigationCallback `json:"callback"`
}

func newCallbackMutation(action string, cb InvestigationCallback, changed *bool) callbackMutation {
	m := cmdio.NewSingleMutation(action, cmdio.MutationTarget{Kind: callbackKind, ID: cb.ID, Name: cb.Name})
	m.Changed = changed
	return callbackMutation{SingleMutation: m, Callback: cb}
}

func callbacksTable() cmdio.Table[InvestigationCallback] {
	saved := func(ok bool) string {
		if ok {
			return "saved"
		}
		return "-"
	}
	return cmdio.Table[InvestigationCallback]{
		Columns: []cmdio.Column[InvestigationCallback]{
			{Header: "ID", Content: func(c InvestigationCallback) string { return c.ID }},
			{Header: "NAME", Content: func(c InvestigationCallback) string { return c.Name }},
			{Header: "ENABLED", Content: func(c InvestigationCallback) string { return strconv.FormatBool(c.Enabled) }},
			{Header: "SOURCES", Content: func(c InvestigationCallback) string { return strings.Join(c.Sources, ",") }},
			{Header: "SOURCE LABELS", Content: func(c InvestigationCallback) string { return formatSourceLabels(c.SourceLabels) }},
			{Header: "NOTIFY", Content: func(c InvestigationCallback) string { return c.Notify }},
			{Header: "URL", Content: func(c InvestigationCallback) string { return cmdio.OrDash(c.URLDisplay) }},
			{Header: "LAST DELIVERY", Content: lastDeliveryCell},
			{Header: "SUMMARY", Visible: cmdio.WideOnly, Content: func(c InvestigationCallback) string { return strconv.FormatBool(c.IncludeSummary) }},
			{Header: "SIGNING SECRET", Visible: cmdio.WideOnly, Content: func(c InvestigationCallback) string { return saved(c.SecureFields.SigningSecret) }},
			{Header: "BEARER TOKEN", Visible: cmdio.WideOnly, Content: func(c InvestigationCallback) string { return saved(c.SecureFields.Authorization) }},
			{Header: "UPDATED", Visible: cmdio.WideOnly, Content: func(c InvestigationCallback) string { return assistanthttp.FormatTime(c.UpdatedAt) }},
		},
	}
}

func lastDeliveryCell(c InvestigationCallback) string {
	d := c.LastDelivery
	if d == nil {
		return "-"
	}
	out := d.Status
	if d.StatusCode != 0 {
		out += " " + strconv.Itoa(d.StatusCode)
	}
	return out + " " + assistanthttp.FormatTime(d.At)
}

// registerCallbackTables lets a single-callback read render as a one-row table.
func registerSingleCallbackTables(opts *cmdio.Options) {
	table := cmdio.TableAdapter[*InvestigationCallback, InvestigationCallback]{
		Table: callbacksTable(),
		Rows: func(cb *InvestigationCallback) ([]InvestigationCallback, error) {
			return []InvestigationCallback{*cb}, nil
		},
	}
	opts.RegisterCustomCodec(cmdio.FormatTable, table.Codec(cmdio.FormatTable))
	opts.RegisterCustomCodec(cmdio.FormatWide, table.Codec(cmdio.FormatWide))
}

// --- list ---

type callbacksListOpts struct{ IO cmdio.Options }

func (o *callbacksListOpts) setup(flags *pflag.FlagSet) {
	table := cmdio.TableAdapter[*CallbackList, InvestigationCallback]{
		Table: callbacksTable(),
		Rows:  func(list *CallbackList) ([]InvestigationCallback, error) { return list.Callbacks, nil },
	}
	o.IO.RegisterCustomCodec(cmdio.FormatTable, table.Codec(cmdio.FormatTable))
	o.IO.RegisterCustomCodec(cmdio.FormatWide, table.Codec(cmdio.FormatWide))
	o.IO.DefaultFormat(cmdio.FormatTable)
	o.IO.BindFlags(flags)
}

func newCallbacksListCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &callbacksListOpts{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List stack-wide investigation callbacks.",
		Long: `List the stack's investigation completion callbacks with their sources,
delivery mode, endpoint host and last delivery outcome. URLs and credentials are
never returned. JSON and YAML output also carry the stack's callback limit.`,
		Example: `  # List callbacks
  gcx assistant investigations callbacks list

  # Include credential presence and summary settings
  gcx assistant investigations callbacks list -o wide

  # Return callbacks as JSON
  gcx assistant investigations callbacks list -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			list, err := client.ListCallbacks(cmd.Context())
			if err != nil {
				return callbacksUnavailable(err)
			}
			return opts.IO.Encode(cmd.OutOrStdout(), list)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// --- get ---

type callbacksGetOpts struct{ IO cmdio.Options }

func (o *callbacksGetOpts) setup(flags *pflag.FlagSet) {
	registerSingleCallbackTables(&o.IO)
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
}

func newCallbacksGetCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &callbacksGetOpts{}
	cmd := &cobra.Command{
		Use:   "get CALLBACK",
		Short: "Get a stack-wide investigation callback.",
		Long: `Get one investigation callback by ID or exact name, including its last
delivery outcome. The URL is shown only as its scheme and host, and credentials
only as whether they are saved.`,
		Example: `  # Get a callback by name
  gcx assistant investigations callbacks get "Pager bridge"

  # Get a callback by ID as JSON
  gcx assistant investigations callbacks get 3f2b0c1e-0000-4000-8000-000000000000 -o json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			cb, err := resolveCallback(cmd, client, args[0])
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), &cb)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// --- create and update ---

type callbackEditOpts struct {
	IO                cmdio.Options
	Name              string
	Sources           []string
	SourceLabelArgs   []string
	ClearSourceLabels bool
	Notify            string
	IncludeSummary    bool
	Enabled           bool
	Endpoint          endpointFlags

	sourceLabels map[string][]string // parsed from SourceLabelArgs
}

func (o *callbackEditOpts) setup(flags *pflag.FlagSet, create bool) {
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
	o.Endpoint = newEndpointFlags("", !create)
	flags.StringVar(&o.Name, "name", "", "Callback name, shown in settings and sent in each delivery")
	flags.StringSliceVar(&o.Sources, "source", nil, sourceUsage)
	flags.StringArrayVar(&o.SourceLabelArgs, "source-label", nil, sourceLabelUsage)
	flags.StringVar(&o.Notify, "notify", "", notifyUsage)
	flags.BoolVar(&o.IncludeSummary, "include-summary", true, includeReportUsage)
	if create {
		flags.BoolVar(&o.Enabled, "enabled", true, "Create the callback turned on")
	} else {
		flags.BoolVar(&o.ClearSourceLabels, "clear-source-labels", false, "Remove every source label rule")
	}
	o.Endpoint.bind(flags)
}

func (o *callbackEditOpts) Validate(flags *pflag.FlagSet) error {
	if err := o.IO.Validate(); err != nil {
		return err
	}
	if flags.Changed("source") {
		sources, err := normalizeSources("source", o.Sources)
		if err != nil {
			return err
		}
		o.Sources = sources
	}
	if flags.Changed("source-label") {
		if o.ClearSourceLabels {
			return errors.New("pass either --source-label or --clear-source-labels, not both")
		}
		rules, err := parseSourceLabels("source-label", o.SourceLabelArgs)
		if err != nil {
			return err
		}
		o.sourceLabels = rules
	}
	if flags.Changed("notify") {
		notify, err := normalizeNotify("notify", o.Notify)
		if err != nil {
			return err
		}
		o.Notify = notify
	}
	return o.Endpoint.validate(flags)
}

// sourceLabelsChange is the update's new rules: nil keeps the saved ones, an
// empty map removes them.
func (o *callbackEditOpts) sourceLabelsChange(flags *pflag.FlagSet) *map[string][]string {
	switch {
	case flags.Changed("source-label"):
		return &o.sourceLabels
	case o.ClearSourceLabels:
		empty := map[string][]string{}
		return &empty
	}
	return nil
}

func newCallbacksCreateCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &callbackEditOpts{}
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a stack-wide investigation callback.",
		Long: `Create a callback that receives finished investigations from the chosen
launch sources. --name, --source and a URL are required. New callbacks are on,
send the first completion they match (with any failed or canceled runs they
match before it), and include the report summary, unless flags say otherwise.
That isn't always the investigation's first completion: an alert group that
joins later can make the callback match a later run. A stack can have at most
10 callbacks. There is no --dry-run; use preview to see what would match.

--source-label NAME=VALUE narrows the callback to investigations with a source
that has the label. Repeat a name to accept several values. One source, what
started the investigation or an alert group that joined it, must have every
label given; labels from different sources are never combined. A callback can
have up to 20 labels, each with up to 20 values.

The signing secret and bearer token are optional and come only from a file,
standard input or an environment variable. Send the bearer token without the
"Bearer " prefix; Assistant adds it.`,
		Example: `  # Send investigations that other service accounts start through the API
  gcx assistant investigations callbacks create --name "CI results" --source api \
    --url https://ci.example.com/hooks/assistant

  # Sign deliveries with a secret from an environment variable
  gcx assistant investigations callbacks create --name "Pager bridge" --source alert,incident \
    --url https://hooks.example.com/assistant --signing-secret-env CALLBACK_SECRET

  # Send only the payments and checkout teams' alert investigations
  gcx assistant investigations callbacks create --name "Payments" --source alert \
    --source-label team=payments --source-label team=checkout \
    --url https://payments.example.com/assistant

  # Read a bearer token from standard input and send every finished run
  op read op://vault/hook/token | gcx assistant investigations callbacks create \
    --name "Audit" --source alert,incident,watcher,api --notify everyFinish \
    --url https://audit.example.com/assistant --bearer-token-file -`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			flags := cmd.Flags()
			if err := opts.Validate(flags); err != nil {
				return err
			}
			if strings.TrimSpace(opts.Name) == "" {
				return gcxerrors.NewCommandUsageError(cmd, "--name is required", nil)
			}
			if !flags.Changed("source") {
				return gcxerrors.NewCommandUsageError(cmd, "--source is required (one or more of "+strings.Join(callbackSources, ", ")+")", nil)
			}
			if !opts.Endpoint.URL.set(flags) {
				return gcxerrors.NewCommandUsageError(cmd, "one of --url, --url-file or --url-env is required", nil)
			}
			endpoint, err := opts.Endpoint.resolve(flags, cmd.InOrStdin())
			if err != nil {
				return err
			}
			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			body := CallbackBody{
				Name:           strings.TrimSpace(opts.Name),
				Enabled:        &opts.Enabled,
				Sources:        opts.Sources,
				Notify:         opts.Notify,
				IncludeSummary: &opts.IncludeSummary,
				URL:            endpoint.URL,
				SigningSecret:  endpoint.Secret,
				Authorization:  endpoint.Token,
			}
			if len(opts.sourceLabels) > 0 {
				body.SourceLabels = &opts.sourceLabels
			}
			saved, err := client.CreateCallback(cmd.Context(), body)
			if err != nil {
				return callbacksUnavailable(err)
			}
			if body.SourceLabels != nil && saved.SourceLabels == nil {
				return rulesDroppedOnCreate(cmd, client, saved)
			}
			return opts.IO.Encode(cmd.OutOrStdout(), newCallbackMutation("created", *saved, nil))
		},
	}
	opts.setup(cmd.Flags(), true)
	return cmd
}

func newCallbacksUpdateCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &callbackEditOpts{}
	cmd := &cobra.Command{
		Use:   "update CALLBACK",
		Short: "Update a stack-wide investigation callback.",
		Long: `Update a callback by ID or exact name. Only the settings given by flags change;
the rest, including whether the callback is on, keep their current values. Use
enable or disable to turn it on or off. There is no --dry-run.

The API replaces a callback's settings as a whole, so gcx reads the callback
first and sends its current values with your changes. A change someone else
saves between that read and this save is overwritten.

--source-label replaces every saved source label rule with the ones given;
--clear-source-labels removes them. Without either, the saved rules stay.

When the URL changes, the saved signing secret and bearer token must be replaced
or removed in the same update: pass a new one with --*-file or --*-env, or
--clear-signing-secret and --clear-bearer-token.`,
		Example: `  # Also send watcher investigations
  gcx assistant investigations callbacks update "Pager bridge" --source alert,incident,watcher

  # Send only the payments team's investigations
  gcx assistant investigations callbacks update "Pager bridge" --source-label team=payments

  # Rotate the signing secret from a file
  gcx assistant investigations callbacks update "Pager bridge" --signing-secret-file ./new-secret.txt

  # Move to a new URL, replacing the secret and removing the bearer token
  gcx assistant investigations callbacks update "Pager bridge" --url https://new.example.com/hook \
    --signing-secret-env NEW_SECRET --clear-bearer-token`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			flags := cmd.Flags()
			if err := opts.Validate(flags); err != nil {
				return err
			}
			changes := slices.ContainsFunc([]string{"name", "source", "source-label", "clear-source-labels", "notify", "include-summary"}, flags.Changed) ||
				opts.Endpoint.set(flags)
			if !changes {
				return gcxerrors.NewCommandUsageError(cmd, "nothing to update: pass at least one setting to change", nil)
			}
			if flags.Changed("name") && strings.TrimSpace(opts.Name) == "" {
				return gcxerrors.NewCommandUsageError(cmd, "--name must not be empty", nil)
			}
			endpoint, err := opts.Endpoint.resolve(flags, cmd.InOrStdin())
			if err != nil {
				return err
			}
			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			current, err := resolveCallback(cmd, client, args[0])
			if err != nil {
				return err
			}
			labels := opts.sourceLabelsChange(flags)
			if labels != nil && current.SourceLabels == nil {
				return sourceLabelsUnsupported()
			}
			// The PUT replaces every setting, and an omitted enabled or
			// includeSummary reads as true, so send the current values.
			body := CallbackBody{
				Name:           current.Name,
				Enabled:        &current.Enabled,
				Sources:        current.Sources,
				Notify:         current.Notify,
				IncludeSummary: &current.IncludeSummary,
				SourceLabels:   labels,
				URL:            endpoint.URL,
				SigningSecret:  endpoint.Secret,
				Authorization:  endpoint.Token,
			}
			if flags.Changed("name") {
				body.Name = strings.TrimSpace(opts.Name)
			}
			if flags.Changed("source") {
				body.Sources = opts.Sources
			}
			if flags.Changed("notify") {
				body.Notify = opts.Notify
			}
			if flags.Changed("include-summary") {
				body.IncludeSummary = &opts.IncludeSummary
			}
			saved, err := client.UpdateCallback(cmd.Context(), current.ID, body)
			if err != nil {
				return mutationNotFound(err, args[0])
			}
			return opts.IO.Encode(cmd.OutOrStdout(), newCallbackMutation("updated", *saved, nil))
		},
	}
	opts.setup(cmd.Flags(), false)
	return cmd
}

// mutationNotFound explains a 404 on a callback that was just resolved: it
// was deleted in between.
func mutationNotFound(err error, ref string) error {
	if statusErr, ok := errors.AsType[*gcxerrors.HTTPStatusError](err); ok && statusErr.Status == http.StatusNotFound {
		return callbackNotFoundError(ref)
	}
	return err
}

// rulesDroppedOnCreate handles an Assistant that saved a new callback but
// ignored its source label rules, so it would receive every investigation from
// its sources. It turns the callback off and says how to remove it.
func rulesDroppedOnCreate(cmd *cobra.Command, client *Client, saved *InvestigationCallback) error {
	failed := sourceLabelsUnsupported()
	failed.Summary = "Investigation callback saved without its source label rules"
	failed.Suggestions = []string{"Delete it: gcx assistant investigations callbacks delete " + saved.ID}
	if !saved.Enabled {
		failed.Details = "This stack's Grafana Assistant does not support source label rules yet, so it saved callback " + saved.ID + " without them. It is off, so it sends nothing."
		return failed
	}
	if _, err := client.SetCallbackEnabled(cmd.Context(), saved.ID, false); err != nil {
		failed.Details = "This stack's Grafana Assistant does not support source label rules yet, so it saved callback " + saved.ID + " without them, and turning it off failed. It sends every finished investigation from its sources."
		failed.Parent = err
		return failed
	}
	failed.Details = "This stack's Grafana Assistant does not support source label rules yet, so it saved callback " + saved.ID + " without them. gcx turned it off so it does not send every investigation from its sources."
	return failed
}

// --- delete ---

type callbacksDeleteOpts struct {
	IO    cmdio.Options
	Force bool
}

func (o *callbacksDeleteOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
	flags.BoolVar(&o.Force, "force", false, "Delete without confirmation")
}

func newCallbacksDeleteCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &callbacksDeleteOpts{}
	cmd := &cobra.Command{
		Use:   "delete CALLBACK",
		Short: "Delete a stack-wide investigation callback.",
		Long: `Delete a callback by ID or exact name. Deliveries already queued for it are
skipped. To stop deliveries but keep the settings, use disable instead.

The command prompts for confirmation by default. Use --force to bypass the
prompt. GCX_AUTO_APPROVE also bypasses the prompt for non-interactive workflows.
In agent mode, deletion requires --force or an enabled GCX_AUTO_APPROVE.`,
		Example: `  # Delete a callback, confirming at the prompt
  gcx assistant investigations callbacks delete "Pager bridge"

  # Delete without a prompt
  gcx assistant investigations callbacks delete "Pager bridge" --force`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			// Resolve first, so the prompt names a callback that exists.
			current, err := resolveCallback(cmd, client, args[0])
			if err != nil {
				return err
			}
			proceed, err := providers.ConfirmDestructive(cmd.InOrStdin(), cmd.ErrOrStderr(), opts.Force,
				fmt.Sprintf("Delete investigation callback %q (%s)?", current.Name, current.ID))
			if err != nil {
				return err
			}
			if !proceed {
				exitCancelled := gcxerrors.ExitCancelled
				return &gcxerrors.DetailedError{
					Summary:  gcxerrors.SummaryOperationCancelled,
					Details:  fmt.Sprintf("Confirmation prompt was declined; investigation callback %q was not deleted.", current.Name),
					ExitCode: &exitCancelled,
				}
			}
			if err := client.DeleteCallback(cmd.Context(), current.ID); err != nil {
				return mutationNotFound(err, args[0])
			}
			result := cmdio.NewSingleMutation("deleted", cmdio.MutationTarget{Kind: callbackKind, ID: current.ID, Name: current.Name})
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// --- enable / disable ---

type callbacksSetEnabledOpts struct{ IO cmdio.Options }

func (o *callbacksSetEnabledOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
}

func newCallbacksSetEnabledCommand(loader *providers.ConfigLoader, enabled bool) *cobra.Command {
	opts := &callbacksSetEnabledOpts{}
	verb, action, short, long := "enable", "enabled", "Turn a stack-wide investigation callback on.",
		`Turn a callback on by ID or exact name, without changing its other settings.
Investigations that finish from now on are sent to it.`
	if !enabled {
		verb, action, short, long = "disable", "disabled", "Turn a stack-wide investigation callback off.",
			`Turn a callback off by ID or exact name, without changing its other settings.
Deliveries already queued for it are skipped. Use enable to turn it back on.`
	}
	cmd := &cobra.Command{
		Use:   verb + " CALLBACK",
		Short: short,
		Long:  long,
		Example: fmt.Sprintf(`  # %s a callback by name
  gcx assistant investigations callbacks %s "Pager bridge"`, strings.ToUpper(verb[:1])+verb[1:], verb),
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			current, err := resolveCallback(cmd, client, args[0])
			if err != nil {
				return err
			}
			saved, err := client.SetCallbackEnabled(cmd.Context(), current.ID, enabled)
			if err != nil {
				return mutationNotFound(err, args[0])
			}
			changed := current.Enabled != enabled
			return opts.IO.Encode(cmd.OutOrStdout(), newCallbackMutation(action, *saved, &changed))
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// --- test ---

type callbacksTestOpts struct {
	IO       cmdio.Options
	Endpoint endpointFlags
}

func (o *callbacksTestOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
	o.Endpoint = newEndpointFlags("", false)
	o.Endpoint.bind(flags)
}

func newCallbacksTestCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &callbacksTestOpts{}
	cmd := &cobra.Command{
		Use:   "test [CALLBACK]",
		Short: "Send a test delivery to an investigation callback endpoint.",
		Long: `Send one test body to a saved callback, or to an endpoint that is not
saved yet, and report the endpoint's response. Endpoint flags override a saved
callback's values for this test only; nothing is saved. Saved credentials
are not sent to a different URL, so testing a saved callback against a new URL
needs a replacement for each signing secret or bearer token it has saved.

The result is written to stdout either way. The command exits 1 when the
endpoint could not be reached or did not answer with a success status.`,
		Example: `  # Test a saved callback
  gcx assistant investigations callbacks test "Pager bridge"

  # Test an endpoint before saving it, with a bearer token from an environment variable
  gcx assistant investigations callbacks test --url https://hooks.example.com/assistant \
    --bearer-token-env CALLBACK_TOKEN

  # Test a saved callback against a new URL without saving it, with credentials for that URL
  gcx assistant investigations callbacks test "Pager bridge" --url https://staging.example.com/hook \
    --signing-secret-env STAGING_SECRET --bearer-token-env STAGING_TOKEN`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			flags := cmd.Flags()
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			if err := opts.Endpoint.validate(flags); err != nil {
				return err
			}
			if len(args) == 0 && !opts.Endpoint.URL.set(flags) {
				return gcxerrors.NewCommandUsageError(cmd, "pass a saved CALLBACK, or a URL with --url, --url-file or --url-env", nil)
			}
			endpoint, err := opts.Endpoint.resolve(flags, cmd.InOrStdin())
			if err != nil {
				return err
			}
			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			req := CallbackTestRequest{URL: endpoint.URL, SigningSecret: endpoint.Secret, Authorization: endpoint.Token}
			if len(args) == 1 {
				current, err := resolveCallback(cmd, client, args[0])
				if err != nil {
					return err
				}
				req.CallbackID = &current.ID
			}
			result, err := client.TestCallback(cmd.Context(), req)
			if err != nil {
				if req.CallbackID != nil {
					return mutationNotFound(err, args[0])
				}
				return callbacksUnavailable(err)
			}
			if err := opts.IO.Encode(cmd.OutOrStdout(), result); err != nil {
				return err
			}
			if !result.Success {
				return gcxerrors.NewEmittedError(gcxerrors.ExitGeneralError, errors.New("test delivery failed: "+result.Error))
			}
			return nil
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// --- preview ---

type callbacksPreviewOpts struct {
	IO              cmdio.Options
	Sources         []string
	SourceLabelArgs []string
}

func (o *callbacksPreviewOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec(cmdio.FormatText, &CallbackPreviewTextCodec{})
	o.IO.DefaultFormat(cmdio.FormatText)
	o.IO.BindFlags(flags)
	flags.StringSliceVar(&o.Sources, "source", nil, sourceUsage)
	flags.StringArrayVar(&o.SourceLabelArgs, "source-label", nil, sourceLabelUsage)
}

func newCallbacksPreviewCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &callbacksPreviewOpts{}
	cmd := &cobra.Command{
		Use:   "preview [CALLBACK]",
		Short: "Preview which recent investigations a callback would match.",
		Long: `Count the investigations created in the last 30 days that a saved callback's
sources and source label rules, or the ones given with --source and
--source-label, would match, and show the newest five. Nothing is sent or
saved. A count marked as a lower bound stopped at the server's scan limit.`,
		Example: `  # Preview a saved callback
  gcx assistant investigations callbacks preview "Pager bridge"

  # Preview sources before creating a callback
  gcx assistant investigations callbacks preview --source alert,incident

  # Preview a source label rule
  gcx assistant investigations callbacks preview --source alert --source-label team=payments

  # Return the preview as JSON
  gcx assistant investigations callbacks preview --source api -o json`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			hasSources := cmd.Flags().Changed("source")
			hasLabels := cmd.Flags().Changed("source-label")
			switch {
			case len(args) == 1 && (hasSources || hasLabels):
				return gcxerrors.NewCommandUsageError(cmd, "pass either CALLBACK or --source and --source-label, not both", nil)
			case len(args) == 0 && !hasSources:
				return gcxerrors.NewCommandUsageError(cmd, "pass a saved CALLBACK or --source", nil)
			}
			var req CallbackPreviewRequest
			if hasSources {
				var err error
				if req.Sources, err = normalizeSources("source", opts.Sources); err != nil {
					return err
				}
			}
			if hasLabels {
				var err error
				if req.SourceLabels, err = parseSourceLabels("source-label", opts.SourceLabelArgs); err != nil {
					return err
				}
			}
			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			if len(args) == 1 {
				current, err := resolveCallback(cmd, client, args[0])
				if err != nil {
					return err
				}
				req = CallbackPreviewRequest{Sources: current.Sources, SourceLabels: current.SourceLabels}
			}
			preview, err := client.PreviewCallback(cmd.Context(), req)
			if err != nil {
				return callbacksUnavailable(err)
			}
			return opts.IO.Encode(cmd.OutOrStdout(), preview)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// CallbackPreviewTextCodec renders a CallbackPreview as a count line followed
// by a table of the newest matches.
type CallbackPreviewTextCodec struct{}

func (c *CallbackPreviewTextCodec) Format() format.Format { return cmdio.FormatText }

func (c *CallbackPreviewTextCodec) Encode(w io.Writer, v any) error {
	preview, ok := v.(*CallbackPreview)
	if !ok {
		return errors.New("invalid data type for text codec: expected *CallbackPreview")
	}
	count := strconv.Itoa(preview.Count)
	if preview.Incomplete {
		count = "At least " + count
	}
	noun := "investigations"
	if preview.Count == 1 && !preview.Incomplete {
		noun = "investigation"
	}
	if _, err := fmt.Fprintf(w, "%s %s from the last 30 days match.\n", count, noun); err != nil {
		return err
	}
	if len(preview.Recent) == 0 {
		return nil
	}
	if _, err := fmt.Fprintln(w); err != nil {
		return err
	}
	tb := style.NewTable("ID", "TITLE", "CREATED")
	for _, m := range preview.Recent {
		tb.Row(m.ID, m.Title, assistanthttp.FormatTime(m.CreatedAt))
	}
	return tb.Render(w)
}

func (c *CallbackPreviewTextCodec) Decode(_ io.Reader, _ any) error {
	return errors.New("text format does not support decoding")
}
