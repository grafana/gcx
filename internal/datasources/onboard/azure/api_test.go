package azure_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/grafana/gcx/internal/datasources/onboard/azure"
)

const (
	appObjectID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	appClientID = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	principalID = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
)

func newAPI(t *testing.T, h http.HandlerFunc) *azure.API {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	api := azure.NewAPI(srv.Client(), "arm-token", "graph-token")
	api.URLs = azure.URLs{ARM: srv.URL, Graph: srv.URL, Login: srv.URL}
	api.PollInterval = 0
	return api
}

func writeJSON(w http.ResponseWriter, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	_, _ = w.Write(b)
}

func TestListSubscriptionsKeepsEnabledAndLowercases(t *testing.T) {
	t.Parallel()
	api := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer arm-token" {
			t.Errorf("unexpected auth %q", r.Header.Get("Authorization"))
		}
		writeJSON(w, map[string]any{"value": []map[string]string{
			{"subscriptionId": strings.ToUpper(subA), "displayName": "prod", "state": "Enabled", "tenantId": strings.ToUpper(tenantID)},
			{"subscriptionId": subB, "displayName": "old", "state": "Disabled", "tenantId": tenantID},
		}})
	})
	subs, err := api.ListSubscriptions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(subs) != 1 || subs[0].ID != subA || subs[0].TenantID != tenantID {
		t.Errorf("unexpected subscriptions %+v", subs)
	}
}

func TestListSubscriptionsFollowsOnlyOwnPagingLinks(t *testing.T) {
	t.Parallel()
	foreignCalled := false
	foreign := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { foreignCalled = true }))
	t.Cleanup(foreign.Close)

	var base string
	pages := 0
	api := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		pages++
		if r.URL.Query().Get("page") == "2" {
			writeJSON(w, map[string]any{"value": []map[string]string{{"subscriptionId": subB, "state": "Enabled"}}})
			return
		}
		writeJSON(w, map[string]any{
			"value":    []map[string]string{{"subscriptionId": subA, "state": "Enabled"}},
			"nextLink": base + "/subscriptions?api-version=2022-12-01&page=2",
		})
	})
	base = api.URLs.ARM
	subs, err := api.ListSubscriptions(context.Background())
	if err != nil || len(subs) != 2 || pages != 2 {
		t.Fatalf("subs %+v pages %d err %v", subs, pages, err)
	}

	hostile := newAPI(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"value": []any{}, "nextLink": foreign.URL + "/steal"})
	})
	if _, err := hostile.ListSubscriptions(context.Background()); err == nil || foreignCalled {
		t.Errorf("a foreign paging link must be refused without a request (err %v, called %v)", err, foreignCalled)
	}
}

func TestListResourceGroups(t *testing.T) {
	t.Parallel()
	api := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/subscriptions/"+subA+"/resourcegroups") {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		writeJSON(w, map[string]any{"value": []map[string]string{{"name": "rg-a"}, {"name": "rg-b"}}})
	})
	groups, err := api.ListResourceGroups(context.Background(), subA)
	if err != nil || strings.Join(groups, ",") != "rg-a,rg-b" {
		t.Fatalf("groups %v err %v", groups, err)
	}
	if _, err := api.ListResourceGroups(context.Background(), "../etc"); err == nil {
		t.Error("an invalid subscription ID must be refused")
	}
}

func TestAssignRole(t *testing.T) {
	t.Parallel()
	scope := azure.Scope{Kind: azure.ScopeResourceGroup, Subscription: subA, ResourceGroup: "rg-prod"}
	const roleDef = "/subscriptions/" + subA + "/providers/Microsoft.Authorization/roleDefinitions/role1"
	tests := []struct {
		name      string
		responses []int
		bodies    []string
		wantErr   bool
		wantCalls int32
	}{
		{name: "created", responses: []int{201}, wantCalls: 1},
		{name: "already assigned is success", responses: []int{409}, bodies: []string{`{"error":{"code":"RoleAssignmentExists"}}`}, wantCalls: 1},
		{name: "retries while the principal replicates", responses: []int{400, 400, 201},
			bodies: []string{`{"error":{"code":"PrincipalNotFound"}}`, `{"error":{"code":"PrincipalNotFound"}}`}, wantCalls: 3},
		{name: "other client errors are not retried", responses: []int{403}, bodies: []string{`{"error":{"code":"AuthorizationFailed"}}`}, wantErr: true, wantCalls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			var names []string
			api := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
				i := int(calls.Add(1)) - 1
				names = append(names, r.URL.Path)
				var in struct {
					Properties map[string]string `json:"properties"`
				}
				_ = json.NewDecoder(r.Body).Decode(&in)
				if in.Properties["principalType"] != "ServicePrincipal" || in.Properties["principalId"] != principalID {
					t.Errorf("unexpected assignment %v", in.Properties)
				}
				w.WriteHeader(tt.responses[i])
				if i < len(tt.bodies) {
					_, _ = w.Write([]byte(tt.bodies[i]))
				}
			})
			err := api.AssignRole(context.Background(), scope, roleDef, principalID)
			if (err != nil) != tt.wantErr || calls.Load() != tt.wantCalls {
				t.Errorf("err %v calls %d, want err %v calls %d", err, calls.Load(), tt.wantErr, tt.wantCalls)
			}
			for _, n := range names[1:] {
				if n != names[0] {
					t.Errorf("retries must reuse the same assignment name: %v", names)
				}
			}
		})
	}
}

