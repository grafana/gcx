package azure_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grafana/gcx/internal/datasources/onboard/azure"
	"github.com/grafana/gcx/internal/datasources/onboard/flow"
)

// fakeAzure answers the Resource Manager and Graph calls that apply makes.
type fakeAzure struct {
	mu sync.Mutex
	// saActions is what the new app registration may do; empty means nothing.
	saActions []string
	// failAssignAfter fails every role assignment after this many succeed (-1 never).
	failAssignAfter int
	assigned        int
	calls           []string
	deletedApps     []string
	deletedAssigns  []string
}

func (f *fakeAzure) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	p := r.URL.Path
	switch {
	case r.Method == http.MethodPost && p == "/v1.0/applications":
		writeJSON(w, map[string]string{"id": appObjectID, "appId": appClientID})
	case r.Method == http.MethodPost && p == "/v1.0/servicePrincipals":
		writeJSON(w, map[string]string{"id": principalID})
	case r.Method == http.MethodPost && strings.HasSuffix(p, "/addPassword"):
		writeJSON(w, map[string]string{"secretText": "fake-client-secret-value"})
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/v1.0/applications/"):
		f.deletedApps = append(f.deletedApps, p)
		w.WriteHeader(http.StatusNoContent)
	case strings.HasSuffix(p, "/providers/Microsoft.Authorization/roleDefinitions"):
		writeJSON(w, map[string]any{"value": []map[string]string{{"id": "/subscriptions/" + subA + "/providers/Microsoft.Authorization/roleDefinitions/role1"}}})
	case r.Method == http.MethodPut && strings.Contains(p, "/roleAssignments/"):
		if f.failAssignAfter >= 0 && f.assigned >= f.failAssignAfter {
			http.Error(w, `{"error":{"code":"AuthorizationFailed"}}`, http.StatusForbidden)
			return
		}
		f.assigned++
		w.WriteHeader(http.StatusCreated)
	case r.Method == http.MethodDelete && strings.Contains(p, "/roleAssignments/"):
		f.deletedAssigns = append(f.deletedAssigns, p)
		w.WriteHeader(http.StatusOK)
	case strings.HasSuffix(p, "/providers/Microsoft.Authorization/permissions"):
		if r.Header.Get("Authorization") == "Bearer sa-token" {
			writeJSON(w, map[string]any{"value": []azure.Permission{{Actions: f.saActions}}})
			return
		}
		writeJSON(w, map[string]any{"value": []azure.Permission{{Actions: []string{"*"}}}})
	default:
		http.NotFound(w, r)
	}
}

type stubTokens struct{ err error }

func (s stubTokens) Token(context.Context, string, string, azure.SecretValue) (string, error) {
	if s.err != nil {
		return "", s.err
	}
	return "sa-token", nil
}

type stubGrafana struct {
	created []flow.DatasourceSpec
	failAt  int
	health  string
}

func (g *stubGrafana) List(context.Context) ([]flow.ExistingDatasource, error) { return nil, nil }

func (g *stubGrafana) Create(_ context.Context, s flow.DatasourceSpec) (string, error) {
	if g.failAt == len(g.created)+1 {
		return "", errors.New("grafana unavailable")
	}
	g.created = append(g.created, s)
	return "uid-1", nil
}

func (g *stubGrafana) Health(context.Context, string) (string, string, error) {
	if g.health == "" {
		return "OK", "", nil
	}
	return g.health, "bad credentials", nil
}

func newEnv(t *testing.T, f *fakeAzure, g *stubGrafana, tokens azure.ClientTokenSource) azure.Env {
	t.Helper()
	api := newAPI(t, f.handler)
	return azure.Env{
		API: api, Tokens: tokens, Grafana: g,
		Now: func() time.Time { return time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC) },
	}
}

func twoGroupPlan() azure.Plan {
	p := validPlan()
	p.Accounts[0].Grants = append(p.Accounts[0].Grants, azure.Grant{
		Role: azure.RoleMonitoringReader, Scope: azure.Scope{Kind: azure.ScopeResourceGroup, Subscription: subA, ResourceGroup: "rg-data"},
	})
	return p
}

