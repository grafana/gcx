package azure_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/datasources/onboard/azure"
	"github.com/grafana/gcx/internal/datasources/onboard/flow"
)

// fakeTenant adds subscription and resource group discovery to fakeAzure.
type fakeTenant struct {
	*fakeAzure

	subscriptions []map[string]string
	groups        []string
}

func (f *fakeTenant) handler(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/subscriptions":
		writeJSON(w, map[string]any{"value": f.subscriptions})
	case strings.HasSuffix(r.URL.Path, "/resourcegroups"):
		groups := make([]map[string]string, 0, len(f.groups))
		for _, g := range f.groups {
			groups = append(groups, map[string]string{"name": g})
		}
		writeJSON(w, map[string]any{"value": groups})
	case r.URL.Path == "/v1.0/policies/authorizationPolicy":
		writeJSON(w, map[string]any{"defaultUserRolePermissions": map[string]bool{"allowedToCreateApps": true}})
	default:
		f.fakeAzure.handler(w, r)
	}
}

func newRunDeps(t *testing.T, f *fakeTenant, g *stubGrafana, confirm bool) (azure.Deps, *bytes.Buffer) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(f.handler))
	t.Cleanup(srv.Close)
	out := &bytes.Buffer{}
	runner := signedIn(tenantID)
	runner.outputs["az account get-access-token --resource https://management.azure.com"] = "arm-token\n"
	runner.outputs["az account get-access-token --resource https://graph.microsoft.com"] = "graph-token\n"
	return azure.Deps{
		Runner: runner, HTTP: srv.Client(), Grafana: g, Out: out,
		Approve: testGate(confirm, out).Approve,
		Tokens:  stubTokens{},
		URLs:    &azure.URLs{ARM: srv.URL, Graph: srv.URL, Login: srv.URL},
		NoWait:  true,
	}, out
}

func tenantWithOneSubscription() *fakeTenant {
	return &fakeTenant{
		fakeAzure: &fakeAzure{saActions: []string{"Microsoft.Insights/metrics/read"}, failAssignAfter: -1},
		subscriptions: []map[string]string{
			{"subscriptionId": subA, "displayName": "prod", "state": "Enabled", "tenantId": tenantID},
			{"subscriptionId": subB, "displayName": "other tenant", "state": "Enabled", "tenantId": "99999999-9999-4999-8999-999999999999"},
		},
		groups: []string{"rg-prod", "rg-data"},
	}
}

func TestRunHappyPath(t *testing.T) {
	t.Parallel()
	f, g := tenantWithOneSubscription(), &stubGrafana{}
	deps, out := newRunDeps(t, f, g, true)
	sum, err := azure.Run(context.Background(), azure.Options{}, deps)
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	if sum.Outcome != flow.OutcomeApplied || sum.Result.Failed() != 0 || len(g.created) != 1 {
		t.Fatalf("outcome %s, failed %d, created %d\n%s", sum.Outcome, sum.Result.Failed(), len(g.created), out)
	}
	if len(sum.Plan.Accounts) != 1 || len(sum.Plan.Accounts[0].Grants) != 2 {
		t.Errorf("only the signed-in tenant's subscription, granted per resource group: %+v", sum.Plan.Accounts)
	}
	text := out.String()
	for _, want := range []string{"Plan: 1 subscriptions", "resourceGroups/rg-prod", "Next steps: none", "client secret expires"} {
		if !strings.Contains(text, want) {
			t.Errorf("output missing %q:\n%s", want, text)
		}
	}
	for _, leaked := range []string{"fake-client-secret-value", "arm-token", "graph-token", "sa-token"} {
		if strings.Contains(text, leaked) {
			t.Errorf("output leaks %q:\n%s", leaked, text)
		}
	}
}

func TestRunSubscriptionScopeOptIn(t *testing.T) {
	t.Parallel()
	f, g := tenantWithOneSubscription(), &stubGrafana{}
	deps, out := newRunDeps(t, f, g, true)
	sum, err := azure.Run(context.Background(), azure.Options{SubscriptionScope: true}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if !sum.Plan.AllowSubscriptionScope || sum.Plan.Accounts[0].Grants[0].Scope.Kind != azure.ScopeSubscription {
		t.Errorf("expected a recorded subscription-scope opt-in: %+v", sum.Plan)
	}
	if !strings.Contains(out.String(), "covers every resource in the subscription") {
		t.Errorf("the plan must warn about the wider grant:\n%s", out)
	}
	for _, c := range f.calls {
		if strings.HasSuffix(c, "/resourcegroups") {
			t.Errorf("resource groups need not be listed for subscription scope: %s", c)
		}
	}
}

func TestRunDryRunChangesNothing(t *testing.T) {
	t.Parallel()
	f, g := tenantWithOneSubscription(), &stubGrafana{}
	deps, _ := newRunDeps(t, f, g, true)
	sum, err := azure.Run(context.Background(), azure.Options{DryRun: true}, deps)
	if err != nil || sum.Outcome != flow.OutcomeDryRun {
		t.Fatalf("outcome %s err %v", sum.Outcome, err)
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "POST /v1.0") || strings.HasPrefix(c, "PUT ") {
			t.Errorf("a dry run must not change anything: %s", c)
		}
	}
	if len(g.created) != 0 {
		t.Error("no datasource may be created in a dry run")
	}
}

func TestRunDeclinedChangesNothing(t *testing.T) {
	t.Parallel()
	f, g := tenantWithOneSubscription(), &stubGrafana{}
	deps, out := newRunDeps(t, f, g, false)
	sum, err := azure.Run(context.Background(), azure.Options{}, deps)
	if err != nil || sum.Outcome != flow.OutcomeDeclined {
		t.Fatalf("outcome %s err %v", sum.Outcome, err)
	}
	if f.assigned != 0 || len(g.created) != 0 || !strings.Contains(out.String(), "Nothing was changed") {
		t.Errorf("declined plan must change nothing:\n%s", out)
	}
}

