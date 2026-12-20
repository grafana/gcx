package gcp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/grafana/gcx/internal/datasources/onboard/flow"
)

// revokeTimeout bounds the cleanup that revokes an unused key.
const revokeTimeout = 30 * time.Second

// Status of one project after apply.
const (
	ProjectCreated = "created"
	ProjectExists  = "exists"
	ProjectFailed  = "failed"
)

// DatasourceResult is one datasource created in a project.
type DatasourceResult struct {
	Name   string `json:"name"`
	UID    string `json:"uid"`
	Health string `json:"health"`
}

// ProjectResult is the outcome for one project.
type ProjectResult struct {
	Project     string             `json:"project"`
	Status      string             `json:"status"`
	Datasources []DatasourceResult `json:"datasources,omitempty"`
	// Step names the step that failed, and Err why. Err never holds credentials.
	Step     string `json:"step,omitempty"`
	Err      string `json:"error,omitempty"`
	NextStep string `json:"nextStep,omitempty"`
}

// Result is the outcome of applying a plan.
type Result struct {
	Projects []ProjectResult `json:"projects"`
}

// Failed counts the projects that did not finish.
func (r Result) Failed() int {
	n := 0
	for _, p := range r.Projects {
		if p.Status == ProjectFailed {
			n++
		}
	}
	return n
}

// errNotApproved is the error for an apply that was not approved.
var errNotApproved = errors.New("the plan was not approved")

func requiredAPIs() []string {
	return []string{"monitoring.googleapis.com", "bigquery.googleapis.com"}
}

// Apply carries out the plan one project at a time. A failure in one project is
// recorded and does not stop the others. Re-running is safe: a project whose
// datasources already exist is left alone, so no new key is created for it.
// If ctx is cancelled, the projects not yet started are reported as failed.
func Apply(ctx context.Context, approval flow.Approval, api *API, tokens KeyTokenSource, gf Grafana, p Plan, existing []ExistingDatasource) Result {
	var res Result
	for _, a := range p.Accounts {
		// After an interrupt, do not start more projects: each would only fail
		// on its first call. Report them so a re-run picks them up.
		if err := ctx.Err(); err != nil {
			res.Projects = append(res.Projects, ProjectResult{
				Project:  a.Project,
				Status:   ProjectFailed,
				Step:     "not started",
				Err:      err.Error(),
				NextStep: "Run the command again to onboard " + a.Project,
			})
			continue
		}
		res.Projects = append(res.Projects, applyProject(ctx, approval, api, tokens, gf, p, a, existing))
	}
	return res
}