func TestApplyCreatesDatasource(t *testing.T) {
	t.Parallel()
	f := &fakeAzure{saActions: []string{"Microsoft.Insights/metrics/read"}, failAssignAfter: -1}
	g := &stubGrafana{}
	res := azure.Apply(context.Background(), approved(t), newEnv(t, f, g, stubTokens{}), twoGroupPlan(), nil)
	if res.Failed() != 0 || len(res.Accounts) != 1 {
		t.Fatalf("result %+v", res)
	}
	got := res.Accounts[0]
	if got.Status != azure.AccountCreated || got.SecretExpires != "2027-06-16" || got.NextStep != "" {
		t.Errorf("unexpected account result %+v", got)
	}
	if f.assigned != 2 {
		t.Errorf("assigned %d roles, want 2", f.assigned)
	}
	if len(g.created) != 1 {
		t.Fatalf("created %d datasources", len(g.created))
	}
	spec := g.created[0]
	if spec.Type != azure.TypeAzureMonitor || spec.JSONData["clientId"] != appClientID || spec.JSONData["azureAuthType"] != "clientsecret" {
		t.Errorf("unexpected spec %+v", spec)
	}
	if spec.Secure["clientSecret"] != "fake-client-secret-value" {
		t.Error("the secret belongs in the secure fields")
	}
	for k, v := range spec.JSONData {
		if s, ok := v.(string); ok && strings.Contains(s, "fake-client-secret-value") {
			t.Errorf("the secret leaked into jsonData[%s]", k)
		}
	}
	if len(f.deletedApps) != 0 {
		t.Error("a successful apply must not roll back")
	}
}

func TestApplySkipsSubscriptionWithADatasource(t *testing.T) {
	t.Parallel()
	f := &fakeAzure{failAssignAfter: -1}
	existing := []flow.ExistingDatasource{{UID: "u1", Type: azure.TypeAzureMonitor, Identity: subA}}
	res := azure.Apply(context.Background(), approved(t), newEnv(t, f, &stubGrafana{}, stubTokens{}), validPlan(), existing)
	if res.Accounts[0].Status != azure.AccountExists || len(f.calls) != 0 {
		t.Errorf("an existing datasource must leave the account untouched: %+v calls %v", res.Accounts[0], f.calls)
	}
}

func TestApplyRollsBackWhenARoleAssignmentFails(t *testing.T) {
	t.Parallel()
	f := &fakeAzure{saActions: []string{"*"}, failAssignAfter: 1}
	g := &stubGrafana{}
	res := azure.Apply(context.Background(), approved(t), newEnv(t, f, g, stubTokens{}), twoGroupPlan(), nil)
	got := res.Accounts[0]
	if got.Status != azure.AccountFailed || !strings.HasPrefix(got.Step, "assign ") {
		t.Fatalf("expected an assignment failure, got %+v", got)
	}
	if len(f.deletedApps) != 1 || len(f.deletedAssigns) != 1 {
		t.Errorf("the app and the one assignment made must be undone (apps %v, assignments %v)", f.deletedApps, f.deletedAssigns)
	}
	if len(g.created) != 0 {
		t.Error("no datasource may be created after a failure")
	}
	if !strings.Contains(got.NextStep, "administrator") {
		t.Errorf("next step should say who can fix it: %q", got.NextStep)
	}
}

func TestApplyRollsBackWhenNothingIsReachable(t *testing.T) {
	t.Parallel()
	f := &fakeAzure{failAssignAfter: -1} // the new app registration has no permissions
	g := &stubGrafana{}
	res := azure.Apply(context.Background(), approved(t), newEnv(t, f, g, stubTokens{}), twoGroupPlan(), nil)
	got := res.Accounts[0]
	if got.Status != azure.AccountFailed || got.Step != "verify access" {
		t.Fatalf("expected a verify failure, got %+v", got)
	}
	if len(f.deletedApps) != 1 || len(f.deletedAssigns) != 2 || len(g.created) != 0 {
		t.Errorf("everything must be undone (apps %d, assignments %d, datasources %d)", len(f.deletedApps), len(f.deletedAssigns), len(g.created))
	}
}

