package gcp

import (
	"fmt"
	"sort"
	"strings"
)

// DefaultAccountName is the service account ID created in every project.
const DefaultAccountName = "gcx-grafana"

// BuildPlan makes the first-milestone plan: for each project, one service
// account in that project with its roles granted on that project, and one
// datasource per service. Projects whose IDs cannot be used (such as
// domain-scoped legacy IDs) are returned as skipped.
func BuildPlan(writtenBy string, projects []string) (Plan, []string) {
	var skipped []string
	plan := Plan{Version: PlanVersion, WrittenBy: writtenBy}
	sorted := append([]string(nil), projects...)
	sort.Strings(sorted)
	for _, id := range sorted {
		if !projectIDPattern.MatchString(id) {
			skipped = append(skipped, id)
			continue
		}
		acct := Account{Name: DefaultAccountName, Project: id}
		for _, role := range []string{RoleMonitoringViewer, RoleBigQueryViewer, RoleBigQueryJobUser} {
			acct.Grants = append(acct.Grants, Grant{Role: role, Scope: Scope{Kind: ScopeProject, ID: id}})
		}
		plan.Accounts = append(plan.Accounts, acct)
		for _, svc := range []string{ServiceMonitoring, ServiceBigQuery} {
			plan.Datasources = append(plan.Datasources, Datasource{Service: svc, Account: acct.Email(), DefaultProject: id})
		}
	}
	return plan, skipped
}

// FormatPlan renders the plan for a person to review, including which project
// is billed for Cloud Monitoring API calls.
func FormatPlan(p Plan, skipped []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Plan: %d projects, %d service accounts, %d datasources\n", len(p.Accounts), len(p.Accounts), len(p.Datasources))
	if p.WrittenBy != "" {
		fmt.Fprintf(&b, "Signed in as %s\n", p.WrittenBy)
	}
	b.WriteString("\n")
	for _, a := range p.Accounts {
		fmt.Fprintf(&b, "%s\n", a.Project)
		fmt.Fprintf(&b, "  service account  %s\n", a.Email())
		roles := make([]string, 0, len(a.Grants))
		for _, g := range a.Grants {
			roles = append(roles, strings.TrimPrefix(g.Role, "roles/"))
		}
		fmt.Fprintf(&b, "  roles on project %s\n", strings.Join(roles, ", "))
		fmt.Fprintf(&b, "  datasources      Cloud Monitoring, BigQuery\n")
		fmt.Fprintf(&b, "  billing          Cloud Monitoring API calls are billed to %s\n", a.Project)
	}
	if len(skipped) > 0 {
		fmt.Fprintf(&b, "\nSkipped %d project(s) whose IDs cannot be used: %s\n", len(skipped), strings.Join(skipped, ", "))
	}
	return b.String()
}
