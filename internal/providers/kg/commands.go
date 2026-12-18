package kg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	dsquery "github.com/grafana/gcx/internal/datasources/query"
	"github.com/grafana/gcx/internal/deeplink"
	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/resources/adapter"
	"github.com/grafana/gcx/internal/shared"
	"github.com/grafana/grafana-app-sdk/logging"
	"github.com/pmezard/go-difflib/difflib"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/sync/errgroup"
	"gopkg.in/yaml.v3"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8syaml "sigs.k8s.io/yaml"
)

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// scopeFlags holds the --env/--namespace/--site/--from/--to/--since flags used by entity search commands.
type scopeFlags struct {
	env       string
	namespace string
	site      string
	from      string
	to        string
	since     string
}

func (f *scopeFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.env, "env", "", "Environment scope")
	cmd.Flags().StringVar(&f.namespace, "namespace", "", "Namespace scope")
	cmd.Flags().StringVar(&f.site, "site", "", "Site scope")
	cmd.Flags().StringVar(&f.from, "from", "", "Start time (RFC3339, Unix timestamp, or relative like 'now-1h')")
	cmd.Flags().StringVar(&f.to, "to", "", "End time (RFC3339, Unix timestamp, or relative like 'now')")
	cmd.Flags().StringVar(&f.since, "since", "", "Duration before --to (or now); mutually exclusive with --from/--to (e.g. 1h, 30m, 7d)")
}

func (f *scopeFlags) resolveTime() (int64, int64, error) {
	if f.since != "" && (f.from != "" || f.to != "") {
		return 0, 0, errors.New("--since is mutually exclusive with --from/--to")
	}
	if f.from != "" || f.to != "" {
		if f.from == "" {
			return 0, 0, errors.New("--from is required when --to is set")
		}
		if f.to == "" {
			return 0, 0, errors.New("--to is required when --from is set")
		}
		now := time.Now()
		start, err := shared.ParseTime(f.from, now)
		if err != nil {
			return 0, 0, fmt.Errorf("invalid --from: %w", err)
		}
		end, err := shared.ParseTime(f.to, now)
		if err != nil {
			return 0, 0, fmt.Errorf("invalid --to: %w", err)
		}
		return start.UnixMilli(), end.UnixMilli(), nil
	}
	return resolveTimeEpochMs(f.since)
}

func (f *scopeFlags) scopeCriteria() *ScopeCriteria {
	vals := map[string][]string{}
	if f.env != "" {
		vals["env"] = []string{f.env}
	}
	if f.site != "" {
		vals["site"] = []string{f.site}
	}
	if f.namespace != "" {
		vals["namespace"] = []string{f.namespace}
	}
	if len(vals) == 0 {
		return nil
	}
	return &ScopeCriteria{NameAndValues: vals}
}

// validateScopes checks that any set scope values exist in the KG scope registry.
// If a value is not an exact match it fetches known values, finds candidates by
// substring match, and returns an error with actionable hints so the caller
// (human or LLM) can retry with the correct value. Validation is best-effort:
// if the scopes API is unavailable the error is silently ignored.
func (f *scopeFlags) validateScopes(ctx context.Context, client *Client) error {
	type check struct{ flag, dim, value string }
	checks := []check{
		{"--env", "env", f.env},
		{"--site", "site", f.site},
		{"--namespace", "namespace", f.namespace},
	}
	var active []check
	for _, c := range checks {
		if c.value != "" {
			active = append(active, c)
		}
	}
	if len(active) == 0 {
		return nil
	}
	startMs, endMs, err := f.resolveTime()
	if err != nil {
		return err
	}
	scopes, err := client.ListEntityScopes(ctx, startMs, endMs)
	if err != nil {
		return nil //nolint:nilerr // best-effort: scope validation is advisory
	}
	var errs []string
	for _, c := range active {
		known := scopes[c.dim]
		if len(known) == 0 {
			continue
		}
		if slices.Contains(known, c.value) {
			continue
		}
		lower := strings.ToLower(c.value)
		var candidates []string
		for _, v := range known {
			if strings.Contains(strings.ToLower(v), lower) {
				candidates = append(candidates, v)
			}
		}
		sort.Strings(candidates)
		var msg string
		if len(candidates) > 0 {
			msg = fmt.Sprintf("unknown %s value %q — did you mean one of: %s", c.flag, c.value, strings.Join(candidates, ", "))
		} else {
			all := append([]string(nil), known...)
			sort.Strings(all)
			shown := all
			suffix := ""
			if len(shown) > 10 {
				shown = shown[:10]
				suffix = fmt.Sprintf(" (and %d more — run gcx kg meta scopes)", len(all)-10)
			}
			msg = fmt.Sprintf("unknown %s value %q — known %s values: %s%s", c.flag, c.value, c.dim, strings.Join(shown, ", "), suffix)
		}
		errs = append(errs, msg)
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "\n"))
	}
	return nil
}

// windowGiven reports whether the caller passed --from, --to or --since.
func (f *scopeFlags) windowGiven() bool {
	return f.from != "" || f.to != "" || f.since != ""
}

func (f *scopeFlags) scopeMap() map[string]string {
	scope := map[string]string{}
	if f.env != "" {
		scope["env"] = f.env
	}
	if f.site != "" {
		scope["site"] = f.site
	}
	if f.namespace != "" {
		scope["namespace"] = f.namespace
	}
	if len(scope) == 0 {
		return nil
	}
	return scope
}

func resolveTimeEpochMs(since string) (int64, int64, error) {
	now := time.Now().UnixMilli()
	if since == "" {
		return now - 3600000, now, nil
	}
	d, err := time.ParseDuration(since)
	if err != nil {
		// Try the "Nd" day suffix (7d, 30d). Atoi, not Sscanf, so trailing
		// junk such as "1.5d" errors instead of being read as one day.
		days, ok := strings.CutSuffix(since, "d")
		if !ok {
			return 0, 0, fmt.Errorf("invalid duration %q: %w", since, err)
		}
		n, perr := strconv.Atoi(days)
		if perr != nil {
			return 0, 0, fmt.Errorf("invalid duration %q", since)
		}
		// A day count beyond what time.Duration holds would wrap to an
		// unrelated window.
		if n > int(math.MaxInt64/int64(24*time.Hour)) || n < -int(math.MaxInt64/int64(24*time.Hour)) {
			return 0, 0, fmt.Errorf("invalid duration %q: day count out of range", since)
		}
		d = time.Duration(n) * 24 * time.Hour
	}
	if d < time.Millisecond {
		return 0, 0, fmt.Errorf("invalid duration %q: --since must be at least 1ms; for example --since 1h", since)
	}
	// Same guard as `kg graph query`: the window must not start at or before
	// the epoch.
	if now-d.Milliseconds() <= 0 {
		return 0, 0, fmt.Errorf("invalid duration %q: --since reaches before 1970", since)
	}
	return now - d.Milliseconds(), now, nil
}

func parseEntityArg(args []string) (string, string, error) {
	if len(args) == 0 {
		return "", "", errors.New("entity argument required (e.g. Service--my-service)")
	}
	const sep = "--"
	idx := strings.Index(args[0], sep)
	if idx <= 0 || idx+len(sep) >= len(args[0]) {
		return "", "", fmt.Errorf("entity argument must be Type--Name (e.g. Service--my-service), got: %q", args[0])
	}
	return args[0][:idx], args[0][idx+len(sep):], nil
}

func resolveEntityTypeAndName(cmd *cobra.Command, args []string) (string, string, error) {
	if len(args) > 0 {
		return parseEntityArg(args)
	}
	name, _ := cmd.Flags().GetString("name")
	entityType, _ := cmd.Flags().GetString("type")
	if entityType == "" || name == "" {
		return "", "", errors.New("entity type and name required: use positional arg (Type--Name) or --type/--name flags")
	}
	return entityType, name, nil
}

func toAnyMap(m map[string]string) map[string]any {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func scopeStr(scope map[string]string) string {
	if len(scope) == 0 {
		return ""
	}
	parts := make([]string, 0, len(scope))
	for k, v := range scope {
		parts = append(parts, k+"="+v)
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}

// parsePropertyFlag parses a property filter string into a PropertyMatcher.
// Supported formats:
//
//	name=value   — exact match (EQUALS)
//	name=~value  — substring match (CONTAINS); mirrors PromQL label-selector syntax
func parsePropertyFlag(s string) (PropertyMatcher, error) {
	name, op, value, ok := splitMatcher(s)
	if !ok {
		return PropertyMatcher{}, fmt.Errorf("--property %q: expected format name=value or name=~value", s)
	}
	return PropertyMatcher{Name: name, Op: op, Value: value}, nil
}

// splitMatcher splits a "name=value" or "name=~value" filter at its first "="
// and reports the operator: "=" for an exact match, "CONTAINS" when the "="
// is directly followed by "~". Splitting at the first "=" keeps a value that
// itself contains "=~" (for example "pattern=a=~b") intact. The last result is
// false when there is no "=" or the name is empty.
func splitMatcher(s string) (string, string, string, bool) {
	name, value, found := strings.Cut(s, "=")
	if !found || name == "" {
		return "", "", "", false
	}
	if rest, contains := strings.CutPrefix(value, "~"); contains {
		return name, "CONTAINS", rest, true
	}
	return name, "=", value, true
}

// insightMatcher is one predicate from --insight, applied client-side against
// the per-assertion entries inlined in SearchResult.Assertion and
// SearchResult.ConnectedAssertion when the request sets withInsights=true.
//
// The bare value "any" is represented as Key="" (wildcard) — it filters to
// entities that have at least one assertion but applies no predicate.
type insightMatcher struct {
	Key   string // "name", "severity", or "" for wildcard ("any")
	Op    string // "=" or "CONTAINS"; "" for wildcard
	Value string
}

// parseInsightFlag parses a --insight predicate.
//
//	any         — match any assertion (entity must have at least one)
//	key=value   — exact match
//	key=~value  — substring match (CONTAINS), allowed for name only
//
// Valid keys: name, severity.
func parseInsightFlag(s string) (insightMatcher, error) {
	if strings.EqualFold(strings.TrimSpace(s), "any") {
		return insightMatcher{}, nil
	}
	if strings.HasPrefix(s, "-") {
		return insightMatcher{}, fmt.Errorf("--insight %q: a predicate cannot start with \"-\"; use --insight any to match any insight, or --insight key=value", s)
	}
	name, op, value, ok := splitMatcher(s)
	if !ok {
		return insightMatcher{}, fmt.Errorf("--insight %q: expected 'any' or format key=value / key=~value", s)
	}
	m := insightMatcher{Key: strings.ToLower(name), Op: op, Value: value}
	if err := validateInsightMatcher(m); err != nil {
		return insightMatcher{}, err
	}
	return m, nil
}

func validateInsightMatcher(m insightMatcher) error {
	switch m.Key {
	case "name":
		return nil
	case "severity":
		if m.Op == "CONTAINS" {
			return errors.New("--insight severity: substring match (=~) is not supported; use severity=critical|warning|info")
		}
		return nil
	default:
		return fmt.Errorf("--insight %q: unsupported key (valid keys: name, severity)", m.Key)
	}
}

func readFileOrStdin(cmd *cobra.Command, path string) ([]byte, error) {
	if path == "-" {
		return io.ReadAll(cmd.InOrStdin())
	}
	if path == "" {
		fi, err := os.Stdin.Stat()
		if err != nil || (fi.Mode()&os.ModeCharDevice) != 0 {
			return nil, errors.New("no input: use -f <file> or pipe YAML via stdin")
		}
		return io.ReadAll(cmd.InOrStdin())
	}
	return os.ReadFile(path)
}

// searchByTypes fans out Search across multiple entity types and merges results.
// Server-side (5xx) failures for individual entity types are logged as warnings and skipped
// so that a broken type does not abort results for all other types.
// When the backend signals more pages (MaxLimitHit, or !LastPage) for a per-type
// page, a hint is emitted to stderr suggesting --page to fetch further results.
func searchByTypes(ctx context.Context, cmd *cobra.Command, client *Client, entityTypes []string, assertionsOnly, includePropagated bool, sc *ScopeCriteria, startMs, endMs int64, pageNum int, propertyFilters []PropertyMatcher) ([]SearchResult, error) {
	if startMs == 0 && endMs == 0 {
		now := time.Now().UnixMilli()
		startMs = now - 3600000
		endMs = now
	}
	var allResults []SearchResult
	for _, et := range entityTypes {
		page, err := searchTypePage(ctx, client, et, assertionsOnly, includePropagated, sc, startMs, endMs, pageNum, propertyFilters)
		if err != nil {
			var apiErr *APIError
			if errors.As(err, &apiErr) && apiErr.IsServerError() {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: skipping entity type %q — server error: %v\n", et, apiErr)
				continue
			}
			return nil, fmt.Errorf("search entity type %s: %w", et, err)
		}
		if hasMorePages(page) {
			cmdio.EmitHint(cmd.ErrOrStderr(),
				fmt.Sprintf("more results available for type %q (page %d returned %d) — use --page %d or narrow with --property/--namespace",
					et, pageNum, len(page.Entities), pageNum+1),
				"")
		}
		allResults = append(allResults, page.Entities...)
	}
	if allResults == nil {
		return []SearchResult{}, nil
	}
	return allResults, nil
}

func collectEntityTypes(cmd *cobra.Command, client *Client) ([]string, error) {
	now := time.Now()
	counts, err := client.CountEntityTypes(cmd.Context(), now.Add(-1*time.Hour).UnixMilli(), now.UnixMilli(), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to get entity types: %w", err)
	}
	types := make([]string, 0, len(counts))
	for t := range counts {
		types = append(types, t)
	}
	return types, nil
}

func resolveEntityTypes(cmd *cobra.Command, client *Client, entityType string) ([]string, error) {
	if entityType != "" {
		return []string{entityType}, nil
	}
	return collectEntityTypes(cmd, client)
}

// ---------------------------------------------------------------------------
// Stack status
// ---------------------------------------------------------------------------

func newStatusCommand(loader RESTConfigLoader) *cobra.Command {
	opts := &statusOpts{}
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show Knowledge Graph stack status.",
		Long: `Show Knowledge Graph stack status.

kgWriteApiEnabled reports whether the Knowledge Graph write API accepts writes
for this stack (used by gcx kg entities upsert and gcx kg relationships upsert).
It is absent when the server does not report it yet.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			status, err := client.GetStatus(cmd.Context())
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), status)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

type statusOpts struct {
	IO cmdio.Options
}

func (o *statusOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("json")
	o.IO.BindFlags(flags)
}

// ---------------------------------------------------------------------------
// Rules commands
// ---------------------------------------------------------------------------

func newRulesCommand(loader RESTConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "prom-rules",
		Short: "Manage Knowledge Graph Custom Prometheus rules.",
	}

	rulesListOpts := &rulesListOpts{}
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List Knowledge Graph Custom Prometheus rules.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := rulesListOpts.IO.Validate(); err != nil {
				return err
			}
			ctx := cmd.Context()
			crud, cfg, err := NewTypedCRUD(ctx, loader)
			if err != nil {
				return err
			}
			typedObjs, err := crud.List(ctx, rulesListOpts.Limit)
			if err != nil {
				return err
			}

			// Convert to K8s envelope unstructured once; all codecs (table,
			// wide, yaml, json) consume the same shape.
			objs := make([]unstructured.Unstructured, 0, len(typedObjs))
			for i := range typedObjs {
				rule := typedObjs[i].Spec
				res, err := RuleToResource(rule, cfg.Namespace)
				if err != nil {
					return fmt.Errorf("failed to convert rule %s to resource: %w", rule.Name, err)
				}
				objs = append(objs, res.ToUnstructured())
			}

			return rulesListOpts.IO.Encode(cmd.OutOrStdout(), objs)
		},
	}
	rulesListOpts.setup(listCmd.Flags())

	getOpts := &rulesGetOpts{}
	getCmd := &cobra.Command{
		Use:   "get <name>",
		Short: "Get a Knowledge Graph Custom Prometheus rule by name.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := getOpts.IO.Validate(); err != nil {
				return err
			}
			ctx := cmd.Context()
			crud, cfg, err := NewTypedCRUD(ctx, loader)
			if err != nil {
				return err
			}
			typedObj, err := crud.Get(ctx, args[0])
			if err != nil {
				return err
			}

			// Convert to K8s envelope Resource for all formats.
			res, err := RuleToResource(typedObj.Spec, cfg.Namespace)
			if err != nil {
				return fmt.Errorf("failed to convert rule %s to resource: %w", typedObj.Spec.Name, err)
			}

			return getOpts.IO.Encode(cmd.OutOrStdout(), res.ToUnstructured())
		},
	}
	getOpts.setup(getCmd.Flags())

	createCmd := newRulesUpsertCommand(loader,
		"Upload Knowledge Graph Custom Prometheus rules from a YAML file.",
		`  gcx kg prom-rules upsert -f rules.yaml

  # Validate against the backend and preview the diff without uploading:
  gcx kg prom-rules upsert -f rules.yaml --dry-run

  # Skip remote PromQL validation for rules too expensive to validate in time:
  gcx kg prom-rules upsert -f rules.yaml --skip-promql-eval`,
		Kind,
		"Knowledge Graph rules uploaded",
		true,
		runPromRulesDryRun,
		(*Client).UploadPromRules,
	)

	rulesDeleteOpts := &guardedDeleteOpts{}
	deleteCmd := &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete a Knowledge Graph Custom Prometheus rule by name.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runGuardedDelete(cmd, rulesDeleteOpts, loader, Kind, args[0],
				fmt.Sprintf("Delete Knowledge Graph rule %q?", args[0]),
				func(ctx context.Context, client *Client) error {
					return client.DeleteRule(ctx, args[0])
				})
		},
	}
	rulesDeleteOpts.setup(deleteCmd.Flags(), func(w io.Writer, m cmdio.SingleMutation) {
		cmdio.Success(w, "Knowledge Graph rule %q deleted", m.Target.Name)
	})

	schemaOpts := &rulesSchemaOpts{}
	schemaCmd := &cobra.Command{
		Use:   "schema",
		Short: "Fetch the live JSON Schema for Custom Prometheus rules from the backend.",
		Long: `Fetches the JSON Schema (Draft 2020-12) that describes the Custom Prometheus rules configuration
shape, derived from the backend DTO tree. Pipe to a file and point your editor at it for autocomplete and
deep validation when authoring prom-rules manifests.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := schemaOpts.IO.Validate(); err != nil {
				return err
			}
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			schema, err := client.GetPromRulesSchema(cmd.Context())
			if err != nil {
				return err
			}
			return schemaOpts.IO.Encode(cmd.OutOrStdout(), schema)
		},
	}
	schemaOpts.setup(schemaCmd.Flags())

	cmd.AddCommand(listCmd, getCmd, createCmd, deleteCmd, schemaCmd)
	return cmd
}

