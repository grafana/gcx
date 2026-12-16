package irm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/shared"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/sync/errgroup"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// alertGroupsListAlertsCap is the default ceiling on per-call alert retrieval.
// Override with `--limit` (0 = no limit).
const alertGroupsListAlertsCap = 100

// alertGroupListDefaultLimit is the default `--limit` for `alert-groups list`.
// Mirrors the synth/slo precedent of 50; bypass with `--limit 0`.
const alertGroupListDefaultLimit = 50

// alertGroupsListAlertsConcurrency bounds the N+1 retrieve fan-out.
const alertGroupsListAlertsConcurrency = shared.DefaultMaxConcurrency

// ---------------------------------------------------------------------------
// alert-groups command: list, get, actions, list-alerts
// ---------------------------------------------------------------------------

type alertGroupListOpts struct {
	listOpts

	MaxAge string

	// Limit caps the number of alert groups returned. Default
	// alertGroupListDefaultLimit; 0 means all — the fetch follows the
	// endpoint's `next` cursors to exhaustion.
	Limit int

	// Filter flags. See alert-group RFC § 1 (alert-groups list defaults).
	States             []string
	Teams              []string
	Integrations       []string
	EscalationChains   []string
	AcknowledgedBy     []string
	ResolvedBy         []string
	Mine               bool
	WithResolutionNote bool
	HasRelatedIncident bool
	All                bool
	IncludeChildGroups bool

	// Absolute time windows. From/To bound started_at, ResolvedFrom/ResolvedTo
	// bound resolved_at. Unlike --max-age (which only ever anchors to now),
	// these can express a historical window. Values accept RFC3339, a unix
	// timestamp, or a relative expression like `now-7d` (shared.ParseTime).
	From         string
	To           string
	ResolvedFrom string
	ResolvedTo   string
}

func (o *alertGroupListOpts) setup(flags *pflag.FlagSet) {
	o.listOpts.setup(flags, "alert-groups")
	// Override the default JSON→sigsyaml YAML codec with the go-yaml encoder so
	// the typed envelope's deliberate field order under status (title, summary,
	// severity, state, ...) is preserved instead of alphabetized.
	o.IO.RegisterCustomCodec("yaml", format.NewOrderedYAMLCodec())
	flags.StringVar(&o.MaxAge, "max-age", "", "Exclude groups older than this duration (e.g. 1h, 24h, 7d)")
	o.IO.BindListLimit(flags, &o.Limit, "alert groups", alertGroupListDefaultLimit)
	flags.StringSliceVar(&o.States, "state", nil, "Filter by state (firing|acknowledged|resolved|silenced; repeatable, comma-separated). Default: firing,acknowledged,silenced")
	flags.StringSliceVar(&o.Teams, "team", nil, "Filter by team PK (repeatable, comma-separated)")
	flags.StringSliceVar(&o.Integrations, "integration", nil, "Filter by integration PK (repeatable, comma-separated)")
	flags.StringSliceVar(&o.EscalationChains, "escalation-chain", nil, "Filter by escalation chain ID (repeatable, comma-separated; see: gcx irm oncall escalation-chains list)")
	flags.StringSliceVar(&o.AcknowledgedBy, "acknowledged-by", nil, "Filter by acknowledging user ID (repeatable, comma-separated; see: gcx irm oncall users list)")
	flags.StringSliceVar(&o.ResolvedBy, "resolved-by", nil, "Filter by resolving user ID (repeatable, comma-separated; see: gcx irm oncall users list)")
	flags.StringVar(&o.From, "from", "", "Start of the started-at window (RFC3339, unix timestamp, or relative e.g. now-30d); cannot be combined with --max-age")
	flags.StringVar(&o.To, "to", "", "End of the started-at window (RFC3339, unix timestamp, or relative e.g. now-7d); defaults to now")
	flags.StringVar(&o.ResolvedFrom, "resolved-from", "", "Start of the resolved-at window (RFC3339, unix timestamp, or relative e.g. now-30d)")
	flags.StringVar(&o.ResolvedTo, "resolved-to", "", "End of the resolved-at window (RFC3339, unix timestamp, or relative e.g. now-7d); defaults to now")
	flags.BoolVar(&o.Mine, "mine", false, "Limit to alert groups for the authenticated user")
	flags.BoolVar(&o.WithResolutionNote, "with-resolution-note", false, "Limit to alert groups that have a resolution note")
	flags.BoolVar(&o.HasRelatedIncident, "has-related-incident", false, "Limit to alert groups linked to an incident")
	flags.BoolVar(&o.All, "all", false, "Bypass the default status and is_root filters (returns resolved groups and child groups too)")
	flags.BoolVar(&o.IncludeChildGroups, "include-child-groups", false, "Include child groups (drops the is_root filter while keeping the status default)")
}

// Validate checks the time-window flags before any config or network work.
// Negative --limit values are rejected by the shared binder's validation
// (Options.Validate, internal/output/format.go), which RunE calls immediately
// after this method — the fetch is no longer bounded by a client-side safety
// cap, so this command uses the uniform "0 means all results are returned"
// contract rather than bespoke capped-source wording (docs/design/output.md
// § 15.1).
func (o *alertGroupListOpts) Validate() error {
	// --max-age and --from/--to both compile into the same started_at range
	// param, so combining them would be ambiguous.
	if o.MaxAge != "" && (o.From != "" || o.To != "") {
		return errors.New("--max-age cannot be combined with --from or --to: both bound the started-at window")
	}
	// Fail on unparseable or inverted windows here — before any config or
	// network work — rather than letting them reach the API as a silently
	// empty result.
	now := time.Now()
	if _, _, err := resolveTimeWindow("from", "to", o.From, o.To, now); err != nil {
		return err
	}
	if _, _, err := resolveTimeWindow("resolved-from", "resolved-to", o.ResolvedFrom, o.ResolvedTo, now); err != nil {
		return err
	}
	return nil
}

// timeWindow is a resolved absolute range, ready to be rendered into the OnCall
// internal API's `<from>_<to>` date-range param encoding.
type timeWindow struct {
	From time.Time
	To   time.Time
}

// onCallDateRangeLayout is the timestamp format the OnCall internal API's
// daterange filters expect: naive UTC, no zone suffix.
const onCallDateRangeLayout = "2006-01-02T15:04:05"

// encode renders the window as the `<from>_<to>` pair the OnCall daterange
// filters (started_at, resolved_at) take.
func (w timeWindow) encode() string {
	return w.From.UTC().Format(onCallDateRangeLayout) + "_" + w.To.UTC().Format(onCallDateRangeLayout)
}

// resolveTimeWindow turns a pair of user-supplied time expressions into an
// absolute window, accepting RFC3339, a unix timestamp, or a relative
// expression like `now-7d` (shared.ParseTime). The bool result is false when
// neither end was supplied (no window to filter on).
//
// The OnCall daterange params require both ends, so a one-sided window is
// completed rather than rejected: an omitted end becomes now, and an omitted
// start becomes the unix epoch — comfortably before any alert group could
// exist. fromFlag/toFlag name the flags in error messages so the same helper
// serves both the started-at and resolved-at pairs.
func resolveTimeWindow(fromFlag, toFlag, from, to string, now time.Time) (timeWindow, bool, error) {
	if from == "" && to == "" {
		return timeWindow{}, false, nil
	}
	w := timeWindow{From: time.Unix(0, 0).UTC(), To: now}
	if from != "" {
		t, err := shared.ParseTime(from, now)
		if err != nil {
			return timeWindow{}, false, fmt.Errorf("invalid --%s value: %w", fromFlag, err)
		}
		w.From = t
	}
	if to != "" {
		t, err := shared.ParseTime(to, now)
		if err != nil {
			return timeWindow{}, false, fmt.Errorf("invalid --%s value: %w", toFlag, err)
		}
		w.To = t
	}
	if w.To.Before(w.From) {
		return timeWindow{}, false, fmt.Errorf("invalid time range: --%s (%s) is after --%s (%s)",
			fromFlag, w.From.UTC().Format(time.RFC3339),
			toFlag, w.To.UTC().Format(time.RFC3339))
	}
	return w, true, nil
}

// stateNameToInt translates a user-facing state name into the OnCall internal
// API integer wire encoding. Accepted: firing|new, acknowledged|ack,
// resolved, silenced.
func stateNameToInt(name string) (int, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "firing", "new":
		return 0, true
	case "acknowledged", "ack":
		return 1, true
	case "resolved":
		return 2, true
	case "silenced":
		return 3, true
	}
	return 0, false
}

func newAlertGroupsCommand(loader OnCallConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "alert-groups",
		Short:   "Manage alert groups.",
		Aliases: []string{"alert-group", "ag"},
	}

	cmd.AddCommand(
		newAlertGroupListCommand(loader),
		newAlertGroupListAlertsCommand(loader),
		newAlertGroupGetRichCommand(loader),
		// Action verbs: every mutating verb emits a
		// MutationResult envelope on stdout, supports bulk-by-filter with the
		// same filter flags as `alert-groups list`, requires --force in agent
		// mode when count > 1, and emits DetailedError on the error path.
		newAcknowledgeCommand(loader),
		newResolveCommand(loader),
		newUnacknowledgeCommand(loader),
		newUnresolveCommand(loader),
		newSilenceCommand(loader),
		newUnsilenceCommand(loader),
		newDeleteCommand(loader),
	)

	return cmd
}