func TestRunIgnoresSubscriptionsOfOtherTenants(t *testing.T) {
	t.Parallel()
	f, g := tenantWithOneSubscription(), &stubGrafana{}
	f.subscriptions = f.subscriptions[1:] // only the other tenant's subscription remains
	deps, _ := newRunDeps(t, f, g, true)
	_, err := azure.Run(context.Background(), azure.Options{}, deps)
	if err == nil || !strings.Contains(err.Error(), "no usable subscriptions") {
		t.Fatalf("expected no usable subscriptions, got %v", err)
	}
	if f.assigned != 0 || len(g.created) != 0 {
		t.Error("nothing may change")
	}
}

func TestRunPermissionFailureStopsBeforeChanges(t *testing.T) {
	t.Parallel()
	f := tenantWithOneSubscription()
	g := &stubGrafana{}
	deps, out := newRunDeps(t, f, g, true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/providers/Microsoft.Authorization/permissions") {
			writeJSON(w, map[string]any{"value": []azure.Permission{{Actions: []string{"*"}, NotActions: []string{"Microsoft.Authorization/*/write"}}}})
			return
		}
		f.handler(w, r)
	}))
	t.Cleanup(srv.Close)
	deps.HTTP = srv.Client()
	deps.URLs = &azure.URLs{ARM: srv.URL, Graph: srv.URL, Login: srv.URL}
	_, err := azure.Run(context.Background(), azure.Options{}, deps)
	var pe *azure.PreflightError
	if !asPreflight(err, &pe) {
		t.Fatalf("expected a preflight error, got %v\n%s", err, out)
	}
	if f.assigned != 0 || len(g.created) != 0 {
		t.Error("nothing may change after a failed preflight")
	}
	if !strings.Contains(out.String(), "An administrator can apply the plan with:") || !strings.Contains(out.String(), "az role assignment create") {
		t.Errorf("the administrator handoff is missing:\n%s", out)
	}
}

func asPreflight(err error, target **azure.PreflightError) bool {
	pe, ok := err.(*azure.PreflightError) //nolint:errorlint // the error is returned unwrapped
	if ok {
		*target = pe
	}
	return ok
}

func TestRunNeedsAnAzureSignIn(t *testing.T) {
	t.Parallel()
	f, g := tenantWithOneSubscription(), &stubGrafana{}
	deps, _ := newRunDeps(t, f, g, true)
	deps.Runner = &fakeRunner{errs: map[string]error{"az": errNotSignedIn}}
	if _, err := azure.Run(context.Background(), azure.Options{}, deps); err == nil || !strings.Contains(err.Error(), "az login") {
		t.Errorf("expected a sign-in hint, got %v", err)
	}
}

var errNotSignedIn = errors.New("not signed in")

func TestRunLargePlanNeedsTheExactCount(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		gate      flow.Gate
		wantApply bool
	}{
		{name: "yes alone is not enough above the threshold", gate: flow.Gate{Bypass: forceBypass, Threshold: 1}},
		{name: "a wrong count does not approve", gate: flow.Gate{Bypass: forceBypass, Threshold: 1, ConfirmCount: 1}},
		{name: "the exact count approves", gate: flow.Gate{Bypass: forceBypass, Threshold: 1, ConfirmCount: 2}, wantApply: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f, g := tenantWithOneSubscription(), &stubGrafana{}
			f.subscriptions[1]["tenantId"] = tenantID // two subscriptions in the signed-in tenant
			deps, out := newRunDeps(t, f, g, true)
			gate := tt.gate
			gate.In, gate.Out, gate.Prompt = bufio.NewReader(strings.NewReader("")), out, func(string) (bool, error) { return false, nil }
			deps.Approve = gate.Approve
			sum, err := azure.Run(context.Background(), azure.Options{}, deps)
			if err != nil {
				t.Fatal(err)
			}
			if (sum.Outcome == flow.OutcomeApplied) != tt.wantApply {
				t.Fatalf("outcome %s, want applied=%v\n%s", sum.Outcome, tt.wantApply, out)
			}
			if !tt.wantApply && (f.assigned != 0 || len(g.created) != 0 || !strings.Contains(out.String(), "--confirm-count 2")) {
				t.Errorf("a declined large plan must change nothing and say how to proceed:\n%s", out)
			}
		})
	}
}

func TestRunNamesTheCauseWhenAzDoesNotAnswer(t *testing.T) {
	t.Parallel()
	f, g := tenantWithOneSubscription(), &stubGrafana{}
	deps, _ := newRunDeps(t, f, g, true)
	deps.Runner = &fakeRunner{errs: map[string]error{"az account get-access-token": errors.New("running az: no answer within 12s")}}
	_, err := azure.Run(context.Background(), azure.Options{}, deps)
	if err == nil || !strings.Contains(err.Error(), "no answer within 12s") || !strings.Contains(err.Error(), "az login") {
		t.Errorf("the error should name the timeout and the fix, got %v", err)
	}
}

// testGate returns a gate that approves with --force and otherwise declines,
// the way a person answering "n" would.
func testGate(force bool, out io.Writer) flow.Gate {
	return flow.Gate{
		Bypass: func() (bool, error) { return force, nil },
		Prompt: func(string) (bool, error) { return false, nil },
		In:     bufio.NewReader(strings.NewReader("")),
		Out:    out,
	}
}

func forceBypass() (bool, error) { return true, nil }
