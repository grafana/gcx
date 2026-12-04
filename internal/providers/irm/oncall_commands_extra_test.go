//nolint:testpackage // white-box tests require access to unexported IRM types and helpers
package irm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/agent"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// TestStringifyAlertGroupListFilters covers the round-17 filter-summary
// stringifier used by the post-result hint on `alert-groups list`.
//
// Coverage:
//   - default-only (no flags) → fixed phrase exposing implicit exclusions,
//   - explicit flags → ordered, comma-joined description prefixed with
//     "default + " when implicit exclusions are still in effect,
//   - --all alone → "all" (caller is expected to suppress emission entirely
//     in this case via alertGroupListHasExplicitFilter — but the stringifier
//     still produces a sensible value),
//   - explicit --state suppresses the "default + " prefix (status-default no
//     longer applies),
//   - very long combinations collapse to the "<N filters>" fallback.
func TestStringifyAlertGroupListFilters(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   *alertGroupListOpts
		want string
	}{
		{
			name: "default only",
			in:   &alertGroupListOpts{},
			want: "default (excludes resolved + child groups)",
		},
		{
			name: "all alone",
			in:   &alertGroupListOpts{All: true},
			want: "all",
		},
		{
			name: "team only — defaults still in effect",
			in:   &alertGroupListOpts{Teams: []string{"prod-sre"}},
			want: "default + team=prod-sre",
		},
		{
			name: "explicit state — defaults dropped",
			in:   &alertGroupListOpts{States: []string{"firing"}},
			want: "status=firing",
		},
		{
			name: "max-age augments default",
			in:   &alertGroupListOpts{MaxAge: "24h"},
			want: "default + max-age=24h",
		},
		{
			name: "include-child-groups + team",
			in: &alertGroupListOpts{
				Teams:              []string{"prod-sre"},
				IncludeChildGroups: true,
			},
			want: "team=prod-sre, include-child-groups",
		},
		{
			name: "escalation-chain augments default",
			in:   &alertGroupListOpts{EscalationChains: []string{"EC1", "EC2"}},
			want: "default + escalation-chain=EC1,EC2",
		},
		{
			name: "acknowledged-by and resolved-by",
			in: &alertGroupListOpts{
				AcknowledgedBy: []string{"U1"},
				ResolvedBy:     []string{"U2"},
			},
			want: "default + acknowledged-by=U1, resolved-by=U2",
		},
		{
			name: "started-at window renders the raw expressions",
			in:   &alertGroupListOpts{From: "now-30d", To: "now-7d"},
			want: "default + from=now-30d, to=now-7d",
		},
		{
			name: "resolved-at window",
			in:   &alertGroupListOpts{ResolvedFrom: "now-7d", ResolvedTo: "now"},
			want: "default + resolved-from=now-7d, resolved-to=now",
		},
		{
			name: "many filters collapse to count",
			in: &alertGroupListOpts{
				States:             []string{"firing", "acknowledged", "silenced"},
				Teams:              []string{"team-with-very-long-identifier-1", "team-with-very-long-identifier-2"},
				Integrations:       []string{"integration-with-a-long-name"},
				MaxAge:             "168h",
				Mine:               true,
				WithResolutionNote: true,
				HasRelatedIncident: true,
			},
			want: "7 filters",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := stringifyAlertGroupListFilters(tc.in)
			if got != tc.want {
				t.Errorf("stringifyAlertGroupListFilters() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestAlertGroupListLimitValidation covers the negative --limit rejection. It
// must fire before any config or network work, and it now carries the uniform
// binder wording — the fetch is no longer bounded by a client-side safety cap,
// so "0 means all results are returned" is an honest promise on this command
// (grafana/gcx#1157). The check lives in the shared Options.Validate, which
// RunE calls right after the command's own Validate, so this drives the real
// command rather than the opts method.
func TestAlertGroupListLimitValidation(t *testing.T) {
	cases := []struct {
		name    string
		limit   string
		wantErr string // exact error message; empty means the flag is accepted
	}{
		{
			name:    "negative limit rejected",
			limit:   "-1",
			wantErr: "invalid --limit -1: must be >= 0 (0 means all results are returned)",
		},
		{
			name:    "large negative limit rejected",
			limit:   "-50",
			wantErr: "invalid --limit -50: must be >= 0 (0 means all results are returned)",
		},
		{name: "zero limit accepted", limit: "0"},
		{name: "limit above the retired 1000 hard cap accepted", limit: "5000"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, state := newPagedAlertGroupsServer(t, []alertGroupPage{{items: rawAlertGroups(1)}})
			resetAgentMode(t)

			cmd := newAlertGroupListCommand(&fakeLoader{client: onCallClientFor(srv)})
			cmd.SetOut(&strings.Builder{})
			cmd.SetErr(&strings.Builder{})
			cmd.SetArgs([]string{"-o", "json", "--limit", tc.limit})

			err := cmd.Execute()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Execute() = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Execute() = nil, want error %q", tc.wantErr)
			}
			if err.Error() != tc.wantErr {
				t.Fatalf("error = %q, want %q", err.Error(), tc.wantErr)
			}
			if state.requests != 0 {
				t.Errorf("requests = %d, want 0 (validation must fire before any network work)", state.requests)
			}
		})
	}
}

// TestAlertGroupListOptsValidateTimeWindows covers the --max-age/--from/--to
// mutual exclusion: both compile into started_at so they cannot be combined.
// Unparseable and inverted windows are covered by
// TestResolveAlertGroupListFiltersTimeWindows — resolveAlertGroupListFilters
// rejects those, still before any config or network work.
func TestAlertGroupListOptsValidateTimeWindows(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		in      *alertGroupListOpts
		wantErr string // exact message; empty means Validate must pass
	}{
		{
			name:    "max-age with from rejected",
			in:      &alertGroupListOpts{MaxAge: "24h", From: "now-30d"},
			wantErr: "--max-age cannot be combined with --from or --to: both bound the started-at window",
		},
		{
			name:    "max-age with to rejected",
			in:      &alertGroupListOpts{MaxAge: "24h", To: "now-7d"},
			wantErr: "--max-age cannot be combined with --from or --to: both bound the started-at window",
		},
		{
			name: "max-age alone still accepted",
			in:   &alertGroupListOpts{MaxAge: "24h"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.in.Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Validate() = nil, want error %q", tc.wantErr)
			}
			if err.Error() != tc.wantErr {
				t.Fatalf("Validate() error = %q, want %q", err.Error(), tc.wantErr)
			}
		})
	}
}