// alertGroupListFilters is the resolved set of filters applied to the
// alertgroups list endpoint. Built from alertGroupListOpts after default
// resolution; passed through both the OAuth-proxy path (listAlertGroupsRaw)
// and the alternate-implementation fallback (listAlertGroupsLegacy — e.g.
// test doubles; not reachable via the production loader today).
type alertGroupListFilters struct {
	Statuses           []int
	IsRoot             *bool
	Teams              []string
	Integrations       []string
	EscalationChains   []string
	AcknowledgedBy     []string
	ResolvedBy         []string
	Mine               bool
	WithResolutionNote bool
	HasRelatedIncident bool

	// StartedAt is the resolved started_at window. Both --max-age and
	// --from/--to compile into it (Validate rejects the combination), so
	// downstream callers see one absolute range regardless of how the user
	// expressed it. Nil means unfiltered.
	StartedAt *timeWindow
	// ResolvedAt is the resolved resolved_at window from
	// --resolved-from/--resolved-to. Nil means unfiltered.
	ResolvedAt *timeWindow
}

// resolveAlertGroupListFilters validates and normalizes the user-facing flag
// set into wire-ready filters, applying alert-group RFC § 1 defaults:
//   - status defaults to firing+acknowledged+silenced (excluding resolved),
//   - is_root=true is always applied (excluding child groups merged into parents),
//   - --all bypasses both defaults,
//   - --include-child-groups drops is_root but keeps the status default,
//   - explicit --state always wins (still subject to --include-child-groups for is_root).
//
// It also collapses the three time expressions (--max-age, --from/--to,
// --resolved-from/--resolved-to) into absolute windows so neither transport
// path has to parse user input.
func resolveAlertGroupListFilters(cmd *cobra.Command, opts *alertGroupListOpts) (alertGroupListFilters, error) {
	out := alertGroupListFilters{
		Teams:              opts.Teams,
		Integrations:       opts.Integrations,
		EscalationChains:   opts.EscalationChains,
		AcknowledgedBy:     opts.AcknowledgedBy,
		ResolvedBy:         opts.ResolvedBy,
		Mine:               opts.Mine,
		WithResolutionNote: opts.WithResolutionNote,
		HasRelatedIncident: opts.HasRelatedIncident,
	}

	now := time.Now()
	switch {
	case opts.MaxAge != "":
		dur, err := parseDuration(opts.MaxAge)
		if err != nil {
			return out, fmt.Errorf("invalid --max-age value %q: %w", opts.MaxAge, err)
		}
		out.StartedAt = &timeWindow{From: now.Add(-dur), To: now}
	default:
		w, ok, err := resolveTimeWindow("from", "to", opts.From, opts.To, now)
		if err != nil {
			return out, err
		}
		if ok {
			out.StartedAt = &w
		}
	}
	resolved, ok, err := resolveTimeWindow("resolved-from", "resolved-to", opts.ResolvedFrom, opts.ResolvedTo, now)
	if err != nil {
		return out, err
	}
	if ok {
		out.ResolvedAt = &resolved
	}

	// Translate user-facing state names into the internal wire encoding.
	stateExplicit := cmd.Flags().Changed("state")
	if stateExplicit {
		for _, name := range opts.States {
			s := strings.TrimSpace(name)
			if s == "" {
				continue
			}
			n, ok := stateNameToInt(s)
			if !ok {
				return out, fmt.Errorf("invalid --state value %q: must be one of firing, acknowledged, resolved, silenced", name)
			}
			out.Statuses = append(out.Statuses, n)
		}
	}

	if !opts.All {
		// Default status filter: firing, acknowledged, silenced.
		if !stateExplicit {
			out.Statuses = []int{0, 1, 3}
		}
		// Default is_root=true unless the user opted into child groups.
		if !opts.IncludeChildGroups {
			t := true
			out.IsRoot = &t
		}
	}

	return out, nil
}

const alertGroupListLong = `List alert groups.

By default, lists root alert groups (excluding child groups merged into parents) in
firing, acknowledged, or silenced state. Resolved groups are excluded.

Use --all to bypass these defaults entirely (returns resolved and child groups too).
Use --state to override the status filter (e.g. --state firing,acknowledged).
Use --include-child-groups to keep the status default but include child groups.

Alert group records carry no escalation chain field, so --escalation-chain is the
only way to attribute alert load to the rotation that was actually paged. It is not
interchangeable with --integration: one integration routes to several chains.

--max-age anchors to now; use --from/--to for a historical started-at window, and
--resolved-from/--resolved-to for a resolved-at window. They accept RFC3339, a unix
timestamp, or a relative expression like now-30d. --max-age and --from/--to cannot
be combined.

--limit 0 returns every matching alert group, walking the endpoint's pages until
they are exhausted. Over a wide window on a busy stack that is many sequential
requests, so narrow the window or the filters when a partial answer will do.

JSON and YAML output is a gcx.list envelope: the alert groups are under .items,
and .metadata.filters.applied shows the filters in effect, including the default
state and root-only filters. A page cut by --limit says so in .metadata.
.metadata.counts.total is set only when the command counted the full result.`

const alertGroupListExample = `  # List firing, acknowledged, and silenced root groups
  gcx irm oncall alert-groups list

  # Narrow to one team, most recent day
  gcx irm oncall alert-groups list --team <team-id> --max-age 24h

  # Attribute load to a rotation (chain IDs: gcx irm oncall escalation-chains list)
  gcx irm oncall alert-groups list --escalation-chain <chain-id> --all

  # Historical window, including resolved groups
  gcx irm oncall alert-groups list --from now-30d --to now-7d --all

  # Groups resolved last week by a given user
  gcx irm oncall alert-groups list --resolved-by <user-id> --resolved-from now-7d --all`

func newAlertGroupListCommand(loader OnCallConfigLoader) *cobra.Command {
	opts := &alertGroupListOpts{}
	cmd := &cobra.Command{
		Use:     "list",
		Short:   "List alert groups.",
		Long:    alertGroupListLong,
		Example: alertGroupListExample,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}
			if err := opts.IO.Validate(); err != nil {
				return err
			}

			filters, err := resolveAlertGroupListFilters(cmd, opts)
			if err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}

			client, namespace, err := loader.LoadOnCallClient(cmd.Context())
			if err != nil {
				return err
			}

			// Rich shape via the OnCall internal API. *OnCallClient always
			// implements RichAlertGroupReader; the type-assert keeps the
			// fallback in place for tests or alternate OnCallAPI
			// implementations that don't speak the internal API.
			reader, ok := client.(RichAlertGroupReader)
			if !ok {
				return listAlertGroupsLegacy(cmd, opts, filters, client, namespace)
			}

			rawItems, pageInfo, err := reader.ListAlertGroupsRaw(cmd.Context(), filters, opts.Limit)
			if err != nil {
				return err
			}

			teams, _ := reader.ResolveTeams(cmd.Context()) // best-effort

			envs := make([]alertGroupEnvelope, 0, len(rawItems))
			for _, item := range rawItems {
				api, rich, err := listAlertGroupRichFromBytes(item, teams)
				if err != nil {
					return err
				}
				env, err := alertGroupRichToEnvelope(rich, decodeOnCallLabels(api), namespace)
				if err != nil {
					return err
				}
				envs = append(envs, env)
			}

			// Truncation state: pageInfo.HasMore is true whenever the
			// fetch stopped at the user's --limit with truncation evidence in
			// hand (a next cursor, or a final page that overshot the limit).
			// The source carries no client-side safety cap, so no cap is
			// passed and --limit 0 always drains: that page is the complete set.
			result := cmdio.PagedList(len(envs), opts.Limit, pageInfo.HasMore, 0)
			// Drained-overshoot case: pagination ended, so the total was
			// genuinely observed — attach it, and the continuation honestly
			// becomes --limit 0. Otherwise the total stays unknown.
			if pageInfo.Total != nil {
				result = result.WithTotal(*pageInfo.Total)
			}
			page, listOpt := alertGroupListPage(cmd, opts, filters, envs, result, true, nil)

			// The envelope is {type, schema_version, metadata, items}; items is
			// [] for an empty result. The table codec reads alertGroupItemsEnvelope.
			if err := cmdio.EncodeList(&opts.IO, cmd.OutOrStdout(), page, alertGroupItemsEnvelope{Items: envs}); err != nil {
				return err
			}

			stderr := cmd.ErrOrStderr()

			// Strict order: warn → note → hint. The limit warn (if any)
			// gets emitted by the upstream branch on the alerts retrieve path;
			// the list path emits only a note (on empty default-filtered
			// result) and hints (filter summary + drill-in / limit suggestion).
			//
			// Empty-result note: when the default
			// filter is in effect (no --all, no --include-child-groups, no
			// explicit --state) AND the result set is empty, surface a note
			// explaining the implicit exclusions so the user knows there may
			// be resolved or child groups they're not seeing.
			if len(envs) == 0 && !opts.All && !opts.IncludeChildGroups && len(opts.States) == 0 {
				emitNote(stderr, "default filter excludes resolved and child groups; pass --all or --include-child-groups to broaden")
			}

			// Truncation hint: the standardized shape shared by all list
			// commands, derived from the metadata and emitted only when the
			// page is partial. The continuation comes from the argv, so filter
			// flags survive.
			opts.IO.EmitListPageHint(stderr, page.Metadata, listOpt)

			// Filter-summary hint (D2 round 17): silent only when --all is
			// passed AND no other filter flag is in effect (the "show me
			// everything, raw" case). De Morgan: !(A && !B) == !A || B.
			if !opts.All || alertGroupListHasExplicitFilter(opts) {
				emitAlertGroupListFilterHint(stderr, stringifyAlertGroupListFilters(opts))
			}

			// Drill-in navigation hints (D2 round 17): always emitted when
			// the result set is non-empty. Use a literal `<id>` placeholder
			// so the agent-mode template stays generic.
			if len(envs) > 0 {
				emitAlertGroupListNavHints(stderr)
			}
			return nil
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// alertGroupListFilterMaxLen caps the rendered filter summary at a generous
// budget so the TTY hint stays readable on a typical terminal width.
const alertGroupListFilterMaxLen = 80