type rulesSchemaOpts struct {
	IO cmdio.Options
}

func (o *rulesSchemaOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("json")
	o.IO.BindFlags(flags)
}

type rulesListOpts struct {
	IO    cmdio.Options
	Limit int64
}

func (o *rulesListOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterTable(&o.IO, RuleTable())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
	flags.Int64Var(&o.Limit, "limit", 50, "Maximum number of items to return (0 for all)")
}

type rulesGetOpts struct {
	IO cmdio.Options
}

func (o *rulesGetOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
}

// ruleStats holds counts derived from a rule file spec.
type ruleStats struct {
	groups, rules, alerts, recording int
}

// ruleSpecStats walks the rule file spec and returns counts.
func ruleSpecStats(obj unstructured.Unstructured) ruleStats {
	var s ruleStats
	spec, ok := obj.Object["spec"].(map[string]any)
	if !ok {
		return s
	}
	groupList, _ := spec["groups"].([]any)
	s.groups = len(groupList)
	for _, g := range groupList {
		gMap, ok := g.(map[string]any)
		if !ok {
			continue
		}
		ruleList, _ := gMap["rules"].([]any)
		s.rules += len(ruleList)
		for _, r := range ruleList {
			rMap, ok := r.(map[string]any)
			if !ok {
				continue
			}
			if alert, _ := rMap["alert"].(string); alert != "" {
				s.alerts++
			}
			if record, _ := rMap["record"].(string); record != "" {
				s.recording++
			}
		}
	}
	return s
}

func RuleTable() cmdio.Table[unstructured.Unstructured] {
	return cmdio.Table[unstructured.Unstructured]{Columns: []cmdio.Column[unstructured.Unstructured]{
		{Header: "NAME", Content: func(obj unstructured.Unstructured) string { return obj.GetName() }},
		{Header: "GROUPS", Content: func(obj unstructured.Unstructured) string { return strconv.Itoa(ruleSpecStats(obj).groups) }},
		{Header: "RULES", Content: func(obj unstructured.Unstructured) string { return strconv.Itoa(ruleSpecStats(obj).rules) }},
		{Header: "ALERTS", Visible: cmdio.WideOnly, Content: func(obj unstructured.Unstructured) string { return strconv.Itoa(ruleSpecStats(obj).alerts) }},
		{Header: "RECORDING", Visible: cmdio.WideOnly, Content: func(obj unstructured.Unstructured) string { return strconv.Itoa(ruleSpecStats(obj).recording) }},
	}}
}

// ---------------------------------------------------------------------------
// Model rules, suppressions, relabel rules commands
// ---------------------------------------------------------------------------

func newModelRulesCommand(loader RESTConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "model-rules",
		Short: "Manage model rules in the Knowledge Graph.",
	}

	createCmd := newRulesUpsertCommand(loader,
		"Upload model rules from a YAML file.",
		`  gcx kg model-rules upsert -f model-rules.yaml

  # Validate against the backend and preview the diff without uploading:
  gcx kg model-rules upsert -f model-rules.yaml --dry-run`,
		"ModelRules",
		"Model rules uploaded",
		false,
		func(cmd *cobra.Command, ioOpts *cmdio.Options, client *Client, data []byte, _ bool) error {
			return runModelRulesDryRun(cmd, ioOpts, client, data)
		},
		func(client *Client, ctx context.Context, yamlContent string, _ bool) error {
			return client.UploadModelRules(ctx, yamlContent)
		},
	)

	listOpts := &modelRulesListOpts{}
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List all custom model rules configurations.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := listOpts.IO.Validate(); err != nil {
				return err
			}
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			names, err := client.ListModelRuleNames(cmd.Context())
			if err != nil {
				return err
			}
			return listOpts.IO.Encode(cmd.OutOrStdout(), names)
		},
	}
	listOpts.setup(listCmd.Flags())

	getOpts := &modelRulesGetOpts{}
	getCmd := &cobra.Command{
		Use:   "get <name>",
		Short: "Get a custom model rules configuration by name.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := getOpts.IO.Validate(); err != nil {
				return err
			}
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			rules, err := client.GetModelRules(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return getOpts.IO.Encode(cmd.OutOrStdout(), rules)
		},
	}
	getOpts.setup(getCmd.Flags())

	deleteOpts := &guardedDeleteOpts{}
	deleteCmd := &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete a custom model rules configuration by name.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runGuardedDelete(cmd, deleteOpts, loader, "ModelRules", args[0],
				fmt.Sprintf("Delete model rules %q?", args[0]),
				func(ctx context.Context, client *Client) error {
					return client.DeleteModelRules(ctx, args[0])
				})
		},
	}
	deleteOpts.setup(deleteCmd.Flags(), func(w io.Writer, m cmdio.SingleMutation) {
		cmdio.Success(w, "Model rules %q deleted", m.Target.Name)
	})

	schemaOpts := &modelRulesSchemaOpts{}
	schemaCmd := &cobra.Command{
		Use:   "schema",
		Short: "Fetch the live JSON Schema for ModelRules from the backend.",
		Long: `Fetches the JSON Schema (Draft 2020-12) that describes the ModelRules configuration shape,
derived from the backend DTO tree. Pipe to a file and point your editor at it for autocomplete and
deep validation when authoring model rules manifests.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := schemaOpts.IO.Validate(); err != nil {
				return err
			}
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			schema, err := client.GetModelRulesSchema(cmd.Context())
			if err != nil {
				return err
			}
			return schemaOpts.IO.Encode(cmd.OutOrStdout(), schema)
		},
	}
	schemaOpts.setup(schemaCmd.Flags())

	cmd.AddCommand(createCmd, listCmd, getCmd, deleteCmd, schemaCmd)
	return cmd
}

type modelRulesSchemaOpts struct {
	IO cmdio.Options
}

func (o *modelRulesSchemaOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("json")
	o.IO.BindFlags(flags)
}

type modelRulesListOpts struct {
	IO cmdio.Options
}

func (o *modelRulesListOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterTable(&o.IO, ModelRulesNameTable())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
}

type modelRulesGetOpts struct {
	IO cmdio.Options
}

func (o *modelRulesGetOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
}

func ModelRulesNameTable() cmdio.Table[string] {
	return cmdio.Table[string]{Columns: []cmdio.Column[string]{
		{Header: "NAME", Content: func(n string) string { return n }},
	}}
}

func newSuppressionsCommand(loader RESTConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "suppressions",
		Short: "Manage alert suppressions in the Knowledge Graph.",
	}

	listOpts := &suppressionsListOpts{}
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List all alert suppressions.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := listOpts.IO.Validate(); err != nil {
				return err
			}
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			suppressions, err := client.GetSuppressions(cmd.Context())
			if err != nil {
				return err
			}
			return listOpts.IO.Encode(cmd.OutOrStdout(), suppressions.DisabledAlertConfigs)
		},
	}
	listOpts.setup(listCmd.Flags())

	createOpts := &suppressionsCreateOpts{}
	createCmd := &cobra.Command{
		Use:   "upsert",
		Short: "Upsert (create or update) one or more suppressions from a YAML file or stdin.",
		Long: `Upsert (create or update) one or more suppressions from a YAML file or stdin.

Applies the entries in the input file, creating each suppression when absent or
updating it when present. Remote suppressions absent from the file are never
deleted. Use --dry-run to validate against the backend and preview the diff,
scoped to the entries in the input file, without uploading.

The input may be a disabledAlertConfigs wrapper, one bare suppression, or a bare
list of suppressions (what suppressions list prints). Field names are
case-sensitive and unknown fields are rejected.

managedBy is sent as given: keep it, as list prints it, to preserve a Terraform
owner. An entry that omits it is stored without one.`,
		Example: `  gcx kg suppressions upsert -f suppressions.yaml

  # Re-apply everything list prints:
  gcx kg suppressions list -o yaml | gcx kg suppressions upsert -f -

  # Validate against the backend and preview the diff without uploading:
  gcx kg suppressions upsert -f suppressions.yaml --dry-run

  echo 'disabledAlertConfigs:
    - name: my-suppression
      matchLabels:
        alertname: ErrorRatioBreach
        job: my-service' | gcx kg suppressions upsert`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := createOpts.IO.Validate(); err != nil {
				return err
			}
			data, err := readFileOrStdin(cmd, createOpts.File)
			if err != nil {
				return err
			}
			parsed, err := parseSuppressions(data)
			if err != nil {
				return fmt.Errorf("failed to parse suppressions file: %w", err)
			}
			if len(parsed) == 0 {
				return errors.New("no suppressions found in file")
			}
			for i, s := range parsed {
				if s.Name == "" {
					return fmt.Errorf("suppression %d has an empty name", i)
				}
			}
			suppressions := Suppressions{DisabledAlertConfigs: parsed}
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			if createOpts.DryRun {
				return runSuppressionsDryRun(cmd, &createOpts.IO, client, &suppressions)
			}
			total := len(suppressions.DisabledAlertConfigs)
			result := cmdio.NewBatchMutation("upserted")
			for i, s := range suppressions.DisabledAlertConfigs {
				// managedBy is sent as given: the backend replaces the whole entry
				// by name, so omitting it would clear a stored "terraform" owner.
				if err := client.UpsertSuppression(cmd.Context(), s); err != nil {
					failure := fmt.Errorf("failed to upsert suppression %q (%d/%d succeeded): %w", s.Name, i, total, err)
					if i == 0 {
						// Nothing succeeded: no result document is owed, so
						// the standard error path emits the single error
						// document (agent mode) or stderr rendering (human).
						return failure
					}
					// Partial failure: the loop stops at the first error, so
					// entries after it were never attempted (skipped).
					result.Summary = cmdio.MutationSummary{Succeeded: i, Failed: 1, Skipped: total - i - 1}
					result.Failures = append(result.Failures, cmdio.MutationFailure{
						Target: cmdio.MutationTarget{Kind: "Suppression", Name: s.Name},
						Error:  err.Error(),
					})
					cmdio.EmitWarn(cmd.ErrOrStderr(), failure.Error())
					if encErr := createOpts.IO.Encode(cmd.OutOrStdout(), result); encErr != nil {
						return encErr
					}
					// The result document (with the enumerated failure) is
					// already on stdout — EmittedError carries exit 4
					// without a second error document.
					return gcxerrors.NewEmittedError(gcxerrors.ExitPartialFailure, failure)
				}
			}
			result.Summary = cmdio.MutationSummary{Succeeded: total}
			return createOpts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	createOpts.setup(createCmd.Flags())

	deleteOpts := &guardedDeleteOpts{}
	deleteCmd := &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete a suppression by name.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runGuardedDelete(cmd, deleteOpts, loader, "Suppression", args[0],
				fmt.Sprintf("Delete suppression %q?", args[0]),
				func(ctx context.Context, client *Client) error {
					return client.DeleteSuppression(ctx, args[0])
				})
		},
	}
	deleteOpts.setup(deleteCmd.Flags(), func(w io.Writer, m cmdio.SingleMutation) {
		cmdio.Success(w, "Suppression %q deleted", m.Target.Name)
	})

	cmd.AddCommand(listCmd, createCmd, deleteCmd)
	return cmd
}

func newNotificationsCommand(loader RESTConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "notifications",
		Short: "Manage alert notification configs in the Knowledge Graph.",
		Long: `Manage alert notification configs (AlertConfig) in the Knowledge Graph.

These govern how matched alerts notify — the labels an alert must match, extra
alert labels and annotations to attach, the "for" duration, and the silenced
flag. Distinct from "gcx kg suppressions", which manages disabled-alert configs.`,
	}

	listOpts := &notificationsListOpts{}
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List alert notification configs, optionally filtered by category.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := listOpts.IO.Validate(); err != nil {
				return err
			}
			category := NotificationCategory(listOpts.Category)
			if listOpts.Category != "" && !category.IsValid() {
				return fmt.Errorf("invalid --category %q: must be one of request, resource, health, slo", listOpts.Category)
			}
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			configs, err := client.ListNotifications(cmd.Context(), category)
			if err != nil {
				return err
			}
			return listOpts.IO.Encode(cmd.OutOrStdout(), configs.AlertConfigs)
		},
	}
	listOpts.setup(listCmd.Flags())

	getOpts := &notificationsGetOpts{}
	getCmd := &cobra.Command{
		Use:   "get <name>",
		Short: "Get an alert notification config by name.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := getOpts.IO.Validate(); err != nil {
				return err
			}
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			config, err := client.GetNotification(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return getOpts.IO.Encode(cmd.OutOrStdout(), config)
		},
	}
	getOpts.setup(getCmd.Flags())

	createOpts := &notificationsCreateOpts{}
	createCmd := &cobra.Command{
		Use:   "upsert",
		Short: "Upsert (create or update) one or more alert notification configs from a YAML file or stdin.",
		Long: `Upsert (create or update) one or more alert notification configs from a YAML file or stdin.

Applies the entries in the input file, creating each config when absent or
updating it when present. Remote configs absent from the file are never
deleted.

The input may be an alertConfigs wrapper, one bare config, or a bare list of
configs, so YAML output from notifications get or list can be edited and passed
back directly. Field names are case-sensitive, and unknown fields are rejected.`,
		Example: `  gcx kg notifications upsert -f notifications.yaml

  echo 'alertConfigs:
    - name: api-server-latency
      matchLabels:
        asserts_slo_name: api-server-latency
      for: 5m
      silenced: false' | gcx kg notifications upsert`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := createOpts.IO.Validate(); err != nil {
				return err
			}
			data, err := readFileOrStdin(cmd, createOpts.File)
			if err != nil {
				return err
			}
			configs, err := parseNotificationConfigs(data)
			if err != nil {
				return fmt.Errorf("failed to parse notifications file: %w", err)
			}
			if len(configs) == 0 {
				return errors.New("no notification configs found in file")
			}
			for i, ac := range configs {
				if ac.Name == "" {
					return fmt.Errorf("notification config %d has an empty name", i)
				}
			}
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			total := len(configs)
			result := cmdio.NewBatchMutation("upserted")
			for i, ac := range configs {
				if err := client.UpsertNotification(cmd.Context(), ac); err != nil {
					failure := fmt.Errorf("failed to upsert notification config %q (%d/%d succeeded): %w", ac.Name, i, total, err)
					if i == 0 {
						// Nothing succeeded: no result document is owed, so the
						// standard error path emits the single error document
						// (agent mode) or stderr rendering (human).
						return failure
					}
					// Partial failure: the loop stops at the first error, so
					// entries after it were never attempted (skipped).
					result.Summary = cmdio.MutationSummary{Succeeded: i, Failed: 1, Skipped: total - i - 1}
					result.Failures = append(result.Failures, cmdio.MutationFailure{
						Target: cmdio.MutationTarget{Kind: "AlertConfig", Name: ac.Name},
						Error:  err.Error(),
					})
					cmdio.EmitWarn(cmd.ErrOrStderr(), failure.Error())
					if encErr := createOpts.IO.Encode(cmd.OutOrStdout(), result); encErr != nil {
						return encErr
					}
					// The result document (with the enumerated failure) is
					// already on stdout — EmittedError carries exit 4 without a
					// second error document.
					return gcxerrors.NewEmittedError(gcxerrors.ExitPartialFailure, failure)
				}
			}
			result.Summary = cmdio.MutationSummary{Succeeded: total}
			return createOpts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	createOpts.setup(createCmd.Flags())

	deleteOpts := &guardedDeleteOpts{}
	deleteCmd := &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete an alert notification config by name.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runGuardedDelete(cmd, deleteOpts, loader, "AlertConfig", args[0],
				fmt.Sprintf("Delete notification config %q?", args[0]),
				func(ctx context.Context, client *Client) error {
					return client.DeleteNotification(ctx, args[0])
				})
		},
	}
	deleteOpts.setup(deleteCmd.Flags(), func(w io.Writer, m cmdio.SingleMutation) {
		cmdio.Success(w, "Notification config %q deleted", m.Target.Name)
	})

	cmd.AddCommand(listCmd, getCmd, createCmd, deleteCmd)
	return cmd
}

