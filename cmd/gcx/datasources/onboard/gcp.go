package onboard

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	cmdconfig "github.com/grafana/gcx/cmd/gcx/config"
	"github.com/grafana/gcx/internal/agent"
	dsclient "github.com/grafana/gcx/internal/datasources"
	"github.com/grafana/gcx/internal/datasources/onboard/gcp"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/term"
)

type gcpOpts struct {
	IO     cmdio.Options
	DryRun bool
	Yes    bool
}

func (o *gcpOpts) setup(flags *pflag.FlagSet) {
	flags.BoolVar(&o.DryRun, "dry-run", false, "Print the plan and check your rights, then stop without changing anything")
	flags.BoolVar(&o.Yes, "yes", false, "Apply the plan without asking for confirmation")
	o.IO.DefaultFormat("json")
	o.IO.BindFlags(flags)
}

func gcpCmd() *cobra.Command {
	configOpts := &cmdconfig.Options{}
	opts := &gcpOpts{}

	cmd := &cobra.Command{
		Use:   "gcp",
		Short: "[experimental] Create Google Cloud datasources for every project you can see",
		Long: experimentalPreamble + `

Discover every Google Cloud project your gcloud sign-in can see, print a plan,
and, once you confirm, create one service account and one Cloud Monitoring and
BigQuery datasource per project.

The plan states which project is billed for Cloud Monitoring API calls. Nothing
changes until the plan is confirmed. Without a terminal, or in agent mode, gcx
prints the plan and stops unless --yes is given. The plan and progress go to
stderr; stdout holds one result document.`,
		Example: `
	# Review the plan and check your rights, changing nothing
	gcx datasources onboard gcp --dry-run

	# Apply the plan without a prompt
	gcx datasources onboard gcp --yes`,
		Args: cobra.NoArgs,
		Annotations: map[string]string{
			agent.AnnotationStability: agent.StabilityExperimental,
			agent.AnnotationTokenCost: "medium",
			agent.AnnotationLLMHint:   "--dry-run to review the plan first, then --yes to apply it",
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			interactive := func() bool { return !agent.IsAgentMode() && term.IsTerminal(int(os.Stdin.Fd())) }
			confirm := newConfirm(opts.Yes, interactive, cmd.InOrStdin(), cmd.ErrOrStderr())

			summary, err := gcp.Run(cmd.Context(), gcp.Options{DryRun: opts.DryRun}, gcp.Deps{
				Runner:  gcp.ExecRunner{},
				HTTP:    &http.Client{Timeout: 60 * time.Second},
				Grafana: &lazyGrafana{load: func(ctx context.Context) (gcp.Grafana, error) { return newGrafana(ctx, configOpts) }},
				Out:     cmd.ErrOrStderr(),
				Confirm: confirm,
			})
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), summary)
		},
	}

	configOpts.BindFlags(cmd.Flags())
	opts.setup(cmd.Flags())
	return cmd
}

// newConfirm returns the gate between the printed plan and the first change.
// The plan is applied only when yes is set or an interactive person answers
// "y". Without a terminal, or in agent mode, it never prompts and never
// applies, so an agent cannot apply a plan without explicit confirmation.
func newConfirm(yes bool, interactive func() bool, in io.Reader, out io.Writer) func(gcp.Plan) (bool, error) {
	return func(gcp.Plan) (bool, error) {
		if yes {
			return true, nil
		}
		if !interactive() {
			return false, nil
		}
		fmt.Fprint(out, "\nApply this plan? (y/n): ")
		line, err := bufio.NewReader(in).ReadString('\n')
		if err != nil && line == "" {
			return false, nil
		}
		return strings.EqualFold(strings.TrimSpace(line), "y"), nil
	}
}

// lazyGrafana connects to Grafana on first use, so a dry run or an unconfirmed
// plan does not need Grafana configured.
type lazyGrafana struct {
	load func(context.Context) (gcp.Grafana, error)
	once sync.Once
	g    gcp.Grafana
	err  error
}

func (l *lazyGrafana) get(ctx context.Context) (gcp.Grafana, error) {
	l.once.Do(func() { l.g, l.err = l.load(ctx) })
	return l.g, l.err
}

func (l *lazyGrafana) List(ctx context.Context) ([]gcp.ExistingDatasource, error) {
	g, err := l.get(ctx)
	if err != nil {
		return nil, err
	}
	return g.List(ctx)
}

func (l *lazyGrafana) Create(ctx context.Context, spec gcp.DatasourceSpec) (string, error) {
	g, err := l.get(ctx)
	if err != nil {
		return "", err
	}
	return g.Create(ctx, spec)
}

func (l *lazyGrafana) Health(ctx context.Context, uid string) (string, string, error) {
	g, err := l.get(ctx)
	if err != nil {
		return "", "", err
	}
	return g.Health(ctx, uid)
}

// grafanaAdapter adapts gcx's datasource transport to gcp.Grafana.
type grafanaAdapter struct {
	t dsclient.Transport
}

func newGrafana(ctx context.Context, configOpts *cmdconfig.Options) (gcp.Grafana, error) {
	restCfg, err := configOpts.LoadGrafanaConfig(ctx)
	if err != nil {
		return nil, err
	}
	t, err := dsclient.NewTransport(restCfg)
	if err != nil {
		return nil, err
	}
	return grafanaAdapter{t: t}, nil
}

func (g grafanaAdapter) List(ctx context.Context) ([]gcp.ExistingDatasource, error) {
	list, err := g.t.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]gcp.ExistingDatasource, 0, len(list))
	for _, ds := range list {
		email, _ := ds.JSONData["clientEmail"].(string)
		out = append(out, gcp.ExistingDatasource{UID: ds.UID, Name: ds.Name, Type: ds.Type, ClientEmail: email})
	}
	return out, nil
}

func (g grafanaAdapter) Create(ctx context.Context, spec gcp.DatasourceSpec) (string, error) {
	created, err := g.t.Create(ctx, &dsclient.Datasource{
		Name:           spec.Name,
		Type:           spec.Type,
		Access:         "proxy",
		JSONData:       spec.JSONData,
		SecureJSONData: spec.Secure,
	})
	if err != nil {
		return "", err
	}
	return created.UID, nil
}

func (g grafanaAdapter) Health(ctx context.Context, uid string) (string, string, error) {
	r, err := g.t.Health(ctx, uid)
	if err != nil {
		return "", "", err
	}
	return r.Status, r.Message, nil
}