// stringifyAlertGroupListFilters renders the user's effective filter set for
// the alert-groups list filter-summary hint (D2 round 17). Returns a compact,
// comma-joined description suitable for embedding in a single hint line.
//
// When only the implicit defaults are in effect (no flag set, --all not
// passed), returns "default (excludes resolved + child groups)". Explicit
// filters are listed in a stable order: state, team, integration, max-age,
// mine, with-resolution-note, has-related-incident, include-child-groups, all.
// If the rendered summary exceeds alertGroupListFilterMaxLen, falls back to a
// short "<N filters>" summary.
func stringifyAlertGroupListFilters(opts *alertGroupListOpts) string {
	parts := make([]string, 0, 16)
	if len(opts.States) > 0 {
		parts = append(parts, "status="+strings.Join(opts.States, ","))
	}
	if len(opts.Teams) > 0 {
		parts = append(parts, "team="+strings.Join(opts.Teams, ","))
	}
	if len(opts.Integrations) > 0 {
		parts = append(parts, "integration="+strings.Join(opts.Integrations, ","))
	}
	if len(opts.EscalationChains) > 0 {
		parts = append(parts, "escalation-chain="+strings.Join(opts.EscalationChains, ","))
	}
	if len(opts.AcknowledgedBy) > 0 {
		parts = append(parts, "acknowledged-by="+strings.Join(opts.AcknowledgedBy, ","))
	}
	if len(opts.ResolvedBy) > 0 {
		parts = append(parts, "resolved-by="+strings.Join(opts.ResolvedBy, ","))
	}
	if opts.MaxAge != "" {
		parts = append(parts, "max-age="+opts.MaxAge)
	}
	if opts.From != "" {
		parts = append(parts, "from="+opts.From)
	}
	if opts.To != "" {
		parts = append(parts, "to="+opts.To)
	}
	if opts.ResolvedFrom != "" {
		parts = append(parts, "resolved-from="+opts.ResolvedFrom)
	}
	if opts.ResolvedTo != "" {
		parts = append(parts, "resolved-to="+opts.ResolvedTo)
	}
	if opts.Mine {
		parts = append(parts, "mine")
	}
	if opts.WithResolutionNote {
		parts = append(parts, "with-resolution-note")
	}
	if opts.HasRelatedIncident {
		parts = append(parts, "has-related-incident")
	}
	if opts.IncludeChildGroups {
		parts = append(parts, "include-child-groups")
	}
	if opts.All {
		parts = append(parts, "all")
	}

	if len(parts) == 0 {
		// Implicit-defaults state — no flags set, --all not passed.
		return "default (excludes resolved + child groups)"
	}
	out := strings.Join(parts, ", ")
	if len(out) > alertGroupListFilterMaxLen {
		return fmt.Sprintf("%d filters", len(parts))
	}
	// When only defaults are augmented (no --all, no --include-child-groups,
	// no explicit --state), prefix with "default" to make the implicit
	// exclusions visible alongside the active filters.
	if !opts.All && !opts.IncludeChildGroups && len(opts.States) == 0 {
		out = "default + " + out
	}
	return out
}

// alertGroupListHasExplicitFilter reports whether any filter flag besides
// --all is in effect. Used to decide whether the filter-summary hint stays
// silent in the "user passed --all and nothing else" case.
func alertGroupListHasExplicitFilter(opts *alertGroupListOpts) bool {
	return opts.MaxAge != "" ||
		opts.From != "" ||
		opts.To != "" ||
		opts.ResolvedFrom != "" ||
		opts.ResolvedTo != "" ||
		len(opts.States) > 0 ||
		len(opts.Teams) > 0 ||
		len(opts.Integrations) > 0 ||
		len(opts.EscalationChains) > 0 ||
		len(opts.AcknowledgedBy) > 0 ||
		len(opts.ResolvedBy) > 0 ||
		opts.Mine ||
		opts.WithResolutionNote ||
		opts.HasRelatedIncident ||
		opts.IncludeChildGroups
}

// emitAlertGroupListFilterHint emits the filter-summary hint for
// `alert-groups list`. Locked shape (each `hint:`
// line MUST contain a runnable gcx command):
//
//	TTY:    "hint: listing alert groups with filter <stringified>: gcx irm oncall alert-groups list --all"
//	agent:  {"class":"hint","summary":"listing alert groups with filter <stringified>","command":"gcx irm oncall alert-groups list --all"}
//
// Both TTY and agent-mode emissions go through the centralised emitHint
// helper so the channel split is uniform across every
// alert-groups command.
func emitAlertGroupListFilterHint(stderr io.Writer, filterSummary string) {
	emitHint(stderr,
		"listing alert groups with filter "+filterSummary,
		"gcx irm oncall alert-groups list --all")
}

// emitAlertGroupListNavHints emits the two drill-in navigation hints fired
// after `alert-groups list` returns a non-empty result set. Both use the
// literal `<id>` placeholder string so the agent-mode events stay
// template-shaped (the user picks the row).
func emitAlertGroupListNavHints(stderr io.Writer) {
	emitHint(stderr, "drill into a group", "gcx irm oncall alert-groups get <id>")
	emitHint(stderr, "see alerts within a group", "gcx irm oncall alert-groups list-alerts <id>")
}

// emitAlertGroupGetNavHints emits the three post-result drilldown hints
// fired after a successful `alert-groups get <id>`:
//
//   - `gcx alert instances list --rule <uid>`     — pivot to the alert rule's live instances
//   - `gcx resources get dashboards/<uid>`        — pivot to the linked dashboard
//   - `gcx irm oncall alert-groups list-alerts <id>` — pivot to per-alert detail
//
// Each hint is conditional on the corresponding identifier being populated:
// rule.uid drives the first hint, dashboard.uid drives the second; the
// list-alerts hint is unconditional because it always has a valid <id>.
// `omitempty` semantics on the status.links block mean a missing
// rule or dashboard simply suppresses its hint.
func emitAlertGroupGetNavHints(stderr io.Writer, env alertGroupEnvelope, id string) {
	if env.Status.Links != nil && env.Status.Links.Alert != nil && env.Status.Links.Alert.Rule != nil && env.Status.Links.Alert.Rule.UID != "" {
		emitHint(stderr, "inspect live instances of the alert rule",
			"gcx alert instances list --rule "+safeUID(env.Status.Links.Alert.Rule.UID))
	}
	if env.Status.Links != nil && env.Status.Links.Dashboard != nil && env.Status.Links.Dashboard.UID != "" {
		emitHint(stderr, "open the linked dashboard",
			"gcx resources get dashboards/"+safeUID(env.Status.Links.Dashboard.UID))
	}
	emitHint(stderr, "see individual alerts in the group",
		"gcx irm oncall alert-groups list-alerts "+id)
}

// safeUID strips ASCII control characters from server-supplied UIDs before
// embedding them in hint command strings, consistent with the pattern in
// oncall_actions.go. Without this, crafted UIDs (e.g. containing newlines)
// could produce misleading multi-line TTY hint output.
func safeUID(uid string) string {
	return strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, uid)
}

// emitListAlertsLinkHints emits the conditional rule/instance hints fired
// after `alert-groups list-alerts <id>` (D2 round 17) when at least one
// alert in the result set carries a links.alert.rule.uid.
//
// Multi-rule case: first occurrence wins (avoids hint noise from per-rule
// repetition). SLO and dashboard hints intentionally skipped this round —
// SLO is group-level, dashboard pivot syntax is unconfirmed.
func emitListAlertsLinkHints(stderr io.Writer, ruleUID string) {
	if ruleUID == "" {
		return
	}
	safe := safeUID(ruleUID)
	emitHint(stderr, "inspect rule", "gcx alert rules get "+safe)
	emitHint(stderr, "see live instances", "gcx alert instances list --rule "+safe)
}