// parseNotificationConfigs accepts the shapes notifications get and list print
// (one config, or a list of configs) as well as an alertConfigs wrapper, and
// rejects unknown fields so a misspelled key isn't silently dropped.
func parseNotificationConfigs(data []byte) ([]AlertConfig, error) {
	return parseConfigShapes(data, "a notification config", "configs", "alertConfigs", "an alertConfigs wrapper",
		func(w AlertConfigs) []AlertConfig { return w.AlertConfigs })
}

// parseSuppressions accepts the shapes suppressions list prints (a list of
// suppressions), one suppression, or a disabledAlertConfigs wrapper, and rejects
// unknown fields so a misspelled key isn't silently dropped.
func parseSuppressions(data []byte) ([]Suppression, error) {
	return parseConfigShapes(data, "a suppression", "suppressions", "disabledAlertConfigs", "a disabledAlertConfigs wrapper",
		func(w Suppressions) []Suppression { return w.DisabledAlertConfigs })
}

// parseConfigShapes decodes data as a list of T, a single T, or a wrapper W
// identified by its top-level wrapperKey, with unknown fields rejected. singular
// and plural name the item, and wrapperDesc the wrapper, in the error shown when
// the input is none of those.
func parseConfigShapes[T, W any](data []byte, singular, plural, wrapperKey, wrapperDesc string, unwrap func(W) []T) ([]T, error) {
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, err
	}
	if len(document.Content) == 0 {
		return nil, nil
	}

	root := document.Content[0]
	decodeStrict := func(v any) error {
		decoder := yaml.NewDecoder(bytes.NewReader(data))
		decoder.KnownFields(true)
		if err := decoder.Decode(v); err != nil {
			return err
		}
		// Reject later documents instead of dropping them, so joined get output
		// can't silently lose every config after the first. yaml.v3 decodes a
		// trailing "---" as an empty null document, which is allowed.
		for {
			var extra yaml.Node
			err := decoder.Decode(&extra)
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			if len(extra.Content) > 0 && extra.Content[0].Tag != "!!null" {
				return fmt.Errorf("multiple YAML documents are not supported; put the %s in one list", plural)
			}
		}
	}

	switch root.Kind {
	case yaml.SequenceNode:
		var items []T
		if err := decodeStrict(&items); err != nil {
			return nil, err
		}
		return items, nil
	case yaml.MappingNode:
		for i := 0; i < len(root.Content); i += 2 {
			if root.Content[i].Value != wrapperKey {
				continue
			}
			var wrapped W
			if err := decodeStrict(&wrapped); err != nil {
				return nil, err
			}
			return unwrap(wrapped), nil
		}
		var item T
		if err := decodeStrict(&item); err != nil {
			return nil, err
		}
		return []T{item}, nil
	default:
		return nil, fmt.Errorf("expected %s, a list of %s, or %s", singular, plural, wrapperDesc)
	}
}

type notificationsListOpts struct {
	Category string
	IO       cmdio.Options
}

func (o *notificationsListOpts) setup(flags *pflag.FlagSet) {
	flags.StringVar(&o.Category, "category", "", "Filter by category: request, resource, health, or slo.")
	cmdio.RegisterTable(&o.IO, NotificationTable())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
}

type notificationsGetOpts struct {
	IO cmdio.Options
}

func (o *notificationsGetOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
}

type notificationsCreateOpts struct {
	File string
	IO   cmdio.Options
}

func (o *notificationsCreateOpts) setup(flags *pflag.FlagSet) {
	flags.StringVarP(&o.File, "file", "f", "", "Input file (YAML), or '-' for stdin. Reads from stdin if omitted.")
	o.IO.RegisterCustomCodec("text", &NotificationsUpsertTextCodec{})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
}

// NotificationsUpsertTextCodec renders the `notifications upsert` write result
// (a cmdio.BatchMutation) as the styled one-line summary in the default text
// format, while -o json/yaml emit the structured mutation document.
type NotificationsUpsertTextCodec struct{}

func (c *NotificationsUpsertTextCodec) Format() format.Format { return "text" }

func (c *NotificationsUpsertTextCodec) Encode(w io.Writer, v any) error {
	result, ok := v.(cmdio.BatchMutation)
	if !ok {
		return errors.New("invalid data type for text codec: expected cmdio.BatchMutation")
	}
	if result.Summary.Failed > 0 {
		cmdio.Warning(w, "%d notification config(s) upserted, %d failed (%d skipped)",
			result.Summary.Succeeded, result.Summary.Failed, result.Summary.Skipped)
		return nil
	}
	cmdio.Success(w, "%d notification config(s) upserted", result.Summary.Succeeded)
	return nil
}

func (c *NotificationsUpsertTextCodec) Decode(_ io.Reader, _ any) error {
	return errors.New("text format does not support decoding")
}

func NotificationTable() cmdio.Table[AlertConfig] {
	return cmdio.Table[AlertConfig]{Columns: []cmdio.Column[AlertConfig]{
		{Header: "NAME", Content: func(ac AlertConfig) string { return ac.Name }},
		{Header: "MATCH LABELS", Content: func(ac AlertConfig) string { return scopeStr(ac.MatchLabels) }},
		{Header: "FOR", Content: func(ac AlertConfig) string { return ac.For }},
		{Header: "SILENCED", Content: func(ac AlertConfig) string { return strconv.FormatBool(ac.Silenced) }},
	}}
}

type suppressionsCreateOpts struct {
	File   string
	DryRun bool
	IO     cmdio.Options
}

func (o *suppressionsCreateOpts) setup(flags *pflag.FlagSet) {
	flags.StringVarP(&o.File, "file", "f", "", "Input file (YAML), or '-' for stdin. Reads from stdin if omitted.")
	flags.BoolVar(&o.DryRun, "dry-run", false, "Validate against the backend and show a diff without uploading.")
	o.IO.RegisterCustomCodec("text", &SuppressionsDryRunTextCodec{})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
}

// SuppressionChange describes one entry-level change `upsert` would apply in a
// dry-run. Action is one of:
//   - "add"    — present locally, absent remotely; `upsert` will add it.
//   - "modify" — present in both but differing; `upsert` will update it.
//
// The dry-run is scoped to the entries in the input file. `upsert` never
// deletes, so remote entries absent from the file are not reported and not
// shown in the diff, keeping the output focused on what `upsert` will
// actually do.
type SuppressionChange struct {
	Name   string `json:"name" yaml:"name"`
	Action string `json:"action" yaml:"action"`
}

// SuppressionsDryRunResult is the structured result of `suppressions upsert
// --dry-run`. It is rendered as a unified diff in the default text format and as
// this struct under -o json/yaml (and the agents format) so consumers do not
// have to parse diff text. Reaching this result implies validation passed.
//
// Both Changes and Diff are scoped to the input file's entries: Changed reports
// whether `upsert` would add or modify anything.
type SuppressionsDryRunResult struct {
	Valid   bool                `json:"valid" yaml:"valid"`
	Changed bool                `json:"changed" yaml:"changed"`
	Changes []SuppressionChange `json:"changes" yaml:"changes"`
	Diff    string              `json:"diff,omitempty" yaml:"diff,omitempty"`
}

// runSuppressionsDryRun validates the parsed suppressions against the backend's
// server-side validator and, if valid, reports what `upsert` would add or modify
// versus the current remote configuration. It never writes. A diagnostic banner
// goes to stderr; the result (unified diff in text mode, structured object under
// -o json/yaml) goes to stdout so pipe consumers receive clean input.
func runSuppressionsDryRun(cmd *cobra.Command, ioOpts *cmdio.Options, client *Client, local *Suppressions) error {
	if err := client.ValidateSuppressions(cmd.Context(), local); err != nil {
		return err
	}

	remote, err := client.GetSuppressions(cmd.Context())
	if err != nil {
		return err
	}

	result, err := buildSuppressionsDryRunResult(remote, local)
	if err != nil {
		return err
	}

	if result.Changed {
		cmdio.Info(cmd.ErrOrStderr(), "[dry-run] suppressions are valid; %d change(s) (remote -> local)", len(result.Changes))
	} else {
		cmdio.Info(cmd.ErrOrStderr(), "[dry-run] suppressions are valid; no changes")
	}
	return ioOpts.Encode(cmd.OutOrStdout(), result)
}

// buildSuppressionsDryRunResult compares the input file's entries against their
// remote counterparts (matched by name), producing per-entry add/modify changes
// and a canonical-YAML unified diff scoped to those entries. Remote entries
// absent from the file are ignored — `upsert` never deletes — so surfacing
// them would only add noise.
//
// managedBy is compared like any other field: an upsert replaces the stored entry
// of the same name with the request as sent, so a file that omits managedBy
// clears a "terraform" owner.
func buildSuppressionsDryRunResult(remote, local *Suppressions) (SuppressionsDryRunResult, error) {
	remoteByName := make(map[string]Suppression, len(remote.DisabledAlertConfigs))
	for _, s := range remote.DisabledAlertConfigs {
		remoteByName[s.Name] = s
	}

	// remoteScoped/localScoped hold the entries the diff compares, in file
	// order. Added entries appear only in localScoped.
	// changes is non-nil so it serializes as [] rather than null when empty.
	changes := []SuppressionChange{}
	var (
		remoteScoped Suppressions
		localScoped  Suppressions
	)
	for _, s := range local.DisabledAlertConfigs {
		r, ok := remoteByName[s.Name]
		if !ok {
			changes = append(changes, SuppressionChange{Name: s.Name, Action: "add"})
			localScoped.DisabledAlertConfigs = append(localScoped.DisabledAlertConfigs, s)
			continue
		}
		remoteScoped.DisabledAlertConfigs = append(remoteScoped.DisabledAlertConfigs, r)
		localScoped.DisabledAlertConfigs = append(localScoped.DisabledAlertConfigs, s)
		if !suppressionEqual(r, s) {
			changes = append(changes, SuppressionChange{Name: s.Name, Action: "modify"})
		}
	}

	result := SuppressionsDryRunResult{Valid: true, Changed: len(changes) > 0, Changes: changes}
	if !result.Changed {
		return result, nil
	}

	remoteYAML, err := normalizeYAMLForDiff(&remoteScoped)
	if err != nil {
		return SuppressionsDryRunResult{}, fmt.Errorf("render remote suppressions: %w", err)
	}
	localYAML, err := normalizeYAMLForDiff(&localScoped)
	if err != nil {
		return SuppressionsDryRunResult{}, fmt.Errorf("render local suppressions: %w", err)
	}
	diff, err := unifiedYAMLDiff(remoteYAML, localYAML)
	if err != nil {
		return SuppressionsDryRunResult{}, fmt.Errorf("render suppressions diff: %w", err)
	}
	result.Diff = diff
	return result, nil
}

func suppressionEqual(a, b Suppression) bool {
	return a.Name == b.Name && a.ManagedBy == b.ManagedBy && maps.Equal(a.MatchLabels, b.MatchLabels)
}

// SuppressionsDryRunTextCodec is the "text" codec for `suppressions upsert`.
// A dry-run result renders as its unified diff (or nothing when there are no
// changes, keeping stdout empty for pipe consumers); the real write path's
// cmdio.BatchMutation renders as the styled one-line summary the command has
// always printed.
type SuppressionsDryRunTextCodec struct{}

func (c *SuppressionsDryRunTextCodec) Format() format.Format { return "text" }

func (c *SuppressionsDryRunTextCodec) Encode(w io.Writer, v any) error {
	switch result := v.(type) {
	case SuppressionsDryRunResult:
		if result.Diff == "" {
			return nil
		}
		_, err := io.WriteString(w, result.Diff)
		return err
	case cmdio.BatchMutation:
		if result.Summary.Failed > 0 {
			cmdio.Warning(w, "%d suppression(s) upserted, %d failed (%d skipped)",
				result.Summary.Succeeded, result.Summary.Failed, result.Summary.Skipped)
			return nil
		}
		cmdio.Success(w, "%d suppression(s) upserted", result.Summary.Succeeded)
		return nil
	default:
		return errors.New("invalid data type for text codec: expected SuppressionsDryRunResult or BatchMutation")
	}
}

func (c *SuppressionsDryRunTextCodec) Decode(_ io.Reader, _ any) error {
	return errors.New("text format does not support decoding")
}

// normalizeYAMLForDiff marshals a value to canonical YAML so that two configs
// with equivalent content but different key ordering or formatting compare and
// diff cleanly.
func normalizeYAMLForDiff(v any) (string, error) {
	out, err := yaml.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// unifiedYAMLDiff renders a unified diff of remote vs local canonical YAML.
func unifiedYAMLDiff(remote, local string) (string, error) {
	return difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A:        difflib.SplitLines(remote),
		B:        difflib.SplitLines(local),
		FromFile: "remote",
		ToFile:   "local",
		Context:  3,
	})
}

// ---------------------------------------------------------------------------
// model-rules / prom-rules upsert --dry-run
//
// These mirror the suppressions dry-run (validate-then-diff), but model-rules
// and prom-rules manage a single named config per file rather than a batch, so
// the result describes one config: add, modify, or no-op. See runSuppressionsDryRun.
//
// Note the deliberate YAML-library split: suppressions parse/diff with
// gopkg.in/yaml.v3 because Suppression carries yaml: tags and only simple types.
// The rule types here carry only json: tags (PromRule.Duration maps the YAML key
// "for") and ModelRules embeds json.RawMessage, both of which yaml.v3 mishandles,
// so the rules path uses sigs.k8s.io/yaml (YAML->JSON->struct) for correctness.
// ---------------------------------------------------------------------------

type rulesCreateOpts struct {
	File           string
	DryRun         bool
	SkipPromQLEval bool
	IO             cmdio.Options
}

func (o *rulesCreateOpts) setup(flags *pflag.FlagSet, successMsg string, withSkipPromQLEval bool) {
	flags.StringVarP(&o.File, "file", "f", "", "Input file (YAML), or '-' for stdin.")
	flags.BoolVar(&o.DryRun, "dry-run", false, "Validate against the backend and show a diff without uploading.")
	if withSkipPromQLEval {
		flags.BoolVar(&o.SkipPromQLEval, "skip-promql-eval", false,
			"Skip the backend's remote PromQL validation (each expression is otherwise executed against the stack's "+
				"metrics datasource). Use for expensive rules that time out. Syntax and Asserts metadata checks still run, "+
				"so a rule that parses but is invalid is accepted and fails later at ruler evaluation. Backends without "+
				"support for the parameter ignore it and validate as before.")
	}
	o.IO.RegisterCustomCodec("text", &RulesDryRunTextCodec{SuccessMsg: successMsg})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
}

// newRulesUpsertCommand builds the shared `upsert` command for the model-rules
// and prom-rules groups: both read a single named config from a YAML file (or
// stdin) and both support --dry-run (validate + client-side diff, no writes).
// dryRun runs the validate/diff path; upload performs the real PUT; kind names
// the mutated resource in the result document and successMsg is the human
// one-liner printed after a real upsert. withSkipPromQLEval registers
// --skip-promql-eval and passes its value to dryRun and upload; commands
// without the flag always receive false.
func newRulesUpsertCommand(
	loader RESTConfigLoader,
	short, example, kind, successMsg string,
	withSkipPromQLEval bool,
	dryRun func(cmd *cobra.Command, ioOpts *cmdio.Options, client *Client, data []byte, skipPromQLEval bool) error,
	upload func(client *Client, ctx context.Context, yamlContent string, skipPromQLEval bool) error,
) *cobra.Command {
	opts := &rulesCreateOpts{}
	createCmd := &cobra.Command{
		Use:     "upsert",
		Short:   short,
		Example: example,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			data, err := readFileOrStdin(cmd, opts.File)
			if err != nil {
				return fmt.Errorf("failed to read file: %w", err)
			}
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			if opts.DryRun {
				return dryRun(cmd, &opts.IO, client, data, opts.SkipPromQLEval)
			}
			if err := upload(client, cmd.Context(), string(data), opts.SkipPromQLEval); err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(),
				cmdio.NewSingleMutation("upserted", cmdio.MutationTarget{Kind: kind}))
		},
	}
	opts.setup(createCmd.Flags(), successMsg, withSkipPromQLEval)
	_ = createCmd.MarkFlagRequired("file")
	return createCmd
}

// RulesDryRunResult is the structured result of a model-rules / prom-rules
// `upsert --dry-run`. Unlike suppressions (a batch), these commands manage a
// single named config per file, so the result describes one config. It is
// rendered as a unified diff in the default text format and as this struct under
// -o json/yaml (and the agents format). Reaching this result implies validation
// passed. Action is one of:
//   - "add"    — absent remotely; `upsert` will add it.
//   - "modify" — present remotely but differing; `upsert` will update it.
//   - "none"   — present remotely and identical; `upsert` is a no-op.
type RulesDryRunResult struct {
	Valid   bool   `json:"valid" yaml:"valid"`
	Changed bool   `json:"changed" yaml:"changed"`
	Action  string `json:"action" yaml:"action"`
	Name    string `json:"name" yaml:"name"`
	Diff    string `json:"diff,omitempty" yaml:"diff,omitempty"`
}

