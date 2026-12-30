package azure_test

import (
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/datasources/onboard/azure"
)

const (
	tenantID = "11111111-1111-4111-8111-111111111111"
	subA     = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	subB     = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
)

func validPlan() azure.Plan {
	return azure.Plan{
		Version:   azure.PlanVersion,
		WrittenBy: "person@example.com",
		Tenant:    tenantID,
		Accounts: []azure.Account{{
			Name:         azure.AccountName(subA),
			Subscription: subA,
			Grants: []azure.Grant{
				{Role: azure.RoleMonitoringReader, Scope: azure.Scope{Kind: azure.ScopeResourceGroup, Subscription: subA, ResourceGroup: "rg-prod"}},
			},
		}},
		Datasources: []azure.Datasource{{Service: azure.ServiceMonitor, Account: azure.AccountName(subA), Subscription: subA}},
	}
}

func TestPlanRoundTrip(t *testing.T) {
	t.Parallel()
	data, err := validPlan().Marshal()
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	got, err := azure.ParsePlan(data)
	if err != nil {
		t.Fatalf("ParsePlan: %v", err)
	}
	if got.Accounts[0].Grants[0].Scope.ID() != "/subscriptions/"+subA+"/resourceGroups/rg-prod" {
		t.Errorf("unexpected scope %q", got.Accounts[0].Grants[0].Scope.ID())
	}
}

func TestParsePlanRejectsUnknownFields(t *testing.T) {
	t.Parallel()
	if _, err := azure.ParsePlan([]byte(`{"version":1,"owner":"x"}`)); err == nil {
		t.Fatal("expected an error")
	}
}

func TestPlanValidate(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		mutate func(*azure.Plan)
		want   string
	}{
		"wrong version":          {func(p *azure.Plan) { p.Version = 9 }, "unsupported plan version"},
		"bad tenant":             {func(p *azure.Plan) { p.Tenant = "contoso.onmicrosoft.com" }, "invalid tenant ID"},
		"no accounts":            {func(p *azure.Plan) { p.Accounts = nil }, "no accounts"},
		"shell in account name":  {func(p *azure.Plan) { p.Accounts[0].Name = "x; rm -rf /" }, "invalid account name"},
		"bad subscription":       {func(p *azure.Plan) { p.Accounts[0].Subscription = "not-a-guid" }, "invalid subscription ID"},
		"duplicate account":      {func(p *azure.Plan) { p.Accounts = append(p.Accounts, p.Accounts[0]) }, "duplicate account"},
		"no grants":              {func(p *azure.Plan) { p.Accounts[0].Grants = nil }, "no grants"},
		"unknown role":           {func(p *azure.Plan) { p.Accounts[0].Grants[0].Role = "Owner" }, "unknown role"},
		"contributor is refused": {func(p *azure.Plan) { p.Accounts[0].Grants[0].Role = "Contributor" }, "unknown role"},
		"shell in group":         {func(p *azure.Plan) { p.Accounts[0].Grants[0].Scope.ResourceGroup = "rg;reboot" }, "invalid resource group"},
		"group ends with dot":    {func(p *azure.Plan) { p.Accounts[0].Grants[0].Scope.ResourceGroup = "rg." }, "invalid resource group"},
		"unknown scope kind":     {func(p *azure.Plan) { p.Accounts[0].Grants[0].Scope.Kind = "management-group" }, "unknown scope kind"},
		"grant in other subscription": {func(p *azure.Plan) {
			p.Accounts[0].Grants[0].Scope.Subscription = subB
		}, "own subscription"},
		"subscription scope needs opt-in": {func(p *azure.Plan) {
			p.Accounts[0].Grants[0].Scope = azure.Scope{Kind: azure.ScopeSubscription, Subscription: subA}
		}, "explicit subscription-scope opt-in"},
		"subscription scope with group": {func(p *azure.Plan) {
			p.AllowSubscriptionScope = true
			p.Accounts[0].Grants[0].Scope = azure.Scope{Kind: azure.ScopeSubscription, Subscription: subA, ResourceGroup: "rg"}
		}, "must not name a resource group"},
		"unknown service":            {func(p *azure.Plan) { p.Datasources[0].Service = "loki" }, "unknown datasource service"},
		"datasource unknown account": {func(p *azure.Plan) { p.Datasources[0].Account = "other-account" }, "unknown account"},
		"datasource other subscription": {func(p *azure.Plan) {
			p.Datasources[0].Subscription = subB
		}, "different subscription"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := validPlan()
			tt.mutate(&p)
			err := p.Validate()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Validate() = %v, want error containing %q", err, tt.want)
			}
		})
	}
}

func TestSubscriptionScopeWithOptInIsValid(t *testing.T) {
	t.Parallel()
	p := validPlan()
	p.AllowSubscriptionScope = true
	p.Accounts[0].Grants[0].Scope = azure.Scope{Kind: azure.ScopeSubscription, Subscription: subA}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestAdminCommandsQuoteEveryArgument(t *testing.T) {
	t.Parallel()
	p := validPlan()
	p.Accounts[0].Grants[0].Scope.ResourceGroup = "rg-(prod)"
	cmds, err := p.AdminCommands()
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(cmds, "\n")
	for _, want := range []string{
		"APP_ID_1=$(az ad app create --display-name 'gcx-grafana-aaaaaaaa'",
		`az ad sp create --id "$APP_ID_1"`,
		"--role 'Monitoring Reader' --scope '/subscriptions/" + subA + "/resourceGroups/rg-(prod)'",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("commands missing %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "secret") || strings.Contains(joined, "password") {
		t.Errorf("a handoff must not create credentials:\n%s", joined)
	}
}

func TestAdminCommandsRefuseInvalidPlan(t *testing.T) {
	t.Parallel()
	p := validPlan()
	p.Accounts[0].Grants[0].Scope.ResourceGroup = "rg;reboot"
	if _, err := p.AdminCommands(); err == nil {
		t.Fatal("expected an error")
	}
}
