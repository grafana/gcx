package alert

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/format"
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
annotation or label the policy requires. Use 'list' to see them.

Alert Advisor is a Grafana Enterprise feature, so these commands need an
Enterprise instance with the alerting.ruleQuality feature toggle enabled.`,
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

	flags.StringVar(&o.Folder, "folder", "", "Only rules in the folder with this full path (exact match).")
	flags.StringVar(&o.Team, "team", "", "Only rules in folders owned by this team UID.")
	flags.StringVar(&o.Group, "group", "", "Only rules in this rule group.")
	flags.StringVar(&o.RuleName, "rule-name", "", "Only rules whose title contains this text, ignoring case.")
	flags.StringArrayVar(&o.Labels, "label", nil, "Label matcher, e.g. team=payments. Supports =, !=, =~ and !~. Repeatable, all matchers must match.")
	flags.StringVar(&o.Missing, "missing", "", "Only rules missing this field, as annotation:<key> or label:<key>.")
	flags.StringVar(&o.Enforcement, "enforcement", "", "Only rules with at least one enforced finding (enforced) or at least one detect-only finding (detect-only).")
	flags.IntVar(&o.Limit, "limit", 0, fmt.Sprintf("Rules per page (max %d, default %d when omitted). Use --all for every rule.", qualityMaxLimit, qualityDefaultLimit))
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
		if flags.Changed(name) && val == "" {
			return fmt.Errorf("--%s must not be empty", name)
		}
	}
	if slices.Contains(o.Labels, "") {
		return errors.New("--label must not be empty")
	}
	if o.Missing != "" && !strings.HasPrefix(o.Missing, "annotation:") && !strings.HasPrefix(o.Missing, "label:") {
		return errors.New("--missing must be annotation:<key> or label:<key>")
	}
	if flags.Changed("limit") && o.Limit == 0 {
		return errors.New("--limit 0 is not supported, use --all to return every rule")
	}
	if o.Limit < 0 || o.Limit > qualityMaxLimit {
		return fmt.Errorf("--limit must be between 1 and %d", qualityMaxLimit)
	}
	if o.All && o.Limit != 0 {
		return errors.New("--all and --limit are mutually exclusive")
	}
	switch o.Enforcement {
	case "", QualityEnforced, QualityDetectOnly:
	default:
		return fmt.Errorf("invalid --enforcement %q: must be one of %s, %s", o.Enforcement, QualityEnforced, QualityDetectOnly)
	}
	return nil
}

func (o *qualityListOpts) query() QualityQuery {
	limit := o.Limit
	if limit == 0 {
		limit = qualityDefaultLimit
	}
	return QualityQuery{
		Folder:      o.Folder,
		Team:        o.Team,
		Group:       o.Group,
		RuleName:    o.RuleName,
		Labels:      o.Labels,
		Missing:     o.Missing,
		Enforcement: o.Enforcement,
		Limit:       limit,
	}
}

func newQualityListCommand(loader GrafanaConfigLoader) *cobra.Command {
	opts := &qualityListOpts{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List non-compliant rules with the compliance score.",
		Long: `List the alert rules that miss a field the Alert Advisor policy requires.

The output carries the compliance score (0 to 10, over all rules you can see,
unaffected by filters), the counts, and each non-compliant rule with its
manager kind and findings. A finding is a missing annotation or label, and is
enforced when it blocks rule writes (marked with a trailing "!" in the table).
Rules are ordered most missing fields first.

Without --limit gcx returns the first 50 rules. Use --all to page through every
matching rule. The score and the Total and NonCompliant counts ignore filters,
Matched counts the rules that pass them.`,
		Example: `  # List the first page of non-compliant rules
  gcx alert quality list

  # List rules of one team with enforced findings
  gcx alert quality list --team <team-uid> --enforcement enforced

  # Return every non-compliant rule as JSON
  gcx alert quality list --all -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(cmd.Flags()); err != nil {
				return err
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
			if list.Rules == nil {
				list.Rules = []QualityRule{}
			}

			if !opts.All {
				list.ListMeta = qualityListMeta(list, opts.Limit)
			}
			if err := opts.IO.Encode(cmd.OutOrStdout(), list); err != nil {
				return err
			}
			cmdio.EmitListTruncationHint(cmd.ErrOrStderr(), list.ListMeta)
			return nil
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// qualityListMeta discloses a partial page. More pages exist when the page is
// full and the reported count is larger than the page. The continuation is
// --all, since a larger --limit is capped.
func qualityListMeta(list *QualityList, limit int) *cmdio.ListMeta {
	if limit == 0 {
		limit = qualityDefaultLimit
	}
	n := len(list.Rules)
	meta := cmdio.PagedListMeta(n, limit, n >= limit && int64(n) < list.Matched, 0)
	if meta != nil {
		meta.Continue = cmdio.RewriteCommand(os.Args, []string{"--limit"}, nil, []string{"--all"})
	}
	return meta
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
	fmt.Fprintf(w, "Non-compliant rules before filters: %d of %d\n", list.NonCompliant, list.Total)
	fmt.Fprintf(w, "Matching the filters: %d\n\n", list.Matched)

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
