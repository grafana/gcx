package azure

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/grafana/gcx/internal/datasources/onboard/flow"
)

// Status of one account after apply.
const (
	AccountCreated = "created"
	AccountExists  = "exists"
	AccountFailed  = "failed"
)

const (
	// DefaultSecretLifetime is how long a new client secret stays valid. Rotation
	// is not managed by gcx, so the expiry is reported.
	DefaultSecretLifetime = 180 * 24 * time.Hour

	verifyAttempts = 6
	// readAction is the permission a working Azure Monitor datasource needs.
	readAction = "Microsoft.Insights/metrics/read"
)

// DatasourceResult is one datasource created for an account.
type DatasourceResult struct {
	Name   string `json:"name"`
	UID    string `json:"uid"`
	Health string `json:"health"`
}

// AccountResult is the outcome for one account.
type AccountResult struct {
	Subscription string             `json:"subscription"`
	Name         string             `json:"name"`
	Status       string             `json:"status"`
	Datasources  []DatasourceResult `json:"datasources,omitempty"`
	// SecretExpires is the date the new client secret stops working.
	SecretExpires string `json:"secretExpires,omitempty"`
	// Step names the step that failed, and Err why. Err never holds credentials.
	Step     string `json:"step,omitempty"`
	Err      string `json:"error,omitempty"`
	NextStep string `json:"nextStep,omitempty"`
}

// Result is the outcome of applying a plan.
type Result struct {
	Accounts []AccountResult `json:"accounts"`
}

// Failed counts the accounts that did not finish.
func (r Result) Failed() int {
	n := 0
	for _, a := range r.Accounts {
		if a.Status == AccountFailed {
			n++
		}
	}
	return n
}

// Env holds what Apply needs. The tokens source and clock are injected so tests
// need no network and no waiting.
type Env struct {
	API     *API
	Tokens  ClientTokenSource
	Grafana flow.Grafana
	Now     func() time.Time
	// SecretLifetime defaults to DefaultSecretLifetime.
	SecretLifetime time.Duration
}

func (e Env) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e Env) lifetime() time.Duration {
	if e.SecretLifetime > 0 {
		return e.SecretLifetime
	}
	return DefaultSecretLifetime
}

// errNotApproved is the error for an apply that was not approved.
var errNotApproved = errors.New("the plan was not approved")

// Apply carries out the plan one account at a time. A failure in one account is
// rolled back and recorded, and does not stop the others. Re-running is safe: a
// subscription that already has an Azure Monitor datasource is left alone.
func Apply(ctx context.Context, approval flow.Approval, env Env, p Plan, existing []flow.ExistingDatasource) Result {
	var res Result
	for _, a := range p.Accounts {
		res.Accounts = append(res.Accounts, applyAccount(ctx, approval, env, p, a, existing))
	}
	return res
}

