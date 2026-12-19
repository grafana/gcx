package gcp_test

import (
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/datasources/onboard/gcp"
)

func validPlan() gcp.Plan {
	return gcp.Plan{
		Version:   gcp.PlanVersion,
		WrittenBy: "person@example.com",
		Accounts: []gcp.Account{{
			Name:    "grafana-reader",
			Project: "example-obs-prod",
			Grants: []gcp.Grant{
				{Role: gcp.RoleMonitoringViewer, Scope: gcp.Scope{Kind: gcp.ScopeFolder, ID: "123456789"}},
				{Role: gcp.RoleBigQueryJobUser, Scope: gcp.Scope{Kind: gcp.ScopeProject, ID: "example-obs-prod"}},
			},
		}},
		Datasources: []gcp.Datasource{
			{Service: gcp.ServiceMonitoring, Account: "grafana-reader@example-obs-prod.iam.gserviceaccount.com", DefaultProject: "example-obs-prod"},
		},
	}
}

func TestPlanRoundTrip(t *testing.T) {
	t.Parallel()
	data, err := validPlan().Marshal()
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	got, err := gcp.ParsePlan(data)
	if err != nil {
		t.Fatalf("ParsePlan: %v", err)
	}
	if got.Accounts[0].Email() != "grafana-reader@example-obs-prod.iam.gserviceaccount.com" {
		t.Errorf("unexpected email %q", got.Accounts[0].Email())
	}
}

func TestPlanValidate(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		mutate func(*gcp.Plan)
		want   string
	}{
		"wrong version":     {func(p *gcp.Plan) { p.Version = 9 }, "unsupported plan version"},
		"no accounts":       {func(p *gcp.Plan) { p.Accounts = nil }, "no accounts"},
		"project number":    {func(p *gcp.Plan) { p.Accounts[0].Project = "123456789012" }, "invalid project ID"},
		"shell in account":  {func(p *gcp.Plan) { p.Accounts[0].Name = "x; rm -rf /" }, "invalid account name"},
		"unknown role":      {func(p *gcp.Plan) { p.Accounts[0].Grants[0].Role = "roles/owner" }, "unknown role"},
		"bad folder":        {func(p *gcp.Plan) { p.Accounts[0].Grants[0].Scope.ID = "abc" }, "expected digits"},
		"bad scope kind":    {func(p *gcp.Plan) { p.Accounts[0].Grants[0].Scope.Kind = "team" }, "unknown scope kind"},
		"unknown service":   {func(p *gcp.Plan) { p.Datasources[0].Service = "loki" }, "unknown datasource service"},
		"unknown account":   {func(p *gcp.Plan) { p.Datasources[0].Account = "other-account" }, "unknown account"},
		"bad default":       {func(p *gcp.Plan) { p.Datasources[0].DefaultProject = "My Project" }, "invalid default project"},
		"duplicate account": {func(p *gcp.Plan) { p.Accounts = append(p.Accounts, p.Accounts[0]) }, "duplicate account"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := validPlan()
			tc.mutate(&p)
			err := p.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate() = %v, want error containing %q", err, tc.want)
			}
		})
	}
}

func TestParsePlanRejectsUnknownFields(t *testing.T) {
	t.Parallel()
	data, err := validPlan().Marshal()
	if err != nil {
		t.Fatal(err)
	}
	tampered := strings.Replace(string(data), `"version": 1,`, `"version": 1, "extra": true,`, 1)
	if _, err := gcp.ParsePlan([]byte(tampered)); err == nil {
		t.Fatal("expected an error for an unknown field")
	}
}

func TestAdminCommands(t *testing.T) {
	t.Parallel()
	cmds, err := validPlan().AdminCommands()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"gcloud services enable monitoring.googleapis.com bigquery.googleapis.com cloudresourcemanager.googleapis.com --project=example-obs-prod",
		"gcloud iam service-accounts create grafana-reader --project=example-obs-prod --display-name=Grafana",
		"gcloud resource-manager folders add-iam-policy-binding 123456789 --member=serviceAccount:grafana-reader@example-obs-prod.iam.gserviceaccount.com --role=roles/monitoring.viewer",
		"gcloud projects add-iam-policy-binding example-obs-prod --member=serviceAccount:grafana-reader@example-obs-prod.iam.gserviceaccount.com --role=roles/bigquery.jobUser",
	}
	if len(cmds) != len(want) {
		t.Fatalf("got %d commands, want %d: %q", len(cmds), len(want), cmds)
	}
	for i := range want {
		if cmds[i] != want[i] {
			t.Errorf("command %d:\n got %q\nwant %q", i, cmds[i], want[i])
		}
	}
}

func TestAdminCommandsRefusesInvalidPlan(t *testing.T) {
	t.Parallel()
	p := validPlan()
	p.Accounts[0].Name = "bad name"
	if _, err := p.AdminCommands(); err == nil {
		t.Fatal("expected an error: invalid identifiers must not reach a command line")
	}
}
