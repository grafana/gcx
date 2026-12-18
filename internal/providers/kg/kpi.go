package kg

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/grafana/gcx/internal/agent"
	dsquery "github.com/grafana/gcx/internal/datasources/query"
	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/query/knowledgegraph"
	"github.com/grafana/gcx/internal/queryerror"
	"github.com/grafana/gcx/internal/style"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// KPILoader loads config for the KPI commands. They never save the Knowledge
// Graph datasource that auto-discovery picks: other kg commands treat
// datasources.knowledgegraph as an explicit choice that does not fall back to
// the app plugin, so a saved guess would become one.
type KPILoader interface {
	dsquery.ConfigLoader
}

// newKPICommand builds the experimental 'kg kpi' tree. KPIs on the Knowledge
// Graph datasource sit behind a feature flag, so every command under it is
// marked experimental.
func newKPICommand(loader KPILoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "kpi",
		Short: "List and query the KPIs of Knowledge Graph entities, such as request rate and error ratio.",
		Long: `List and query the KPIs of Knowledge Graph entities, such as request rate,
error ratio and latency.

A KPI is computed by the Knowledge Graph datasource, the same way the KPI
panels and Explore compute it: 'list' shows the KPIs an entity type supports,
and 'query' finds entities with a Cypher query and returns a KPI's value for
each of them. Use them instead of building PromQL from 'kg meta metrics', so
values match what users see in Grafana.

KPIs must be enabled for the stack. When they aren't, both commands fail with
the reason the datasource reports.

Datasource. A stack can have several Knowledge Graph datasources, some reading
another stack's graph. Pick one with -d. Without it, gcx uses
datasources.knowledgegraph from the context config, the only Knowledge Graph
datasource, the provisioned grafanacloud-knowledgegraph, or the stack's
grafanacloud-<stack>-knowledgegraph, and fails listing the choices otherwise.
It never saves the datasource it picks. Other kg commands, such as
'kg graph query', take no -d: they read the datasource set in
datasources.knowledgegraph, or try grafanacloud-knowledgegraph first. To find
entities and query KPIs on the same graph, set datasources.knowledgegraph
instead of passing -d.`,
	}
	cmd.AddCommand(newKPIListCommand(loader), newKPIQueryCommand(loader))
	agent.MarkExperimental(cmd)
	return cmd
}

// kpiTarget is the resolved Knowledge Graph datasource: a client for it and
// what an Explore link to it needs.
type kpiTarget struct {
	client *knowledgegraph.Client
	host   string
	orgID  int64
}

// newKPITarget resolves the Knowledge Graph datasource and checks its type.
func newKPITarget(ctx context.Context, loader KPILoader, flagUID string) (*kpiTarget, error) {
	cfgCtx, cfg, err := dsquery.LoadContextAndConfig(ctx, loader)
	if err != nil {
		return nil, err
	}
	uid, _, err := dsquery.ResolveValidateAndSaveDatasource(ctx, nil, flagUID, cfgCtx, cfg, knowledgegraph.Kind)
	if err != nil {
		return nil, err
	}
	client, err := knowledgegraph.NewClient(cfg, uid)
	if err != nil {
		return nil, err
	}
	return &kpiTarget{client: client, host: cfg.GrafanaURL, orgID: dsquery.OrgID(cfgCtx)}, nil
}

// errKPIsDisabled reports a datasource that can't run KPIs, with its reason.
func errKPIsDisabled(uid string, catalog *knowledgegraph.KPICatalog) error {
	msg := catalog.Message
	if msg == "" {
		msg = "KPIs are not enabled for this stack"
	}
	return &gcxerrors.DetailedError{
		Summary:     fmt.Sprintf("KPIs are not available on datasource %s (%s)", uid, catalog.Reason),
		Details:     msg,
		Suggestions: append(kpiDisabledFixes(catalog.Reason), "Pick another Knowledge Graph datasource with -d"),
	}
}