// listAlertGroupsLegacy is the alternate-implementation fallback (e.g. test
// doubles; not reachable via the production loader today, which always
// returns *OnCallClient — see config.go) that goes through the
// public-API client (which doesn't return the rich shape). The public API
// supports a smaller filter set than the internal API; unsupported filters
// are passed through to the public client which silently ignores them, and
// we surface a `note:` warning here so the user knows.
func listAlertGroupsLegacy(cmd *cobra.Command, opts *alertGroupListOpts, filters alertGroupListFilters, client OnCallAPI, namespace string) error {
	var listOpts []ListOption
	// The public API only understands a lower bound on started_at, so a
	// resolved window contributes its start and the note below owns the rest.
	if filters.StartedAt != nil {
		listOpts = append(listOpts, WithStartedAfter(filters.StartedAt.From.UTC()))
	}
	if len(filters.Statuses) > 0 {
		listOpts = append(listOpts, WithStatuses(filters.Statuses...))
	}
	if len(filters.Teams) > 0 {
		listOpts = append(listOpts, WithTeams(filters.Teams...))
	}
	if len(filters.Integrations) > 0 {
		listOpts = append(listOpts, WithIntegrations(filters.Integrations...))
	}
	if opts.Limit > 0 {
		// Over-fetch by one: the public API has no more-pages signal, so a
		// spare item is the cheap proof that the page is partial — without
		// draining the source just to count it. --limit 0 keeps draining
		// fully on this path (no safety cap here) and stays metadata-free.
		listOpts = append(listOpts, WithLimit(opts.Limit+1))
	}

	// Surface unsupported-filter warnings once at the command edge — the
	// public API doesn't speak is_root, mine, with_resolution_note,
	// has_related_incident, the escalation_chain / acknowledged_by /
	// resolved_by option filters, or either daterange's upper bound. Honor
	// what we can and tell the user about the rest.
	var unsupported []string
	if filters.IsRoot != nil {
		unsupported = append(unsupported, "is_root (root-only / include-child-groups)")
	}
	if filters.Mine {
		unsupported = append(unsupported, "--mine")
	}
	if filters.WithResolutionNote {
		unsupported = append(unsupported, "--with-resolution-note")
	}
	if filters.HasRelatedIncident {
		unsupported = append(unsupported, "--has-related-incident")
	}
	if len(filters.EscalationChains) > 0 {
		unsupported = append(unsupported, "--escalation-chain")
	}
	if len(filters.AcknowledgedBy) > 0 {
		unsupported = append(unsupported, "--acknowledged-by")
	}
	if len(filters.ResolvedBy) > 0 {
		unsupported = append(unsupported, "--resolved-by")
	}
	// --from's lower bound survives as started_after above; the upper bound
	// and the whole resolved_at window have no public-API equivalent.
	if opts.To != "" {
		unsupported = append(unsupported, "--to")
	}
	if opts.ResolvedFrom != "" {
		unsupported = append(unsupported, "--resolved-from")
	}
	if opts.ResolvedTo != "" {
		unsupported = append(unsupported, "--resolved-to")
	}
	var warnings []string
	if len(unsupported) > 0 {
		// Centralised note emission. Agent mode renders
		// JSONL with typed `class`; TTY renders dim plain text. Direct
		// fmt.Fprintf is forbidden because it would bypass the class split.
		note := "SA-token mode uses the OnCall public API which does not honor: " + strings.Join(unsupported, ", ")
		emitNote(cmd.ErrOrStderr(), note)
		warnings = []string{note}
	}

	items, err := client.ListAlertGroups(cmd.Context(), listOpts...)
	if err != nil {
		return err
	}
	// A spare (limit+1) row proves more data exists; Total stays unknown —
	// the source was not drained.
	items, result := cmdio.OverFetchedList(items, opts.Limit)
	// SA-token mode doesn't get the rich shape (no internal API access). The
	// envelope type is the same — most status fields stay empty (omitempty);
	// only AlertsCount/Status (decoded) are populated from the public payload.
	envs := make([]alertGroupEnvelope, 0, len(items))
	for _, item := range items {
		state := ""
		if n, ok := item.Status.(float64); ok {
			s := int(n)
			state = decodeAlertGroupState(&s)
		}
		envs = append(envs, alertGroupEnvelope{
			APIVersion: APIVersion,
			Kind:       "AlertGroup",
			Metadata: k8sMetadata{
				Name:              item.PK,
				Namespace:         namespace,
				CreationTimestamp: item.StartedAt,
			},
			Status: AlertGroupStatus{
				State:       state,
				AlertsCount: item.AlertsCount,
			},
		})
	}
	// Emit the gcx.list page on every list path, including the
	// alternate-implementation fallback (e.g. test doubles; not reachable
	// via the production loader today). The filters the public API ignores
	// are named in metadata.warnings, not in filters.applied.
	page, listOpt := alertGroupListPage(cmd, opts, filters, envs, result, false, warnings)
	if err := cmdio.EncodeList(&opts.IO, cmd.OutOrStdout(), page, alertGroupItemsEnvelope{Items: envs}); err != nil {
		return err
	}
	opts.IO.EmitListPageHint(cmd.ErrOrStderr(), page.Metadata, listOpt)
	return nil
}

// alertGroupFilterFlags returns the flags that filter the list. The internal
// API honors them all. The public API takes statuses, teams, integrations and
// a lower bound on started_at and ignores the rest, so the rest never count as
// applied. --include-child-groups is a filter flag on the internal API because
// its default (false) narrows the list to root groups; --all and --limit are
// not filters.
func alertGroupFilterFlags(rich bool) []string {
	if !rich {
		return []string{"state", "team", "integration", "from", "max-age"}
	}
	return []string{
		"state", "team", "integration", "escalation-chain", "acknowledged-by", "resolved-by",
		"from", "to", "max-age", "resolved-from", "resolved-to",
		"mine", "with-resolution-note", "has-related-incident", "include-child-groups",
	}
}

// alertGroupListPage builds the gcx.list page. filters.applied holds the
// effective filters: the status default and the root-only default narrow the
// list even when no flag was typed (RFC D8), and a false bool flag narrows
// nothing.
func alertGroupListPage(cmd *cobra.Command, opts *alertGroupListOpts, filters alertGroupListFilters, envs []alertGroupEnvelope, result cmdio.ListResult, rich bool, warnings []string) (cmdio.ListPage[alertGroupEnvelope], cmdio.ListOptions) {
	applied := map[string]any{}
	if len(filters.Statuses) > 0 {
		names := make([]string, 0, len(filters.Statuses))
		for _, s := range filters.Statuses {
			names = append(names, decodeAlertGroupState(&s))
		}
		applied["--state"] = names
	}
	// The root-only default (is_root) is expressed through its flag:
	// --include-child-groups is false while the list is narrowed to root groups.
	rootOnly := rich && filters.IsRoot != nil && *filters.IsRoot
	if rootOnly {
		applied["--include-child-groups"] = false
	}
	listOpt := cmdio.ListOptions{FilterFlags: alertGroupFilterFlags(rich), Applied: applied, Warnings: warnings}
	page := cmdio.NewListPage(envs, result, cmd.Flags(), listOpt)
	for flag, on := range map[string]bool{"--mine": opts.Mine, "--with-resolution-note": opts.WithResolutionNote, "--has-related-incident": opts.HasRelatedIncident, "--include-child-groups": rootOnly} {
		if !on {
			delete(page.Metadata.Filters.Applied, flag)
		}
	}
	return page, listOpt
}

// alertGroupListPerPageMax bounds the per-page request size sent to the
// internal API. Conservative — keeps individual round trips small while still
// fitting the default limit (50) into a single request.
const alertGroupListPerPageMax = 100

// alertGroupPageInfo reports how a paginated alert-group fetch ended.
type alertGroupPageInfo struct {
	// HasMore is true when items beyond the returned page exist: the fetch
	// stopped at the caller's limit with the server reporting a next cursor,
	// or the in-hand items of the final page exceeded the limit and were
	// trimmed. Always false for limit == 0, which drains every page.
	HasMore bool
	// Total is the observed size of the complete result set. It is set only
	// when the source was fully drained (pagination ended with no next
	// cursor) yet more items were in hand than the bound allowed — the one
	// case where the loop actually observes the full count. Nil means
	// unknown; never a guess.
	Total *int
}

