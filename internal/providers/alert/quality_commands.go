package alert

import (
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// qualityCommands returns the quality command group.
func qualityCommands(loader GrafanaConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "quality",
		Short: "Check alert rules against the Alert Advisor policy.",
		Long: `Check alert rules against the Alert Advisor policy (AlertRuleQualityPolicy).

These commands are read-only. A non-compliant rule misses at least one
annotation or label the policy requires. Use 'list' to see them.`,
	}
	cmd.AddCommand(newQualityListCommand(loader))
	agent.MarkExperimental(cmd)
	return cmd
}

type qualityListOpts struct {
	IO          cmdio.Options
	Folder      string
	Team        string
	Group       string
	RuleName    string
	Labels      []string
	Missing     string
	Enforcement string
	Limit       int
	All         bool
}

func (o *qualityListOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("table", &qualityTableCodec{})
	o.IO.RegisterCustomCodec("wide", &qualityTableCodec{wide: true})
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)

	flags.StringVar(&o.Folder, "folder", "", "Only rules in this folder, by exact, case-sensitive full path.")
	flags.StringVar(&o.Team, "team", "", "Only rules in folders owned by this team UID, directly or through an ancestor.")
	flags.StringVar(&o.Group, "group", "", "Only rules in this exact, case-sensitive group name.")
	flags.StringVar(&o.RuleName, "rule-name", "", "Only rules whose title contains this text, ignoring case.")
	flags.StringArrayVar(&o.Labels, "label", nil, "Label matcher with =, !=, =~, or !~ (e.g. env=~prod.*). Repeatable; all must match. Matching is case-sensitive by default.")
	flags.StringVar(&o.Missing, "missing", "", "Only rules missing this field, as annotation:<key> or label:<key> (case-sensitive).")
	flags.StringVar(&o.Enforcement, "enforcement", "", "Only rules with enforced findings (enforced) or only detect-only ones (detect-only).")
	flags.IntVar(&o.Limit, "limit", qualityDefaultLimit, fmt.Sprintf("Rules per page (max %d). Use --all for every matching rule.", qualityMaxLimit))
	flags.BoolVar(&o.All, "all", false, "Return every matching rule by paging through the endpoint.")
}

func (o *qualityListOpts) Validate(flags *pflag.FlagSet) error {
	if err := o.IO.Validate(); err != nil {
		return err
	}
	// An explicitly empty filter, such as an unset shell variable, would silently widen the query.
	for name, val := range map[string]string{
		"folder": o.Folder, "team": o.Team, "group": o.Group, "rule-name": o.RuleName,
		"missing": o.Missing, "enforcement": o.Enforcement,
	} {
		if flags.Changed(name) && strings.TrimSpace(val) == "" {
			return fmt.Errorf("--%s must not be empty", name)
		}
	}
	for _, label := range o.Labels {
		if err := validateQualityLabel(label); err != nil {
			return err
		}
	}
	if o.Missing != "" {
		kind, key, ok := strings.Cut(o.Missing, ":")
		if !ok || (kind != "annotation" && kind != "label") || strings.TrimSpace(key) == "" {
			return fmt.Errorf("invalid --missing %q: use annotation:<key> or label:<key> (e.g. annotation:runbook_url)", o.Missing)
		}
	}
	if flags.Changed("limit") && o.Limit == 0 {
		return errors.New("--limit 0 is not supported, use --all to return every rule")
	}
	if o.Limit < 0 || o.Limit > qualityMaxLimit {
		return fmt.Errorf("--limit must be between 1 and %d", qualityMaxLimit)
	}
	if o.All && flags.Changed("limit") {
		return errors.New("--all and --limit are mutually exclusive")
	}
	switch o.Enforcement {
	case "", QualityEnforced, QualityDetectOnly:
	default:
		return fmt.Errorf("invalid --enforcement %q: must be one of %s, %s", o.Enforcement, QualityEnforced, QualityDetectOnly)
	}
	return nil
}

var qualityLabelMatcher = regexp.MustCompile(`(?s)^(.*?)(=~|!~|!=|=)(.*)$`)

func validateQualityLabel(label string) error {
	trimmed := strings.TrimSpace(label)
	if trimmed == "" {
		return errors.New("--label must not be empty")
	}

	// The endpoint uses the first operator and keeps the value verbatim, not PromQL quoting.
	parts := qualityLabelMatcher.FindStringSubmatch(label)
	if parts == nil || strings.TrimSpace(parts[1]) == "" || (strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}")) {
		return fmt.Errorf("invalid --label %q: expected a single matcher with =, !=, =~, or !~ and no enclosing braces", label)
	}
	if parts[2] == "=~" || parts[2] == "!~" {
		if _, err := regexp.Compile("^(?:" + parts[3] + ")$"); err != nil {
			return fmt.Errorf("invalid --label %q: %w", label, err)
		}
	}
	return nil
}

func (o *qualityListOpts) query() QualityQuery {
	return QualityQuery{
		Folder:      o.Folder,
		Team:        o.Team,
		Group:       o.Group,
		RuleName:    o.RuleName,
		Labels:      o.Labels,
		Missing:     o.Missing,
		Enforcement: o.Enforcement,
		Limit:       o.Limit,
	}
}