// kpiDisabledFixes suggests how to fix each reason the catalog gives for
// KPIs being off.
func kpiDisabledFixes(reason string) []string {
	switch reason {
	case "flag-off":
		return []string{"KPIs on the Knowledge Graph datasource are behind a feature flag; ask a stack admin to enable them"}
	case "managed-cross-stack":
		return []string{
			"This datasource reads another stack's graph, so it can't use this stack's Cloud Prometheus; ask a Grafana admin to set it to use a custom service account",
			"Or query this stack's own Knowledge Graph datasource",
		}
	case "missing-credentials":
		return []string{"Ask a Grafana admin to add the service account token, and the Prometheus datasource if it asks for one, to the datasource's KPI metrics settings"}
	case "invalid-configuration":
		return []string{"Ask a Grafana admin to check the datasource's KPI metrics settings"}
	default:
		return nil
	}
}

// ---------------------------------------------------------------------------
// kpi list
// ---------------------------------------------------------------------------

type kpiListOpts struct {
	IO         cmdio.Options
	Type       string
	Datasource string
}

func (o *kpiListOpts) setup(flags *pflag.FlagSet) {
	flags.StringVar(&o.Type, "type", "", "Only KPIs for this entity type: bare (Service) or domain-qualified (metrics.Service)")
	flags.StringVarP(&o.Datasource, "datasource", "d", "", "Knowledge Graph datasource UID")
	cmdio.RegisterTable(&o.IO, KPIListTable())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
}

func (o *kpiListOpts) Validate() error { return o.IO.Validate() }