// listAlertGroupsRaw issues the paginated GET against alertgroups/?... and
// returns the per-item raw JSON for downstream rich conversion plus page
// info describing how the fetch ended (see alertGroupPageInfo).
//
// limit semantics:
//   - limit > 0  → fetch up to `limit` items; perpage=min(limit, perPageMax).
//   - limit == 0 → fetch every page, following `next` cursors to exhaustion.
//
// There is no client-side ceiling: `--limit 0` genuinely means all
// (grafana/gcx#1157). Callers that need a bound pass one as `limit` —
// resolveBulkTargets (oncall_actions.go) passes alertGroupBulkTargetCap so a
// bulk mutation sweep stays bounded.
//
// HasMore is true whenever the fetch stopped at the caller's limit with
// truncation evidence in hand: the stopping page reported a non-empty `next`
// cursor, or the in-hand items exceeded the limit (a final overshooting page
// proves truncation even without a cursor). It stays false when the server's
// pagination ends at or before the limit, and always at limit == 0. Nothing
// is silenced here; each caller decides how to surface the page info. The
// list command emits the gcx.list metadata plus stderr hints; resolveBulkTargets
// discards it, so a bounded bulk-by-filter sweep is still silent.
func listAlertGroupsRaw(ctx context.Context, c *OnCallClient, filters alertGroupListFilters, limit int) ([]json.RawMessage, alertGroupPageInfo, error) {
	params := url.Values{}
	if w := filters.StartedAt; w != nil {
		params.Set("started_at", w.encode())
	}
	if w := filters.ResolvedAt; w != nil {
		params.Set("resolved_at", w.encode())
	}
	for _, s := range filters.Statuses {
		params.Add("status", strconv.Itoa(s))
	}
	if filters.IsRoot != nil {
		if *filters.IsRoot {
			params.Set("is_root", "true")
		} else {
			params.Set("is_root", "false")
		}
	}
	for _, t := range filters.Teams {
		params.Add("team", t)
	}
	for _, i := range filters.Integrations {
		params.Add("integration", i)
	}
	for _, e := range filters.EscalationChains {
		params.Add("escalation_chain", e)
	}
	for _, u := range filters.AcknowledgedBy {
		params.Add("acknowledged_by", u)
	}
	for _, u := range filters.ResolvedBy {
		params.Add("resolved_by", u)
	}
	if filters.Mine {
		params.Set("mine", "true")
	}
	if filters.WithResolutionNote {
		params.Set("with_resolution_note", "true")
	}
	if filters.HasRelatedIncident {
		params.Set("has_related_incident", "true")
	}

	// perpage: the OnCall internal API uses `perpage` (NOT page_size, which is
	// silently ignored). We set it only on the first request — the cursor URL
	// echoed in `next` already encodes perpage for follow-up pages.
	perPage := alertGroupListPerPageMax
	if limit > 0 {
		perPage = min(limit, alertGroupListPerPageMax)
	}
	params.Set("perpage", strconv.Itoa(perPage))

	path := alertGroupsPath + "?" + params.Encode()

	var (
		out  []json.RawMessage
		next = path
		info alertGroupPageInfo
	)
	for next != "" {
		resp, err := c.DoRequest(ctx, http.MethodGet, next, nil)
		if err != nil {
			return nil, alertGroupPageInfo{}, fmt.Errorf("irm: list alert groups: %w", err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, alertGroupPageInfo{}, err
		}
		if resp.StatusCode != http.StatusOK {
			return nil, alertGroupPageInfo{}, fmt.Errorf("irm: list alert groups: HTTP %d: %s", resp.StatusCode, string(body))
		}
		var page struct {
			Results []json.RawMessage `json:"results"`
			Next    *string           `json:"next"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, alertGroupPageInfo{}, fmt.Errorf("irm: decode alert groups: %w", err)
		}
		out = append(out, page.Results...)
		pageNext := ""
		if page.Next != nil {
			pageNext = *page.Next
		}
		// limit is the only bound on `out`; limit == 0 is unbounded, so this
		// block never fires and the walk runs until the cursors are exhausted.
		if limit > 0 && len(out) >= limit {
			// Truncation evidence comes from either signal: the stopping page
			// reported a next cursor, or the final page overshot the limit and
			// in-hand items are about to be dropped. Evaluate BEFORE trimming.
			info.HasMore = pageNext != "" || len(out) > limit
			if pageNext == "" && len(out) > limit {
				// Pagination ended naturally, so the source was fully drained
				// and the total is genuinely observed — not a guess.
				total := len(out)
				info.Total = &total
			}
			out = out[:limit]
			break
		}
		if pageNext == "" {
			break
		}
		np, err := ExtractNextPath(pageNext)
		if err != nil {
			return nil, alertGroupPageInfo{}, err
		}
		// An unbounded drain trusts the server to advance; a cursor that
		// points back at the page we just fetched would otherwise spin
		// forever. Stop instead — the items in hand are what the server gave.
		if np == next {
			break
		}
		next = np
	}

	// The caller decides how to surface the page info (gcx.list metadata + hints)
	// based on its own --limit semantics.
	return out, info, nil
}

func parseDuration(s string) (time.Duration, error) {
	if days, ok := strings.CutSuffix(s, "d"); ok && days != "" {
		// Atoi, not Sscanf, so trailing text such as "7dd" is an error
		// instead of being dropped.
		if n, err := strconv.Atoi(days); err == nil {
			if n <= 0 || n > int(math.MaxInt64/int64(24*time.Hour)) {
				return 0, fmt.Errorf("invalid duration %q: day count out of range", s)
			}
			return time.Duration(n) * 24 * time.Hour, nil
		}
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, err
	}
	// A zero or negative age would build an empty or inverted started-at
	// window (from after to), so bulk verbs and list filters would match
	// nothing instead of reporting the bad flag.
	if d <= 0 {
		return 0, fmt.Errorf("invalid duration %q: must be greater than zero", s)
	}
	return d, nil
}

// formatRelativeAge renders a timestamp as a compact "Nh ago" / "Nd ago" string
// for the STARTED column on alert-groups list and list-alerts. Empty/zero/
// unparseable input yields "-" so the column never renders empty cells.
func formatRelativeAge(ts string) string {
	if ts == "" {
		return "-"
	}
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		// OnCall sometimes serializes without a trailing Z — try a couple of
		// fallback layouts before giving up.
		for _, layout := range []string{"2006-01-02T15:04:05.999999Z", "2006-01-02T15:04:05Z", "2006-01-02T15:04:05"} {
			if tt, e := time.Parse(layout, ts); e == nil {
				t = tt
				err = nil
				break
			}
		}
		if err != nil {
			return "-"
		}
	}
	return cmdio.RelativeAge(time.Since(t).Abs())
}

// alertCollapseKey returns the de-duplication key for an alert envelope:
// the Alertmanager fingerprint (status.links.alert.instance.id) when
// present (== hash of the alert's labels per AM semantics, so collapsing
// by fingerprint is equivalent to collapsing by sorted-labels equality);
// otherwise the canonical sorted-labels rendering of the dimensions block,
// otherwise the alert's own metadata.name (so alerts with no fingerprint
// AND no dimensions stay distinct rows — the natural fallback).
func alertCollapseKey(env alertEnvelope) string {
	if env.Status.Links != nil && env.Status.Links.Alert != nil && env.Status.Links.Alert.Instance != nil {
		if id := env.Status.Links.Alert.Instance.ID; id != "" {
			return "fp:" + id
		}
	}
	if env.Status.Dimensions != nil && len(env.Status.Dimensions.Labels) > 0 {
		return "dim:" + canonicalLabelKey(env.Status.Dimensions.Labels)
	}
	// Distinct metadata.name → distinct row. Prefix avoids collisions with
	// the fp: / dim: namespaces.
	return "id:" + env.Metadata.Name
}

// applyAlertCollapse implements the alert-group RFC §6 collapse semantics for
// `alert-groups list-alerts`. With history=false (default), groups stored
// alerts by alertCollapseKey; emits one envelope per unique key with
// status.occurrences = count within that group; preserves the first-seen
// envelope's metadata/spec/status for the row. With history=true, every
// stored alert keeps its own row and occurrences=1.
//
// The collapse is uniform across -o table / -o yaml / -o json (it's a
// behaviour mode, not an output mode).
func applyAlertCollapse(envs []alertEnvelope, history bool) []alertEnvelope {
	if history {
		out := make([]alertEnvelope, len(envs))
		for i, env := range envs {
			env.Status.Occurrences = 1
			out[i] = env
		}
		return out
	}
	if len(envs) == 0 {
		return envs
	}
	type slot struct {
		idx int
		env alertEnvelope
	}
	order := make([]string, 0, len(envs))
	bucket := make(map[string]*slot, len(envs))
	for _, env := range envs {
		key := alertCollapseKey(env)
		if s, ok := bucket[key]; ok {
			s.env.Status.Occurrences++
			continue
		}
		s := &slot{idx: len(order), env: env}
		s.env.Status.Occurrences = 1
		bucket[key] = s
		order = append(order, key)
	}
	out := make([]alertEnvelope, 0, len(order))
	for _, k := range order {
		out = append(out, bucket[k].env)
	}
	return out
}

// alertGroupGetRichOpts wires up `alert-groups get <id>` with the codec
// contract: `text` (single-row table) is the TTY default; `agents` flips
// in via the shared mechanism in agent mode; `yaml`, `json`, `agents`, and
// `wide` are selectable via `-o`. format.NewOrderedYAMLCodec()
// preserves the rich-type Go struct field declaration order under -o yaml.
type alertGroupGetRichOpts struct {
	IO         cmdio.Options
	IncludeRaw bool
}

func (o *alertGroupGetRichOpts) setup(flags *pflag.FlagSet) {
	// Register the table codec so `get` renders the same
	// single-row layout as `list` and call DefaultFormat("table") — uniform
	// with the CRUD-data-command default model in DESIGN.md.
	// The codec.Encode method accepts a single `alertGroupEnvelope` value as
	// well as the list envelope shapes (see alertGroupTableCodec.Encode).
	o.IO.RegisterCustomCodec("table", &alertGroupTableCodec{})
	o.IO.RegisterCustomCodec("wide", &alertGroupTableCodec{Wide: true})
	// Stable yaml key order via format.NewOrderedYAMLCodec().
	o.IO.RegisterCustomCodec("yaml", format.NewOrderedYAMLCodec())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
	flags.BoolVar(&o.IncludeRaw, "include-raw", false, "Include the unprocessed Alertmanager-shape payload under status.raw (hidden by default; the curated status.{target,links,...} blocks are the promoted view of the same data)")
}

// Validate is a stub to satisfy the CONTRIBUTING.md options-pattern
// opts/setup/Validate/constructor quartet. The flag set has no cross-field
// invariants beyond what opts.IO.Validate() already enforces.
func (o *alertGroupGetRichOpts) Validate() error { return nil }

func newAlertGroupGetRichCommand(loader OnCallConfigLoader) *cobra.Command {
	opts := &alertGroupGetRichOpts{}
	cmd := &cobra.Command{
		Use:   "get <id>",
		Short: "Get an alert group by ID.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			ctx := cmd.Context()
			client, namespace, err := loader.LoadOnCallClient(ctx)
			if err != nil {
				return err
			}
			reader, ok := client.(RichAlertGroupReader)
			if !ok {
				return errors.New("alert-groups get requires the OAuth plugin proxy; SA-token mode does not support rich operations")
			}

			rich, err := reader.GetAlertGroupRich(ctx, args[0])
			if err != nil {
				return err
			}
			if !opts.IncludeRaw {
				rich.Status.Raw = nil
			}
			// Labels are not available on the get path (GetAlertGroupRich does
			// not return the raw *alertGroupAPI). Pass nil so metadata.labels is
			// omitted (omitempty); the curated status block carries the data.
			env, err := alertGroupRichToEnvelope(rich, nil, namespace)
			if err != nil {
				return err
			}
			if err := opts.IO.Encode(cmd.OutOrStdout(), env); err != nil {
				return err
			}
			// Post-result drilldown hints on success.
			// Three pivots (alert rule, dashboard, per-alert detail), each
			// filled with the actual identifiers from the result. Hints are
			// only emitted when the corresponding identifier is populated —
			// omitempty everywhere keeps the JSON honest —
			// so the same omission logic applies to hints.
			emitAlertGroupGetNavHints(cmd.ErrOrStderr(), env, args[0])
			return nil
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

type alertGroupListAlertsOpts struct {
	listOpts

	Slim       bool
	Limit      int
	IncludeRaw bool
	History    bool
}

func (o *alertGroupListAlertsOpts) setup(flags *pflag.FlagSet) {
	o.listOpts.setup(flags, "alerts")
	o.IO.RegisterCustomCodec("yaml", format.NewOrderedYAMLCodec())
	flags.BoolVar(&o.Slim, "slim", false, "Skip per-alert retrieval; emit only metadata + alert-group back-pointer")
	flags.IntVar(&o.Limit, "limit", alertGroupsListAlertsCap, "Cap on number of alerts retrieved (0 = no cap)")
	flags.BoolVar(&o.IncludeRaw, "include-raw", false, "Include the unprocessed Alertmanager-shape payload under status.raw on each alert (hidden by default; status.{dimensions,links,...} are the promoted view of the same data)")
	flags.BoolVar(&o.History, "history", false, "Opt out of collapse: emit every stored Alert as its own row with status.occurrences=1 (default behaviour collapses re-fires by alert label set)")
}

// Validate is a stub to satisfy the CONTRIBUTING.md options-pattern
// opts/setup/Validate/constructor quartet. The flag set has no cross-field
// invariants beyond what opts.IO.Validate() already enforces.
func (o *alertGroupListAlertsOpts) Validate() error { return nil }

func newAlertGroupListAlertsCommand(loader OnCallConfigLoader) *cobra.Command {
	opts := &alertGroupListAlertsOpts{}
	cmd := &cobra.Command{
		Use:   "list-alerts <alert-group-id>",
		Short: "List individual alerts for an alert group.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			ctx := cmd.Context()
			groupID := args[0]

			client, namespace, err := loader.LoadOnCallClient(ctx)
			if err != nil {
				return err
			}
			stderr := cmd.ErrOrStderr()
			reader, ok := client.(RichAlertGroupReader)
			if !ok {
				// Fall back to the slim public-API alerts list — no rich shape.
				items, err := client.ListAlerts(ctx, groupID)
				if err != nil {
					return err
				}
				envs := make([]alertEnvelope, 0, len(items))
				for _, item := range items {
					envs = append(envs, alertEnvelope{
						APIVersion: APIVersion,
						Kind:       "Alert",
						Metadata: k8sMetadata{
							Name:              item.ID,
							Namespace:         namespace,
							CreationTimestamp: item.CreatedAt,
						},
						Spec: AlertSpec{AlertGroupID: groupID},
					})
				}
				return opts.IO.Encode(cmd.OutOrStdout(), alertItemsEnvelope{Items: envs})
			}

			limit := opts.Limit
			ids, total, err := reader.ListAlertIDs(ctx, groupID, limit)
			if err != nil {
				return err
			}
			if limit > 0 && len(ids) > limit {
				ids = ids[:limit]
			}
			if limit > 0 && total > len(ids) {
				// Warn class on stderr; agent mode renders
				// JSONL with typed `class`, TTY renders dim plain text.
				emitWarn(stderr,
					fmt.Sprintf("retrieved %d of %d alerts; pass `--limit 0` to fetch all", len(ids), total))
			}

			if opts.Slim {
				envs := make([]alertEnvelope, 0, len(ids))
				for _, id := range ids {
					envs = append(envs, slimAlertEnvelope(id, groupID, namespace))
				}
				return opts.IO.Encode(cmd.OutOrStdout(), alertItemsEnvelope{Items: envs})
			}

			envs, err := fetchAlertsRichConcurrent(ctx, reader, ids, groupID, namespace, opts.IncludeRaw)
			if err != nil {
				return err
			}

			// Collapse semantics (alert-group RFC §6 + brief A2): default mode groups
			// stored alerts by their AM fingerprint (== hash of labels) and
			// emits one row per unique label set with occurrences=N. With
			// --history the collapse is bypassed: every stored alert is its
			// own row with occurrences=1.
			envs = applyAlertCollapse(envs, opts.History)

			if err := opts.IO.Encode(cmd.OutOrStdout(), alertItemsEnvelope{Items: envs}); err != nil {
				return err
			}

			// Conditional rule-pivot hints (D2 round 17). Emit when the
			// result set carries at least one rule UID; first occurrence
			// wins so multi-rule groups don't produce hint noise.
			emitListAlertsLinkHints(cmd.ErrOrStderr(), firstAlertRuleUID(envs))
			return nil
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// slimAlertEnvelope builds a typed envelope for an alert without the rich
// status block — used for `--slim` output that skips the N+1 fetch.
func slimAlertEnvelope(id, groupID, namespace string) alertEnvelope {
	return alertEnvelope{
		APIVersion: APIVersion,
		Kind:       "Alert",
		Metadata: k8sMetadata{
			Name:      id,
			Namespace: namespace,
		},
		Spec: AlertSpec{AlertGroupID: groupID},
	}
}

// fetchAlertsRichConcurrent fans out alert retrieves with bounded concurrency.
// On error from any single retrieve, the function aborts and returns the first error.
func fetchAlertsRichConcurrent(ctx context.Context, c RichAlertGroupReader, ids []string, groupID, namespace string, includeRaw bool) ([]alertEnvelope, error) {
	results := make([]alertEnvelope, len(ids))

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(alertGroupsListAlertsConcurrency)
	for i, id := range ids {
		g.Go(func() error {
			api, rich, err := c.GetAlertRich(gctx, id)
			if err != nil {
				return fmt.Errorf("alert %s: %w", id, err)
			}
			if !includeRaw {
				rich.Status.Raw = nil
			}
			env, err := alertRichToEnvelope(api, rich, groupID, namespace)
			if err != nil {
				return err
			}
			results[i] = env
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return results, nil
}

// (Action-verb wiring lives in oncall_actions.go: every mutating verb on
// `alert-groups` goes through newActionVerbCommand against a verbConfig.)

// ---------------------------------------------------------------------------
// list-final-shifts command (mounted under schedules)
// ---------------------------------------------------------------------------

type finalShiftsOpts struct {
	IO       cmdio.Options
	Start    string
	End      string
	Timezone string
}

func (o *finalShiftsOpts) setup(flags *pflag.FlagSet) {
	today := time.Now().Format("2006-01-02")
	endDate := time.Now().AddDate(0, 0, 7).Format("2006-01-02")
	o.Start = today
	o.End = endDate

	cmdio.RegisterTable(&o.IO, finalShiftTable())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
	flags.StringVar(&o.Start, "start", o.Start, "Start date (YYYY-MM-DD)")
	flags.StringVar(&o.End, "end", o.End, "End date (YYYY-MM-DD)")
	flags.StringVar(&o.Timezone, "timezone", "",
		"IANA timezone for the shift boundaries (default: the timezone of the schedule, else UTC)")
}

// Validate rejects "Local", the name that Go gives the zone of the host when
// TZ is unset. That name is the value which issue #1185 reports, and the API
// answers it with "Invalid timezone".
//
// Validate does not check the name against the tz database. time.LoadLocation
// reads that database from the host, and the binary embeds no copy of it, so
// the check rejects every real IANA name on Windows and inside a minimal
// container image. The API adjudicates the name instead.
func (o *finalShiftsOpts) Validate() error {
	if err := o.IO.Validate(); err != nil {
		return err
	}
	if o.Timezone == "Local" {
		return errors.New(`invalid --timezone "Local": expected an IANA name such as Europe/Amsterdam`)
	}
	return nil
}

// resolveTimezone picks the timezone that the final-shifts request carries.
// The API rejects the Go local-zone name ("Local"), so the command never
// derives the value from the clock of the host: the flag wins, then the
// timezone of the schedule, then UTC.
//
// The API renders every shift boundary in this zone, so a fallback to UTC
// moves the timestamps that the caller reads. resolveTimezone therefore writes
// a warning to stderr when it cannot read the timezone of the schedule.
func resolveTimezone(ctx context.Context, client OnCallAPI, stderr io.Writer, flagValue, scheduleID string) string {
	if flagValue != "" {
		return flagValue
	}
	schedule, err := client.GetSchedule(ctx, scheduleID)
	switch {
	case err != nil:
		emitWarn(stderr, fmt.Sprintf("cannot read the timezone of schedule %s (%v); the shift boundaries use UTC", scheduleID, err))
	case schedule == nil || schedule.TimeZone == "":
		emitWarn(stderr, fmt.Sprintf("schedule %s declares no timezone; the shift boundaries use UTC", scheduleID))
	default:
		return schedule.TimeZone
	}
	return "UTC"
}

// newScheduleListFinalShiftsCommand builds `schedules list-final-shifts
// <schedule-id>`: a parent-scoped collection addressed by the schedule's ID
// whose members have no ID of their own, so it takes the operation-subject
// compound spelling.
func newScheduleListFinalShiftsCommand(loader OnCallConfigLoader) *cobra.Command {
	opts := &finalShiftsOpts{}
	cmd := &cobra.Command{
		Use:   "list-final-shifts <schedule-id>",
		Short: "List final shifts for a schedule.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}

			client, _, err := loader.LoadOnCallClient(cmd.Context())
			if err != nil {
				return err
			}

			startDate, err := time.Parse("2006-01-02", opts.Start)
			if err != nil {
				return fmt.Errorf("invalid --start date %q: expected YYYY-MM-DD", opts.Start)
			}
			endDate, err := time.Parse("2006-01-02", opts.End)
			if err != nil {
				return fmt.Errorf("invalid --end date %q: expected YYYY-MM-DD", opts.End)
			}
			days := int(endDate.Sub(startDate).Hours()/24) + 1
			if days < 1 {
				return errors.New("--end must be after --start")
			}

			tz := resolveTimezone(cmd.Context(), client, cmd.ErrOrStderr(), opts.Timezone, args[0])
			result, err := client.ListFilterEvents(cmd.Context(), args[0], tz, opts.Start, days)
			if err != nil {
				return err
			}

			// Initialized (not nil) so an empty window encodes as [] — never
			// null — for predictable agent-side parsing.
			shifts := []FlatShift{}
			for _, event := range result.Events {
				if event.IsGap {
					continue
				}
				for _, user := range event.Users {
					shifts = append(shifts, FlatShift{
						UserPK:       user.PK,
						UserEmail:    user.Email,
						UserUsername: user.DisplayName,
						ShiftStart:   event.Start,
						ShiftEnd:     event.End,
					})
				}
			}

			return opts.IO.Encode(cmd.OutOrStdout(), shifts)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// ---------------------------------------------------------------------------
// users command: list, get, current
// ---------------------------------------------------------------------------

type usersCurrentOpts struct {
	IO cmdio.Options
}

func (o *usersCurrentOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
}

func newUsersCommand(loader OnCallConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "users",
		Short:   "Manage OnCall users.",
		Aliases: []string{"user"},
	}

	cmd.AddCommand(
		newListSubcommand(loader, "users", "User", "List OnCall users.", "pk",
			func(ctx context.Context, c OnCallAPI) ([]User, error) { return c.ListUsers(ctx) },
			func(ctx context.Context, c OnCallAPI, name string) (*User, error) { return c.GetUser(ctx, name) }),
		newGetSubcommand(loader, "Get a user by ID.",
			func(ctx context.Context, c OnCallAPI, name string) (*User, error) { return c.GetUser(ctx, name) }),
		newUsersCurrentCommand(loader),
	)

	return cmd
}

func newUsersCurrentCommand(loader OnCallConfigLoader) *cobra.Command {
	opts := &usersCurrentOpts{}
	cmd := &cobra.Command{
		Use:   "current",
		Short: "Get the current user.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}

			client, _, err := loader.LoadOnCallClient(cmd.Context())
			if err != nil {
				return err
			}

			user, err := client.GetCurrentUser(cmd.Context())
			if err != nil {
				return err
			}

			return opts.IO.Encode(cmd.OutOrStdout(), user)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// ---------------------------------------------------------------------------
// escalate command (uses internal API direct_paging endpoint)
// ---------------------------------------------------------------------------

type escalateOpts struct {
	IO            cmdio.Options
	Title         string
	Message       string
	Team          string
	UserIDs       []string
	Important     bool
	IncidentID    string
	incidentIDSet bool
}

func (o *escalateOpts) setup(flags *pflag.FlagSet) {
	// `text` is the human default but the global registry has no built-in text
	// codec, so it must be registered explicitly — otherwise the default format
	// fails IO.Validate(). yaml uses the stable-key-order codec to match the
	// sibling oncall mutation commands; json/agents are built-in.
	o.IO.RegisterCustomCodec("text", &escalationTextCodec{})
	o.IO.RegisterCustomCodec("yaml", format.NewOrderedYAMLCodec())
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
	flags.StringVar(&o.Title, "title", "", "Title of the escalation (required)")
	flags.StringVar(&o.Message, "message", "", "Message for the escalation")
	flags.StringVar(&o.Team, "team", "", "Team ID")
	flags.StringSliceVar(&o.UserIDs, "user-ids", nil, "User IDs (comma-separated)")
	flags.BoolVar(&o.Important, "important", false, "Mark as important")
	flags.StringVar(&o.IncidentID, "incident-id", "", "Incident ID to associate with the page (optional, must not be blank when set)")
}

func (o *escalateOpts) Validate() error {
	if strings.TrimSpace(o.Title) == "" {
		return &gcxerrors.UsageError{
			Message:     `--title is required and must not be blank. Provide a title, for example --title "Database outage".`,
			Suggestions: []string{"See examples: gcx irm oncall escalate --help"},
		}
	}
	o.IncidentID = strings.TrimSpace(o.IncidentID)
	if o.incidentIDSet && o.IncidentID == "" {
		return &gcxerrors.UsageError{
			Message:     "--incident-id must not be blank: provide an incident ID or omit the flag to page without linking an incident",
			Suggestions: []string{"Find incident IDs: gcx irm incidents list"},
		}
	}
	return nil
}

func newEscalateCommand(loader OnCallConfigLoader) *cobra.Command {
	opts := &escalateOpts{}
	cmd := &cobra.Command{
		Use:   "escalate",
		Short: "Create a direct escalation.",
		Long: `Page users or a team. Use --incident-id to associate the page with an existing incident.
Incident participants, timeline activity, and context update asynchronously;
do not repeat a successful page while waiting for those updates.`,
		Example: `  # Page a user
  gcx irm oncall escalate --title "Database outage" --user-ids U123

  # Page a team for an incident (IDs: gcx irm incidents list)
  gcx irm oncall escalate --title "Database outage" --team T123 --incident-id 4

  # Send an important page to multiple users for an incident
  gcx irm oncall escalate --title "Database outage" --user-ids U123,U456 --important --incident-id 4`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.incidentIDSet = cmd.Flags().Changed("incident-id")
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			if err := opts.Validate(); err != nil {
				return err
			}

			client, _, err := loader.LoadOnCallClient(cmd.Context())
			if err != nil {
				return err
			}

			// Build internal API input with per-user importance.
			var users []UserReference
			for _, uid := range opts.UserIDs {
				users = append(users, UserReference{
					ID:        uid,
					Important: opts.Important,
				})
			}

			input := DirectPagingInput{
				Title:                   opts.Title,
				Message:                 opts.Message,
				Team:                    opts.Team,
				Users:                   users,
				ImportantTeamEscalation: opts.Important,
				IncidentID:              opts.IncidentID,
			}

			result, err := client.CreateDirectPaging(cmd.Context(), input)
			if err != nil {
				return err
			}

			// Emit through the codec system so json/yaml/agents modes get a
			// structured document; the text codec renders the human one-liner.
			res := escalationResult{
				AlertGroupID: result.AlertGroupID,
				Title:        opts.Title,
			}
			return opts.IO.Encode(cmd.OutOrStdout(), res)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// escalationResult is the structured output of `escalate`: the alert group ID
// created by the direct paging call, plus the title for context. Emitted via
// the codec system so json/yaml/agents modes produce a structured document.
type escalationResult struct {
	AlertGroupID string `json:"alertGroupId"`
	Title        string `json:"title,omitempty"`
}

// escalationTextCodec renders escalationResult as the human one-line summary.
// Registered as `-o text` (the default). Output-only: decoding is unsupported.
type escalationTextCodec struct{}

func (c *escalationTextCodec) Format() format.Format { return format.Format("text") }

func (c *escalationTextCodec) Encode(w io.Writer, v any) error {
	r, ok := v.(escalationResult)
	if !ok {
		return fmt.Errorf("text codec: unsupported value type %T (expected escalationResult)", v)
	}
	_, err := fmt.Fprintf(w, "Direct escalation created with alert group ID: %s\n", r.AlertGroupID)
	return err
}

func (c *escalationTextCodec) Decode(_ io.Reader, _ any) error {
	return errors.New("text format does not support decoding")
}

// ---------------------------------------------------------------------------
// itemsToUnstructured + FinalShift table codec
// ---------------------------------------------------------------------------

func itemsToUnstructured[T any](items []T, kind, idField, namespace string) ([]unstructured.Unstructured, error) {
	objs := make([]unstructured.Unstructured, 0, len(items))
	for _, item := range items {
		data, err := json.Marshal(item)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal %s: %w", kind, err)
		}

		var m map[string]any
		if err := json.Unmarshal(data, &m); err != nil {
			return nil, fmt.Errorf("failed to unmarshal %s: %w", kind, err)
		}

		id := ""
		if v, ok := m[idField]; ok {
			id = fmt.Sprint(v)
		}
		delete(m, idField)

		obj := unstructured.Unstructured{Object: map[string]any{
			"apiVersion": APIVersion,
			"kind":       kind,
			"metadata": map[string]any{
				"name":      id,
				"namespace": namespace,
			},
			"spec": m,
		}}
		objs = append(objs, obj)
	}
	return objs, nil
}

// decodeOnCallLabels extracts the OnCall app's user-set labels[] off the alert
// group payload and returns them as a {key: value} map for inclusion under
// metadata.labels. Returns nil when no usable labels are present.
//
// The OnCall internal API serializes labels as `[{"key": {...}, "value": {...}}, ...]`
// where each side is itself an object — we accept either string or {name|repr|id}
// nested forms as the value to be friendly to schema variation.
func decodeOnCallLabels(api *alertGroupAPI) map[string]any {
	if len(api.Labels) == 0 || string(api.Labels) == "null" {
		return nil
	}
	var arr []map[string]any
	if err := json.Unmarshal(api.Labels, &arr); err != nil {
		return nil
	}
	out := map[string]any{}
	for _, lbl := range arr {
		k := lblFieldString(lbl["key"])
		v := lblFieldString(lbl["value"])
		if k != "" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// lblFieldString coerces a label key/value field into a flat string. Strings
// pass through; nested objects yield the first non-empty of name/repr/id.
func lblFieldString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case map[string]any:
		for _, k := range []string{"name", "repr", "id"} {
			if s, ok := t[k].(string); ok && s != "" {
				return s
			}
		}
	}
	return ""
}

// k8sMetadata is a typed metadata block with explicit field order (name,
// namespace, creationTimestamp, labels). Used by the typed envelope structs
// below to render meaningful YAML order through go-yaml's struct-aware encoder.
type k8sMetadata struct {
	Name              string         `json:"name" yaml:"name"`
	Namespace         string         `json:"namespace,omitempty" yaml:"namespace,omitempty"`
	CreationTimestamp string         `json:"creationTimestamp,omitempty" yaml:"creationTimestamp,omitempty"`
	Labels            map[string]any `json:"labels,omitempty" yaml:"labels,omitempty"`
}

// alertGroupEnvelope is the K8s-style envelope for a single AlertGroup with
// fields in a meaningful order — used in place of unstructured.Unstructured
// where ordered YAML/JSON output matters (i.e., the get-style commands).
type alertGroupEnvelope struct {
	APIVersion string           `json:"apiVersion" yaml:"apiVersion"`
	Kind       string           `json:"kind" yaml:"kind"`
	Metadata   k8sMetadata      `json:"metadata" yaml:"metadata"`
	Spec       AlertGroupSpec   `json:"spec" yaml:"spec"`
	Status     AlertGroupStatus `json:"status" yaml:"status"`
}

// alertEnvelope is the K8s-style envelope for a single Alert with explicit field order.
type alertEnvelope struct {
	APIVersion string      `json:"apiVersion" yaml:"apiVersion"`
	Kind       string      `json:"kind" yaml:"kind"`
	Metadata   k8sMetadata `json:"metadata" yaml:"metadata"`
	Spec       AlertSpec   `json:"spec" yaml:"spec"`
	Status     AlertStatus `json:"status" yaml:"status"`
}

// alertGroupItemsEnvelope is the display value of `alert-groups list` for the
// table and wide codecs, which render the embedded slice. JSON, YAML and
// agents output get the gcx.list envelope instead (see cmdio.EncodeList).
type alertGroupItemsEnvelope struct {
	Items []alertGroupEnvelope `json:"items" yaml:"items"`
}

// alertItemsEnvelope is the list envelope for `alert-groups list-alerts`.
type alertItemsEnvelope struct {
	Items []alertEnvelope `json:"items" yaml:"items"`
}

// alertGroupRichToEnvelope wraps the rich AlertGroup into the typed envelope
// for ordered emission. Mirrors alertGroupRichToUnstructured but produces a
// struct (not an unstructured map) so JSON/YAML encoders preserve field order.
//
// labels is the decoded OnCall metadata.labels map; callers that hold the raw
// alertGroupAPI should pass decodeOnCallLabels(api). On the get path (where
// GetAlertGroupRich returns only *AlertGroupRich), pass nil — metadata.labels
// will be omitted (omitempty).
func alertGroupRichToEnvelope(rich *AlertGroupRich, labels map[string]any, namespace string) (alertGroupEnvelope, error) {
	if rich == nil {
		return alertGroupEnvelope{}, errors.New("internal: nil rich payload")
	}
	return alertGroupEnvelope{
		APIVersion: APIVersion,
		Kind:       "AlertGroup",
		Metadata: k8sMetadata{
			Name:              rich.Metadata.PK,
			Namespace:         namespace,
			CreationTimestamp: rich.Metadata.StartedAt,
			Labels:            labels,
		},
		Spec:   rich.Spec,
		Status: rich.Status,
	}, nil
}

// alertRichToEnvelope wraps the rich Alert into the typed envelope.
func alertRichToEnvelope(api *alertAPI, rich *AlertRich, groupID, namespace string) (alertEnvelope, error) {
	if api == nil || rich == nil {
		return alertEnvelope{}, errors.New("internal: nil api or rich payload")
	}
	if rich.Spec.AlertGroupID == "" && groupID != "" {
		rich.Spec.AlertGroupID = groupID
	}
	return alertEnvelope{
		APIVersion: APIVersion,
		Kind:       "Alert",
		Metadata: k8sMetadata{
			Name:              api.ID,
			Namespace:         namespace,
			CreationTimestamp: api.CreatedAt,
		},
		Spec:   rich.Spec,
		Status: rich.Status,
	}, nil
}

func finalShiftTable() cmdio.Table[FlatShift] {
	return cmdio.Table[FlatShift]{
		Columns: []cmdio.Column[FlatShift]{
			{Header: "USER_PK", Content: func(s FlatShift) string { return s.UserPK }},
			{Header: "EMAIL", Content: func(s FlatShift) string { return s.UserEmail }},
			{Header: "USERNAME", Content: func(s FlatShift) string { return s.UserUsername }},
			{Header: "START", Content: func(s FlatShift) string { return s.ShiftStart[:min(len(s.ShiftStart), 16)] }},
			{Header: "END", Content: func(s FlatShift) string { return s.ShiftEnd[:min(len(s.ShiftEnd), 16)] }},
		},
	}
}