// runModelRulesDryRun validates the model rules file against the backend's
// synchronous validator and, if valid, reports what `upsert` would add or modify
// versus the current remote config. It never writes. A diagnostic banner goes to
// stderr; the result (diff in text mode, struct under -o json/yaml) to stdout.
func runModelRulesDryRun(cmd *cobra.Command, ioOpts *cmdio.Options, client *Client, data []byte) error {
	ctx := cmd.Context()

	var local ModelRules
	if err := k8syaml.Unmarshal(data, &local); err != nil {
		return fmt.Errorf("failed to parse model-rules file: %w", err)
	}
	if local.Name == "" {
		return errors.New("model-rules file has no name")
	}

	if err := client.ValidateModelRules(ctx, string(data)); err != nil {
		return err
	}

	remote, found, err := client.getModelRulesForDiff(ctx, local.Name)
	if err != nil {
		return err
	}

	localYAML, err := normalizeK8sYAMLForDiff(modelRulesForDiff(local))
	if err != nil {
		return fmt.Errorf("render local model rules: %w", err)
	}
	var remoteYAML string
	if found {
		remoteYAML, err = normalizeK8sYAMLForDiff(modelRulesForDiff(*remote))
		if err != nil {
			return fmt.Errorf("render remote model rules: %w", err)
		}
	}

	result, err := buildRulesDryRunResult(local.Name, remoteYAML, localYAML, found)
	if err != nil {
		return err
	}
	reportRulesDryRun(cmd, "model rules", result)
	return ioOpts.Encode(cmd.OutOrStdout(), result)
}

// runPromRulesDryRun is the prom-rules counterpart to runModelRulesDryRun.
func runPromRulesDryRun(cmd *cobra.Command, ioOpts *cmdio.Options, client *Client, data []byte, skipPromQLEval bool) error {
	ctx := cmd.Context()

	var local Rule
	if err := k8syaml.Unmarshal(data, &local); err != nil {
		return fmt.Errorf("failed to parse prom-rules file: %w", err)
	}
	if local.Name == "" {
		return errors.New("prom-rules file has no name")
	}

	if err := client.ValidatePromRules(ctx, string(data), skipPromQLEval); err != nil {
		return err
	}

	remote, found, err := client.getPromRuleForDiff(ctx, local.Name)
	if err != nil {
		return err
	}

	localYAML, err := normalizeK8sYAMLForDiff(local)
	if err != nil {
		return fmt.Errorf("render local prom-rules: %w", err)
	}
	var remoteYAML string
	if found {
		remoteYAML, err = normalizeK8sYAMLForDiff(*remote)
		if err != nil {
			return fmt.Errorf("render remote prom-rules: %w", err)
		}
	}

	result, err := buildRulesDryRunResult(local.Name, remoteYAML, localYAML, found)
	if err != nil {
		return err
	}
	reportRulesDryRun(cmd, "prom-rules", result)
	return ioOpts.Encode(cmd.OutOrStdout(), result)
}

// buildRulesDryRunResult compares a single local config's canonical YAML against
// its remote counterpart. found is false (remoteYAML "") when the config does not
// exist remotely, which `create` would add. Reaching this implies validation
// passed.
func buildRulesDryRunResult(name, remoteYAML, localYAML string, found bool) (RulesDryRunResult, error) {
	result := RulesDryRunResult{Valid: true, Name: name}
	switch {
	case !found:
		result.Action = "add"
		result.Changed = true
	case remoteYAML != localYAML:
		result.Action = "modify"
		result.Changed = true
	default:
		result.Action = "none"
		return result, nil
	}

	diff, err := unifiedYAMLDiff(remoteYAML, localYAML)
	if err != nil {
		return RulesDryRunResult{}, fmt.Errorf("render rules diff: %w", err)
	}
	result.Diff = diff
	return result, nil
}

// reportRulesDryRun writes the stderr banner summarizing a rules dry-run.
func reportRulesDryRun(cmd *cobra.Command, kind string, result RulesDryRunResult) {
	if result.Changed {
		cmdio.Info(cmd.ErrOrStderr(), "[dry-run] %s are valid; would %s %q (remote -> local)", kind, result.Action, result.Name)
	} else {
		cmdio.Info(cmd.ErrOrStderr(), "[dry-run] %s are valid; no changes to %q", kind, result.Name)
	}
}

// modelRulesForDiff returns a copy of m with managedBy cleared, so dry-run
// comparison and diffing consider only the user-authored fields. Unlike
// suppressions (see buildSuppressionsDryRunResult), whether the model-rules
// backend clears an omitted managedBy is unverified, so it stays out of the diff.
func modelRulesForDiff(m ModelRules) ModelRules {
	m.ManagedBy = ""
	return m
}

// normalizeK8sYAMLForDiff marshals a value to canonical YAML via sigs.k8s.io/yaml
// (struct->JSON->YAML) so json-tagged fields and json.RawMessage render correctly
// and two configs with equivalent content compare and diff cleanly.
func normalizeK8sYAMLForDiff(v any) (string, error) {
	out, err := k8syaml.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// RulesDryRunTextCodec is the "text" codec for the model-rules / prom-rules
// `upsert`. Dry-run results render as their unified diff (or nothing when
// there are no changes, keeping stdout empty for pipe consumers); a real
// upsert's mutation result renders as the styled SuccessMsg one-liner.
type RulesDryRunTextCodec struct {
	SuccessMsg string
}

func (c *RulesDryRunTextCodec) Format() format.Format { return "text" }

func (c *RulesDryRunTextCodec) Encode(w io.Writer, v any) error {
	switch result := v.(type) {
	case RulesDryRunResult:
		if result.Diff == "" {
			return nil
		}
		_, err := io.WriteString(w, result.Diff)
		return err
	case cmdio.SingleMutation:
		cmdio.Success(w, "%s", c.SuccessMsg)
		return nil
	default:
		return errors.New("invalid data type for text codec: expected RulesDryRunResult or SingleMutation")
	}
}

func (c *RulesDryRunTextCodec) Decode(_ io.Reader, _ any) error {
	return errors.New("text format does not support decoding")
}

type suppressionsListOpts struct {
	IO cmdio.Options
}

func (o *suppressionsListOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterTable(&o.IO, SuppressionTable())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
}

func SuppressionTable() cmdio.Table[Suppression] {
	return cmdio.Table[Suppression]{Columns: []cmdio.Column[Suppression]{
		{Header: "NAME", Content: func(s Suppression) string { return s.Name }},
		{Header: "MATCH LABELS", Content: func(s Suppression) string { return scopeStr(s.MatchLabels) }},
	}}
}

func newRelabelRulesCommand(loader RESTConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "relabel-rules",
		Short: "Inspect Mimir relabel rules used by the Knowledge Graph.",
	}

	var (
		ruleType string
		io       cmdio.Options
	)
	io.RegisterCustomCodec("table", &RelabelRuleTableCodec{})
	io.DefaultFormat("table")

	getCmd := &cobra.Command{
		Use:   "get",
		Short: "Fetch a relabel rule group (prologue, epilogue, or generated).",
		RunE: func(cmd *cobra.Command, _ []string) error {
			t := RelabelRuleType(ruleType)
			if !t.IsValid() {
				return fmt.Errorf("invalid --type %q: must be one of prologue, epilogue, generated", ruleType)
			}
			if err := io.Validate(); err != nil {
				return err
			}
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			rules, err := client.GetRelabelRules(cmd.Context(), t)
			if err != nil {
				return err
			}
			if rules == nil {
				// The note is advisory (stderr); the nil group still goes
				// through the codec so machine consumers always receive
				// exactly one JSON value (null) instead of empty stdout.
				cmdio.Info(cmd.ErrOrStderr(), "No %s relabel rules configured.", t)
			}
			return io.Encode(cmd.OutOrStdout(), rules)
		},
	}
	getCmd.Flags().StringVar(&ruleType, "type", string(RelabelRuleTypeGenerated),
		"Rule group to fetch: prologue, epilogue, or generated")
	io.BindFlags(getCmd.Flags())

	cmd.AddCommand(getCmd)
	return cmd
}

// RelabelRuleTableCodec renders a relabel rule group as a compact table.
// Shows the commonly-inspected fields — use `-o yaml` or `-o json` for
// the remaining ones (transform_*, join_separator).
type RelabelRuleTableCodec struct{}

func (c *RelabelRuleTableCodec) Format() format.Format { return "table" }

func (c *RelabelRuleTableCodec) Encode(w io.Writer, v any) error {
	group, ok := v.(map[string]any)
	if !ok {
		return errors.New("invalid data type for table codec: expected map[string]any")
	}
	if group == nil {
		// No rule group configured: the human default has always printed
		// nothing on stdout (an advisory note goes to stderr).
		return nil
	}
	return relabelRuleTable().Codec(cmdio.FormatTable).Encode(w, group)
}

func relabelRuleTable() cmdio.TableAdapter[map[string]any, map[string]any] {
	return cmdio.TableAdapter[map[string]any, map[string]any]{
		Table: cmdio.Table[map[string]any]{Columns: []cmdio.Column[map[string]any]{
			{Header: "SELECTOR", Content: func(r map[string]any) string { return stringField(r["selector"]) }},
			{Header: "TARGET LABEL", Content: func(r map[string]any) string { return stringField(r["target_label"]) }},
			{Header: "JOIN LABELS", Content: func(r map[string]any) string { return joinStringSlice(r["join_labels"]) }},
			{Header: "RANKED CHOICE", Content: func(r map[string]any) string { return joinStringSlice(r["ranked_choice"]) }},
			{Header: "REPLACEMENT", Content: func(r map[string]any) string { return stringField(r["replacement"]) }},
			{Header: "DROP", Content: func(r map[string]any) string { return boolField(r["drop"]) }},
		}},
		Rows: func(group map[string]any) ([]map[string]any, error) {
			rawRules, _ := group["rules"].([]any)
			rules := make([]map[string]any, 0, len(rawRules))
			for _, r := range rawRules {
				rule, _ := r.(map[string]any)
				if rule != nil {
					rules = append(rules, rule)
				}
			}
			return rules, nil
		},
	}
}

func (c *RelabelRuleTableCodec) Decode(_ io.Reader, _ any) error {
	return errors.New("table format does not support decoding")
}

func stringField(v any) string {
	if v == nil {
		return ""
	}
	s, _ := v.(string)
	return s
}

func boolField(v any) string {
	b, ok := v.(bool)
	if !ok || !b {
		return ""
	}
	return "true"
}

func joinStringSlice(v any) string {
	arr, ok := v.([]any)
	if !ok {
		return ""
	}
	parts := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, ", ")
}

// ---------------------------------------------------------------------------
// Entities commands
// ---------------------------------------------------------------------------

func newEntitiesCommand(loader RESTConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "entities",
		Short: "List and look up Knowledge Graph entities with their type, scope and properties; also upsert and delete custom ones.",
		Long: `List, look up and manage Knowledge Graph entities.

Prefer 'list' for listing and for basic lookups (an entity's identity and
properties — the labels used to build PromQL/Loki queries); it is cheap and is
the right choice even when you already know the exact entity. Use 'inspect'
only for root-cause analysis — it is heavy and can return large output, so
don't reach for it just to read properties.

Pick the read verb by what you start with:

  list       Default for listing and basic lookups: an entity's identity, scope,
             and properties. Filter to one known entity with
             '--property name=<name>'. Cheap — use this for plain lookups.
             It returns at most --limit entities (default 50); when it
             stops there, only a hint on stderr says so. --limit 0 follows
             the backend's pages, up to 50 per type; pages can leave out
             rows at their boundaries, and when they repeat rows, a hint
             says how many. For an exact count, use 'gcx kg graph query'
             with count(); for a complete list, page through it with SKIP
             and LIMIT, ordered by keys that are unique per row (with ties
             in the ORDER BY keys, pages can repeat rows and leave out
             others).
  correlate  You have a firing alert (its labels) but not the entity → find
             which entity the alert hangs off. The "I have an alert, which
             entity is it?" entry point.
  inspect    Root-cause analysis only — heavy: insight timeline + related
             entities. Don't use it just to read an entity's properties (use
             'list'); reach for it only when you need the RCA view.
  query      Deprecated legacy entity/edge search. For Cypher projections,
             aggregates, and paths, use 'gcx kg graph query'.`,
	}

	cmd.AddCommand(newEntitiesListCommand(loader), newCorrelateCommand(loader), newEntitiesInspectCommand(loader), newCypherCommand(loader),
		newEntitiesCreateCommand(loader), newEntitiesDeleteCommand(loader))
	return cmd
}

// newEntitiesListCommand returns 'gcx kg entities list'.
func newEntitiesListCommand(loader RESTConfigLoader) *cobra.Command {
	var (
		listType        string
		listScope       scopeFlags
		listPage        int
		listPropertyRaw []string
		listInsightRaw  []string
	)
	listOpts := &entitiesListOpts{}
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List entities by type/scope, or look up an entity's identity and properties.",
		Long: `List Knowledge Graph entities for a given type, env, site, namespace.

The cheap default for listing entities or looking up basic information about
one: its identity (name, type, scope), properties (the labels used to build
PromQL/Loki queries — job, namespace, container, image, etc.), and a small
snapshot of its current insights. Filter to a single entity with
'--property name=<exact-name>'.

It returns at most --limit entities (default 50); when the limit cuts the
list short, the rows carry no marker and only a hint on stderr says so.
--limit 0 follows the backend's pages, up to 50 per type. The backend can
leave out some rows at page boundaries, so the row count can fall short of
the true count; list drops the rows a later page repeats, and a hint on
stderr says how many. For an exact count, use 'gcx kg graph query' with
count(); for a complete list, page through it with SKIP and LIMIT, ordered
by keys that are unique per row. With ties in the ORDER BY keys, pages can
repeat some rows and leave out others. Entities can share a name and scope,
so check the keys first: a count() grouped by them shows any that repeat.

For an entity's full insight timeline or related entities for root-cause
analysis, use 'gcx kg entities inspect' instead.`,
		Example: `  gcx kg entities list --type Service --env <env> --namespace <namespace> --property name=<service-name>
  gcx kg entities list --type Service --env <env> --insight any
  gcx kg entities list --type Service --env <env> --insight name=Saturation --insight severity=critical
  gcx kg entities list --type Service --env <env> --property name=~api --insight severity=critical
  gcx kg entities list --type Service --env <env> --insight severity=critical --json name,scope`,
		// A bare --insight takes the next argument as its value. Reject a
		// flag-looking value here: PreRunE runs before cobra's required-flag
		// check, which would otherwise report the swallowed flag (for example
		// --type) as missing, and before RunE, where the leftover value would
		// surface as an unrelated time-window error.
		PreRunE: func(cmd *cobra.Command, _ []string) error {
			return rejectFlagLikeInsight(cmd, listInsightRaw, os.Args[1:])
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := listOpts.IO.Validate(); err != nil {
				return err
			}
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			startMs, endMs, err := listScope.resolveTime()
			if err != nil {
				return err
			}
			if err := listScope.validateScopes(cmd.Context(), client); err != nil {
				return err
			}
			propertyFilters, nameFilter, insightMatchers, err := parseListFilters(listPropertyRaw, listInsightRaw)
			if err != nil {
				return err
			}
			search := typeSearch{
				// --insight requests inlined assertion data so we can filter client-side.
				assertionsOnly:    len(insightMatchers) > 0,
				includePropagated: true,
				sc:                listScope.scopeCriteria(),
				startMs:           startMs,
				endMs:             endMs,
				propertyFilters:   propertyFilters,
			}
			if len(insightMatchers) > 0 {
				search.keep = func(rs []SearchResult) []SearchResult {
					return filterByInsightMatchers(rs, insightMatchers)
				}
			}
			maxPages := maxListPages
			if !cmd.Flags().Changed("limit") {
				maxPages = maxDefaultListPages
			}
			run := func(entityType string) ([]SearchResult, error) {
				entityTypes, err := resolveEntityTypes(cmd, client, entityType)
				if err != nil {
					return nil, err
				}
				if cmd.Flags().Changed("page") {
					rs, err := searchByTypes(cmd.Context(), cmd, client, entityTypes, search.assertionsOnly, search.includePropagated, search.sc, startMs, endMs, listPage, propertyFilters)
					if err != nil {
						return nil, err
					}
					return search.filter(rs), nil
				}
				return searchByTypesAllPages(cmd.Context(), cmd, client, entityTypes, search, listOpts.Limit, maxPages)
			}
			results, err := run(listType)
			// The type is checked only when the search finds nothing, so a
			// lookup that finds entities costs no extra call.
			if listType != "" && ((err == nil && len(results) == 0) || isClientAPIError(err)) {
				checked, cerr := checkEntityType(cmd.Context(), client, listType, typeCheck{
					verb:        "list",
					name:        nameFilter,
					search:      search,
					windowGiven: listScope.windowGiven(),
					flags:       listSuggestionFlags(listPropertyRaw, listInsightRaw, listScope),
				})
				if cerr != nil {
					return cerr
				}
				if checked != listType {
					results, err = run(checked)
				}
			}
			if err != nil {
				return err
			}
			results = adapter.TruncateSlice(results, listOpts.Limit)
			if listOpts.Limit > 0 && int64(len(results)) >= listOpts.Limit {
				cmdio.EmitHint(cmd.ErrOrStderr(), listLimitHint(listOpts.Limit, cmd.Flags().Changed("page")), "")
			}
			return listOpts.IO.Encode(cmd.OutOrStdout(), results)
		},
	}
	listCmd.Flags().StringVar(&listType, "type", "", "Entity type to list (run 'gcx kg meta schema' to see available types)")
	listCmd.Flags().IntVar(&listPage, "page", 0, "Return only this backend page (0-based); without --page, list follows the backend's pages until --limit is reached")
	listCmd.Flags().StringArrayVar(&listPropertyRaw, "property", nil, "Filter by property: name=value (exact) or name=~value (contains); repeatable (run 'gcx kg meta schema' to list property names)")
	listCmd.Flags().StringArrayVar(&listInsightRaw, "insight", nil, "Filter to entities with an active insight: 'any' (has any insight) or key=value (key=~value for substring; name only); valid keys: name, severity (critical|warning|info); repeatable — multiple predicates must match the same assertion")
	listScope.register(listCmd)
	listCmd.Flags().Lookup("env").Usage = "Environment scope (run 'gcx kg meta scopes' to see valid values)"
	listCmd.Flags().Lookup("namespace").Usage = "Namespace scope (run 'gcx kg meta scopes' to see valid values)"
	listCmd.Flags().Lookup("site").Usage = "Site scope (run 'gcx kg meta scopes' to see valid values)"
	listOpts.setup(listCmd.Flags())
	_ = listCmd.MarkFlagRequired("type")
	return listCmd
}