func TestApplyRollsBackWhenTheTokenCannotBeObtained(t *testing.T) {
	t.Parallel()
	f := &fakeAzure{failAssignAfter: -1}
	res := azure.Apply(context.Background(), approved(t), newEnv(t, f, &stubGrafana{}, stubTokens{err: errors.New("invalid_client")}), validPlan(), nil)
	got := res.Accounts[0]
	if got.Status != azure.AccountFailed || got.Step != "verify access" || len(f.deletedApps) != 1 {
		t.Errorf("result %+v, deleted apps %v", got, f.deletedApps)
	}
}

func TestApplyRollsBackWhenGrafanaFails(t *testing.T) {
	t.Parallel()
	f := &fakeAzure{saActions: []string{"*"}, failAssignAfter: -1}
	g := &stubGrafana{failAt: 1}
	res := azure.Apply(context.Background(), approved(t), newEnv(t, f, g, stubTokens{}), validPlan(), nil)
	got := res.Accounts[0]
	if got.Status != azure.AccountFailed || !strings.HasPrefix(got.Step, "create datasource") || len(f.deletedApps) != 1 {
		t.Errorf("result %+v, deleted apps %v", got, f.deletedApps)
	}
}

func TestApplyReportsAnUnhealthyDatasourceAsANextStep(t *testing.T) {
	t.Parallel()
	f := &fakeAzure{saActions: []string{"Microsoft.Insights/metrics/read"}, failAssignAfter: -1}
	res := azure.Apply(context.Background(), approved(t), newEnv(t, f, &stubGrafana{health: "ERROR"}, stubTokens{}), validPlan(), nil)
	got := res.Accounts[0]
	if got.Status != azure.AccountCreated || !strings.Contains(got.NextStep, "is not healthy") {
		t.Errorf("an unhealthy datasource becomes a next step: %+v", got)
	}
}

func TestResultsNeverContainTheSecret(t *testing.T) {
	t.Parallel()
	f := &fakeAzure{saActions: []string{"*"}, failAssignAfter: -1}
	res := azure.Apply(context.Background(), approved(t), newEnv(t, f, &stubGrafana{health: "ERROR"}, stubTokens{}), validPlan(), nil)
	if strings.Contains(strings.Join(f.calls, " "), "fake-client-secret-value") {
		t.Error("the secret must never appear in a request path")
	}
	if got := azure.FormatResult(res); strings.Contains(got, "fake-client-secret-value") {
		t.Errorf("the secret leaked into the result text:\n%s", got)
	}
}

// approved returns a real approval from a gate with --yes, the only way to get one.
func approved(t *testing.T) flow.Approval {
	t.Helper()
	a, err := flow.Gate{Yes: true, In: strings.NewReader(""), Out: &bytes.Buffer{}}.Approve(1)
	if err != nil || !a.Granted() {
		t.Fatalf("approval %+v err %v", a, err)
	}
	return a
}

func TestApplyWithoutApprovalCreatesNothing(t *testing.T) {
	t.Parallel()
	f := &fakeAzure{saActions: []string{"*"}, failAssignAfter: -1}
	g := &stubGrafana{}
	var zero flow.Approval // never asked: must not be enough to create anything
	res := azure.Apply(context.Background(), zero, newEnv(t, f, g, stubTokens{}), validPlan(), nil)
	got := res.Accounts[0]
	if got.Status != azure.AccountFailed || got.Step != "approval" {
		t.Fatalf("an unapproved apply must fail at the approval step: %+v", got)
	}
	if len(f.calls) != 0 || len(g.created) != 0 {
		t.Errorf("no app registration, role or secret may be created without approval: %v", f.calls)
	}
}
