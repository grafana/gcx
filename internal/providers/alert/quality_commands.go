package alert

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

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

These commands are read-only. A Non-compliant rule misses at least one
annotation or label the policy requires. Use 'list' to see them.`,
	}
	cmd.AddCommand(newQualityListCommand(loader))
	return cmd
}

type qualityListOpts struct {
	IO          cmdio.Options
	Folder      string
	Team        string
	Group       string
	RuleName    string
	Search      string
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

	flags.StringVar(&o.Folder, "folder", "", "Only rules in this folder UID.")
	flags.StringVar(&o.Team, "team", "", "Only rules in folders owned by this team UID.")
	flags.StringVar(&o.Group, "group", "", "Only rules in this rule group.")
	flags.StringVar(&o.RuleName, "rule-name", "", "Only rules with this title.")
	flags.StringVar(&o.Search, "search", "", "Free-text search over rule, folder and group names.")
	flags.StringArrayVar(&o.Labels, "label", nil, "Label matcher, e.g. team=payments. Repeatable; a rule must match all.")
	flags.StringVar(&o.Missing, "missing", "", "Only rules missing this annotation or label key.")
	flags.StringVar(&o.Enforcement, "enforcement", "", "Only rules with enforced Findings (enforced) or only detect-only ones (detect-only).")
	flags.IntVar(&o.Limit, "limit", 0, fmt.Sprintf("Rules per page (max %d). 0 uses the endpoint default of %d, not all rules; use --all for every rule.", qualityMaxLimit, qualityDefaultLimit))
	flags.BoolVar(&o.All, "all", false, "Return every matching rule by paging through the endpoint.")
}

func (o *qualityListOpts) Validate() error {
	if err := o.IO.Validate(); err != nil {
		return err
	}
	if o.Limit < 0 || o.Limit > qualityMaxLimit {
		return fmt.Errorf("--limit must be between 0 and %d", qualityMaxLimit)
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
	return QualityQuery{
		Folder:      o.Folder,
		Team:        o.Team,
		Group:       o.Group,
		RuleName:    o.RuleName,
		Search:      o.Search,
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
		Short: "List Non-compliant rules with the Compliance score.",
		Long: `List the alert rules that miss a field the Alert Advisor policy requires.

The output carries the Compliance score (0 to 10, over all rules you can see,
unaffected by filters), the counts, and each Non-compliant rule with its
manager kind and Findings. A Finding is a missing annotation or label, and is
enforced when it blocks rule writes (marked with a trailing "!" in the table).
Rules are ordered most missing fields first.

Without --limit the endpoint returns its default page (50 rules). Use --all to
page through every matching rule.`,
		Example: `  gcx alert quality list
  gcx alert quality list --team <team-uid> --enforcement enforced
  gcx alert quality list --all -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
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
	meta := cmdio.PagedListMeta(n, limit, n >= limit && int64(n) < list.NonCompliant, 0)
	meta = cmdio.AttachListMeta(meta, os.Args)
	if meta != nil {
		meta.Continue = qualityAllCommand(os.Args)
	}
	return meta
}

// qualityAllCommand rewrites argv to fetch every rule: --limit is dropped and --all added.
func qualityAllCommand(argv []string) string {
	args := make([]string, 0, len(argv)+1)
	for i := 0; i < len(argv); i++ {
		switch {
		case argv[i] == "--limit":
			i++
		case strings.HasPrefix(argv[i], "--limit="):
		default:
			args = append(args, argv[i])
		}
	}
	return cmdio.ShellCommand(append(args, "--all"))
}

// qualityTableCodec renders the Compliance score and counts, then the
// Non-compliant rules as a table.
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
	fmt.Fprintf(w, "Non-compliant rules: %d of %d\n\n", list.NonCompliant, list.Total)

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

// formatFindings renders "kind:key" per Finding, with "!" marking enforced ones.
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