// parseListFilters parses list's --property and --insight values. nameFilter
// is the value of an exact --property name=<value>, if one was given.
func parseListFilters(propertyRaw, insightRaw []string) ([]PropertyMatcher, string, []insightMatcher, error) {
	var propertyFilters []PropertyMatcher // stays nil without --property, as before
	nameFilter := ""
	for _, raw := range propertyRaw {
		pm, err := parsePropertyFlag(raw)
		if err != nil {
			return nil, "", nil, err
		}
		if pm.Name == "name" && pm.Op == "=" {
			nameFilter = pm.Value
		}
		propertyFilters = append(propertyFilters, pm)
	}
	var insightMatchers []insightMatcher
	for _, raw := range insightRaw {
		im, err := parseInsightFlag(raw)
		if err != nil {
			return nil, "", nil, err
		}
		insightMatchers = append(insightMatchers, im)
	}
	return propertyFilters, nameFilter, insightMatchers, nil
}

// rejectFlagLikeInsight returns a usage error for the first --insight value
// that starts with "-". argv is the invocation's arguments: when the value is
// the argument after a bare --insight, the error says that --insight took it
// as its value; otherwise (as with --insight=<value>) it names the value.
func rejectFlagLikeInsight(cmd *cobra.Command, insightRaw, argv []string) error {
	for _, raw := range insightRaw {
		if !strings.HasPrefix(raw, "-") {
			continue
		}
		if followsBareFlag(argv, "--insight", raw) {
			return gcxerrors.NewCommandUsageError(cmd, fmt.Sprintf("--insight needs a value, but it took the next argument %q as its value; use --insight any to match any insight, or --insight key=value", raw), nil)
		}
		_, err := parseInsightFlag(raw)
		return gcxerrors.NewCommandUsageError(cmd, "", err)
	}
	return nil
}

// followsBareFlag reports whether value is the argument right after flag
// given without "=<value>" in argv, before any "--".
func followsBareFlag(argv []string, flag, value string) bool {
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == "--" {
			return false
		}
		if argv[i] == flag && argv[i+1] == value {
			return true
		}
	}
	return false
}

// listSuggestionFlags renders the caller's filters for a suggested list command.
func listSuggestionFlags(propertyRaw, insightRaw []string, scope scopeFlags) []string {
	scopeArgs := scope.args()
	flags := make([]string, 0, len(propertyRaw)+len(insightRaw)+len(scopeArgs))
	flags = append(flags, flagArgs("--property", propertyRaw)...)
	flags = append(flags, flagArgs("--insight", insightRaw)...)
	return append(flags, scopeArgs...)
}

// listLimitHint is the hint list prints when it returned --limit entities.
func listLimitHint(limit int64, singlePage bool) string {
	msg := fmt.Sprintf("--limit of %d reached — results may be truncated; raise --limit", limit)
	if !singlePage {
		msg += fmt.Sprintf(" (--limit 0 follows up to %d backend pages per type)", maxListPages)
	}
	return msg + "; for an exact count use 'gcx kg graph query' with count()"
}

type entitiesListOpts struct {
	IO    cmdio.Options
	Limit int64
}

func (o *entitiesListOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterTable(&o.IO, EntityTable())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
	flags.Int64Var(&o.Limit, "limit", 50, "Maximum number of entities to return; list fetches further backend pages as needed, up to 10 per type when --limit is not passed and 50 when it is (0 means no limit, still at most 50 pages)")
}

func EntityTable() cmdio.Table[SearchResult] {
	return cmdio.Table[SearchResult]{Columns: []cmdio.Column[SearchResult]{
		{Header: "TYPE", Content: func(r SearchResult) string {
			if r.Type != "" {
				return r.Type
			}
			return r.EntityType
		}},
		{Header: "NAME", Content: func(r SearchResult) string { return r.Name }},
		{Header: "SCOPE", Content: func(r SearchResult) string { return scopeStr(r.Scope) }},
		{Header: "ACTIVE", Content: func(r SearchResult) string { return strconv.FormatBool(r.Active) }},
	}}
}

// ---------------------------------------------------------------------------
// Insights commands
// ---------------------------------------------------------------------------

func newAssertionsCommand(loader RESTConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "insights",
		Short: "Fetch chart data and source metrics for an active insight.",
	}

	// chart subcommand
	var entityMetricScope scopeFlags
	var entityMetricLabels []string
	chartOpts := &insightsOpts{}
	entityMetricCmd := &cobra.Command{
		Use:   "chart [Type--Name]",
		Short: "Get chart data (series + thresholds) for a specific insight on an entity.",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := chartOpts.IO.Validate(); err != nil {
				return err
			}
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			var req EntityMetricRequest
			//nolint:nestif
			if cmd.Flags().Changed("file") {
				file, _ := cmd.Flags().GetString("file")
				data, err := readFileOrStdin(cmd, file)
				if err != nil {
					return fmt.Errorf("failed to read file: %w", err)
				}
				if err := yaml.Unmarshal(data, &req); err != nil {
					return fmt.Errorf("invalid YAML: %w", err)
				}
			} else {
				entityType, name, err := resolveEntityTypeAndName(cmd, args)
				if err != nil {
					return err
				}
				assertionID, _ := cmd.Flags().GetString("insight")
				if assertionID == "" {
					return errors.New("--insight is required (or use --file)")
				}
				startMs, endMs, err := entityMetricScope.resolveTime()
				if err != nil {
					return err
				}
				if err := entityMetricScope.validateScopes(cmd.Context(), client); err != nil {
					return err
				}
				labels := map[string]string{
					"alertname":           assertionID,
					"asserts_entity_type": entityType,
					"asserts_entity_name": name,
				}
				maps.Copy(labels, entityMetricScope.scopeMap())
				for _, kv := range entityMetricLabels {
					k, v, ok := strings.Cut(kv, "=")
					if !ok || k == "" {
						return fmt.Errorf("invalid --label %q: expected key=value", kv)
					}
					labels[k] = v
				}
				req = EntityMetricRequest{
					StartTime: startMs,
					EndTime:   endMs,
					Labels:    labels,
				}
			}
			result, err := client.AssertionEntityMetric(cmd.Context(), req)
			if err != nil {
				return err
			}
			return chartOpts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	chartOpts.setup(entityMetricCmd.Flags())
	entityMetricCmd.Flags().StringP("file", "f", "", "Input file (YAML)")
	entityMetricCmd.Flags().String("name", "", "Entity name")
	entityMetricCmd.Flags().String("type", "", "Entity type")
	entityMetricCmd.Flags().String("insight", "", "Insight name (e.g. LatencyAverageBreach, ResourceRateAnomaly) — sets the 'alertname' label")
	entityMetricCmd.Flags().StringArrayVar(&entityMetricLabels, "label", nil, "Extra assertion label as key=value (repeatable; e.g. asserts_resource_type=jvm:live_threads to narrow ResourceRateAnomaly to a specific resource)")
	entityMetricScope.register(entityMetricCmd)

	// sources subcommand. The server matches on the assertion's full label set
	// (alertname + request_context + request_type + job + ...), so the user
	// typically pastes the labels block from `kg entities inspect`
	// timeLines[].labels (which includes alertname). --insight is sugar
	// for --label alertname=<value>.
	var sourceMetricsScope scopeFlags
	var sourceMetricsLabels []string
	sourcesOpts := &insightsOpts{}
	sourceMetricsCmd := &cobra.Command{
		Use:   "sources [Type--Name]",
		Short: "List the underlying metrics (name + label matchers) that source a specific insight.",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := sourcesOpts.IO.Validate(); err != nil {
				return err
			}
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			var req SourceMetricsRequest
			//nolint:nestif
			if cmd.Flags().Changed("file") {
				file, _ := cmd.Flags().GetString("file")
				data, err := readFileOrStdin(cmd, file)
				if err != nil {
					return fmt.Errorf("failed to read file: %w", err)
				}
				if err := yaml.Unmarshal(data, &req); err != nil {
					return fmt.Errorf("invalid YAML: %w", err)
				}
			} else {
				entityType, name, err := resolveEntityTypeAndName(cmd, args)
				if err != nil {
					return err
				}
				startMs, endMs, err := sourceMetricsScope.resolveTime()
				if err != nil {
					return err
				}
				if err := sourceMetricsScope.validateScopes(cmd.Context(), client); err != nil {
					return err
				}
				labels := map[string]string{
					"asserts_entity_type": entityType,
					"asserts_entity_name": name,
				}
				if id, _ := cmd.Flags().GetString("insight"); id != "" {
					labels["alertname"] = id
				}
				maps.Copy(labels, sourceMetricsScope.scopeMap())
				for _, kv := range sourceMetricsLabels {
					k, v, ok := strings.Cut(kv, "=")
					if !ok || k == "" {
						return fmt.Errorf("invalid --label %q: expected key=value", kv)
					}
					labels[k] = v
				}
				req = SourceMetricsRequest{
					StartTime: startMs,
					EndTime:   endMs,
					Labels:    labels,
				}
			}
			results, err := client.AssertionSourceMetrics(cmd.Context(), req)
			if err != nil {
				return err
			}
			return sourcesOpts.IO.Encode(cmd.OutOrStdout(), results)
		},
	}
	sourcesOpts.setup(sourceMetricsCmd.Flags())
	sourceMetricsCmd.Flags().StringP("file", "f", "", "Input file (YAML)")
	sourceMetricsCmd.Flags().String("name", "", "Entity name")
	sourceMetricsCmd.Flags().String("type", "", "Entity type")
	sourceMetricsCmd.Flags().String("insight", "", "Insight name (e.g. LatencyAverageBreach, ResourceRateAnomaly) — sets the 'alertname' label")
	sourceMetricsCmd.Flags().StringArrayVar(&sourceMetricsLabels, "label", nil, "Assertion label as key=value (repeatable; typically copied from 'kg entities inspect' timeLines[].labels)")
	sourceMetricsScope.register(sourceMetricsCmd)

	cmd.AddCommand(entityMetricCmd, sourceMetricsCmd)
	return cmd
}

// insightsOpts carries the output options for the insights subcommands. The
// human default stays plain JSON (the format these commands always printed);
// agent mode resolves to the agents codec, which adds the oversized-payload
// spill envelope chart data can need.
type insightsOpts struct {
	IO cmdio.Options
}

func (o *insightsOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("json")
	o.IO.BindFlags(flags)
}

// filterByInsightMatchers filters results to those whose inlined assertions
// satisfy all matchers. An entity matches when at least one assertion in
// SearchResult.Assertion.assertions or SearchResult.ConnectedAssertion.assertions
// satisfies every matcher (matchers AND on the same assertion).
func filterByInsightMatchers(results []SearchResult, matchers []insightMatcher) []SearchResult {
	if len(matchers) == 0 {
		return results
	}
	out := make([]SearchResult, 0, len(results))
	for _, r := range results {
		if anyAssertionMatches(r.Assertion, matchers) || anyAssertionMatches(r.ConnectedAssertion, matchers) {
			out = append(out, r)
		}
	}
	return out
}

func anyAssertionMatches(group map[string]any, matchers []insightMatcher) bool {
	if group == nil {
		return false
	}
	arr, ok := group["assertions"].([]any)
	if !ok {
		return false
	}
	for _, a := range arr {
		m, ok := a.(map[string]any)
		if !ok {
			continue
		}
		if assertionMatchesAll(m, matchers) {
			return true
		}
	}
	return false
}