func applyAccount(ctx context.Context, approval flow.Approval, env Env, p Plan, a Account, existing []flow.ExistingDatasource) AccountResult {
	out := AccountResult{Subscription: a.Subscription, Name: a.Name}
	if hasDatasource(existing, a.Subscription) {
		out.Status = AccountExists
		return out
	}

	var rb flow.Rollback
	fail := func(step string, err error, next string) AccountResult {
		out.Status, out.Step, out.Err, out.NextStep = AccountFailed, step, flow.Redact(err.Error()), next
		if failures := rb.Run(ctx); len(failures) > 0 {
			out.NextStep = joinNext(out.NextStep, failures...)
		}
		return out
	}

	if !approval.Granted() {
		return fail("approval", errNotApproved, approval.Reason())
	}
	app, err := env.API.CreateApplication(ctx, a.Name)
	if err != nil {
		return fail("create app registration", err, "Ask an administrator to create the app registration, or to run the commands in the plan")
	}
	rb.Add("app registration "+a.Name, func(ctx context.Context) error { return env.API.DeleteApplication(ctx, app.ObjectID) })

	principal, err := env.API.CreateServicePrincipal(ctx, app.ClientID)
	if err != nil {
		return fail("create service principal", err, "")
	}
	if err := assignRoles(ctx, env, a, principal, &rb); err != nil {
		return fail(err.step, err.err, err.next)
	}

	// Credentials are the most sensitive thing created, so the approval is
	// checked again right before them.
	if !approval.Granted() {
		return fail("approval", errNotApproved, approval.Reason())
	}
	expiry := env.now().Add(env.lifetime())
	secret, err := env.API.AddSecret(ctx, app.ObjectID, expiry)
	if err != nil {
		return fail("create client secret", err, "Check that your tenant policy allows client secrets")
	}

	reachable, notes, err := verifyReach(ctx, env, p.Tenant, app.ClientID, secret, a)
	if err != nil {
		return fail("verify access", err, "")
	}
	if reachable == 0 {
		return fail("verify access", errors.New("the new app registration reaches none of the planned scopes"), joinNext("", notes...))
	}
	out.NextStep = joinNext("", notes...)

	spec := specFor(p.Tenant, a.Subscription, app.ClientID, secret)
	uid, err := env.Grafana.Create(ctx, spec)
	if err != nil {
		return fail("create datasource "+spec.Name, err, "Check your Grafana connection and permissions with gcx config check")
	}
	status, msg, herr := env.Grafana.Health(ctx, uid)
	r := DatasourceResult{Name: spec.Name, UID: uid, Health: status}
	switch {
	case herr != nil:
		r.Health = "error"
		out.NextStep = joinNext(out.NextStep, fmt.Sprintf("Health check failed for %s: %v", spec.Name, flow.Redact(herr.Error())))
	case !flow.Healthy(status):
		out.NextStep = joinNext(out.NextStep, fmt.Sprintf("%s is not healthy: %s", spec.Name, flow.Redact(msg)))
	}
	out.Datasources = append(out.Datasources, r)
	out.SecretExpires = expiry.UTC().Format("2006-01-02")
	out.Status = AccountCreated
	rb.Commit()
	return out
}

type stepError struct {
	step string
	err  error
	next string
}

// assignRoles looks up each role once and assigns it on every scope, registering
// an undo step for each assignment.
func assignRoles(ctx context.Context, env Env, a Account, principal string, rb *flow.Rollback) *stepError {
	roleIDs := map[string]string{}
	for _, g := range a.Grants {
		id, ok := roleIDs[g.Role]
		if !ok {
			var err error
			if id, err = env.API.RoleDefinitionID(ctx, a.Subscription, g.Role); err != nil {
				return &stepError{"look up role " + g.Role, err, ""}
			}
			roleIDs[g.Role] = id
		}
		if err := env.API.AssignRole(ctx, g.Scope, id, principal); err != nil {
			return &stepError{"assign " + g.Role, err,
				fmt.Sprintf("Ask an administrator to assign %s to %s on %s", g.Role, a.Name, g.Scope.ID())}
		}
		rb.Add("role assignment on "+g.Scope.ID(), func(ctx context.Context) error {
			return env.API.DeleteRoleAssignment(ctx, g.Scope, id, principal)
		})
	}
	return nil
}

// verifyReach checks, as the new app registration, which planned scopes it can
// read metrics on. It retries while the new credential and roles propagate and
// returns the number of reachable scopes and a note for each that is not.
func verifyReach(ctx context.Context, env Env, tenant, clientID string, secret SecretValue, a Account) (int, []string, error) {
	var token string
	var err error
	for i := range verifyAttempts {
		if token, err = env.Tokens.Token(ctx, tenant, clientID, secret); err == nil {
			break
		}
		if i < verifyAttempts-1 {
			if serr := env.API.sleep(ctx); serr != nil {
				return 0, nil, serr
			}
		}
	}
	if err != nil {
		return 0, nil, fmt.Errorf("getting a token for the new app registration: %w", err)
	}
	sa := env.API.WithARMToken(token)

	scopes := map[string]Scope{}
	for _, g := range a.Grants {
		scopes[g.Scope.ID()] = g.Scope
	}
	ids := make([]string, 0, len(scopes))
	for id := range scopes {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	reachable := 0
	var notes []string
	for _, id := range ids {
		if scopeReachable(ctx, sa, scopes[id]) {
			reachable++
			continue
		}
		notes = append(notes, fmt.Sprintf("The new app registration cannot read metrics on %s yet. Check the role assignment and run again", id))
	}
	return reachable, notes, nil
}

func scopeReachable(ctx context.Context, sa *API, scope Scope) bool {
	for i := range verifyAttempts {
		if perms, err := sa.Permissions(ctx, scope); err == nil && Allows(perms, readAction) {
			return true
		}
		if i < verifyAttempts-1 && sa.sleep(ctx) != nil {
			return false
		}
	}
	return false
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
