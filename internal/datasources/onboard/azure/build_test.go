package azure_test

import (
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/datasources/onboard/azure"
)

func TestBuildPlanGrantsOnResourceGroupsByDefault(t *testing.T) {
	t.Parallel()
	plan, skipped := azure.BuildPlan("person@example.com", tenantID, []azure.Subscription{
		{ID: subB, ResourceGroups: []string{"rg-b"}},
		{ID: subA, ResourceGroups: []string{"rg-z", "rg-a"}},
	}, azure.BuildOptions{})
	if len(skipped) != 0 {
		t.Fatalf("unexpected skipped %v", skipped)
	}
	if err := plan.Validate(); err != nil {
		t.Fatalf("a built plan must validate: %v", err)
	}
	if plan.AllowSubscriptionScope {
		t.Error("subscription scope must be off by default")
	}
	if len(plan.Accounts) != 2 || plan.Accounts[0].Subscription != subA {
		t.Fatalf("accounts should be sorted by subscription: %+v", plan.Accounts)
	}
	scopes := make([]string, 0, len(plan.Accounts[0].Grants))
	for _, g := range plan.Accounts[0].Grants {
		if g.Scope.Kind != azure.ScopeResourceGroup || g.Role != azure.RoleMonitoringReader {
			t.Errorf("unexpected grant %+v", g)
		}
		scopes = append(scopes, g.Scope.ResourceGroup)
	}
	if strings.Join(scopes, ",") != "rg-a,rg-z" {
		t.Errorf("grants should be sorted, got %v", scopes)
	}
	if len(plan.Datasources) != 2 {
		t.Errorf("want one datasource per subscription, got %d", len(plan.Datasources))
	}
}

func TestBuildPlanSubscriptionScopeOptIn(t *testing.T) {
	t.Parallel()
	plan, skipped := azure.BuildPlan("", tenantID, []azure.Subscription{{ID: subA}}, azure.BuildOptions{SubscriptionScope: true})
	if len(skipped) != 0 || len(plan.Accounts) != 1 {
		t.Fatalf("plan %+v skipped %v", plan, skipped)
	}
	g := plan.Accounts[0].Grants
	if len(g) != 1 || g[0].Scope.Kind != azure.ScopeSubscription || !plan.AllowSubscriptionScope {
		t.Errorf("expected one subscription-wide grant with the opt-in recorded: %+v", plan)
	}
	if err := plan.Validate(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(azure.FormatPlan(plan, nil), "covers every resource in the subscription") {
		t.Error("the plan text must warn about a subscription-wide grant")
	}
}

func TestBuildPlanSkipsUnusableInput(t *testing.T) {
	t.Parallel()
	plan, skipped := azure.BuildPlan("", tenantID, []azure.Subscription{
		{ID: "not-a-guid", ResourceGroups: []string{"rg"}},
		{ID: subA},
		{ID: subB, ResourceGroups: []string{"good", "bad;name"}},
	}, azure.BuildOptions{})
	if len(plan.Accounts) != 1 || len(plan.Accounts[0].Grants) != 1 {
		t.Fatalf("only the usable group of the usable subscription should remain: %+v", plan.Accounts)
	}
	text := azure.FormatPlan(plan, skipped)
	for _, want := range []string{"not-a-guid", "no resource group to grant on", "bad;name"} {
		if !strings.Contains(text, want) {
			t.Errorf("skipped output missing %q:\n%s", want, text)
		}
	}
}

func TestFormatPlanShowsScopes(t *testing.T) {
	t.Parallel()
	plan, _ := azure.BuildPlan("person@example.com", tenantID, []azure.Subscription{{ID: subA, ResourceGroups: []string{"rg-prod"}}}, azure.BuildOptions{})
	text := azure.FormatPlan(plan, nil)
	for _, want := range []string{"Plan: 1 subscriptions, 1 app registrations, 1 datasources", "Monitoring Reader on /subscriptions/" + subA + "/resourceGroups/rg-prod", "Signed in as person@example.com"} {
		if !strings.Contains(text, want) {
			t.Errorf("output missing %q:\n%s", want, text)
		}
	}
}