func assertionMatchesAll(a map[string]any, matchers []insightMatcher) bool {
	for _, m := range matchers {
		var field string
		switch m.Key {
		case "":
			// Wildcard ("any") — predicate is a no-op; the surrounding
			// anyAssertionMatches already enforces that an assertion exists.
			continue
		case "name":
			field, _ = a["assertionName"].(string)
		case "severity":
			field, _ = a["severity"].(string)
		default:
			return false
		}
		switch m.Op {
		case "=":
			if !strings.EqualFold(field, m.Value) {
				return false
			}
		case "CONTAINS":
			if !strings.Contains(strings.ToLower(field), strings.ToLower(m.Value)) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// Entities describe command
// ---------------------------------------------------------------------------

// inspectScopeHint searches for an entity by exact name across all scopes and
// returns formatted retry suggestions when LLMSummary returns 404. This helps
// agents and users recover when the scope is incomplete or wrong.
func inspectScopeHint(ctx context.Context, client *Client, entityType, name string, startMs, endMs int64) string {
	req := SampleSearchRequest{
		TimeCriteria: &TimeCriteria{Start: startMs, End: endMs},
		FilterCriteria: []EntityMatcher{{
			EntityType:       entityType,
			PropertyMatchers: []PropertyMatcher{{Name: "name", Op: "=", Value: name}},
		}},
		SampleSize: 10,
	}
	results, err := client.SearchSample(ctx, req)
	if err != nil || len(results) == 0 {
		return ""
	}
	var lines []string
	lines = append(lines, fmt.Sprintf("Found %d matching %s entr%s in other scopes — retry with:", len(results), entityType, map[bool]string{true: "y", false: "ies"}[len(results) == 1]))
	for _, r := range results {
		parts := []string{fmt.Sprintf("  gcx kg entities inspect %s--%s", r.Type, r.Name)}
		for _, dim := range []string{"env", "namespace", "site"} {
			if v := r.Scope[dim]; v != "" {
				parts = append(parts, fmt.Sprintf("--%s %s", dim, v))
			}
		}
		lines = append(lines, strings.Join(parts, " "))
	}
	return strings.Join(lines, "\n")
}

// isEmptyLLMResult returns true when llm-summary returns 200 but no real data.
// The endpoint echoes the requested entity in "summaries" regardless of whether
// it exists, so summaries being non-empty is not a "found" signal. The only
// reliable indicator of actual data is a non-empty "graphData".
func isEmptyLLMResult(result map[string]any) bool {
	gd, _ := result["graphData"].([]any)
	return len(gd) == 0
}

// discoverEntityScope resolves the scope for an entity when the caller didn't
// provide one. It first tries LookupEntity, then falls back to a name-exact
// search. Returns nil scope (not an error) when the entity simply isn't found —
// the caller lets LLMSummary produce the definitive not-found response.
func discoverEntityScope(cmd *cobra.Command, client *Client, entityType, name, domain string, startMs, endMs int64) (map[string]string, error) {
	lookup, err := client.LookupEntity(cmd.Context(), entityType, name, nil, domain, startMs, endMs)
	if err != nil {
		return nil, err
	}
	if lookup != nil {
		return lookup.Scope, nil
	}
	// Only LookupEntity honors the domain filter. The searchByTypes fallback
	// below has no domain filter (the Search API's ScopeCriteria is label
	// values only, and SearchResult carries no domain), so widening to it
	// when --domain is set could surface an entity from another domain —
	// contradicting the flag. Stop here and let the caller produce the
	// not-found response, keeping discovery scoped to the requested domain.
	if domain != "" {
		return nil, nil //nolint:nilnil // deliberate: no match within the requested domain is not an error
	}
	results, err := searchByTypes(cmd.Context(), cmd, client, []string{entityType}, false, false, nil, startMs, endMs, 0, []PropertyMatcher{{Name: "name", Op: "=", Value: name}})
	if err != nil {
		return nil, err
	}
	switch len(results) {
	case 0:
		return nil, nil //nolint:nilnil // deliberate: no scope found is not an error; caller lets LLMSummary produce the not-found response
	case 1:
		return results[0].Scope, nil
	default:
		var lines []string
		lines = append(lines, fmt.Sprintf("found %d entities named %q — re-run with one of:", len(results), name))
		for _, r := range results {
			parts := []string{fmt.Sprintf("  gcx kg entities inspect %s--%s", r.Type, r.Name)}
			for _, dim := range []string{"env", "namespace", "site"} {
				if v := r.Scope[dim]; v != "" {
					parts = append(parts, fmt.Sprintf("--%s %s", dim, v))
				}
			}
			lines = append(lines, strings.Join(parts, " "))
		}
		return nil, errors.New(strings.Join(lines, "\n"))
	}
}

func newEntitiesInspectCommand(loader RESTConfigLoader) *cobra.Command {
	var inspectScope scopeFlags
	var inspectDomain string
	ioOpts := &inspectOpts{}
	cmd := &cobra.Command{
		Use:   "inspect [Type--Name]",
		Short: "Show the insight timeline and related entities for a single entity (root-cause analysis).",
		Long: `Show detailed root-cause-analysis context for a single entity, including a link
to the RCA Workbench.

Use this only when you need the detail: the entity's insight/assertion timeline
and the related entities to investigate next. It calls a heavier
endpoint and can return large output.

Do not use 'inspect' just to read an entity's identity or properties — for that,
use 'gcx kg entities list' (optionally with '--property name=<exact-name>' to
narrow to one entity), which is cheaper and returns those fields directly.

Each top-level insight timeline carries, beside its name, category and labels:
  onset         when its first firing run in the window started (epoch ms);
                it can be well before the window
  until         "windowEnd" if it was firing at the last sample in the window,
                otherwise when it was last seen firing (epoch ms)
  peakSeverity  the highest severity seen in the window's samples
  presence      the share of the window it was firing (0.001 to 1)

until and peakSeverity are estimates from samples. An insight that stopped
just before the window's last sample can still show "windowEnd".

onset to until can span several separate runs. A presence well below that
span's share of the window means the insight came and went, not that it fired
throughout. A timeline that did not fire inside the window, such as one that
resolved at its start, carries none of the four.

Each timeline also carries its healthStates by default. Pass
--include-health-states=false to leave them out; a later release will make that
the default. On a crowded timeline healthStates are merged states, so they can
differ from the fields. onset is not always the first healthStates start: a
state that began before the window can give a later onset. Nested timelines
keep their healthStates and carry no fields, and a server older than these
fields returns healthStates only.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := ioOpts.Validate(cmd.Flags()); err != nil {
				return err
			}
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			startMs, endMs, err := inspectScope.resolveTime()
			if err != nil {
				return err
			}
			if err := inspectScope.validateScopes(cmd.Context(), client); err != nil {
				return err
			}
			entityType, name, err := resolveEntityTypeAndName(cmd, args)
			if err != nil {
				return err
			}
			// lookup inspects entityType/name. notFound reports that the
			// entity was not found, which is when the type is checked.
			lookup := func(entityType string) (map[string]any, map[string]string, bool, error) {
				scope := inspectScope.scopeMap()
				if scope == nil {
					discovered, err := discoverEntityScope(cmd, client, entityType, name, inspectDomain, startMs, endMs)
					if err != nil {
						return nil, nil, false, err
					}
					scope = discovered
				}

				hideOlderHours, hideChronicPct := ioOpts.resolveInsightFilters(cmd.Flags())

				llmReq := LLMSummaryRequest{
					StartTime: startMs,
					EndTime:   endMs,
					EntityKeys: []EntityKey{{
						Type:  entityType,
						Name:  name,
						Scope: toAnyMap(scope),
					}},
					SuggestionSrcEntities:                         []EntityKey{},
					AlertCategories:                               ioOpts.InsightCategories,
					HideAssertionsOlderThanNHours:                 hideOlderHours,
					HideAssertionsPresentMoreThanPercentageOfTime: hideChronicPct,
					IncludeSuggestions:                            true,
					IncludeRcaPatterns:                            false,
					IncludeHealthStates:                           ioOpts.IncludeHealthStates,
					IncludeTimelineFields:                         true,
				}
				result, err := client.LLMSummary(cmd.Context(), llmReq)
				if err != nil {
					var apiErr *APIError
					if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
						if hint := inspectScopeHint(cmd.Context(), client, entityType, name, startMs, endMs); hint != "" {
							return nil, nil, true, fmt.Errorf("%w\n\n%s", err, hint)
						}
						return nil, nil, true, err
					}
					return nil, nil, false, err
				}
				// The llm-summary endpoint echoes an empty "rcaPatterns" array (we
				// request IncludeRcaPatterns: false). Drop it when empty so inspect
				// output doesn't carry a permanently-empty field.
				if p, ok := result["rcaPatterns"].([]any); ok && len(p) == 0 {
					delete(result, "rcaPatterns")
				}
				if isEmptyLLMResult(result) {
					scopeDesc := ""
					if len(scope) > 0 {
						scopeDesc = " in " + scopeStr(scope)
					}
					if hint := inspectScopeHint(cmd.Context(), client, entityType, name, startMs, endMs); hint != "" {
						return nil, nil, true, fmt.Errorf("%s/%s not found%s\n\n%s", entityType, name, scopeDesc, hint)
					}
					return nil, nil, true, fmt.Errorf("%s/%s not found%s\nRun 'gcx kg entities list --type %s --property name=~%s' to find matching entities and their correct scope", entityType, name, scopeDesc, entityType, name)
				}
				return result, scope, false, nil
			}
			result, scope, notFound, err := lookup(entityType)
			if notFound {
				search := typeSearch{
					sc:              inspectScope.scopeCriteria(),
					startMs:         startMs,
					endMs:           endMs,
					propertyFilters: []PropertyMatcher{{Name: "name", Op: "=", Value: name}},
				}
				checked, cerr := checkEntityType(cmd.Context(), client, entityType, typeCheck{
					verb:        "inspect",
					name:        name,
					search:      search,
					windowGiven: inspectScope.windowGiven(),
					flags:       inspectScope.args(),
				})
				if cerr != nil {
					return cerr
				}
				if checked != entityType {
					entityType = checked
					result, scope, _, err = lookup(checked)
				}
			}
			if err != nil {
				return err
			}
			if u := rcaWorkbenchURL(cfg.GrafanaURL, entityType, name, scope, startMs, endMs, inspectScope.since); u != "" {
				if ioOpts.ShareLink {
					cmdio.Info(cmd.ErrOrStderr(), "RCA Workbench: %s", u)
				}
				if ioOpts.Open {
					cmdio.Info(cmd.ErrOrStderr(), "Opening RCA Workbench for %s/%s", entityType, name)
					if err := deeplink.Open(u); err != nil {
						cmdio.Warning(cmd.ErrOrStderr(), "could not open browser: %v", err)
					}
				}
			}
			return ioOpts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	cmd.Flags().String("type", "", "Entity type (run 'gcx kg meta schema' to see available types)")
	cmd.Flags().String("name", "", "Entity name")
	cmd.Flags().StringVar(&inspectDomain, "domain", "", "Restrict scope auto-discovery to a single KG domain (only applies when scope is auto-discovered; no effect when --env/--namespace/--site is given)")
	inspectScope.register(cmd)
	cmd.Flags().Lookup("env").Usage = "Environment scope (run 'gcx kg meta scopes' to see valid values)"
	cmd.Flags().Lookup("namespace").Usage = "Namespace scope (run 'gcx kg meta scopes' to see valid values)"
	cmd.Flags().Lookup("site").Usage = "Site scope (run 'gcx kg meta scopes' to see valid values)"
	ioOpts.setup(cmd.Flags())
	return cmd
}

type inspectOpts struct {
	IO                      cmdio.Options
	ShareLink               bool
	Open                    bool
	InsightCategories       []string
	InsightHideNoise        bool
	InsightHideOlderThan    time.Duration
	InsightHideChronicAbove int
	IncludeHealthStates     bool
}

func (o *inspectOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("json")
	o.IO.BindFlags(flags)
	flags.BoolVar(&o.ShareLink, "share-link", false, "Print the RCA Workbench URL for this entity to stderr")
	flags.BoolVar(&o.Open, "open", false, "Open the entity in the RCA Workbench in your browser")
	flags.StringSliceVar(&o.InsightCategories, "insight-categories", nil, "Filter insights by category (comma-separated, e.g. saturation,anomaly,failure,error,amend); empty = all categories")
	flags.BoolVar(&o.InsightHideNoise, "insight-hide-noise", false, "Apply RCA Workbench noise filter: hide insights older than 48h or present >90% of the window")
	flags.DurationVar(&o.InsightHideOlderThan, "insight-hide-older-than", 0, "Hide insights older than a whole number of hours (e.g. 24h); overrides --insight-hide-noise on this axis")
	flags.IntVar(&o.InsightHideChronicAbove, "insight-hide-chronic-above", 0, "Hide insights present more than this percent of the window (0-100); overrides --insight-hide-noise on this axis")
	flags.BoolVar(&o.IncludeHealthStates, "include-health-states", true, "Include each insight timeline's healthStates (start, end and severity of its states) beside onset, until, peakSeverity and presence. A later release will default this to false")
}

func (o *inspectOpts) Validate(flags *pflag.FlagSet) error {
	if err := o.IO.Validate(); err != nil {
		return err
	}
	if flags.Changed("insight-hide-older-than") {
		if o.InsightHideOlderThan <= 0 || o.InsightHideOlderThan%time.Hour != 0 {
			return fmt.Errorf("--insight-hide-older-than must be a positive whole number of hours (e.g. 24h), got %s", o.InsightHideOlderThan)
		}
	}
	if flags.Changed("insight-hide-chronic-above") {
		if o.InsightHideChronicAbove < 0 || o.InsightHideChronicAbove > 100 {
			return fmt.Errorf("--insight-hide-chronic-above must be between 0 and 100, got %d", o.InsightHideChronicAbove)
		}
	}
	return nil
}

// resolveInsightFilters returns the hours and percent thresholds to send to the
// LLM summary API, applying the --insight-hide-noise preset and per-axis overrides.
func (o *inspectOpts) resolveInsightFilters(flags *pflag.FlagSet) (int, int) {
	hideOlderHours := 0
	hideChronicPct := 0
	if o.InsightHideNoise {
		hideOlderHours = 48
		hideChronicPct = 90
	}
	if flags.Changed("insight-hide-older-than") {
		hideOlderHours = int(o.InsightHideOlderThan.Hours())
	}
	if flags.Changed("insight-hide-chronic-above") {
		hideChronicPct = o.InsightHideChronicAbove
	}
	return hideOlderHours, hideChronicPct
}

// rcaWorkbenchURL builds a deep link to the Asserts RCA Workbench for a single entity.
// start/end use the relative expression (e.g. "now-24h"/"now") when since is set,
// otherwise fall back to millisecond epoch timestamps. The relative expression
// goes through dsquery.DatemathFrom rather than a bare "now-"+since: PromQL
// durations permit compound units (e.g. "1h30m") that datemath doesn't accept.
func rcaWorkbenchURL(host, entityType, name string, scope map[string]string, startMs, endMs int64, since string) string {
	if host == "" {
		return ""
	}
	start, end := strconv.FormatInt(startMs, 10), strconv.FormatInt(endMs, 10)
	if since != "" {
		start, end = dsquery.DatemathFrom(since), "now"
	}

	q := url.Values{}
	q.Set("start", start)
	q.Set("end", end)
	if v := scope["env"]; v != "" {
		q.Set("env[0]", v)
	}
	if v := scope["namespace"]; v != "" {
		q.Set("namespace[0]", v)
	}
	if v := scope["site"]; v != "" {
		q.Set("site[0]", v)
	}
	q.Set("we[0][n]", name)
	q.Set("we[0][tp]", entityType)
	if v := scope["namespace"]; v != "" {
		q.Set("we[0][sc][ns]", v)
	}
	if v := scope["env"]; v != "" {
		q.Set("we[0][sc][env]", v)
	}
	if v := scope["site"]; v != "" {
		q.Set("we[0][sc][site]", v)
	}
	q.Set("view", "BY_ENTITY")

	// url.Values.Encode percent-encodes brackets; replace them back for readability.
	encoded := strings.NewReplacer("%5B", "[", "%5D", "]").Replace(q.Encode())
	return strings.TrimRight(host, "/") + "/a/grafana-asserts-app/assertions?" + encoded
}

// ---------------------------------------------------------------------------
// Stats command
// ---------------------------------------------------------------------------

func newSummaryCommand(loader RESTConfigLoader) *cobra.Command {
	var (
		summaryScope      scopeFlags
		summaryEntityType string
	)
	ioOpts := &summaryOpts{}
	cmd := &cobra.Command{
		Use:   "stats",
		Short: "Show entity counts by type and active-insight counts by category (with per-name counts) and severity.",
		Long: fmt.Sprintf(`Show entity counts by type and active-insight counts by category (with
per-name counts) and severity, for the requested window (the last hour by
default; pass --from/--to for older data).

entities.total and entities.byType leave out the graph's catalog records: the
counted types that 'kg meta schema' does not list for the same window. They are
listed separately under entities.internal, and insights on them still count in
the insight totals. If the schema cannot be read, stats warns on stderr and
leaves out only the graph's catalog record types (Account, EntityType, Env and
Schema).

--type limits only the insight counts; the entity counts always cover every
type.

insights.byCategory splits insights.total by the insights' categories (for
example failure, error, anomaly, saturation and amend; insights without one count
under unknown), each with its own total and byName. Every active insight counts
in exactly one category, so the byCategory totals add up to insights.total.

stats follows each entity type's search pages while the server reports more,
up to %d pages per type. insights.incompleteTypes lists every type whose
insight-carrying entities it could not read in full (the server's result limit,
more pages than that, a server error, or a rate limit that persisted through
gcx's retries); insights on the entities it did not read are not counted.`, statsMaxSearchPages),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := ioOpts.IO.Validate(); err != nil {
				return err
			}
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			startMs, endMs, err := summaryScope.resolveTime()
			if err != nil {
				return err
			}
			if err := summaryScope.validateScopes(cmd.Context(), client); err != nil {
				return err
			}

			// The schema for the same window tells which counted types are
			// the graph's catalog records (see isCatalogType). Reading it is
			// best effort: without it, only the catalog record types are
			// left out of the entity totals.
			var (
				counts    map[string]int64
				listed    map[string]bool
				schemaErr error
			)
			g, gCtx := errgroup.WithContext(cmd.Context())
			g.Go(func() error {
				var countErr error
				counts, countErr = client.CountEntityTypes(gCtx, startMs, endMs, summaryScope.scopeCriteria())
				return countErr
			})
			g.Go(func() error {
				schemaResp, err := client.FetchGraphSchema(gCtx, startMs, endMs)
				if err != nil {
					schemaErr = err
					return nil //nolint:nilerr // Best effort: reported below, and the split falls back to isCatalogRecordType.
				}
				listed = listedSchemaTypes(schemaResp)
				return nil
			})
			if err := g.Wait(); err != nil {
				return err
			}
			if schemaErr != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: could not read the graph schema (%v); entities.total leaves out only the graph's catalog record types\n", schemaErr)
			}
			entities := summarizeEntityCounts(counts, listed)
			// Every counted type is searched for insights, catalog types
			// included: catalog records can carry active insights of their
			// own.
			entityTypes := make([]string, 0, len(counts))
			for t, n := range counts {
				if n > 0 {
					entityTypes = append(entityTypes, t)
				}
			}
			sort.Strings(entityTypes)
			if summaryEntityType != "" {
				entityTypes = []string{summaryEntityType}
			}
			results, incomplete, err := searchInsightCarriers(cmd.Context(), cmd.ErrOrStderr(), client, entityTypes, summaryScope.scopeCriteria(), startMs, endMs)
			if err != nil {
				return err
			}
			insights := summarizeInsights(results)
			insights.IncompleteTypes = incomplete
			return ioOpts.IO.Encode(cmd.OutOrStdout(), struct {
				Entities entitiesSummary `json:"entities" yaml:"entities"`
				Insights insightsSummary `json:"insights" yaml:"insights"`
			}{
				Entities: entities,
				Insights: insights,
			})
		},
	}
	summaryScope.register(cmd)
	cmd.Flags().StringVar(&summaryEntityType, "type", "", "Limit the insight counts to one entity type (entity counts always cover every type)")
	ioOpts.setup(cmd.Flags())
	return cmd
}

// entityCount is a total with its per-type breakdown.
type entityCount struct {
	Total  int64            `json:"total" yaml:"total"`
	ByType map[string]int64 `json:"byType" yaml:"byType"`
}

// entitiesSummary is the entities block of `kg stats`. Total and ByType
// leave out the graph's catalog records (see isCatalogType), which are
// reported under Internal.
type entitiesSummary struct {
	Total    int64            `json:"total" yaml:"total"`
	ByType   map[string]int64 `json:"byType" yaml:"byType"`
	Internal *entityCount     `json:"internal,omitempty" yaml:"internal,omitempty"`
}

// summarizeEntityCounts splits per-type entity counts into the graph's own
// catalog records (see isCatalogType; listed is the set of types the schema
// lists for the same window) and every other type. Types with a zero count
// are dropped.
func summarizeEntityCounts(counts map[string]int64, listed map[string]bool) entitiesSummary {
	out := entitiesSummary{ByType: map[string]int64{}}
	for t, n := range counts {
		if n <= 0 {
			continue
		}
		if isCatalogType(t, listed) {
			if out.Internal == nil {
				out.Internal = &entityCount{ByType: map[string]int64{}}
			}
			out.Internal.ByType[t] = n
			out.Internal.Total += n
			continue
		}
		out.ByType[t] = n
		out.Total += n
	}
	return out
}

// insightGroup is one category's share of the active insights.
type insightGroup struct {
	Total  int            `json:"total" yaml:"total"`
	ByName map[string]int `json:"byName" yaml:"byName"`
}

