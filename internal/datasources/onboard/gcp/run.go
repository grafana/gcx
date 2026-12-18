package gcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// PreflightError is returned when a rights check failed. Nothing was changed.
type PreflightError struct {
	Report Report
}

func (e *PreflightError) Error() string {
	var parts []string
	for _, c := range e.Report.Checks {
		if c.Status == StatusFail {
			msg := c.ID + ": " + c.Detail
			if c.Fix != "" {
				msg += " (" + c.Fix + ")"
			}
			parts = append(parts, msg)
		}
	}
	return "preflight checks failed, nothing was changed: " + strings.Join(parts, "; ")
}

// Summary is the machine-readable outcome of a run. It holds no credentials.
type Summary struct {
	Outcome   Outcome  `json:"outcome"`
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

// Deps are the services Run needs. Confirm is the gate between the printed plan
// and the first change; it returns false to stop without changing anything.
type Deps struct {
	Runner  Runner
	HTTP    *http.Client
	Grafana Grafana
	// Tokens turns a new key into an access token for verification. It defaults
	// to JWTTokenSource.
	Tokens  KeyTokenSource
	Out     io.Writer
	Confirm func(plan Plan) (bool, error)
	// URLs overrides the Google Cloud endpoints in tests.
	URLs *URLs
	// NoWait removes the waits between polls and retries, for tests.
	NoWait bool
}

// Outcome says how a run ended.
type Outcome string

// How a run can end.
const (
	OutcomeApplied  Outcome = "applied"
	OutcomeDryRun   Outcome = "dry-run"
	OutcomeDeclined Outcome = "declined"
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

	account := strings.TrimSpace(firstLine(mustRun(ctx, d.Runner, "gcloud", "auth", "list", "--filter=status:ACTIVE", "--format=value(account)")))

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
		fmt.Fprintln(d.Out, "\nPreflight checks:")
		for _, c := range report.Checks {
			if c.Status == StatusFail || c.Status == StatusWarn {
				fmt.Fprintf(d.Out, "  %s %s: %s\n", c.Status, c.ID, c.Detail)
				if c.Fix != "" {
					fmt.Fprintf(d.Out, "    %s\n", c.Fix)
				}
			}
		}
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
	ok, err := d.Confirm(plan)
	if err != nil {
		return Summary{}, err
	}
	if !ok {
		fmt.Fprintln(d.Out, "\nNothing was changed. Review the plan, then run again with --yes to apply it.")
		return sum(OutcomeDeclined, plan, skipped, report, Result{}), nil
	}

	existing, err := d.Grafana.List(ctx)
	if err != nil {
		return Summary{}, fmt.Errorf("listing Grafana datasources: %w", err)
	}
	tokens := d.Tokens
	if tokens == nil {
		tokens = JWTTokenSource{HTTP: d.HTTP}
	}
	res := Apply(ctx, api, tokens, d.Grafana, plan, existing)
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
