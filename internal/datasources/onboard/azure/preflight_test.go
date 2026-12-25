package azure_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/datasources/onboard/azure"
	"github.com/grafana/gcx/internal/datasources/onboard/flow"
)

// fakeRunner answers az commands from a table keyed by the joined command line.
type fakeRunner struct {
	outputs map[string]string
	errs    map[string]error
	calls   []string
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	key := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, key)
	for prefix, err := range f.errs {
		if strings.HasPrefix(key, prefix) {
			return nil, err
		}
	}
	for prefix, out := range f.outputs {
		if strings.HasPrefix(key, prefix) {
			return []byte(out), nil
		}
	}
	return nil, errors.New("unexpected command " + key)
}

func signedIn(tenant string) *fakeRunner {
	return &fakeRunner{outputs: map[string]string{
		"az account show": `{"tenant":"` + tenant + `","user":"person@example.com"}`,
	}}
}

// permissionsAPI serves the permissions and tenant policy endpoints.
func permissionsAPI(t *testing.T, actions []string, notActions []string, appsAllowed bool) *azure.API {
	t.Helper()
	return newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/providers/Microsoft.Authorization/permissions"):
			writeJSON(w, map[string]any{"value": []azure.Permission{{Actions: actions, NotActions: notActions}}})
		case r.URL.Path == "/v1.0/policies/authorizationPolicy":
			writeJSON(w, map[string]any{"defaultUserRolePermissions": map[string]bool{"allowedToCreateApps": appsAllowed}})
		default:
			http.NotFound(w, r)
		}
	})
}

func statusOf(rep flow.Report, id string) flow.Status {
	for _, c := range rep.Checks {
		if c.ID == id {
			return c.Status
		}
	}
	return ""
}

func TestPreflightReady(t *testing.T) {
	t.Parallel()
	api := permissionsAPI(t, []string{"*"}, nil, true)
	rep, err := azure.Preflight(context.Background(), signedIn(tenantID), api, validPlan())
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Ready() || rep.Account != "person@example.com" {
		t.Fatalf("report %+v", rep)
	}
	for _, id := range []string{azure.CheckAccount, azure.CheckPermissions, azure.CheckAppCreation} {
		if statusOf(rep, id) != flow.StatusOK {
			t.Errorf("%s = %q, want ok", id, statusOf(rep, id))
		}
	}
}

func TestPreflightFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		runner   *fakeRunner
		actions  []string
		notAct   []string
		apps     bool
		wantID   string
		wantStat flow.Status
		wantFix  string
	}{
		{
			name:     "az missing",
			runner:   &fakeRunner{errs: map[string]error{"az": errors.New("not found")}},
			apps:     true,
			wantID:   azure.CheckAccount,
			wantStat: flow.StatusFail,
			wantFix:  "az login",
		},
		{
			name:     "wrong tenant",
			runner:   signedIn("99999999-9999-4999-8999-999999999999"),
			apps:     true,
			wantID:   azure.CheckAccount,
			wantStat: flow.StatusFail,
			wantFix:  "az login --tenant '" + tenantID + "'",
		},
		{
			name:     "cannot assign roles",
			runner:   signedIn(tenantID),
			actions:  []string{"*"},
			notAct:   []string{"Microsoft.Authorization/*/write"},
			apps:     true,
			wantID:   azure.CheckPermissions,
			wantStat: flow.StatusFail,
			wantFix:  "Role Based Access Control Administrator",
		},
		{
			name:     "app registration restricted warns",
			runner:   signedIn(tenantID),
			actions:  []string{"*"},
			wantID:   azure.CheckAppCreation,
			wantStat: flow.StatusWarn,
			wantFix:  "administrator",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rep, err := azure.Preflight(context.Background(), tt.runner, permissionsAPI(t, tt.actions, tt.notAct, tt.apps), validPlan())
			if err != nil {
				t.Fatal(err)
			}
			if statusOf(rep, tt.wantID) != tt.wantStat {
				t.Fatalf("%s = %q, want %q (%+v)", tt.wantID, statusOf(rep, tt.wantID), tt.wantStat, rep.Checks)
			}
			var fix string
			for _, c := range rep.Checks {
				if c.ID == tt.wantID {
					fix = c.Fix
				}
			}
			if !strings.Contains(fix, tt.wantFix) {
				t.Errorf("fix %q should mention %q", fix, tt.wantFix)
			}
		})
	}
}

func TestPreflightStopsAfterAccountFailure(t *testing.T) {
	t.Parallel()
	api := newAPI(t, func(http.ResponseWriter, *http.Request) { t.Error("no cloud call expected without a sign-in") })
	rep, err := azure.Preflight(context.Background(), &fakeRunner{errs: map[string]error{"az": errors.New("x")}}, api, validPlan())
	if err != nil || len(rep.Checks) != 1 {
		t.Fatalf("report %+v err %v", rep, err)
	}
}

func TestPreflightRefusesInvalidPlan(t *testing.T) {
	t.Parallel()
	p := validPlan()
	p.Accounts[0].Grants[0].Scope.ResourceGroup = "rg;x"
	if _, err := azure.Preflight(context.Background(), signedIn(tenantID), permissionsAPI(t, nil, nil, true), p); err == nil {
		t.Fatal("expected an error")
	}
}

func TestPreflightUnreadablePermissionsWarn(t *testing.T) {
	t.Parallel()
	api := newAPI(t, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "boom", http.StatusInternalServerError) })
	rep, err := azure.Preflight(context.Background(), signedIn(tenantID), api, validPlan())
	if err != nil {
		t.Fatal(err)
	}
	if statusOf(rep, azure.CheckPermissions) != flow.StatusWarn || !rep.Ready() {
		t.Errorf("an unreadable permission check is a warning, not a block: %+v", rep.Checks)
	}
}