func newQualityListCommand(loader GrafanaConfigLoader) *cobra.Command {
	opts := &qualityListOpts{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List non-compliant rules with the compliance score.",
		Long: `List the alert rules that miss a field the Alert Advisor policy requires.

Requires Grafana Enterprise or Grafana Cloud with alert quality filters and
pagination and the alerting.ruleQuality feature toggle enabled. Grafana OSS
does not serve this endpoint.

Rules are ordered most missing fields first. A finding is a missing annotation
or label and is enforced when it blocks rule writes (marked with "!" in the
table). Grafana applies all filters to determine which rules match.

By default, return the first 50 matching rules. Use --all to page through every
matching rule. If fewer rules are retrieved than Grafana reports matching, the
result is marked as truncated, even with --all.

In structured output, items contains the rules and metadata.counts.total is the
number of matching rules across all pages. metadata.context contains the
unfiltered nonCompliant and total counts and, when available, complianceScore
(0 to 10, over all rules you can see).`,
		Example: `  # List the first page of non-compliant rules
  gcx alert quality list

  # List rules of one team with enforced findings
  gcx alert quality list --team <team-uid> --enforcement enforced

  # Return every non-compliant rule as JSON
  gcx alert quality list --all -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(cmd.Flags()); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}

			ctx := cmd.Context()
			restCfg, err := loader.LoadGrafanaConfig(ctx)
			if err != nil {
				return err
			}
			client, err := NewClient(restCfg)
			if err != nil {
				return err
			}

			var list *QualityList
			if opts.All {
				list, err = client.ListAllNonCompliantRules(ctx, opts.query())
			} else {
				list, err = client.ListNonCompliantRules(ctx, opts.query())
			}
			if err != nil {
				return err
			}
			return opts.encodeList(cmd, list)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

func (o *qualityListOpts) encodeList(cmd *cobra.Command, list *QualityList) error {
	limit := o.Limit
	if o.All {
		limit = 0
	}
	returned := len(list.Rules)
	result := cmdio.PagedList(returned, limit, int64(returned) < list.Matched, 0).WithTotal(int(list.Matched))
	listOpts := cmdio.ListOptions{
		FilterFlags: []string{"folder", "team", "group", "rule-name", "label", "missing", "enforcement"},
		Context:     map[string]any{"nonCompliant": list.NonCompliant, "total": list.Total},
		Next: func(cmdio.ListResult) *string {
			if o.All {
				return nil
			}
			return new(o.allCommand(cmd))
		},
	}
	if list.ComplianceScore != nil {
		listOpts.Context["complianceScore"] = *list.ComplianceScore
	}

	page := cmdio.NewListPage(list.Rules, result, cmd.Flags(), listOpts)
	if err := cmdio.EncodeList(&o.IO, cmd.OutOrStdout(), page, list); err != nil {
		return err
	}
	o.IO.EmitListPageHint(cmd.ErrOrStderr(), page.Metadata, listOpts)
	return nil
}

func (o *qualityListOpts) allCommand(cmd *cobra.Command) string {
	// Use parsed flags so a filter value spelled "--limit" is not stripped.
	args := append([]string{os.Args[0]}, strings.Fields(cmd.CommandPath())[1:]...)
	cmd.Flags().Visit(func(flag *pflag.Flag) {
		switch flag.Name {
		case "limit":
		case "label":
			for _, label := range o.Labels {
				args = append(args, "--label="+label)
			}
		default:
			args = append(args, "--"+flag.Name+"="+flag.Value.String())
		}
	})
	return cmdio.ShellCommand(append(args, "--all"))
}

// qualityTableCodec renders the compliance score and counts, then the
// non-compliant rules as a table.
type qualityTableCodec struct {
	wide bool
}

func (c *qualityTableCodec) Format() format.Format {
	if c.wide {
		return "wide"
	}
	return "table"
}

func (c *qualityTableCodec) Decode(io.Reader, any) error {
	return errors.New("table format does not support decoding")
}

func (c *qualityTableCodec) Encode(w io.Writer, v any) error {
	list, ok := v.(*QualityList)
	if !ok {
		return fmt.Errorf("quality table: unsupported type %T", v)
	}

	score := "none (the policy requires nothing)"
	if list.ComplianceScore != nil {
		score = fmt.Sprintf("%.1f / 10", *list.ComplianceScore)
	}
	fmt.Fprintf(w, "Compliance score: %s\n", score)
	fmt.Fprintf(w, "Non-compliant rules: %d of %d\n", list.NonCompliant, list.Total)
	fmt.Fprintf(w, "Matching rules: %d\n\n", list.Matched)

	return qualityTable().Codec(string(c.Format())).Encode(w, list.Rules)
}

func qualityTable() cmdio.Table[QualityRule] {
	return cmdio.Table[QualityRule]{Columns: []cmdio.Column[QualityRule]{
		{Header: "RULE_UID", Content: func(r QualityRule) string { return r.RuleUID }},
		{Header: "TITLE", Content: func(r QualityRule) string { return r.Title }},
		{Header: "FOLDER", Content: func(r QualityRule) string { return r.FolderTitle }},
		{Header: "FOLDER_UID", Visible: cmdio.WideOnly, Content: func(r QualityRule) string { return r.FolderUID }},
		{Header: "GROUP", Content: func(r QualityRule) string { return r.Group }},
		{Header: "MANAGER", Content: func(r QualityRule) string { return cmdio.OrDash(r.ManagerKind) }},
		{Header: "FINDINGS", Content: func(r QualityRule) string { return formatFindings(r.Findings) }},
	}}
}

// formatFindings renders "kind:key" per finding, with "!" marking enforced ones.
func formatFindings(findings []QualityFinding) string {
	parts := make([]string, 0, len(findings))
	for _, f := range findings {
		s := f.Kind + ":" + f.Key
		if f.Enforced {
			s += "!"
		}
		parts = append(parts, s)
	}
	return cmdio.OrDash(strings.Join(parts, ", "))
}