func newKPIListCommand(loader KPILoader) *cobra.Command {
	opts := &kpiListOpts{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the KPIs the Knowledge Graph datasource can compute, optionally for one entity type.",
		Long: `List the KPIs the Knowledge Graph datasource can compute: name, title, unit,
the entity types each applies to, and a description. Pass a KPI's name to
'kg kpi query'. --type keeps the KPIs for one entity type, written bare
(Service) or qualified with its domain (metrics.Service).`,
		Example: `  gcx kg kpi list
  gcx kg kpi list --type Service
  gcx kg kpi list --type Service --json name,unit,description`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}
			if opts.IO.JSONDiscovery {
				return opts.IO.Encode(cmd.OutOrStdout(), []knowledgegraph.KPIDefinition{{}})
			}
			target, err := newKPITarget(cmd.Context(), loader, opts.Datasource)
			if err != nil {
				return err
			}
			client := target.client
			catalog, err := client.Catalog(cmd.Context(), opts.Type)
			if err != nil {
				return err
			}
			if !catalog.Enabled {
				return errKPIsDisabled(client.UID(), catalog)
			}
			if len(catalog.KPIs) == 0 && opts.Type != "" {
				cmdio.EmitHint(cmd.ErrOrStderr(), fmt.Sprintf("no KPIs for %s; list them all to see the types KPIs apply to", opts.Type), "gcx kg kpi list")
			}
			return opts.IO.Encode(cmd.OutOrStdout(), catalog.KPIs)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// KPIListTable renders the KPI catalog.
func KPIListTable() cmdio.Table[knowledgegraph.KPIDefinition] {
	return cmdio.Table[knowledgegraph.KPIDefinition]{Columns: []cmdio.Column[knowledgegraph.KPIDefinition]{
		{Header: "NAME", Content: func(k knowledgegraph.KPIDefinition) string { return k.Name }},
		{Header: "UNIT", Content: func(k knowledgegraph.KPIDefinition) string { return k.Unit }},
		{Header: "FOR", Content: func(k knowledgegraph.KPIDefinition) string { return strings.Join(k.For, ", ") }},
		{Header: "DESCRIPTION", Content: func(k knowledgegraph.KPIDefinition) string { return k.Description }},
	}}
}

// ---------------------------------------------------------------------------
// kpi query
// ---------------------------------------------------------------------------

type kpiQueryOpts struct {
	IO         cmdio.Options
	Cypher     string
	Datasource string
	Points     bool
	Share      dsquery.ExploreLinkOpts
	window     queryWindowFlags
	query      knowledgegraph.KPIQuery
}

func (o *kpiQueryOpts) setup(flags *pflag.FlagSet) {
	flags.StringVar(&o.Cypher, "cypher", "", "Read-only Cypher query that returns the entities, such as \"MATCH (n:Service {namespace: 'shop'}) RETURN n LIMIT 100\"")
	flags.StringVarP(&o.Datasource, "datasource", "d", "", "Knowledge Graph datasource UID")
	flags.BoolVar(&o.Points, "points", false, "Include every sample of each series (with -o json or -o yaml)")
	o.window.setup(flags)
	o.Share.Setup(flags, "KPI query")
	o.IO.RegisterCustomCodec("table", &KPIQueryTableCodec{})
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
}

// Validate checks the query flags. The output flags are checked first, in
// RunE, so field discovery works without a query.
func (o *kpiQueryOpts) Validate(kpi string) error {
	if strings.TrimSpace(kpi) == "" {
		return errors.New("KPI name must not be blank; run 'gcx kg kpi list' for the names")
	}
	if strings.TrimSpace(o.Cypher) == "" {
		return errors.New("--cypher is required: a read-only Cypher query that returns the entities, such as \"MATCH (n:Service {name: '<name>'}) RETURN n LIMIT 10\"")
	}
	// The table shows one row per series, so it has no place for samples.
	if o.Points && o.IO.OutputFormat == "table" {
		return errors.New("--points needs structured output: add -o json or -o yaml; the table shows only the average, maximum and last value of each series")
	}
	start, end, err := o.window.resolve()
	if err != nil {
		return err
	}
	o.query = knowledgegraph.KPIQuery{KPI: kpi, Cypher: o.Cypher, Start: start, End: end, Points: o.Points}
	return nil
}

func newKPIQueryCommand(loader KPILoader) *cobra.Command {
	opts := &kpiQueryOpts{}
	cmd := &cobra.Command{
		Use:   "query <kpi>",
		Short: "Compute a KPI for the entities a Cypher query returns.",
		Long: `Compute a KPI for the entities a Cypher query returns, as the Knowledge
Graph datasource computes it for KPI panels and Explore.

The Cypher query must return entity nodes, such as RETURN n, not projected
properties. Each series gets its entity, scope, and the average, maximum and
last value of its samples in the window, taken about 300 times across it, so
a spike shorter than that step can be missed. Prefer avg and max: the last
sample can be a partial bucket that reads low. --points adds every sample; it
needs -o json or -o yaml. --share-link prints a Grafana Explore URL that
charts the same KPI, and --open opens it. Explore keeps the KPI only when the
Cypher names an entity type the KPI applies to in a node pattern, such as
(n:Service); otherwise it shows the Cypher's graph.

Entities without data in the window are left out. The datasource can add
notices, for example that the KPI isn't available for a type, but it doesn't
list every entity left out. With table output the notices go to stderr. queries holds the PromQL the datasource ran.

The KPI name comes from 'gcx kg kpi list', bare (RequestRate) or qualified
with its domain (metrics.RequestRate). The window defaults to the last hour.`,
		Example: `  gcx kg kpi query RequestRate --cypher "MATCH (n:Service {name: '<name>'}) RETURN n LIMIT 10"
  gcx kg kpi query ErrorRatio --cypher "MATCH (n:Service {namespace: '<namespace>'}) RETURN n LIMIT 100" --since 6h
  gcx kg kpi query LatencyP95 --cypher "MATCH (n:Service {name: '<name>'}) RETURN n LIMIT 10" --points -o json
  gcx kg kpi query RequestRate --cypher "MATCH (n:Service {name: '<name>'}) RETURN n LIMIT 10" --share-link`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			if opts.IO.JSONDiscovery {
				// The fields are the same for every KPI, so field discovery
				// lists them without running the query.
				return opts.IO.Encode(cmd.OutOrStdout(), &knowledgegraph.KPIResult{})
			}
			if err := opts.Validate(args[0]); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}
			target, err := newKPITarget(cmd.Context(), loader, opts.Datasource)
			if err != nil {
				return err
			}
			result, err := target.client.QueryKPI(cmd.Context(), opts.query)
			if err != nil {
				return explainKPIQueryError(cmd.Context(), target.client, err)
			}
			if opts.IO.OutputFormat == "table" {
				// The table holds the series; notices go to stderr, as
				// diagnostics. Structured output keeps them in the document.
				for _, n := range result.Notices {
					cmdio.EmitHint(cmd.ErrOrStderr(), n, "")
				}
			}
			from, to := opts.window.exploreRange(opts.query.Start, opts.query.End)
			unavailableMsg, failedOpenMsg := dsquery.ExploreMessages("KPI query")
			return dsquery.EncodeAndHandleExplore(cmd, func() error {
				return opts.IO.Encode(cmd.OutOrStdout(), result)
			}, opts.Share, dsquery.ExploreLink{
				URL: KPIExploreURL(target.host, dsquery.ExploreQuery{
					DatasourceUID: target.client.UID(),
					From:          from,
					To:            to,
					OrgID:         target.orgID,
				}, opts.query),
				UnavailableMsg: unavailableMsg,
				FailedOpenMsg:  failedOpenMsg,
			})
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// explainKPIQueryError explains a failed query. When KPIs are off it gives
// the catalog's reason, which the query error doesn't say: the datasource
// reports some of those reasons as 4xx and some as 5xx, so any HTTP error is
// checked. An unknown KPI name gets a pointer to the list. Transport errors
// are returned as they are.
func explainKPIQueryError(ctx context.Context, client *knowledgegraph.Client, err error) error {
	var apiErr *queryerror.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode < http.StatusBadRequest {
		return err
	}
	if catalog, catErr := client.Catalog(ctx, ""); catErr == nil && !catalog.Enabled {
		return errKPIsDisabled(client.UID(), catalog)
	}
	if apiErr.StatusCode < http.StatusInternalServerError && strings.HasPrefix(apiErr.Message, "unknown KPI: ") {
		return &gcxerrors.DetailedError{
			Summary:     apiErr.Message,
			Parent:      err,
			Suggestions: []string{"Run 'gcx kg kpi list' for the KPI names, or 'gcx kg kpi list --type <Type>' for one entity type's"},
		}
	}
	return err
}

// KPIQueryTableCodec renders one row per series. The command writes the
// notices to stderr.
type KPIQueryTableCodec struct{}

func (c *KPIQueryTableCodec) Format() format.Format { return "table" }

func (c *KPIQueryTableCodec) Encode(w io.Writer, v any) error {
	r, ok := v.(*knowledgegraph.KPIResult)
	if !ok || r == nil {
		return errors.New("invalid data type for table codec: expected *knowledgegraph.KPIResult")
	}
	if len(r.Series) > 0 {
		// A SERIES column tells apart a KPI's several series per entity.
		labelled := slices.ContainsFunc(r.Series, func(s knowledgegraph.KPISeries) bool { return len(s.Labels) > 0 })
		headers := []string{"ENTITY", "TYPE", "SCOPE"}
		if labelled {
			headers = append(headers, "SERIES")
		}
		t := style.NewTable(append(headers, "AVG", "MAX", "LAST", "UNIT", "LAST AT")...)
		for _, s := range r.Series {
			last, at := "-", "-"
			if s.Last != nil && s.Last.Value != nil {
				last = formatKPIValue(s.Last.Value)
				at = s.Last.Time.Format(time.RFC3339)
			}
			row := []string{s.Entity, s.Type, qualityScopeStr(s.Env, s.Namespace, s.Site)}
			if labelled {
				row = append(row, s.LabelString())
			}
			t.Row(append(row, formatKPIValue(s.Avg), formatKPIValue(s.Max), last, s.Unit, at)...)
		}
		if err := t.Render(w); err != nil {
			return err
		}
	}
	return nil
}

// formatKPIValue renders a value with 6 significant digits, or - for none.
func formatKPIValue(v *float64) string {
	if v == nil {
		return "-"
	}
	return strconv.FormatFloat(*v, 'g', 6, 64)
}

func (c *KPIQueryTableCodec) Decode(_ io.Reader, _ any) error {
	return errors.New("table format does not support decoding")
}
