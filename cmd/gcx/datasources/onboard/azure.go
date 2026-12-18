package onboard

import (
	"context"
	"errors"
	"net/http"
	"time"

	cmdconfig "github.com/grafana/gcx/cmd/gcx/config"
	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/datasources/onboard/azure"
	"github.com/grafana/gcx/internal/datasources/onboard/flow"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type azureOpts struct {
	IO                cmdio.Options
	DryRun            bool
	Force             bool
	SubscriptionScope bool
}

func (o *azureOpts) setup(flags *pflag.FlagSet) {
	flags.BoolVar(&o.DryRun, "dry-run", false, "Print the plan and check your rights, then stop without changing anything")
	flags.BoolVar(&o.Force, "force", false, "Apply the plan without asking for confirmation")
	flags.BoolVar(&o.SubscriptionScope, "subscription-scope", false, "Grant the role on each whole subscription instead of on its resource groups (wider access)")
	o.IO.DefaultFormat("json")
	o.IO.BindFlags(flags)
}

// Validate checks the flags before anything runs.
func (o *azureOpts) Validate() error {
	return o.IO.Validate()
}

func azureCmd() *cobra.Command {
	configOpts := &cmdconfig.Options{}
	opts := &azureOpts{}

	cmd := &cobra.Command{
		Use:   "azure",
		Short: "[experimental] Create Azure Monitor datasources for the subscriptions you can see",
		Long: experimentalPreamble + `

Discover the Azure subscriptions and resource groups your az sign-in can see,
print a plan, and, once you confirm, create one app registration and one Azure
Monitor datasource per subscription.

The role is Monitoring Reader, assigned on each resource group by default.
--subscription-scope assigns it on the whole subscription instead; the plan
warns about the wider access. Nothing changes until the plan is confirmed.
Without a terminal, or in agent mode, gcx prints the plan and stops unless --force
is given. A failed account is rolled back. The client secret expires after 180
days and is reported by date. The plan and progress go to stderr; stdout holds
one result document.`,
		Example: `
	# Review the plan and check your rights, changing nothing
	gcx datasources onboard azure --dry-run

	# Apply the plan without a prompt
	gcx datasources onboard azure --force`,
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
			summary, err := azure.Run(cmd.Context(), azure.Options{DryRun: opts.DryRun, SubscriptionScope: opts.SubscriptionScope}, azure.Deps{
				Runner:  flow.ExecRunner{},
				HTTP:    &http.Client{Timeout: 60 * time.Second},
				Grafana: &lazyGrafana{load: func(ctx context.Context) (flow.Grafana, error) { return newGrafana(ctx, configOpts, azure.IdentityKey) }},
				Out:     cmd.ErrOrStderr(),
				Confirm: func(azure.Plan) (bool, error) { return confirmApply(cmd, opts.Force) },
			})
			var pre *azure.PreflightError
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
			return resultStatus(summary.Result.Failed(), len(summary.Result.Accounts))
		},
	}

	configOpts.BindFlags(cmd.Flags())
	opts.setup(cmd.Flags())
	return cmd
}
