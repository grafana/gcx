package dashboards_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/providers/dashboards"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
)

type staticLoader struct{ cfg config.NamespacedRESTConfig }

func (l staticLoader) LoadGrafanaConfig(context.Context) (config.NamespacedRESTConfig, error) {
	return l.cfg, nil
}

// draftListServer serves dashboard discovery, the dashboard list and the
// lifecycle setting. settingStatus and settingBody answer the setting read;
// listStatus answers the list. It records the list's labelSelector.
func draftListServer(t *testing.T, settingStatus int, settingBody string, listStatus int, gotSelector *string) *httptest.Server {
	t.Helper()
	gv := metav1.GroupVersionForDiscovery{GroupVersion: "dashboard.grafana.app/v1", Version: "v1"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		write := func(status int, v any) {
			w.WriteHeader(status)
			if s, ok := v.(string); ok {
				_, _ = w.Write([]byte(s))
				return
			}
			if err := json.NewEncoder(w).Encode(v); err != nil {
				t.Errorf("encode response: %v", err)
			}
		}
		switch r.URL.Path {
		case "/api":
			write(http.StatusOK, metav1.APIVersions{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "APIVersions"}})
		case "/apis":
			write(http.StatusOK, metav1.APIGroupList{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "APIGroupList"},
				Groups:   []metav1.APIGroup{{Name: "dashboard.grafana.app", Versions: []metav1.GroupVersionForDiscovery{gv}, PreferredVersion: gv}},
			})
		case "/apis/dashboard.grafana.app/v1":
			write(http.StatusOK, metav1.APIResourceList{
				TypeMeta:     metav1.TypeMeta{APIVersion: "v1", Kind: "APIResourceList"},
				GroupVersion: "dashboard.grafana.app/v1",
				APIResources: []metav1.APIResource{{Name: "dashboards", SingularName: "dashboard", Namespaced: true, Kind: "Dashboard", Verbs: metav1.Verbs{"get", "list"}}},
			})
		case "/apis/dashboardlifecycle.grafana.app/v0alpha1/namespaces/default/lifecyclesettings/default":
			write(settingStatus, settingBody)
		case "/apis/dashboard.grafana.app/v1/namespaces/default/dashboards":
			*gotSelector = r.URL.Query().Get("labelSelector")
			if listStatus != http.StatusOK {
				write(listStatus, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"InternalError","code":500,"message":"boom"}`)
				return
			}
			write(http.StatusOK, `{"apiVersion":"dashboard.grafana.app/v1","kind":"DashboardList","metadata":{},"items":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestListCommand_IncludeDrafts(t *testing.T) {
	const on = `{"apiVersion":"dashboardlifecycle.grafana.app/v0alpha1","kind":"LifecycleSetting","metadata":{"name":"default"},"spec":{"draftMode":true}}`
	const off = `{"apiVersion":"dashboardlifecycle.grafana.app/v0alpha1","kind":"LifecycleSetting","metadata":{"name":"default"},"spec":{"draftMode":false}}`
	tests := []struct {
		name          string
		settingStatus int
		settingBody   string
		listStatus    int
		wantSelector  string
		wantWarning   string
		wantErr       bool
	}{
		{"draft mode on", http.StatusOK, on, http.StatusOK, "grafana.app/include-drafts=true", "", false},
		{"draft mode off", http.StatusOK, off, http.StatusOK, "", "draft mode is off", false},
		{"setting not served", http.StatusNotFound, `404 page not found`, http.StatusOK, "", "could not be read", false},
		{"list fails", http.StatusOK, off, http.StatusInternalServerError, "", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agent.SetFlag(false)
			t.Cleanup(agent.ResetForTesting)
			t.Setenv("GCX_DISCOVERY_CACHE_DIR", t.TempDir())

			var gotSelector string
			srv := draftListServer(t, tt.settingStatus, tt.settingBody, tt.listStatus, &gotSelector)
			cmd := dashboards.NewTestListCommand(staticLoader{cfg: config.NamespacedRESTConfig{Config: rest.Config{Host: srv.URL}, Namespace: "default"}})
			var stdout, stderr bytes.Buffer
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			cmd.SilenceUsage, cmd.SilenceErrors = true, true
			cmd.SetContext(context.Background())
			cmd.SetArgs([]string{"--include-drafts", "-o", "json"})

			err := cmd.Execute()
			if (err != nil) != tt.wantErr {
				t.Fatalf("Execute() = %v, wantErr %v", err, tt.wantErr)
			}
			if gotSelector != tt.wantSelector {
				t.Errorf("labelSelector = %q, want %q", gotSelector, tt.wantSelector)
			}
			if tt.wantWarning == "" {
				if strings.Contains(stderr.String(), "--include-drafts had no effect") {
					t.Errorf("stderr = %q, want no --include-drafts warning", stderr.String())
				}
			} else if !strings.Contains(stderr.String(), tt.wantWarning) {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), tt.wantWarning)
			}
			if strings.Contains(stdout.String(), "include-drafts") {
				t.Errorf("stdout = %q, the warning belongs on stderr", stdout.String())
			}
		})
	}
}