// TestResolveAlertGroupListFiltersTimeWindows covers the time-window
// guardrails on --from/--to and --resolved-from/--resolved-to: unparseable
// expressions are rejected by flag name, and an inverted window is an error
// rather than a silently empty result. resolveAlertGroupListFilters runs
// before any config or network work, so these still fire early.
func TestResolveAlertGroupListFiltersTimeWindows(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		in      *alertGroupListOpts
		wantErr string // exact message; empty means resolution must pass
	}{
		{
			name:    "unparseable from rejected by flag name",
			in:      &alertGroupListOpts{From: "last tuesday"},
			wantErr: "invalid --from value: unable to parse time: last tuesday",
		},
		{
			name:    "unparseable resolved-to rejected by flag name",
			in:      &alertGroupListOpts{ResolvedTo: "yesterday"},
			wantErr: "invalid --resolved-to value: unable to parse time: yesterday",
		},
		{
			name: "inverted started-at window rejected",
			in: &alertGroupListOpts{
				From: "2026-01-31T00:00:00Z",
				To:   "2026-01-01T00:00:00Z",
			},
			wantErr: "invalid time range: --from (2026-01-31T00:00:00Z) is after --to (2026-01-01T00:00:00Z)",
		},
		{
			name: "inverted resolved-at window rejected",
			in: &alertGroupListOpts{
				ResolvedFrom: "2026-01-31T00:00:00Z",
				ResolvedTo:   "2026-01-01T00:00:00Z",
			},
			wantErr: "invalid time range: --resolved-from (2026-01-31T00:00:00Z) is after --resolved-to (2026-01-01T00:00:00Z)",
		},
		{
			name: "both windows, valid, accepted",
			in: &alertGroupListOpts{
				From: "now-30d", To: "now-7d",
				ResolvedFrom: "now-30d", ResolvedTo: "now",
			},
		},
		{
			// --to alone is legal: the start defaults to the unix epoch, so
			// the pair the API requires is still well-defined.
			name: "to alone accepted",
			in:   &alertGroupListOpts{To: "now-7d"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// resolveAlertGroupListFilters needs a command for the
			// "did the user pass --state explicitly" check; bind the flags
			// to a throwaway opts so tc.in keeps its field values.
			cmd := &cobra.Command{}
			(&alertGroupListOpts{}).setup(cmd.Flags())
			_, err := resolveAlertGroupListFilters(cmd, tc.in)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("resolveAlertGroupListFilters() = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("resolveAlertGroupListFilters() = nil, want error %q", tc.wantErr)
			}
			if err.Error() != tc.wantErr {
				t.Fatalf("resolveAlertGroupListFilters() error = %q, want %q", err.Error(), tc.wantErr)
			}
		})
	}
}

