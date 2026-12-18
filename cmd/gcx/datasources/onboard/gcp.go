package onboard

import (
	"context"
	"errors"
	"net/http"
	"time"

	cmdconfig "github.com/grafana/gcx/cmd/gcx/config"
	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/datasources/onboard/flow"
	"github.com/grafana/gcx/internal/datasources/onboard/gcp"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type gcpOpts struct {
	IO     cmdio.Options
	DryRun bool
	Force  bool
}

func (o *gcpOpts) setup(flags *pflag.FlagSet) {
	flags.BoolVar(&o.DryRun, "dry-run", false, "Print the plan and check your rights, then stop without changing anything")
	flags.BoolVar(&o.Force, "force", false, "Apply the plan without asking for confirmation")
	o.IO.DefaultFormat("json")
	o.IO.BindFlags(flags)
}

// Validate checks the flags before anything runs.
func (o *gcpOpts) Validate() error {
	return o.IO.Validate()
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
prints the plan and stops unless --force is given. The plan and progress go to
stderr; stdout holds one result document.`,
		Example: `
	# Review the plan and check your rights, changing nothing
	gcx datasources onboard gcp --dry-run

	# Apply the plan without a prompt
	gcx datasources onboard gcp --force`,
		Args: cobra.NoArgs,
		Annotations: map[string]string{
			agent.AnnotationStability: agent.StabilityExperimental,
			agent.AnnotationTokenCost: "medium",
			agent.AnnotationLLMHint:   "--dry-run to review the plan first, then --force to apply it",
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}
			confirm := func(gcp.Plan) (bool, error) { return confirmApply(cmd, opts.Force) }

			summary, err := gcp.Run(cmd.Context(), gcp.Options{DryRun: opts.DryRun}, gcp.Deps{
				Runner:  gcp.ExecRunner{},
				HTTP:    &http.Client{Timeout: 60 * time.Second},
				Grafana: &lazyGrafana{load: func(ctx context.Context) (flow.Grafana, error) { return newGrafana(ctx, configOpts, "clientEmail") }},
				Out:     cmd.ErrOrStderr(),
				Confirm: confirm,
			})
			var pre *gcp.PreflightError
			switch {
			case errors.As(err, &pre):
				return preflightFailure(pre.Report)
			case err != nil:
				return err
			case summary.Outcome == flow.OutcomeDeclined:
				return cancelledError("the plan was not confirmed")
			}
			if err := opts.IO.Encode(cmd.OutOrStdout(), summary); err != nil {
				return err
			}
			return resultStatus(summary.Result.Failed(), len(summary.Result.Projects))
		},
	}

	configOpts.BindFlags(cmd.Flags())
	opts.setup(cmd.Flags())
	return cmd
}