// insightsSummary is the insights block of `kg stats`. IncompleteTypes
// lists the entity types whose insight-carrying entities could not all be
// read, so their insights are undercounted.
type insightsSummary struct {
	Total           int                     `json:"total" yaml:"total"`
	ByCategory      map[string]insightGroup `json:"byCategory" yaml:"byCategory"`
	BySeverity      map[string]int          `json:"bySeverity" yaml:"bySeverity"`
	IncompleteTypes []string                `json:"incompleteTypes,omitempty" yaml:"incompleteTypes,omitempty"`
}

// summarizeInsights counts the active insights on the given entities by
// severity and by category (each category with its own per-name counts).
// Missing names, severities and categories count as UNKNOWN / unknown.
func summarizeInsights(results []SearchResult) insightsSummary {
	out := insightsSummary{
		ByCategory: map[string]insightGroup{},
		BySeverity: map[string]int{},
	}
	for _, r := range results {
		assertions, _ := r.Assertion["assertions"].([]any)
		for _, a := range assertions {
			m, ok := a.(map[string]any)
			if !ok {
				continue
			}
			out.Total++
			name, _ := m["assertionName"].(string)
			if name == "" {
				name = "UNKNOWN"
			}
			sev, _ := m["severity"].(string)
			if sev == "" {
				out.BySeverity["UNKNOWN"]++
			} else {
				out.BySeverity[strings.ToUpper(sev)]++
			}
			cat, _ := m["category"].(string)
			cat = strings.ToLower(cat)
			if cat == "" {
				cat = "unknown"
			}
			g, ok := out.ByCategory[cat]
			if !ok {
				g = insightGroup{ByName: map[string]int{}}
			}
			g.Total++
			g.ByName[name]++
			out.ByCategory[cat] = g
		}
	}
	return out
}

type summaryOpts struct {
	IO cmdio.Options
}

func (o *summaryOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("json")
	o.IO.BindFlags(flags)
}

// ---------------------------------------------------------------------------
// Open command
// ---------------------------------------------------------------------------

// kgOpenLink is the finite stdout document for `kg open`: the deep link
// handed to the host browser. Bespoke shape (not a cmdio mutation) because
// the command's effect is a browser launch and the URL is the whole payload;
// it carries the discriminators required of bespoke results.
type kgOpenLink struct {
	Type          string `json:"type" yaml:"type"`
	SchemaVersion string `json:"schema_version" yaml:"schema_version"`
	URL           string `json:"url" yaml:"url"`
}

func newKGOpenLink(url string) kgOpenLink {
	return kgOpenLink{Type: "gcx.kg.deeplink", SchemaVersion: "1", URL: url}
}

func newOpenCommand(loader RESTConfigLoader) *cobra.Command {
	var ioOpts cmdio.Options
	cmd := &cobra.Command{
		Use:   "open",
		Short: "Open the Knowledge Graph app in the browser.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := ioOpts.Validate(); err != nil {
				return err
			}
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			url := strings.TrimRight(cfg.GrafanaURL, "/") + "/a/grafana-asserts-app"
			cmdio.Info(cmd.ErrOrStderr(), "Opening %s", url)
			if err := deeplink.Open(url); err != nil {
				return err
			}
			// The browser launch is the command's real effect; the stdout
			// document is a receipt carrying the opened URL. The text codec
			// prints nothing, matching the command's historical (empty)
			// human stdout.
			return ioOpts.Encode(cmd.OutOrStdout(), newKGOpenLink(url))
		},
	}
	ioOpts.RegisterCustomCodec("text", &textLineCodec{render: func(io.Writer, any) error { return nil }})
	ioOpts.DefaultFormat("text")
	ioOpts.BindFlags(cmd.Flags())
	return cmd
}

// ---------------------------------------------------------------------------
// Cypher query command
// ---------------------------------------------------------------------------

func newCypherCommand(loader RESTConfigLoader) *cobra.Command {
	var (
		cypherScope  scopeFlags
		cypherPage   int
		withInsights bool
	)
	ioOpts := &cypherOpts{}
	cmd := &cobra.Command{
		Use:   "query <cypher-query>",
		Short: "Query entities with the legacy Cypher API (Deprecated: use gcx kg graph query).",
		Long: `Query entities by running a read-only Cypher query against the Knowledge Graph.

Deprecated: use 'gcx kg graph query' for new workflows. That command returns
columns/rows/stats, requires a literal LIMIT, and does not support --page or
--insights-only. Update queries and output parsing when migrating.
This command retains its search endpoint, entities/edges response, and flags
through v1.x; it will not be removed before the next major release.

Run 'gcx kg meta schema' to discover valid entity types, property names, and relationship names.

Response shape (not raw Cypher rows — results are aggregated into this envelope):

  {
    "entities": [ { "type", "name", "scope", "properties", "insights" }, ... ],
    "edges":    [ { "type", "sourceName", "sourceType", "sourceScope",
                    "destinationName", "destinationType", "destinationScope" }, ... ],
    "pageNum":  <int>,
    "lastPage": <bool>
  }

Tips:
  - Prefer whole-entity projections like 'RETURN s, d' over scalar projections
    like 'RETURN d.name'. Whole entities populate the 'entities' array with
    full type/name/scope/properties; scalar projections do not round-trip
    through this envelope.
  - The --json flag selects keys from the envelope above (entities, edges,
    pageNum, lastPage) — it does NOT filter properties inside each entity.
    Use '--json list' to see the envelope keys, then '--json entities' and
    pipe to jq/python for per-entity field shaping.`,
		Example: `  gcx kg entities query "MATCH (s:Service) RETURN s LIMIT 10"
  gcx kg entities query "MATCH (s:Service)-[:CALLS]->(d:Service) RETURN s, d" --since 1h
  gcx kg entities query "MATCH (s:Service {namespace: 'prod'}) RETURN s" --since 1h`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := ioOpts.IO.Validate(); err != nil {
				return err
			}
			// Cobra's Deprecated field writes to stdout and would corrupt JSON output.
			logging.FromContext(cmd.Context()).Warn("gcx kg entities query is deprecated; migrate to gcx kg graph query (columns/rows/stats; requires LIMIT; no --page or --insights-only). The legacy command remains supported through v1.x.")
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			startMs, endMs, err := cypherScope.resolveTime()
			if err != nil {
				return err
			}
			req := CypherSearchRequest{
				CypherQuery:  args[0],
				TimeCriteria: &TimeCriteria{Start: startMs, End: endMs},
				PageNum:      cypherPage,
				WithInsights: withInsights,
			}
			resp, err := client.CypherSearch(cmd.Context(), req)
			if err != nil {
				return err
			}
			return ioOpts.IO.Encode(cmd.OutOrStdout(), resp)
		},
	}
	cmd.Flags().StringVar(&cypherScope.from, "from", "", "Start time (RFC3339, Unix timestamp, or relative like 'now-1h')")
	cmd.Flags().StringVar(&cypherScope.to, "to", "", "End time (RFC3339, Unix timestamp, or relative like 'now')")
	cmd.Flags().StringVar(&cypherScope.since, "since", "", "Duration before --to (or now); mutually exclusive with --from/--to (e.g. 1h, 30m, 7d)")
	cmd.Flags().IntVar(&cypherPage, "page", 0, "Page number (0-based)")
	cmd.Flags().BoolVar(&withInsights, "insights-only", false, "Return only entities with active insights")
	ioOpts.setup(cmd.Flags())
	return cmd
}

type cypherOpts struct {
	IO cmdio.Options
}

func (o *cypherOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec(cmdio.FormatTable, cypherTable().Codec(cmdio.FormatTable))
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
}

func cypherTable() cmdio.TableAdapter[*CypherSearchResponse, CypherEntity] {
	return cmdio.TableAdapter[*CypherSearchResponse, CypherEntity]{
		Table: cmdio.Table[CypherEntity]{Columns: []cmdio.Column[CypherEntity]{
			{Header: "TYPE", Content: func(e CypherEntity) string { return e.Type }},
			{Header: "NAME", Content: func(e CypherEntity) string { return e.Name }},
			{Header: "SCOPE", Content: func(e CypherEntity) string {
				parts := make([]string, 0, len(e.Scope))
				for k, val := range e.Scope {
					parts = append(parts, fmt.Sprintf("%s=%v", k, val))
				}
				sort.Strings(parts)
				return strings.Join(parts, ", ")
			}},
		}},
		Rows: func(resp *CypherSearchResponse) ([]CypherEntity, error) { return resp.Entities, nil },
	}
}

// ---------------------------------------------------------------------------
// Correlate command
// ---------------------------------------------------------------------------

func newCorrelateCommand(loader RESTConfigLoader) *cobra.Command {
	var (
		correlateScope scopeFlags
		alertLabelsRaw []string
		file           string
	)
	ioOpts := &correlateOpts{}
	cmd := &cobra.Command{
		Use:   "correlate",
		Short: "Resolve the affected entities for a firing alert from its labels.",
		Long: `Resolve the affected Knowledge Graph entities for one or more firing alerts.

Give it an alert's labels and a time window; it returns the entities the alert
hangs off, using the same correlation the product uses to attach alerts to
entities. This is the "I have an alert, which entity is it?" entry point — no
entity type/name or Cypher required.

Provide alerts as inline label sets, from an Alertmanager webhook file, or both:

  --alert-labels 'k=v,k=v'   one firing alert per flag (repeatable)
  -f/--file / stdin          Alertmanager JSON — an envelope {"alerts":[...]}
                             or a bare array [{"labels":{...}}], auto-detected

At least one of --alert-labels or -f is required. When nothing correlates the
command prints a notice and exits 0 (an empty result is not an error).

Note: correlation from a PromQL alert expression (--query) is not yet supported
here — the backend fallback is unreliable today; use alert labels instead.`,
		Example: `  gcx kg entities correlate --alert-labels 'alertname=ErrorRatioBreach,job=cart' --since 1h
  gcx kg entities correlate -f am-webhook.json --since 1h
  cat am-webhook.json | gcx kg entities correlate -f - --since 6h`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := ioOpts.IO.Validate(); err != nil {
				return err
			}
			// Parse inputs first so bad input fails fast, before any network I/O.
			var alertLabels []map[string]string
			for _, raw := range alertLabelsRaw {
				labels, err := parseAlertLabelSet(raw)
				if err != nil {
					return err
				}
				alertLabels = append(alertLabels, labels)
			}
			if file != "" {
				data, err := readFileOrStdin(cmd, file)
				if err != nil {
					return err
				}
				fromFile, err := parseAlertmanagerLabels(data)
				if err != nil {
					return err
				}
				alertLabels = append(alertLabels, fromFile...)
			}
			if len(alertLabels) == 0 {
				return errors.New("no alerts provided: use --alert-labels 'k=v,k=v' (repeatable) and/or -f <alertmanager.json>")
			}

			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			startMs, endMs, err := correlateScope.resolveTime()
			if err != nil {
				return err
			}
			resp, err := client.Correlate(cmd.Context(), AlertInspectionRequest{
				AlertLabels:  alertLabels,
				TimeCriteria: &TimeCriteria{Start: startMs, End: endMs},
			})
			if err != nil {
				return err
			}
			if len(resp.Data.Entities) == 0 {
				fmt.Fprintln(cmd.ErrOrStderr(), "no entities correlated for the given alert(s)")
			}
			// Return the bare entities slice (like 'entities list') rather than
			// the full graph envelope — agents only need the entities, and the
			// envelope's edges/paging fields are noise for this command.
			return ioOpts.IO.Encode(cmd.OutOrStdout(), resp.Data.Entities)
		},
	}
	cmd.Flags().StringArrayVar(&alertLabelsRaw, "alert-labels", nil, "Firing alert label set as comma-separated key=value pairs; one flag per alert (repeatable)")
	cmd.Flags().StringVarP(&file, "file", "f", "", "Alertmanager webhook JSON file, or '-' for stdin (envelope {\"alerts\":[...]} or bare array [{\"labels\":...}])")
	cmd.Flags().StringVar(&correlateScope.from, "from", "", "Start time (RFC3339, Unix timestamp, or relative like 'now-1h')")
	cmd.Flags().StringVar(&correlateScope.to, "to", "", "End time (RFC3339, Unix timestamp, or relative like 'now')")
	cmd.Flags().StringVar(&correlateScope.since, "since", "", "Duration before --to (or now); mutually exclusive with --from/--to (default 1h; e.g. 1h, 30m, 7d)")
	ioOpts.setup(cmd.Flags())
	return cmd
}

type correlateOpts struct {
	IO cmdio.Options
}

func (o *correlateOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterTable(&o.IO, AlertCorrelateTable())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
}

// parseAlertLabelSet parses a single 'k=v,k=v' alert label set. Values may
// contain '=' (split on the first only); commas separate pairs.
func parseAlertLabelSet(raw string) (map[string]string, error) {
	labels := map[string]string{}
	for pair := range strings.SplitSeq(raw, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		k, v, ok := strings.Cut(pair, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return nil, fmt.Errorf("invalid --alert-labels entry %q: expected comma-separated key=value pairs", pair)
		}
		labels[k] = strings.TrimSpace(v)
	}
	if len(labels) == 0 {
		return nil, fmt.Errorf("invalid --alert-labels %q: no key=value pairs found", raw)
	}
	return labels, nil
}

// parseAlertmanagerLabels extracts per-alert label sets from Alertmanager
// webhook JSON. It auto-detects an envelope ({"alerts":[{"labels":...}]}) and a
// bare array ([{"labels":...}]). JSON is valid YAML, so yaml.Unmarshal handles
// both wire formats.
func parseAlertmanagerLabels(data []byte) ([]map[string]string, error) {
	type amAlert struct {
		Labels map[string]string `yaml:"labels"`
	}
	collect := func(alerts []amAlert) []map[string]string {
		out := make([]map[string]string, 0, len(alerts))
		for _, a := range alerts {
			if len(a.Labels) > 0 {
				out = append(out, a.Labels)
			}
		}
		return out
	}

	// Envelope: {"alerts": [{"labels": {...}}, ...]}.
	var env struct {
		Alerts []amAlert `yaml:"alerts"`
	}
	if err := yaml.Unmarshal(data, &env); err == nil {
		if out := collect(env.Alerts); len(out) > 0 {
			return out, nil
		}
	}
	// Bare array: [{"labels": {...}}, ...].
	var arr []amAlert
	if err := yaml.Unmarshal(data, &arr); err == nil {
		if out := collect(arr); len(out) > 0 {
			return out, nil
		}
	}
	return nil, errors.New(`no alert labels found in input: expected an Alertmanager envelope {"alerts":[{"labels":{...}}]} or a bare array [{"labels":{...}}]`)
}

func AlertCorrelateTable() cmdio.Table[GraphEntity] {
	return cmdio.Table[GraphEntity]{Columns: []cmdio.Column[GraphEntity]{
		{Header: "TYPE", Content: func(e GraphEntity) string { return e.Type }},
		{Header: "NAME", Content: func(e GraphEntity) string { return e.Name }},
		{Header: "SCOPE", Content: func(e GraphEntity) string { return scopeStr(e.Scope) }},
		{Header: "CONNECTED", Content: func(e GraphEntity) string {
			parts := make([]string, 0, len(e.ConnectedEntityTypes))
			for k, n := range e.ConnectedEntityTypes {
				parts = append(parts, fmt.Sprintf("%s=%d", k, n))
			}
			sort.Strings(parts)
			return strings.Join(parts, ", ")
		}},
	}}
}

// ---------------------------------------------------------------------------
// Metadata command
// ---------------------------------------------------------------------------

// processGraphSchema converts a raw GraphSchemaResponse into a KGSchemaResult.
// It leaves out the graph's catalog record types (see isCatalogRecordType) and
// the relationships that touch them.
func processGraphSchema(resp GraphSchemaResponse) KGSchemaResult {
	ignoredProps := map[string]bool{"Discovered": true, "Updated": true, "labelsForName": true}

	idToName := make(map[int64]string)
	catalogIDs := make(map[int64]bool)
	typeProps := make(map[string]map[string]bool)

	for _, e := range resp.Data.Entities {
		name := e.Name
		if name == "" {
			name = "Unknown"
		}
		if isCatalogRecordType(name) {
			if e.ID != nil {
				catalogIDs[*e.ID] = true
			}
			continue
		}
		if e.ID != nil {
			idToName[*e.ID] = name
		}
		if _, ok := typeProps[name]; !ok {
			typeProps[name] = map[string]bool{"name": true}
		}
		scopeRename := map[string]string{
			"scope_env":       "env",
			"scope_site":      "site",
			"scope_namespace": "namespace",
		}
		for prop := range e.Properties {
			if ignoredProps[prop] || strings.HasPrefix(prop, "_") || strings.HasPrefix(prop, "lookup_") {
				continue
			}
			if renamed, ok := scopeRename[prop]; ok {
				typeProps[name][renamed] = true
				continue
			}
			if strings.HasPrefix(prop, "scope_") {
				continue
			}
			typeProps[name][prop] = true
		}
	}

	types := make([]string, 0, len(typeProps))
	for t := range typeProps {
		types = append(types, t)
	}
	sort.Strings(types)

	entityTypes := make([]EntityTypeSchema, 0, len(types))
	for _, t := range types {
		props := make([]string, 0, len(typeProps[t]))
		for p := range typeProps[t] {
			props = append(props, p)
		}
		sort.Strings(props)
		entityTypes = append(entityTypes, EntityTypeSchema{Type: t, Properties: props})
	}

	relSet := make(map[string]bool)
	for _, edge := range resp.Data.Edges {
		rel := strings.TrimSpace(edge.Type)
		if rel == "" || catalogIDs[edge.Source] || catalogIDs[edge.Destination] {
			continue
		}
		src := idToName[edge.Source]
		if src == "" {
			src = fmt.Sprintf("id:%d", edge.Source)
		}
		dst := idToName[edge.Destination]
		if dst == "" {
			dst = fmt.Sprintf("id:%d", edge.Destination)
		}
		relSet[fmt.Sprintf("%s --%s--> %s", src, rel, dst)] = true
	}
	rels := make([]string, 0, len(relSet))
	for r := range relSet {
		rels = append(rels, r)
	}
	sort.Strings(rels)

	return KGSchemaResult{EntityTypes: entityTypes, Relationships: rels}
}

