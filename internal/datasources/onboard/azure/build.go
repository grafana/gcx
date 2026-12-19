package azure

import (
	"fmt"
	"sort"
	"strings"
)

// accountPrefix starts the display name of every app registration gcx creates.
const accountPrefix = "gcx-grafana-"

// Subscription is a discovered subscription and the resource groups the person
// can see in it.
type Subscription struct {
	ID             string
	Name           string
	ResourceGroups []string
}

// BuildOptions are the person's choices that shape the plan.
type BuildOptions struct {
	// SubscriptionScope grants the role on each whole subscription instead of
	// on its resource groups. It is the explicit opt-in to a wider grant.
	SubscriptionScope bool
}

// Skipped explains why a subscription or resource group is not in the plan.
type Skipped struct {
	What   string
	Reason string
}

// AccountName returns the app registration name for a subscription.
func AccountName(subscriptionID string) string {
	id := strings.ReplaceAll(subscriptionID, "-", "")
	if len(id) > 8 {
		id = id[:8]
	}
	return accountPrefix + id
}

// BuildPlan makes the plan: for each subscription, one app registration with
// Monitoring Reader on each of its resource groups, or on the subscription
// itself when opted in, and one Azure Monitor datasource. Subscriptions whose
// IDs cannot be used, and subscriptions with no resource group to grant on, are
// returned as skipped.
func BuildPlan(writtenBy, tenant string, subs []Subscription, opts BuildOptions) (Plan, []Skipped) {
	plan := Plan{Version: PlanVersion, WrittenBy: writtenBy, Tenant: tenant, AllowSubscriptionScope: opts.SubscriptionScope}
	var skipped []Skipped
	sorted := append([]Subscription(nil), subs...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	for _, s := range sorted {
		if !guidPattern.MatchString(s.ID) {
			skipped = append(skipped, Skipped{What: s.ID, Reason: "subscription ID is not a lowercase GUID"})
			continue
		}
		acct := Account{Name: AccountName(s.ID), Subscription: s.ID}
		if opts.SubscriptionScope {
			acct.Grants = []Grant{{Role: RoleMonitoringReader, Scope: Scope{Kind: ScopeSubscription, Subscription: s.ID}}}
		} else {
			groups := append([]string(nil), s.ResourceGroups...)
			sort.Strings(groups)
			for _, rg := range groups {
				scope := Scope{Kind: ScopeResourceGroup, Subscription: s.ID, ResourceGroup: rg}
				if scope.validate() != nil {
					skipped = append(skipped, Skipped{What: s.ID + "/" + rg, Reason: "resource group name cannot be used"})
					continue
				}
				acct.Grants = append(acct.Grants, Grant{Role: RoleMonitoringReader, Scope: scope})
			}
			if len(acct.Grants) == 0 {
				skipped = append(skipped, Skipped{What: s.ID, Reason: "no resource group to grant on; use the subscription-scope opt-in to grant on the whole subscription"})
				continue
			}
		}
		plan.Accounts = append(plan.Accounts, acct)
		plan.Datasources = append(plan.Datasources, Datasource{Service: ServiceMonitor, Account: acct.Name, Subscription: s.ID})
	}
	return plan, skipped
}

// FormatPlan renders the plan for a person to review, including how wide each
// grant is.
func FormatPlan(p Plan, skipped []Skipped) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Plan: %d subscriptions, %d app registrations, %d datasources\n", len(p.Accounts), len(p.Accounts), len(p.Datasources))
	if p.WrittenBy != "" {
		fmt.Fprintf(&b, "Signed in as %s\n", p.WrittenBy)
	}
	b.WriteString("\n")
	for _, a := range p.Accounts {
		fmt.Fprintf(&b, "%s\n", a.Subscription)
		fmt.Fprintf(&b, "  app registration  %s\n", a.Name)
		for _, g := range a.Grants {
			fmt.Fprintf(&b, "  role              %s on %s\n", g.Role, g.Scope.ID())
		}
		if a.Grants[0].Scope.Kind == ScopeSubscription {
			b.WriteString("  warning           the role covers every resource in the subscription (opted in)\n")
		}
		b.WriteString("  datasources       Azure Monitor\n")
	}
	if len(skipped) > 0 {
		b.WriteString("\nSkipped:\n")
		for _, s := range skipped {
			fmt.Fprintf(&b, "  %s: %s\n", s.What, s.Reason)
		}
	}
	return b.String()
}