// TestAlertGroupListHasExplicitFilter — silent-on-`--all` decision predicate.
func TestAlertGroupListHasExplicitFilter(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   *alertGroupListOpts
		want bool
	}{
		{"empty", &alertGroupListOpts{}, false},
		{"all alone", &alertGroupListOpts{All: true}, false},
		{"team", &alertGroupListOpts{Teams: []string{"x"}}, true},
		{"escalation-chain", &alertGroupListOpts{EscalationChains: []string{"EC1"}}, true},
		{"acknowledged-by", &alertGroupListOpts{AcknowledgedBy: []string{"U1"}}, true},
		{"resolved-by", &alertGroupListOpts{ResolvedBy: []string{"U1"}}, true},
		{"max-age", &alertGroupListOpts{MaxAge: "1h"}, true},
		{"from", &alertGroupListOpts{From: "now-7d"}, true},
		{"to", &alertGroupListOpts{To: "now-1h"}, true},
		{"resolved-from", &alertGroupListOpts{ResolvedFrom: "now-7d"}, true},
		{"resolved-to", &alertGroupListOpts{ResolvedTo: "now-1h"}, true},
		{"mine", &alertGroupListOpts{Mine: true}, true},
		{"include-child-groups", &alertGroupListOpts{IncludeChildGroups: true}, true},
		{"all + team", &alertGroupListOpts{All: true, Teams: []string{"x"}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := alertGroupListHasExplicitFilter(tc.in); got != tc.want {
				t.Errorf("alertGroupListHasExplicitFilter() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestFirstAlertRuleUID — first-occurrence-wins extraction used by the
// list-alerts rule-pivot hints.
func TestFirstAlertRuleUID(t *testing.T) {
	t.Parallel()
	mkEnv := func(uid string) alertEnvelope {
		var links *AlertLinks
		if uid != "" {
			links = &AlertLinks{
				Alert: &AlertLinkAlert{
					Rule: &AlertRule{UID: uid},
				},
			}
		}
		return alertEnvelope{
			Status: AlertStatus{Links: links},
		}
	}

	cases := []struct {
		name string
		in   []alertEnvelope
		want string
	}{
		{"empty slice", nil, ""},
		{"all empty", []alertEnvelope{mkEnv(""), mkEnv("")}, ""},
		{"single", []alertEnvelope{mkEnv("rule-1")}, "rule-1"},
		{"multi same", []alertEnvelope{mkEnv("rule-1"), mkEnv("rule-1")}, "rule-1"},
		{"multi differ — first wins", []alertEnvelope{mkEnv("rule-a"), mkEnv("rule-b")}, "rule-a"},
		{"empty then non-empty", []alertEnvelope{mkEnv(""), mkEnv("rule-c")}, "rule-c"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := firstAlertRuleUID(tc.in)
			if got != tc.want {
				t.Errorf("firstAlertRuleUID() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestFormatTeamCell — TEAM column rendering with ID preservation across
// width regimes (round 2 brief). Team IDs MUST stay intact when the cell
// overflows budget so they remain copy-pasteable for `--team-id=...`.
func TestFormatTeamCell(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		teamName string
		teamID   string
		budget   int
		want     string
	}{
		// Empty inputs.
		{"both empty", "", "", 0, "-"},
		{"name empty, id only", "", "T123", 0, "(T123)"},
		{"id empty, name only", "team-x", "", 0, "team-x"},
		{"id empty, name truncated to budget", "longteamname", "", 6, "longt…"},
		// Budget=0 — no truncation, render verbatim.
		{"no budget renders verbatim", "loki_Ingest-Query", "TIRSPU012345", 0, "loki_Ingest-Query (TIRSPU012345)"},
		// Negative budget treated like 0 (no truncation).
		{"negative budget no truncation", "team-a", "T1", -1, "team-a (T1)"},
		// Regime 1: full string fits in budget → verbatim.
		{"fits exactly", "team-a", "T1", 11, "team-a (T1)"},
		{"fits with headroom", "team-a", "T1", 100, "team-a (T1)"},
		// Regime 2: budget tight → truncate name, keep full id.
		{
			name: "name truncated id intact",
			// "loki_Ingest-Query (TIRSPU012345)" = 32 runes total.
			// Budget = 28; need to drop 4 runes from name segment.
			// nameBudget = 28 - 14 (wrapper "(TIRSPU012345)") - 1 (space) = 13.
			// truncateRunes("loki_Ingest-Query", 13) -> "loki_Ingest-…" (12 runes + …).
			teamName: "loki_Ingest-Query",
			teamID:   "TIRSPU012345",
			budget:   28,
			want:     "loki_Ingest-… (TIRSPU012345)",
		},
		{
			name:     "name barely truncated — id intact",
			teamName: "very-long-team-name",
			teamID:   "T123",
			// "very-long-team-name (T123)" = 26 runes total.
			// Budget=20: nameBudget = 20 - 6 - 1 = 13 → "very-long-te…" (13 runes incl …).
			budget: 20,
			want:   "very-long-te… (T123)",
		},
		// Regime 3: budget so tight that even `… (<id>)` doesn't fit
		// → fall back to `(<id>)` alone.
		{
			name:     "tight budget — id-only fallback",
			teamName: "long",
			teamID:   "T1234567",
			// `(T1234567)` = 10 runes; smaller budget falls back.
			budget: 8,
			want:   "(T1234567)",
		},
		{
			name:     "very tight budget — id preserved",
			teamName: "anything",
			teamID:   "TIRSPU012345",
			budget:   5,
			want:     "(TIRSPU012345)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := formatTeamCell(tc.teamName, tc.teamID, tc.budget)
			if got != tc.want {
				t.Errorf("formatTeamCell(%q, %q, %d) = %q, want %q", tc.teamName, tc.teamID, tc.budget, got, tc.want)
			}
		})
	}
}

// TestFormatTeamCellPreservesID is a property-style assertion: across all
// truncation regimes (except the empty-id case), the rendered cell MUST
// contain the full team ID literally. This guards against future budget
// math regressions silently chopping into the ID.
func TestFormatTeamCellPreservesID(t *testing.T) {
	t.Parallel()
	const id = "TIRSPU012345"
	const name = "this-is-a-fairly-long-team-name-for-overflow-testing"
	for budget := range 80 {
		got := formatTeamCell(name, id, budget)
		if !strings.Contains(got, id) {
			t.Errorf("budget=%d: cell %q dropped id %q", budget, got, id)
		}
	}

	// Regime-2 concrete case: budget allows `<truncated-name>… (<id>)` but
	// not the full string. The ID must be intact and the cell must carry an
	// ellipsis indicating the name was truncated.
	//
	// full = "this-is-a-fairly-long-team-name (TIRSPU012345)" (47 runes)
	// budget = 25 → nameBudget = 25 - 14 (wrapper "(TIRSPU012345)") - 1 = 10
	// truncateRunes("this-is-a-fairly-long-team-name", 10) → "this-is-a…"
	// result = "this-is-a… (TIRSPU012345)"
	regime2 := formatTeamCell("this-is-a-fairly-long-team-name", "TIRSPU012345", 25)
	if !strings.Contains(regime2, "TIRSPU012345") {
		t.Errorf("regime-2 budget=25: team ID must be preserved; got %q", regime2)
	}
	if !strings.Contains(regime2, "…") {
		t.Errorf("regime-2 budget=25: cell must contain ellipsis to indicate name truncation; got %q", regime2)
	}
}

// TestAlertRuleCell — wide-mode RULE column URL-over-UID precedence.
// (Default columns dropped DASHBOARD; RULE is wide-only — see alert-group RFC §6.)
func TestAlertRuleCell(t *testing.T) {
	t.Parallel()
	mk := func(uid, urlStr string) alertEnvelope {
		return alertEnvelope{
			Status: AlertStatus{
				Links: &AlertLinks{
					Alert: &AlertLinkAlert{
						Rule: &AlertRule{UID: uid, URL: urlStr},
					},
				},
			},
		}
	}
	cases := []struct {
		name string
		in   alertEnvelope
		want string
	}{
		{"empty links", alertEnvelope{}, "-"},
		{"uid only", mk("uid-1", ""), "uid-1"},
		{"url preferred", mk("uid-1", "https://example.com/rule"), "https://example.com/rule"},
		{"both empty", mk("", ""), "-"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := alertRuleCell(tc.in)
			if got != tc.want {
				t.Errorf("alertRuleCell() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestAlertGroupItemsEnvelope_JSONShape pins the list envelope
// contract for `alert-groups list` / `list-alerts`: stdout MUST be
// `{"items": [...]}` — never a bare array, never null. Empty result is
// `{"items": []}` (not `{"items": null}`).
func TestAlertGroupItemsEnvelope_JSONShape(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		env  any
		want string
	}{
		{
			"alert-groups list empty",
			alertGroupItemsEnvelope{Items: []alertGroupEnvelope{}},
			`{"items":[]}`,
		},
		{
			"alert-groups list non-empty",
			alertGroupItemsEnvelope{Items: []alertGroupEnvelope{
				{APIVersion: APIVersion, Kind: "AlertGroup", Metadata: k8sMetadata{Name: "I1"}},
			}},
			`"items":[`,
		},
		{
			"list-alerts empty",
			alertItemsEnvelope{Items: []alertEnvelope{}},
			`{"items":[]}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, err := json.Marshal(tc.env)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			got := string(b)
			if !strings.Contains(got, tc.want) {
				t.Errorf("missing fragment %q in %s", tc.want, got)
			}
			// Negative: must not be a bare array or null.
			if strings.HasPrefix(got, "[") || got == "null" {
				t.Errorf("top-level must be an object with `items`, got %s", got)
			}
		})
	}
}

// TestAlertGroupTableCodec_AcceptsSingleAndItemsEnvelope verifies that the
// single-row `get` path and the items envelope `list` path
// both round-trip through the same alertGroupTableCodec without errors.
func TestAlertGroupTableCodec_AcceptsSingleAndItemsEnvelope(t *testing.T) {
	t.Parallel()
	codec := &alertGroupTableCodec{}
	wide := &alertGroupTableCodec{Wide: true}

	one := alertGroupEnvelope{
		APIVersion: APIVersion,
		Kind:       "AlertGroup",
		Metadata:   k8sMetadata{Name: "I1"},
		Status:     AlertGroupStatus{State: "firing", Title: "ex"},
	}
	wrapped := alertGroupItemsEnvelope{Items: []alertGroupEnvelope{one, one}}

	cases := []struct {
		name string
		v    any
	}{
		{"single envelope (get path)", one},
		{"items envelope (list path)", wrapped},
		{"bare slice (back-compat)", []alertGroupEnvelope{one}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			if err := codec.Encode(&buf, tc.v); err != nil {
				t.Errorf("default codec encode failed: %v", err)
			}
			if buf.Len() == 0 {
				t.Errorf("default codec produced empty output for %T", tc.v)
			}
			buf.Reset()
			if err := wide.Encode(&buf, tc.v); err != nil {
				t.Errorf("wide codec encode failed: %v", err)
			}
			if buf.Len() == 0 {
				t.Errorf("wide codec produced empty output for %T", tc.v)
			}
		})
	}
}

// TestAlertTableCodec_AcceptsItemsEnvelope verifies the list envelope
// is rendered by the list-alerts table codec.
func TestAlertTableCodec_AcceptsItemsEnvelope(t *testing.T) {
	t.Parallel()
	codec := &alertTableCodec{}
	envs := []alertEnvelope{{
		APIVersion: APIVersion,
		Kind:       "Alert",
		Metadata:   k8sMetadata{Name: "A1"},
		Status:     AlertStatus{State: "firing"},
	}}
	var buf bytes.Buffer
	if err := codec.Encode(&buf, alertItemsEnvelope{Items: envs}); err != nil {
		t.Fatalf("encode items envelope: %v", err)
	}
	if buf.Len() == 0 {
		t.Fatal("empty output for items envelope")
	}
	buf.Reset()
	// Back-compat: bare slice still works.
	if err := codec.Encode(&buf, envs); err != nil {
		t.Fatalf("encode bare slice: %v", err)
	}
}

// TestAlertGroupGetRichOpts_DefaultsToTable pins the codec default for
// `alert-groups get`: the default format MUST be "table" (NOT yaml),
// with the table codec registered — uniform with `list` and `list-alerts`.
func TestAlertGroupGetRichOpts_DefaultsToTable(t *testing.T) {
	resetAgentMode(t)
	opts := &alertGroupGetRichOpts{}
	flagset := pflag.NewFlagSet("test", pflag.ContinueOnError)
	opts.setup(flagset)
	// The output flag default reflects what DefaultFormat() seeded.
	out := flagset.Lookup("output")
	if out == nil {
		t.Fatal("expected --output flag to be bound by setup()")
	}
	if got := out.DefValue; got != "table" {
		t.Errorf("alert-groups get default codec want %q, got %q", "table", got)
	}
}

// TestEscalateOpts_DefaultFormatIsValid is the regression guard for #681: the
// escalate command set DefaultFormat("text") without registering a text codec,
// so in human/TTY mode IO.Validate() rejected its own default with "unknown
// output format". Agent mode is forced off because BindFlags would otherwise
// override the default with the (always-registered) agents codec and mask the
// bug.
func TestEscalateOpts_DefaultFormatIsValid(t *testing.T) {
	resetAgentMode(t)
	opts := &escalateOpts{}
	opts.setup(pflag.NewFlagSet("test", pflag.ContinueOnError))

	if got := opts.IO.OutputFormat; got != "text" {
		t.Errorf("escalate default format want %q, got %q", "text", got)
	}
	if err := opts.IO.Validate(); err != nil {
		t.Fatalf("IO.Validate() on default format returned error: %v", err)
	}
}

func TestEscalateCommand_IncidentRequest(t *testing.T) {
	resetAgentMode(t)
	for _, tc := range []struct {
		name string
		args []string
		want map[string]any
	}{
		{
			name: "ordinary user page",
			args: []string{"--user-ids", "U123"},
			want: map[string]any{"title": "Database outage", "users": []any{map[string]any{"id": "U123", "important": false}}},
		},
		{
			name: "incident user page",
			args: []string{"--user-ids", "U123", "--incident-id", "4"},
			want: map[string]any{"title": "Database outage", "users": []any{map[string]any{"id": "U123", "important": false}}, "incident_id": "4"},
		},
		{
			name: "trimmed opaque ID and important users",
			args: []string{"--user-ids", "U123,U456", "--important", "--message", "Please investigate", "--incident-id", "  abcd1234  "},
			want: map[string]any{"title": "Database outage", "message": "Please investigate", "users": []any{map[string]any{"id": "U123", "important": true}, map[string]any{"id": "U456", "important": true}}, "important_team_escalation": true, "incident_id": "abcd1234"},
		},
		{
			name: "incident team page",
			args: []string{"--team", "T123", "--incident-id", "4"},
			want: map[string]any{"title": "Database outage", "team": "T123", "incident_id": "4"},
		},
		{
			name: "important incident team page",
			args: []string{"--team", "T123", "--important", "--incident-id", "4"},
			want: map[string]any{"title": "Database outage", "team": "T123", "important_team_escalation": true, "incident_id": "4"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got map[string]any
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method != http.MethodPost || r.URL.Path != BasePath+"/direct_paging" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					t.Errorf("decode request: %v", err)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"alert_group_id":"I123"}`))
			}))
			t.Cleanup(server.Close)
			cmd := newEscalateCommand(&fakeLoader{client: onCallClientFor(server)})
			var stdout, stderr bytes.Buffer
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			cmd.SetArgs(append([]string{"--title", "Database outage", "-o", "json"}, tc.args...))
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			if calls != 1 || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %d requests with body %#v; want one with %#v", calls, got, tc.want)
			}
			if stderr.Len() != 0 {
				t.Errorf("unexpected stderr: %s", &stderr)
			}
			var result map[string]any
			if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			want := map[string]any{"alertGroupId": "I123", "title": "Database outage"}
			if !reflect.DeepEqual(result, want) {
				t.Errorf("got output %#v, want %#v", result, want)
			}
		})
	}
}

func TestEscalateCommand_InvalidInputBeforeClientLoading(t *testing.T) {
	resetAgentMode(t)
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"empty incident ID", []string{"--title", "Page", "--incident-id="}, "--incident-id must not be blank"},
		{"whitespace incident ID", []string{"--title", "Page", "--incident-id", " \t\n "}, "--incident-id must not be blank"},
		{"missing incident value", []string{"--title", "Page", "--incident-id"}, "flag needs an argument"},
		{"missing title", []string{"--incident-id", "4"}, "--title is required"},
		{"stray positional", []string{"--title", "Page", "--incident-id", "4", "unexpected"}, "unknown command"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A nil loader makes any attempted client loading fail the test.
			cmd := newEscalateCommand(nil)
			var stdout, stderr bytes.Buffer
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			cmd.SilenceUsage = true
			cmd.SetArgs(tc.args)
			err := cmd.Execute()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got error %v, want %q", err, tc.want)
			}
			if stdout.Len() != 0 {
				t.Errorf("invalid request emitted stdout: %s", &stdout)
			}
		})
	}
}

func TestEscalateCommand_IncidentBackendFailure(t *testing.T) {
	resetAgentMode(t)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		http.Error(w, `{"detail":"paging rejected"}`, http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)
	cmd := newEscalateCommand(&fakeLoader{client: onCallClientFor(server)})
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SilenceUsage = true
	cmd.SetArgs([]string{"--title", "Page", "--user-ids", "U123", "--incident-id", "4", "-o", "json"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("expected backend error")
	}
	if calls != 1 || stdout.Len() != 0 {
		t.Fatalf("got %d requests and stdout %q; want one request and no success output", calls, stdout.String())
	}
}

// TestEscalationResult_Codecs pins escalate's output contract across modes:
// the text codec renders the human one-liner, while json carries the
// structured document with the alert group ID.
func TestEscalationResult_Codecs(t *testing.T) {
	t.Parallel()
	res := escalationResult{AlertGroupID: "I123", Title: "DB down"}

	t.Run("text", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		if err := (&escalationTextCodec{}).Encode(&buf, res); err != nil {
			t.Fatalf("text encode: %v", err)
		}
		want := "Direct escalation created with alert group ID: I123\n"
		if got := buf.String(); got != want {
			t.Errorf("text codec output = %q, want %q", got, want)
		}
	})

	t.Run("json", func(t *testing.T) {
		t.Parallel()
		b, err := json.Marshal(res)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if got := string(b); !strings.Contains(got, `"alertGroupId":"I123"`) {
			t.Errorf("json must carry alertGroupId; got %s", got)
		}
	})

	t.Run("text codec rejects foreign type", func(t *testing.T) {
		t.Parallel()
		if err := (&escalationTextCodec{}).Encode(&bytes.Buffer{}, struct{}{}); err == nil {
			t.Error("text codec must reject non-escalationResult values")
		}
	})
}

// TestEmitWarnEmitNote_Format pins the output contract for the
// centralised diagnostic helpers: TTY plain-text with the prefixed class
// name; agent mode JSONL with typed `class` field.
func TestEmitWarnEmitNote_Format(t *testing.T) {
	t.Run("tty", func(t *testing.T) {
		resetAgentMode(t)
		var buf bytes.Buffer
		emitWarn(&buf, "near the cap")
		emitNote(&buf, "filter is in effect")

		got := buf.String()
		if !strings.Contains(got, "warn: near the cap") {
			t.Errorf("TTY emitWarn must render `warn: <summary>`; got %q", got)
		}
		if !strings.Contains(got, "note: filter is in effect") {
			t.Errorf("TTY emitNote must render `note: <summary>`; got %q", got)
		}
	})

	t.Run("agent mode JSONL", func(t *testing.T) {
		t.Setenv("GCX_AGENT_MODE", "true")
		agent.ResetForTesting()
		defer agent.ResetForTesting()

		var warnBuf, noteBuf bytes.Buffer
		emitWarn(&warnBuf, "near the cap")
		emitNote(&noteBuf, "rate limited")

		// Parse warn JSON.
		var warnEv map[string]any
		if err := json.Unmarshal(warnBuf.Bytes(), &warnEv); err != nil {
			t.Fatalf("emitWarn agent mode: expected valid JSON; got %q: %v", warnBuf.String(), err)
		}
		if got := warnEv["class"]; got != "warning" {
			t.Errorf("emitWarn agent mode: class want %q, got %v", "warning", got)
		}
		if got := warnEv["summary"]; got != "near the cap" {
			t.Errorf("emitWarn agent mode: summary want %q, got %v", "near the cap", got)
		}

		// Parse note JSON.
		var noteEv map[string]any
		if err := json.Unmarshal(noteBuf.Bytes(), &noteEv); err != nil {
			t.Fatalf("emitNote agent mode: expected valid JSON; got %q: %v", noteBuf.String(), err)
		}
		if got := noteEv["class"]; got != "note" {
			t.Errorf("emitNote agent mode: class want %q, got %v", "note", got)
		}
		if got := noteEv["summary"]; got != "rate limited" {
			t.Errorf("emitNote agent mode: summary want %q, got %v", "rate limited", got)
		}
	})
}

// fakeTimezoneAPI records the timezone and start date that list-final-shifts sends and serves
// the schedule that the command falls back to.
type fakeTimezoneAPI struct {
	OnCallAPI

	scheduleTZ  string
	scheduleErr error
	gotTZ       string
	gotDate     string
	getCalls    int
}

func (f *fakeTimezoneAPI) GetSchedule(_ context.Context, id string) (*Schedule, error) {
	f.getCalls++
	if f.scheduleErr != nil {
		return nil, f.scheduleErr
	}
	return &Schedule{ID: id, Name: "probe", TimeZone: f.scheduleTZ}, nil
}

func (f *fakeTimezoneAPI) ListFilterEvents(_ context.Context, _, userTZ, date string, _ int) (*FilterEventsResponse, error) {
	f.gotTZ = userTZ
	f.gotDate = date
	return &FilterEventsResponse{}, nil
}

// TestScheduleListFinalShiftsTimezone pins issue #1185 problem 2: the command
// must send a timezone that the API accepts, never the local zone name "Local"
// that time.Now().Location() reports when TZ is unset. The API renders every
// shift boundary in this zone, so each fallback to UTC must warn.
func TestScheduleListFinalShiftsTimezone(t *testing.T) {
	tests := []struct {
		name         string
		scheduleTZ   string
		scheduleErr  error
		args         []string
		wantTZ       string
		wantGetCalls int
		wantWarn     string
		wantErr      string
	}{
		{
			name:         "flag wins over the schedule",
			scheduleTZ:   "Europe/Amsterdam",
			args:         []string{"--timezone", "America/New_York"},
			wantTZ:       "America/New_York",
			wantGetCalls: 0,
		},
		{
			// Validate does not check the name against the tz database, so an
			// unknown name reaches the API, which adjudicates it.
			name:         "an unknown name reaches the API unchanged",
			args:         []string{"--timezone", "Mars/Olympus"},
			wantTZ:       "Mars/Olympus",
			wantGetCalls: 0,
		},
		{
			name:         "falls back to the timezone of the schedule",
			scheduleTZ:   "Europe/Amsterdam",
			wantTZ:       "Europe/Amsterdam",
			wantGetCalls: 1,
		},
		{
			name:         "warns and uses UTC when the schedule has no timezone",
			scheduleTZ:   "",
			wantTZ:       "UTC",
			wantGetCalls: 1,
			wantWarn:     "schedule SCHED1 declares no timezone",
		},
		{
			name:         "warns and uses UTC when the schedule lookup fails",
			scheduleErr:  errors.New("boom"),
			wantTZ:       "UTC",
			wantGetCalls: 1,
			wantWarn:     "cannot read the timezone of schedule SCHED1",
		},
		{
			// Go names the zone of the host "Local" when TZ is unset. The API
			// rejects that name, so the command rejects it first.
			name:    "rejects the local zone name",
			args:    []string{"--timezone", "Local"},
			wantErr: `invalid --timezone "Local"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setAgentMode(t, false)

			fake := &fakeTimezoneAPI{scheduleTZ: tt.scheduleTZ, scheduleErr: tt.scheduleErr}
			args := append([]string{"list-final-shifts", "SCHED1", "-o", "json"}, tt.args...)
			_, stderr, err := runNounCmd(t, func() *cobra.Command {
				return newSchedulesCmd(&fakeLoader{client: fake})
			}, "", args...)

			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
				}
				if fake.gotTZ != "" {
					t.Errorf("request sent with timezone %q, want no request", fake.gotTZ)
				}
				// Validate runs before any client call, so a rejected value
				// must not reach the schedule lookup either.
				if fake.getCalls != 0 {
					t.Errorf("GetSchedule calls = %d, want 0", fake.getCalls)
				}
				return
			}

			if err != nil {
				t.Fatalf("error = %v, want nil", err)
			}
			if fake.gotTZ != tt.wantTZ {
				t.Errorf("user_tz = %q, want %q", fake.gotTZ, tt.wantTZ)
			}
			if fake.getCalls != tt.wantGetCalls {
				t.Errorf("GetSchedule calls = %d, want %d", fake.getCalls, tt.wantGetCalls)
			}
			if tt.wantWarn == "" {
				if stderr != "" {
					t.Errorf("stderr = %q, want no diagnostic", stderr)
				}
				return
			}
			if !strings.Contains(stderr, tt.wantWarn) {
				t.Errorf("stderr = %q, want it to contain %q", stderr, tt.wantWarn)
			}
		})
	}
}

// TestScheduleListFinalShiftsStart pins that --start reaches the client as the
// start of the range instead of being dropped on the way.
func TestScheduleListFinalShiftsStart(t *testing.T) {
	setAgentMode(t, false)

	fake := &fakeTimezoneAPI{scheduleTZ: "UTC"}
	_, _, err := runNounCmd(t, func() *cobra.Command {
		return newSchedulesCmd(&fakeLoader{client: fake})
	}, "", "list-final-shifts", "SCHED1", "-o", "json", "--start", "2026-11-01", "--end", "2026-11-30")
	if err != nil {
		t.Fatalf("error = %v, want nil", err)
	}
	if fake.gotDate != "2026-11-01" {
		t.Errorf("date = %q, want %q", fake.gotDate, "2026-11-01")
	}
}
