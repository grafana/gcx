package azure

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/grafana/gcx/internal/datasources/onboard/flow"
)

// PreflightError is returned when a check failed. Nothing was changed.
type PreflightError struct {
	Report flow.Report
}

func (e *PreflightError) Error() string {
	return "preflight checks failed, nothing was changed: " + e.Report.FailureSummary()
}

// Summary is the machine-readable outcome of a run. It holds no credentials.
type Summary struct {
	Outcome flow.Outcome `json:"outcome"`
	// Reason says why a plan was not applied, when the outcome is declined.
	Reason    string      `json:"reason,omitempty"`
	Plan      Plan        `json:"plan"`
	Skipped   []Skipped   `json:"skipped,omitempty"`
	Preflight flow.Report `json:"preflight"`
	Result    Result      `json:"result"`
}

// Options are the person's choices.
type Options struct {
	// DryRun stops after the plan and preflight checks.
	DryRun bool
	// SubscriptionScope grants roles on whole subscriptions instead of resource
	// groups. It is the explicit opt-in to a wider grant.
	SubscriptionScope bool
}

// Deps are the services Run needs.
type Deps struct {
	Runner  flow.Runner
	HTTP    *http.Client
	Grafana flow.Grafana
	Out     io.Writer
	// Approve is the gate between the printed plan and the first change. It is
	// given the number of accounts the plan creates.
	Approve func(accounts int) (flow.Approval, error)
	// Tokens verifies a new app registration. It defaults to the real login
	// endpoint.
	Tokens ClientTokenSource
	// URLs overrides the Azure endpoints in tests.
	URLs *URLs
	// NoWait removes the waits between retries, for tests.
	NoWait bool
}

const (
	armResource   = "https://management.azure.com"
	graphResource = "https://graph.microsoft.com"
)

// Run discovers the subscriptions and resource groups the person can see, plans
// one app registration and datasource per subscription, prints the plan, checks
// rights, asks for confirmation and applies it.
func Run(ctx context.Context, opts Options, d Deps) (Summary, error) {
	armToken, err := cliToken(ctx, d.Runner, armResource)
	if err != nil {
		return Summary{}, err
	}
	graphToken, err := cliToken(ctx, d.Runner, graphResource)
	if err != nil {
		return Summary{}, err
	}
	api := NewAPI(d.HTTP, armToken, graphToken)
	if d.URLs != nil {
		api.URLs = *d.URLs
	}
	if d.NoWait {
		api.PollInterval = 0
	}

	tenant, user, err := activeAccount(ctx, d.Runner)
	if err != nil {
		return Summary{}, errors.New("could not read the active Azure account: run az login")
	}
	subs, err := discover(ctx, api, tenant, opts)
	if err != nil {
		return Summary{}, err
	}
	plan, skipped := BuildPlan(user, tenant, subs, BuildOptions{SubscriptionScope: opts.SubscriptionScope})
	if len(plan.Accounts) == 0 {
		return Summary{}, errors.New("no usable subscriptions are visible to this account")
	}
	if err := plan.Validate(); err != nil {
		return Summary{}, fmt.Errorf("the generated plan is invalid: %w", err)
	}
	fmt.Fprint(d.Out, FormatPlan(plan, skipped))

	report, err := Preflight(ctx, d.Runner, api, plan)
	if err != nil {
		return Summary{}, err
	}
	if !report.Ready() {
		report.WriteProblems(d.Out)
		if cmds, cerr := plan.AdminCommands(); cerr == nil {
			fmt.Fprintln(d.Out, "\nAn administrator can apply the plan with:")
			for _, c := range cmds {
				fmt.Fprintf(d.Out, "  %s\n", c)
			}
		}
		return Summary{}, &PreflightError{Report: report}
	}

	if opts.DryRun {
		fmt.Fprintln(d.Out, "\nDry run: nothing was changed.")
		return Summary{Outcome: flow.OutcomeDryRun, Plan: plan, Skipped: skipped, Preflight: report}, nil
	}
	approval, err := d.Approve(len(plan.Accounts))
	if err != nil {
		return Summary{}, err
	}
	if !approval.Granted() {
		fmt.Fprintf(d.Out, "\nNothing was changed. %s.\n", capitalizeFirst(approval.Reason()))
		return Summary{Outcome: flow.OutcomeDeclined, Reason: approval.Reason(), Plan: plan, Skipped: skipped, Preflight: report}, nil
	}

	existing, err := d.Grafana.List(ctx)
	if err != nil {
		return Summary{}, fmt.Errorf("listing Grafana datasources: %w", err)
	}
	tokens := d.Tokens
	if tokens == nil {
		tokens = ClientCredentialsSource{HTTP: d.HTTP, LoginURL: api.URLs.Login}
	}
	res := Apply(ctx, approval, Env{API: api, Tokens: tokens, Grafana: d.Grafana}, plan, existing)
	fmt.Fprint(d.Out, FormatResult(res))
	return Summary{Outcome: flow.OutcomeApplied, Plan: plan, Skipped: skipped, Preflight: report, Result: res}, nil
}

// cliToken asks the Azure CLI for an access token for a resource.
func cliToken(ctx context.Context, run flow.Runner, resource string) (string, error) {
	out, err := run.Run(ctx, "az", "account", "get-access-token", "--resource", resource, "--query", "accessToken", "-o", "tsv")
	token := strings.TrimSpace(string(out))
	if err != nil {
		return "", fmt.Errorf("could not get an access token (%w): run az login", err)
	}
	if token == "" {
		return "", errors.New("could not get an access token: run az login")
	}
	return token, nil
}

// discover lists the enabled subscriptions in the active tenant and, unless the
// person opted into subscription scope, their resource groups.
func discover(ctx context.Context, api *API, tenant string, opts Options) ([]Subscription, error) {
	infos, err := api.ListSubscriptions(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing subscriptions: %w", err)
	}
	var subs []Subscription
	for _, info := range infos {
		if info.TenantID != tenant {
			continue
		}
		s := Subscription{ID: info.ID, Name: info.Name}
		if !opts.SubscriptionScope && guidPattern.MatchString(info.ID) {
			if s.ResourceGroups, err = api.ListResourceGroups(ctx, info.ID); err != nil {
				return nil, fmt.Errorf("listing resource groups in %s: %w", info.ID, err)
			}
		}
		subs = append(subs, s)
	}
	return subs, nil
}

func capitalizeFirst(s string) string {
	if s == "" {
		return "Review the plan, then run again with --force to apply it"
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
