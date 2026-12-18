package onboard

import (
	"context"
	"net/http"
	"os"
	"time"

	cmdconfig "github.com/grafana/gcx/cmd/gcx/config"
	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/datasources/onboard/flow"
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
			gate := flow.NewConfirm(opts.Yes, interactive, cmd.InOrStdin(), cmd.ErrOrStderr())
			confirm := func(gcp.Plan) (bool, error) { return gate() }

			summary, err := gcp.Run(cmd.Context(), gcp.Options{DryRun: opts.DryRun}, gcp.Deps{
				Runner:  gcp.ExecRunner{},
				HTTP:    &http.Client{Timeout: 60 * time.Second},
				Grafana: &lazyGrafana{load: func(ctx context.Context) (flow.Grafana, error) { return newGrafana(ctx, configOpts, "clientEmail") }},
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