func TestAssignRoleRefusesInvalidInput(t *testing.T) {
	t.Parallel()
	api := newAPI(t, func(http.ResponseWriter, *http.Request) { t.Error("no request expected") })
	bad := azure.Scope{Kind: azure.ScopeResourceGroup, Subscription: subA, ResourceGroup: "rg;x"}
	if err := api.AssignRole(context.Background(), bad, "role", principalID); err == nil {
		t.Error("an invalid scope must be refused")
	}
	good := azure.Scope{Kind: azure.ScopeSubscription, Subscription: subA}
	if err := api.AssignRole(context.Background(), good, "role", "not-a-guid"); err == nil {
		t.Error("an invalid principal must be refused")
	}
}

func TestSecretNeverPrints(t *testing.T) {
	t.Parallel()
	api := newAPI(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]string{"secretText": "fake-client-secret-value"})
	})
	secret, err := api.AddSecret(context.Background(), appObjectID, time.Unix(1_900_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	shownAs := []string{
		fmt.Sprintf("%v", secret), fmt.Sprint(secret), fmt.Sprintf("%#v", secret), fmt.Sprintf("%+v", struct{ S azure.SecretValue }{secret}),
	}
	for _, shown := range shownAs {
		if strings.Contains(shown, "fake-client-secret-value") {
			t.Errorf("secret leaked through formatting: %q", shown)
		}
	}
	if secret.Reveal() != "fake-client-secret-value" {
		t.Error("Reveal must return the credential for Grafana")
	}
}

func TestCreateApplicationAndPrincipal(t *testing.T) {
	t.Parallel()
	api := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer graph-token" {
			t.Errorf("Graph calls must use the Graph token, got %q", r.Header.Get("Authorization"))
		}
		switch r.URL.Path {
		case "/v1.0/applications":
			writeJSON(w, map[string]string{"id": appObjectID, "appId": appClientID})
		case "/v1.0/servicePrincipals":
			writeJSON(w, map[string]string{"id": principalID})
		default:
			http.NotFound(w, r)
		}
	})
	app, err := api.CreateApplication(context.Background(), "gcx-grafana-aaaaaaaa")
	if err != nil || app.ClientID != appClientID {
		t.Fatalf("app %+v err %v", app, err)
	}
	sp, err := api.CreateServicePrincipal(context.Background(), app.ClientID)
	if err != nil || sp != principalID {
		t.Fatalf("sp %q err %v", sp, err)
	}
	if _, err := api.CreateApplication(context.Background(), "x; drop"); err == nil {
		t.Error("an invalid name must be refused")
	}
}

func TestDeleteApplicationToleratesMissing(t *testing.T) {
	t.Parallel()
	api := newAPI(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })
	if err := api.DeleteApplication(context.Background(), appObjectID); err != nil {
		t.Errorf("an already deleted app is not an error: %v", err)
	}
	if err := api.DeleteApplication(context.Background(), "../x"); err == nil {
		t.Error("an invalid ID must be refused")
	}
}

func TestAPIErrorsAreRedacted(t *testing.T) {
	t.Parallel()
	api := newAPI(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"bad","client_secret":"fake-secret-value"}`, http.StatusBadRequest)
	})
	_, err := api.ListSubscriptions(context.Background())
	if err == nil || strings.Contains(err.Error(), "fake-secret-value") || !strings.Contains(err.Error(), "bad") {
		t.Errorf("error should keep the reason and drop the secret, got %v", err)
	}
}

func TestDeleteRoleAssignmentUsesTheAssignedName(t *testing.T) {
	t.Parallel()
	scope := azure.Scope{Kind: azure.ScopeResourceGroup, Subscription: subA, ResourceGroup: "rg-prod"}
	const roleDef = "/subscriptions/" + subA + "/providers/Microsoft.Authorization/roleDefinitions/role1"
	var putPath, deletePath string
	api := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			putPath = r.URL.Path
			w.WriteHeader(http.StatusCreated)
			return
		}
		deletePath = r.URL.Path
		w.WriteHeader(http.StatusNotFound)
	})
	if err := api.AssignRole(context.Background(), scope, roleDef, principalID); err != nil {
		t.Fatal(err)
	}
	if err := api.DeleteRoleAssignment(context.Background(), scope, roleDef, principalID); err != nil {
		t.Errorf("an already removed assignment is not an error: %v", err)
	}
	if putPath == "" || putPath != deletePath {
		t.Errorf("delete must target the assigned name: put %q delete %q", putPath, deletePath)
	}
}
