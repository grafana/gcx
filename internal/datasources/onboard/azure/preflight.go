package azure

import (
	"context"
	"encoding/json"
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

// accountCheck confirms an Azure CLI sign-in in the plan's tenant.
func accountCheck(ctx context.Context, run flow.Runner, tenant string) accountResult {
	out, err := run.Run(ctx, "az", "account", "show", "--query", "{tenant:tenantId,user:user.name}", "-o", "json")
	if err != nil {
		return accountResult{check: flow.Check{ID: CheckAccount, Status: flow.StatusFail,
			Detail: "the Azure CLI is missing or not signed in", Fix: "Install the Azure CLI and run: az login"}}
	}
	var acct struct {
		Tenant string `json:"tenant"`
		User   string `json:"user"`
	}
	if json.Unmarshal(out, &acct) != nil || acct.Tenant == "" {
		return accountResult{check: flow.Check{ID: CheckAccount, Status: flow.StatusFail,
			Detail: "could not read the active Azure account", Fix: "Run: az login"}}
	}
	if !strings.EqualFold(acct.Tenant, tenant) {
		return accountResult{account: acct.User, check: flow.Check{ID: CheckAccount, Status: flow.StatusFail,
			Detail: "the active account is signed in to a different tenant than the plan",
			Fix:    "Run: az login --tenant " + flow.ShellQuote(tenant)}}
	}
	return accountResult{account: acct.User, check: flow.Check{ID: CheckAccount, Status: flow.StatusOK}}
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
