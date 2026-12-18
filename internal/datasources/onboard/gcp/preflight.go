package gcp

import (
	"context"
	"fmt"
	"strings"
)

// Runner runs an external command and returns its standard output. It is the
// seam that lets tests replace gcloud.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// PermissionTester reports which of the given IAM permissions the signed-in
// person holds on a scope. The Resource Manager testIamPermissions call
// implements it in a later phase.
type PermissionTester interface {
	TestPermissions(ctx context.Context, scope Scope, permissions []string) (granted []string, err error)
}

// Status is the outcome of one preflight check.
type Status string

// Check outcomes. Warn means the check could not run, which is not a block.
const (
	StatusOK   Status = "ok"
	StatusWarn Status = "warn"
	StatusFail Status = "fail"
	StatusSkip Status = "skipped"
)

// Check is one preflight result. Fix says what to run or whom to ask.
type Check struct {
	ID     string `json:"id"`
	Status Status `json:"status"`
	Detail string `json:"detail,omitempty"`
	Fix    string `json:"fix,omitempty"`
}

// Report is the full preflight result.
type Report struct {
	Account string  `json:"account,omitempty"`
	Checks  []Check `json:"checks"`
}

// Ready is true when no check failed.
func (r Report) Ready() bool {
	for _, c := range r.Checks {
		if c.Status == StatusFail {
			return false
		}
	}
	return true
}

// Check IDs.
const (
	CheckGcloud      = "gcloud"
	CheckAccount     = "account"
	CheckProject     = "project"
	CheckPermissions = "permissions"
	CheckKeyPolicy   = "key-policy"
)

const keyPolicyConstraint = "iam.disableServiceAccountKeyCreation"

// Preflight tests whether the signed-in person can carry out the plan, before
// anything is created. A failed check ends the checks that depend on it.
func Preflight(ctx context.Context, run Runner, perms PermissionTester, p Plan) (Report, error) {
	if err := p.Validate(); err != nil {
		return Report{}, err
	}
	var rep Report
	add := func(c Check) { rep.Checks = append(rep.Checks, c) }

	if _, err := run.Run(ctx, "gcloud", "version"); err != nil {
		add(Check{ID: CheckGcloud, Status: StatusFail, Detail: "gcloud did not run: " + err.Error(),
			Fix: "Install the Google Cloud CLI and run gcloud auth login"})
		for _, id := range []string{CheckAccount, CheckProject, CheckPermissions, CheckKeyPolicy} {
			add(Check{ID: id, Status: StatusSkip})
		}
		return rep, nil
	}
	add(Check{ID: CheckGcloud, Status: StatusOK})

	out, err := run.Run(ctx, "gcloud", "auth", "list", "--filter=status:ACTIVE", "--format=value(account)")
	account := firstLine(out)
	if err != nil || account == "" {
		add(Check{ID: CheckAccount, Status: StatusFail, Detail: "no active gcloud account",
			Fix: "Run gcloud auth login"})
		for _, id := range []string{CheckProject, CheckPermissions, CheckKeyPolicy} {
			add(Check{ID: id, Status: StatusSkip})
		}
		return rep, nil
	}
	rep.Account = account
	add(Check{ID: CheckAccount, Status: StatusOK, Detail: account})

	project := defaultProject(p)
	if _, err := run.Run(ctx, "gcloud", "projects", "describe", project, "--format=value(projectId)"); err != nil {
		add(Check{ID: CheckProject, Status: StatusFail, Detail: fmt.Sprintf("cannot read project %s: %v", project, err),
			Fix: "Check the project ID and that your account can view it"})
		add(Check{ID: CheckPermissions, Status: StatusSkip})
		add(Check{ID: CheckKeyPolicy, Status: StatusSkip})
		return rep, nil
	}
	add(Check{ID: CheckProject, Status: StatusOK, Detail: project})

	add(permissionsCheck(ctx, perms, p))
	add(keyPolicyCheck(ctx, run, project))
	return rep, nil
}

// defaultProject is the project that holds the first account.
func defaultProject(p Plan) string {
	return p.Accounts[0].Project
}

// requiredPermissions maps each scope to the permissions the plan needs there.
func requiredPermissions(p Plan) map[Scope][]string {
	need := map[Scope]map[string]bool{}
	add := func(s Scope, perms ...string) {
		if need[s] == nil {
			need[s] = map[string]bool{}
		}
		for _, perm := range perms {
			need[s][perm] = true
		}
	}
	for _, a := range p.Accounts {
		proj := Scope{Kind: ScopeProject, ID: a.Project}
		add(proj, "iam.serviceAccounts.create", "iam.serviceAccountKeys.create", "serviceusage.services.enable")
		for _, g := range a.Grants {
			add(g.Scope, setIamPolicyPermission(g.Scope.Kind))
		}
	}
	out := make(map[Scope][]string, len(need))
	for s, set := range need {
		for perm := range set {
			out[s] = append(out[s], perm)
		}
		sortStrings(out[s])
	}
	return out
}

func setIamPolicyPermission(k ScopeKind) string {
	switch k {
	case ScopeFolder:
		return "resourcemanager.folders.setIamPolicy"
	case ScopeOrganization:
		return "resourcemanager.organizations.setIamPolicy"
	default:
		return "resourcemanager.projects.setIamPolicy"
	}
}

func permissionsCheck(ctx context.Context, perms PermissionTester, p Plan) Check {
	need := requiredPermissions(p)
	scopes := make([]Scope, 0, len(need))
	for s := range need {
		scopes = append(scopes, s)
	}
	sortScopes(scopes)

	var missing []string
	for _, s := range scopes {
		granted, err := perms.TestPermissions(ctx, s, need[s])
		if err != nil {
			return Check{ID: CheckPermissions, Status: StatusWarn,
				Detail: fmt.Sprintf("could not test permissions on %s %s: %v", s.Kind, s.ID, err)}
		}
		have := map[string]bool{}
		for _, g := range granted {
			have[g] = true
		}
		for _, perm := range need[s] {
			if !have[perm] {
				missing = append(missing, fmt.Sprintf("%s on %s %s", perm, s.Kind, s.ID))
			}
		}
	}
	if len(missing) > 0 {
		return Check{ID: CheckPermissions, Status: StatusFail,
			Detail: "missing " + strings.Join(missing, "; "),
			Fix:    "Ask an administrator to run the commands in the plan (gcx can print them)"}
	}
	return Check{ID: CheckPermissions, Status: StatusOK}
}

func keyPolicyCheck(ctx context.Context, run Runner, project string) Check {
	out, err := run.Run(ctx, "gcloud", "resource-manager", "org-policies", "describe",
		keyPolicyConstraint, "--project="+project, "--effective")
	if err != nil {
		return Check{ID: CheckKeyPolicy, Status: StatusWarn,
			Detail: "could not read the organization policy " + keyPolicyConstraint}
	}
	if strings.Contains(string(out), "enforced: true") {
		return Check{ID: CheckKeyPolicy, Status: StatusFail,
			Detail: "organization policy " + keyPolicyConstraint + " blocks key creation in " + project,
			Fix:    "Ask an organization policy administrator for an exception for project " + project}
	}
	return Check{ID: CheckKeyPolicy, Status: StatusOK}
}

func firstLine(b []byte) string {
	s := strings.TrimSpace(string(b))
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}
