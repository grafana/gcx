package azure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/grafana/gcx/internal/datasources/onboard/flow"
)

// Check IDs.
const (
	CheckAccount     = "account"
	CheckPermissions = "permissions"
	CheckAppCreation = "app-creation"
)

const roleAssignmentWrite = "Microsoft.Authorization/roleAssignments/write"

// Preflight tests whether the signed-in person can carry out the plan, before
// anything is created. A failed check ends the checks that depend on it.
func Preflight(ctx context.Context, run flow.Runner, api *API, p Plan) (flow.Report, error) {
	if err := p.Validate(); err != nil {
		return flow.Report{}, err
	}
	var rep flow.Report
	add := func(c flow.Check) { rep.Checks = append(rep.Checks, c) }

	acct := accountCheck(ctx, run, p.Tenant)
	rep.Account = acct.account
	add(acct.check)
	if acct.check.Status == flow.StatusFail {
		return rep, nil
	}
	add(permissionsCheck(ctx, api, p))
	add(appCreationCheck(ctx, api))
	return rep, nil
}

type accountResult struct {
	account string
	check   flow.Check
}

// activeAccount reads the tenant and user of the Azure CLI's active sign-in.
func activeAccount(ctx context.Context, run flow.Runner) (string, string, error) {
	out, err := run.Run(ctx, "az", "account", "show", "--query", "{tenant:tenantId,user:user.name}", "-o", "json")
	if err != nil {
		return "", "", err
	}
	var acct struct {
		Tenant string `json:"tenant"`
		User   string `json:"user"`
	}
	if err := json.Unmarshal(out, &acct); err != nil || acct.Tenant == "" {
		return "", "", errors.New("could not read the active Azure account")
	}
	return strings.ToLower(acct.Tenant), acct.User, nil
}

// accountCheck confirms an Azure CLI sign-in in the plan's tenant.
func accountCheck(ctx context.Context, run flow.Runner, tenant string) accountResult {
	active, user, err := activeAccount(ctx, run)
	if err != nil {
		return accountResult{check: flow.Check{ID: CheckAccount, Status: flow.StatusFail,
			Detail: "the Azure CLI is missing, not signed in, or its account could not be read", Fix: "Install the Azure CLI and run: az login"}}
	}
	if active != tenant {
		return accountResult{account: user, check: flow.Check{ID: CheckAccount, Status: flow.StatusFail,
			Detail: "the active account is signed in to a different tenant than the plan",
			Fix:    "Run: az login --tenant " + flow.ShellQuote(tenant)}}
	}
	return accountResult{account: user, check: flow.Check{ID: CheckAccount, Status: flow.StatusOK}}
}

// permissionsCheck tests that the person may assign roles on every scope the
// plan grants on.
func permissionsCheck(ctx context.Context, api *API, p Plan) flow.Check {
	scopes := map[string]Scope{}
	for _, a := range p.Accounts {
		for _, g := range a.Grants {
			scopes[g.Scope.ID()] = g.Scope
		}
	}
	ids := make([]string, 0, len(scopes))
	for id := range scopes {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	var missing []string
	for _, id := range ids {
		perms, err := api.Permissions(ctx, scopes[id])
		if err != nil {
			return flow.Check{ID: CheckPermissions, Status: flow.StatusWarn,
				Detail: fmt.Sprintf("could not test permissions on %s: %v", id, err)}
		}
		if !Allows(perms, roleAssignmentWrite) {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		return flow.Check{ID: CheckPermissions, Status: flow.StatusFail,
			Detail: "cannot assign roles on " + strings.Join(missing, ", "),
			Fix:    "Ask an administrator for Role Based Access Control Administrator on those scopes, or to run the commands in the plan (gcx can print them)"}
	}
	return flow.Check{ID: CheckPermissions, Status: flow.StatusOK}
}

// appCreationCheck reads the tenant policy that says whether people may
// register applications. Reading it needs rights many people lack, so an
// unreadable policy is a warning, not a block.
func appCreationCheck(ctx context.Context, api *API) flow.Check {
	var resp struct {
		DefaultUserRolePermissions struct {
			AllowedToCreateApps bool `json:"allowedToCreateApps"`
		} `json:"defaultUserRolePermissions"`
	}
	err := api.do(ctx, http.MethodGet, api.URLs.Graph, api.GraphToken, "/v1.0/policies/authorizationPolicy", nil, &resp)
	if err != nil {
		return flow.Check{ID: CheckAppCreation, Status: flow.StatusWarn,
			Detail: "could not read whether this tenant lets people register applications"}
	}
	if !resp.DefaultUserRolePermissions.AllowedToCreateApps {
		return flow.Check{ID: CheckAppCreation, Status: flow.StatusWarn,
			Detail: "this tenant restricts app registration to administrators; creation fails unless you hold the Application Developer role",
			Fix:    "Ask an administrator to run the commands in the plan (gcx can print them)"}
	}
	return flow.Check{ID: CheckAppCreation, Status: flow.StatusOK}
}
