package gcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/grafana/gcx/internal/datasources/onboard/flow"
)

// PreflightError is returned when a rights check failed. Nothing was changed.
type PreflightError struct {
	Report Report
}

func (e *PreflightError) Error() string {
	return "preflight checks failed, nothing was changed: " + e.Report.FailureSummary()
}

// Summary is the machine-readable outcome of a run. It holds no credentials.
type Summary struct {
	Outcome Outcome `json:"outcome"`
	// Reason says why a plan was not applied, when the outcome is declined.
	Reason    string   `json:"reason,omitempty"`
	Plan      Plan     `json:"plan"`
	Skipped   []string `json:"skippedProjects,omitempty"`
	Preflight Report   `json:"preflight"`
	Result    Result   `json:"result"`
}

// Options are the user's choices.
type Options struct {
	// DryRun stops after the plan and preflight checks.
	DryRun bool
}

// Deps are the services Run needs.
type Deps struct {
	Runner  Runner
	HTTP    *http.Client
	Grafana Grafana
	// Tokens turns a new key into an access token for verification. It defaults
	// to JWTTokenSource.
	Tokens KeyTokenSource
	Out    io.Writer
	// Approve is the gate between the printed plan and the first change. It is
	// given the number of accounts the plan creates.
	Approve func(accounts int) (flow.Approval, error)
	// URLs overrides the Google Cloud endpoints in tests.
	URLs *URLs
	// NoWait removes the waits between polls and retries, for tests.
	NoWait bool
}

// Outcome says how a run ended.
type Outcome = flow.Outcome

// How a run can end.
const (
	OutcomeApplied  = flow.OutcomeApplied
	OutcomeDryRun   = flow.OutcomeDryRun
	OutcomeDeclined = flow.OutcomeDeclined
)

// Run is the milestone-1 happy path: discover every visible project, plan one
// account and datasources per project, print the plan, check rights, ask for
// confirmation, then apply.
func Run(ctx context.Context, opts Options, d Deps) (Summary, error) {
	tokenOut, err := d.Runner.Run(ctx, "gcloud", "auth", "print-access-token")
	token := strings.TrimSpace(string(tokenOut))
	if err != nil || token == "" {
		return Summary{}, errors.New("could not get an access token: run gcloud auth login")
	}
	api := NewAPI(d.HTTP, token)
	if d.URLs != nil {
		api.URLs = *d.URLs
	}
	if d.NoWait {
		api.PollInterval = 0
	}

	account := strings.TrimSpace(flow.FirstLine(mustRun(ctx, d.Runner, "gcloud", "auth", "list", "--filter=status:ACTIVE", "--format=value(account)")))

	projects, err := api.ListProjects(ctx)
	if err != nil {
		return Summary{}, fmt.Errorf("listing projects: %w", err)
	}
	plan, skipped := BuildPlan(account, projects)
	if len(plan.Accounts) == 0 {
		return Summary{}, errors.New("no usable projects are visible to this account")
	}
	// The plan is printed into commands and sent to Google Cloud, so check it
	// even though BuildPlan only produces valid plans.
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
		return sum(OutcomeDryRun, plan, skipped, report, Result{}), nil
	}
	approval, err := d.Approve(len(plan.Accounts))
	if err != nil {
		return Summary{}, err
	}
	if !approval.Granted() {
		fmt.Fprintf(d.Out, "\nNothing was changed. %s.\n", capitalizeFirst(approval.Reason()))
		s := sum(OutcomeDeclined, plan, skipped, report, Result{})
		s.Reason = approval.Reason()
		return s, nil
	}

	existing, err := d.Grafana.List(ctx)
	if err != nil {
		return Summary{}, fmt.Errorf("listing Grafana datasources: %w", err)
	}
	tokens := d.Tokens
	if tokens == nil {
		tokens = JWTTokenSource{HTTP: d.HTTP}
	}
	res := Apply(ctx, approval, api, tokens, d.Grafana, plan, existing)
	fmt.Fprint(d.Out, FormatResult(res))
	return sum(OutcomeApplied, plan, skipped, report, res), nil
}

func sum(o Outcome, p Plan, skipped []string, r Report, res Result) Summary {
	return Summary{Outcome: o, Plan: p, Skipped: skipped, Preflight: r, Result: res}
}

func mustRun(ctx context.Context, r Runner, name string, args ...string) []byte {
	out, _ := r.Run(ctx, name, args...)
	return out
}

// FormatResult renders the outcome and the next steps.
func FormatResult(r Result) string {
	var b strings.Builder
	b.WriteString("\n")
	var next []string
	for _, p := range r.Projects {
		switch p.Status {
		case ProjectExists:
			fmt.Fprintf(&b, "%s: already onboarded, left unchanged\n", p.Project)
		case ProjectCreated:
			parts := make([]string, 0, len(p.Datasources))
			for _, d := range p.Datasources {
				parts = append(parts, describe(d))
			}
			fmt.Fprintf(&b, "%s: created %s\n", p.Project, strings.Join(parts, ", "))
		case ProjectFailed:
			fmt.Fprintf(&b, "%s: failed at %q: %s\n", p.Project, p.Step, p.Err)
		}
		if p.NextStep != "" {
			next = append(next, p.Project+": "+p.NextStep)
		}
	}
	if len(next) == 0 {
		b.WriteString("\nNext steps: none\n")
	} else {
		b.WriteString("\nNext steps:\n")
		for _, n := range next {
			fmt.Fprintf(&b, "  %s\n", n)
		}
	}
	return b.String()
}

func capitalizeFirst(s string) string {
	if s == "" {
		return "Review the plan, then run again with --force to apply it"
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