func applyProject(ctx context.Context, approval flow.Approval, api *API, tokens KeyTokenSource, gf Grafana, p Plan, a Account, existing []ExistingDatasource) ProjectResult {
	out := ProjectResult{Project: a.Project}
	fail := func(step string, err error, next string) ProjectResult {
		out.Status, out.Step, out.Err, out.NextStep = ProjectFailed, step, err.Error(), next
		return out
	}

	var missing []Datasource
	for _, d := range p.Datasources {
		if d.Account != a.Email() {
			continue
		}
		if _, ok := findExisting(existing, d.Service, a.Email()); !ok {
			missing = append(missing, d)
		}
	}
	if len(missing) == 0 {
		out.Status = ProjectExists
		return out
	}

	if !approval.Granted() {
		return fail("approval", errNotApproved, approval.Reason())
	}
	if err := api.EnableServices(ctx, a.Project, requiredAPIs()); err != nil {
		return fail("enable APIs", err, fmt.Sprintf("Enable monitoring.googleapis.com and bigquery.googleapis.com in %s, or ask an administrator to", a.Project))
	}
	if _, err := api.CreateServiceAccount(ctx, a.Project, a.Name, "Grafana"); err != nil {
		return fail("create service account", err, fmt.Sprintf("Grant iam.serviceAccounts.create on %s, or ask an administrator to create %s", a.Project, a.Email()))
	}
	member := "serviceAccount:" + a.Email()
	for _, g := range a.Grants {
		if err := api.AddBinding(ctx, g.Scope.ID, g.Role, member); err != nil {
			return fail("grant "+g.Role, err, fmt.Sprintf("Grant %s to %s on %s, or ask an administrator to", g.Role, a.Email(), g.Scope.ID))
		}
	}
	// Credentials are the most sensitive thing created, so the approval is
	// checked again right before them.
	if !approval.Granted() {
		return fail("approval", errNotApproved, approval.Reason())
	}
	key, err := api.CreateKey(ctx, a.Project, a.Email())
	if err != nil {
		return fail("create key", err, "Check that the organization policy iam.disableServiceAccountKeyCreation allows keys in "+a.Project)
	}

	usable, notes, verr := verifyKey(ctx, api, tokens, key, missing)
	if verr != nil || len(usable) == 0 {
		if verr == nil {
			verr = errors.New("the new key reaches none of the services")
		}
		return fail("verify key", verr, joinNext(revokeUnused(ctx, api, key, out, ""), notes...))
	}
	out.NextStep = joinNext("", notes...)

	for _, d := range usable {
		spec, err := specFor(d.Service, d.DefaultProject, key.Credentials)
		if err != nil {
			return fail("build datasource", err, revokeUnused(ctx, api, key, out, ""))
		}
		uid, err := gf.Create(ctx, spec)
		if err != nil {
			return fail("create datasource "+spec.Name, err, revokeUnused(ctx, api, key, out, "Check your Grafana connection and permissions with gcx config check"))
		}
		status, msg, herr := gf.Health(ctx, uid)
		r := DatasourceResult{Name: spec.Name, UID: uid, Health: status}
		switch {
		case herr != nil:
			r.Health = "error"
			out.NextStep = joinNext(out.NextStep, fmt.Sprintf("Health check failed for %s: %v", spec.Name, herr))
		case !healthy(status):
			out.NextStep = joinNext(out.NextStep, fmt.Sprintf("%s is not healthy: %s", spec.Name, msg))
		}
		out.Datasources = append(out.Datasources, r)
	}
	out.Status = ProjectCreated
	return out
}

// revokeUnused deletes a key that no datasource uses, so a failed run does not
// leave a long-lived credential behind. A key that a created datasource already
// uses is kept. It returns the next step to show: base, plus a warning when the
// key could not be revoked.
func revokeUnused(ctx context.Context, api *API, key Key, out ProjectResult, base string) string {
	if len(out.Datasources) > 0 {
		return base
	}
	// Revoke even when the run was interrupted: a cancelled ctx would fail the
	// call and leave the credential behind.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeTimeout)
	defer cancel()
	if err := api.DeleteKey(rctx, key.Name); err != nil {
		warn := fmt.Sprintf("Revoke key %s manually: it was created but no datasource uses it", key.Name)
		if base == "" {
			return warn
		}
		return base + ". " + warn
	}
	return base
}

// verifyKey checks, as the new service account, which of the datasources it can
// serve. It returns the usable ones and a next step for each that is not.
func verifyKey(ctx context.Context, api *API, tokens KeyTokenSource, key Key, ds []Datasource) ([]Datasource, []string, error) {
	token, err := api.ServiceAccountToken(ctx, tokens, key)
	if err != nil {
		return nil, nil, err
	}
	sa := api.WithToken(token)
	var usable []Datasource
	var notes []string
	for _, d := range ds {
		reach, err := sa.VerifyReach(ctx, d.DefaultProject, d.Service)
		switch {
		case reach.Usable():
			usable = append(usable, d)
		case err != nil:
			notes = append(notes, fmt.Sprintf("Could not verify %s in %s: %v", d.Service, d.DefaultProject, err))
		default:
			notes = append(notes, fmt.Sprintf("%s was not created: the account lacks %s in %s. Grant the missing roles and run again",
				datasourceName(d.Service, d.DefaultProject), strings.Join(reach.Missing, ", "), d.DefaultProject))
		}
	}
	return usable, notes, nil
}

// joinNext joins next-step messages, skipping empty ones.
func joinNext(base string, more ...string) string {
	parts := make([]string, 0, len(more)+1)
	if base != "" {
		parts = append(parts, base)
	}
	for _, m := range more {
		if m != "" {
			parts = append(parts, m)
		}
	}
	return strings.Join(parts, ". ")
}