func formatMatchCriteria(matchers []TelemetryConfigMatcher) string {
	if len(matchers) == 0 {
		return "any entity"
	}
	parts := make([]string, 0, len(matchers))
	for _, m := range matchers {
		if len(m.Values) > 0 {
			parts = append(parts, fmt.Sprintf("%s %s [%s]", m.Property, m.Op, strings.Join(m.Values, ", ")))
		} else {
			parts = append(parts, fmt.Sprintf("%s %s", m.Property, m.Op))
		}
	}
	return strings.Join(parts, " AND ")
}

func formatLabelMapping(mapping map[string]string) string {
	if len(mapping) == 0 {
		return "(none)"
	}
	pairs := make([]string, 0, len(mapping))
	for entityProp, label := range mapping {
		pairs = append(pairs, entityProp+" → "+label)
	}
	sort.Strings(pairs)
	return strings.Join(pairs, ", ")
}

func formatLogSection(cfgs []LogDrilldownConfig) string {
	if len(cfgs) == 0 {
		return ""
	}
	lines := make([]string, 0, len(cfgs))
	for _, cfg := range cfgs {
		l := fmt.Sprintf("  - %q (priority: %d, datasource: %s, default: %t)", cfg.Name, cfg.Priority, cfg.DataSourceUID, cfg.DefaultConfig)
		l += "\n    match: " + formatMatchCriteria(cfg.Match)
		l += "\n    entityProperty→logLabel: " + formatLabelMapping(cfg.EntityPropertyToLogLabelMapping)
		if cfg.ErrorLabel != "" {
			l += "\n    errorLabel: " + cfg.ErrorLabel
		}
		if cfg.FilterByTraceID {
			l += "\n    filterByTraceId: true"
		}
		if cfg.FilterBySpanID {
			l += "\n    filterBySpanId: true"
		}
		lines = append(lines, l)
	}
	return "Log configs:\n" + strings.Join(lines, "\n")
}

func formatTraceSection(cfgs []TraceDrilldownConfig) string {
	if len(cfgs) == 0 {
		return ""
	}
	lines := make([]string, 0, len(cfgs))
	for _, cfg := range cfgs {
		l := fmt.Sprintf("  - %q (priority: %d, datasource: %s, default: %t)", cfg.Name, cfg.Priority, cfg.DataSourceUID, cfg.DefaultConfig)
		l += "\n    match: " + formatMatchCriteria(cfg.Match)
		l += "\n    entityProperty→traceLabel: " + formatLabelMapping(cfg.EntityPropertyToTraceLabelMapping)
		lines = append(lines, l)
	}
	return "Trace configs:\n" + strings.Join(lines, "\n")
}

func formatProfileSection(cfgs []ProfileDrilldownConfig) string {
	if len(cfgs) == 0 {
		return ""
	}
	lines := make([]string, 0, len(cfgs))
	for _, cfg := range cfgs {
		l := fmt.Sprintf("  - %q (priority: %d, datasource: %s, default: %t)", cfg.Name, cfg.Priority, cfg.DataSourceUID, cfg.DefaultConfig)
		l += "\n    match: " + formatMatchCriteria(cfg.Match)
		l += "\n    entityProperty→profileLabel: " + formatLabelMapping(cfg.EntityPropertyToProfileLabelMapping)
		lines = append(lines, l)
	}
	return "Profile configs:\n" + strings.Join(lines, "\n")
}

type describeOpts struct {
	IO   cmdio.Options
	Time scopeFlags
}

func (o *describeOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("text", &DescribeTextCodec{})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
}

func (o *describeOpts) setupWithTime(flags *pflag.FlagSet) {
	o.setup(flags)
	flags.StringVar(&o.Time.from, "from", "", "Start time (RFC3339, Unix timestamp, or relative like 'now-1h')")
	flags.StringVar(&o.Time.to, "to", "", "End time (RFC3339, Unix timestamp, or relative like 'now')")
	flags.StringVar(&o.Time.since, "since", "", "Duration before --to (or now); mutually exclusive with --from/--to (e.g. 1h, 30m, 7d)")
}

// DescribeTextCodec renders KGMetadataOutput in the compact LLM-friendly text format
// used by the lodestone load_knowledge_graph_metadata tool.
type DescribeTextCodec struct{}

func (c *DescribeTextCodec) Format() format.Format { return "text" }

func (c *DescribeTextCodec) Encode(w io.Writer, v any) error {
	out, ok := v.(KGMetadataOutput)
	if !ok {
		return errors.New("invalid data type for text codec: expected KGMetadataOutput")
	}

	var sections []string

	if out.Schema != nil {
		var lines []string
		lines = append(lines, "Entity types and properties:")
		for _, et := range out.Schema.EntityTypes {
			lines = append(lines, fmt.Sprintf("  %s: %s", et.Type, strings.Join(et.Properties, ", ")))
		}
		if len(out.Schema.Relationships) > 0 {
			lines = append(lines, "Relationships: "+strings.Join(out.Schema.Relationships, "; "))
		}
		sections = append(sections, strings.Join(lines, "\n"))
	}

	if len(out.Scopes) > 0 {
		var parts []string
		for _, dim := range []string{"env", "site", "namespace"} {
			if vals := out.Scopes[dim]; len(vals) > 0 {
				parts = append(parts, dim+": "+strings.Join(vals, ", "))
			}
		}
		if len(parts) > 0 {
			sections = append(sections, "Scope values (env, site, namespace):\n  "+strings.Join(parts, "\n  "))
		}
	}

	hasTelemetry := len(out.Logs) > 0 || len(out.Traces) > 0 || len(out.Profiles) > 0
	if hasTelemetry {
		const telHeader = "Telemetry configs map entity properties to datasource labels for querying telemetry.\n" +
			"To query telemetry for an entity: find the matching config (by match criteria and priority), " +
			"then use entityProperty→label mappings to build filters from the entity's properties."
		var telSections []string
		if s := formatLogSection(out.Logs); s != "" {
			telSections = append(telSections, s)
		}
		if s := formatTraceSection(out.Traces); s != "" {
			telSections = append(telSections, s)
		}
		if s := formatProfileSection(out.Profiles); s != "" {
			telSections = append(telSections, s)
		}
		sections = append(sections, telHeader+"\n\n"+strings.Join(telSections, "\n\n"))
	}

	for _, key := range []string{"logs", "traces", "profiles"} {
		if note, ok := out.Notes[key]; ok {
			sections = append(sections, "Note ("+key+"): "+note)
		}
	}

	if out.Metrics != nil {
		sections = append(sections, formatMetricSection(*out.Metrics))
	}

	if len(sections) == 0 {
		fmt.Fprintln(w, "No metadata requested.")
		return nil
	}
	_, err := fmt.Fprint(w, strings.Join(sections, "\n\n"))
	return err
}

func (c *DescribeTextCodec) Decode(_ io.Reader, _ any) error {
	return errors.New("text format does not support decoding")
}

func newDescribeCommand(loader RESTConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "meta",
		Short: "Show what the Knowledge Graph contains: entity and relationship types, valid env/namespace/site values, and telemetry query configs.",
	}
	cmd.AddCommand(
		newDescribeSchemaCmd(loader),
		newDescribeScopesCmd(loader),
		newDescribeLogsCmd(loader),
		newDescribeTracesCmd(loader),
		newDescribeProfilesCmd(loader),
		newDescribeMetricsCmd(loader),
		newDescribeAllCmd(loader),
	)
	return cmd
}

func newDescribeSchemaCmd(loader RESTConfigLoader) *cobra.Command {
	opts := &describeOpts{}
	cmd := &cobra.Command{
		Use:   "schema",
		Short: "Show entity types, their properties and the relationships between them (last hour by default; --from/--to for older data).",
		Long: `Show the entity types with their properties, and the relationships between
them as 'A --TYPE--> B', for the requested window (the last hour by default;
pass --from/--to for older data, the same window as your queries).

The JSON output nests everything under .schema: .schema.entityTypes[] is
{type, properties} and .schema.relationships[] is a string. Filter it with the
built-in --jq rather than an external parser; -o text prints one line per type
with its properties, then one line with every relationship.`,
		Example: `  # Show the schema for an incident window
  gcx kg meta schema --from <start> --to <end>

  # Print one line per entity type with its properties, then every relationship
  gcx kg meta schema --since 1h -o text

  # List the properties of one entity type
  gcx kg meta schema --since 1h --jq '.schema.entityTypes[] | select(.type == "Pod") | .properties'

  # List the relationships that involve one entity type
  gcx kg meta schema --since 1h --jq '.schema.relationships[] | select(contains("Pod"))'`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			startMs, endMs, err := opts.Time.resolveTime()
			if err != nil {
				return err
			}
			schemaResp, err := client.FetchGraphSchema(cmd.Context(), startMs, endMs)
			if err != nil {
				return err
			}
			result := processGraphSchema(schemaResp)
			return opts.IO.Encode(cmd.OutOrStdout(), KGMetadataOutput{Schema: &result})
		},
	}
	opts.setupWithTime(cmd.Flags())
	return cmd
}

func newDescribeScopesCmd(loader RESTConfigLoader) *cobra.Command {
	opts := &describeOpts{}
	cmd := &cobra.Command{
		Use:   "scopes",
		Short: "List the environments, namespaces and sites the stack has (last hour by default; --from/--to for older data).",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			startMs, endMs, err := opts.Time.resolveTime()
			if err != nil {
				return err
			}
			scopes, err := client.ListEntityScopes(cmd.Context(), startMs, endMs)
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), KGMetadataOutput{Scopes: scopes})
		},
	}
	opts.setupWithTime(cmd.Flags())
	return cmd
}

// drillDownNote is the notes entry for a drill-down section the server
// returned no configs for.
func drillDownNote(signal, backend string) string {
	return "the server returned no " + signal + " drill-down configs for this stack " +
		"(not a failed request), so there is no entity-property to " +
		backend + " label mapping to show"
}

// drillDownSection describes one of kg meta logs, traces and profiles.
type drillDownSection struct {
	// use is the command name and the section's notes key.
	use, short string
	// backend names the datasource in notes (Loki, Tempo, Pyroscope) and
	// signal names the configs (log, trace, profile).
	backend, signal string
	// fetch reads the section's configs and reports whether there were none.
	fetch func(ctx context.Context, client *Client) (out KGMetadataOutput, empty bool, err error)
}

func newDrillDownCmd(loader RESTConfigLoader, sec drillDownSection) *cobra.Command {
	opts := &describeOpts{}
	cmd := &cobra.Command{
		Use:   sec.use,
		Short: sec.short,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			out, empty, err := sec.fetch(cmd.Context(), client)
			if err != nil {
				return err
			}
			if empty {
				out.Notes = map[string]string{sec.use: drillDownNote(sec.signal, sec.backend)}
			}
			return opts.IO.Encode(cmd.OutOrStdout(), out)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

func newDescribeLogsCmd(loader RESTConfigLoader) *cobra.Command {
	return newDrillDownCmd(loader, drillDownSection{
		use: "logs", short: "Show Loki label mappings for log drilldown.",
		backend: "Loki", signal: "log",
		fetch: func(ctx context.Context, client *Client) (KGMetadataOutput, bool, error) {
			resp, err := client.FetchLogConfigs(ctx)
			return KGMetadataOutput{Logs: resp.LogDrilldownConfigs}, len(resp.LogDrilldownConfigs) == 0, err
		},
	})
}

func newDescribeTracesCmd(loader RESTConfigLoader) *cobra.Command {
	return newDrillDownCmd(loader, drillDownSection{
		use: "traces", short: "Show Tempo label mappings for trace drilldown.",
		backend: "Tempo", signal: "trace",
		fetch: func(ctx context.Context, client *Client) (KGMetadataOutput, bool, error) {
			resp, err := client.FetchTraceConfigs(ctx)
			return KGMetadataOutput{Traces: resp.TraceDrilldownConfigs}, len(resp.TraceDrilldownConfigs) == 0, err
		},
	})
}

func newDescribeProfilesCmd(loader RESTConfigLoader) *cobra.Command {
	return newDrillDownCmd(loader, drillDownSection{
		use: "profiles", short: "Show Pyroscope label mappings for profile drilldown.",
		backend: "Pyroscope", signal: "profile",
		fetch: func(ctx context.Context, client *Client) (KGMetadataOutput, bool, error) {
			resp, err := client.FetchProfileConfigs(ctx)
			return KGMetadataOutput{Profiles: resp.ProfileDrilldownConfigs}, len(resp.ProfileDrilldownConfigs) == 0, err
		},
	})
}

func newDescribeAllCmd(loader RESTConfigLoader) *cobra.Command {
	opts := &describeOpts{}
	cmd := &cobra.Command{
		Use:   "all",
		Short: "Load all sections: schema, scopes, logs, traces, profiles, and metrics.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			startMs, endMs, err := opts.Time.resolveTime()
			if err != nil {
				return err
			}
			var (
				out     KGMetadataOutput
				mu      sync.Mutex
				g, gCtx = errgroup.WithContext(cmd.Context())
			)
			// Section fetches are best-effort: a failure is warned on stderr
			// AND recorded in the payload's errors map (under the section
			// key), so a stdout-only consumer can distinguish "failed to
			// load" from "empty".
			recordSectionError := func(key, label string, err error) {
				mu.Lock()
				defer mu.Unlock()
				// The warning write shares the mutex: section fetches run
				// concurrently and the stderr writer is not safe for
				// concurrent use.
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s failed to load: %v\n", label, err)
				if out.Errors == nil {
					out.Errors = make(map[string]string)
				}
				out.Errors[key] = err.Error()
			}
			// recordEmptySection must be called with mu held.
			recordEmptySection := func(key, signal, backend string) {
				if out.Notes == nil {
					out.Notes = make(map[string]string)
				}
				out.Notes[key] = drillDownNote(signal, backend)
			}
			g.Go(func() error {
				schemaResp, schemaErr := client.FetchGraphSchema(gCtx, startMs, endMs)
				if schemaErr != nil {
					recordSectionError("schema", "schema", schemaErr)
					return nil
				}
				result := processGraphSchema(schemaResp)
				mu.Lock()
				out.Schema = &result
				mu.Unlock()
				return nil
			})
			g.Go(func() error {
				scopes, scopeErr := client.ListEntityScopes(gCtx, startMs, endMs)
				if scopeErr != nil {
					recordSectionError("scopes", "scope values", scopeErr)
					return nil
				}
				mu.Lock()
				out.Scopes = scopes
				mu.Unlock()
				return nil
			})
			g.Go(func() error {
				logResp, logErr := client.FetchLogConfigs(gCtx)
				if logErr != nil {
					recordSectionError("logs", "log configs", logErr)
					return nil
				}
				mu.Lock()
				out.Logs = logResp.LogDrilldownConfigs
				if len(out.Logs) == 0 {
					recordEmptySection("logs", "log", "Loki")
				}
				mu.Unlock()
				return nil
			})
			g.Go(func() error {
				traceResp, traceErr := client.FetchTraceConfigs(gCtx)
				if traceErr != nil {
					recordSectionError("traces", "trace configs", traceErr)
					return nil
				}
				mu.Lock()
				out.Traces = traceResp.TraceDrilldownConfigs
				if len(out.Traces) == 0 {
					recordEmptySection("traces", "trace", "Tempo")
				}
				mu.Unlock()
				return nil
			})
			g.Go(func() error {
				profileResp, profileErr := client.FetchProfileConfigs(gCtx)
				if profileErr != nil {
					recordSectionError("profiles", "profile configs", profileErr)
					return nil
				}
				mu.Lock()
				out.Profiles = profileResp.ProfileDrilldownConfigs
				if len(out.Profiles) == 0 {
					recordEmptySection("profiles", "profile", "Pyroscope")
				}
				mu.Unlock()
				return nil
			})
			if err := g.Wait(); err != nil {
				return err
			}
			// Metric guide is locally-defined
			// so it's set directly rather than via an errgroup fetch.
			guide := DefaultAssertsMetricGuide()
			out.Metrics = &guide
			return opts.IO.Encode(cmd.OutOrStdout(), out)
		},
	}
	opts.setupWithTime(cmd.Flags())
	return cmd
}

// ---------------------------------------------------------------------------
// Unused import guard for pflag
// ---------------------------------------------------------------------------

var _ = (*pflag.FlagSet)(nil)
