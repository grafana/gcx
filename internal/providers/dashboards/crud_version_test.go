package dashboards_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/providers/dashboards"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
)

// versionedDashboardServer serves discovery for the dashboard group with the
// given versions (the last is preferred) and echoes dashboard writes back.
// It records the method and path of every write.
func versionedDashboardServer(t *testing.T, versions ...string) (config.NamespacedRESTConfig, func() []string) {
	t.Helper()
	const group = "dashboard.grafana.app"
	groupVersions := make([]metav1.GroupVersionForDiscovery, 0, len(versions))
	for _, version := range versions {
		groupVersions = append(groupVersions, metav1.GroupVersionForDiscovery{GroupVersion: group + "/" + version, Version: version})
	}

	var mu sync.Mutex
	var writes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		encode := func(v any) {
			if err := json.NewEncoder(w).Encode(v); err != nil {
				t.Errorf("encode response: %v", err)
			}
		}
		switch {
		case r.URL.Path == "/api":
			encode(metav1.APIVersions{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "APIVersions"}})
		case r.URL.Path == "/apis":
			encode(metav1.APIGroupList{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "APIGroupList"},
				Groups:   []metav1.APIGroup{{Name: group, Versions: groupVersions, PreferredVersion: groupVersions[len(groupVersions)-1]}},
			})
		case r.Method == http.MethodPost || r.Method == http.MethodPut:
			mu.Lock()
			writes = append(writes, r.Method+" "+r.URL.Path)
			mu.Unlock()
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read body: %v", err)
			}
			_, _ = w.Write(body)
		case strings.HasPrefix(r.URL.Path, "/apis/"+group+"/"):
			encode(metav1.APIResourceList{
				TypeMeta:     metav1.TypeMeta{APIVersion: "v1", Kind: "APIResourceList"},
				GroupVersion: group + "/" + strings.TrimPrefix(r.URL.Path, "/apis/"+group+"/"),
				APIResources: []metav1.APIResource{{Name: "dashboards", SingularName: "dashboard", Namespaced: true, Kind: "Dashboard", Verbs: metav1.Verbs{"get", "list", "create", "update"}}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	cfg := config.NamespacedRESTConfig{Config: rest.Config{Host: srv.URL}, Namespace: "default"}
	return cfg, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), writes...)
	}
}

func writeDashboardManifest(t *testing.T, apiVersion string) string {
	t.Helper()
	manifest := map[string]any{
		"kind":     "Dashboard",
		"metadata": map[string]any{"name": "my-dash", "resourceVersion": "1"},
		"spec":     map[string]any{"title": "My dashboard"},
	}
	if apiVersion != "" {
		manifest["apiVersion"] = apiVersion
	}
	data, err := json.Marshal(manifest)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "dashboard.json")
	require.NoError(t, os.WriteFile(path, data, 0o600))
	return path
}

func TestMutationCommands_ManifestAPIVersion(t *testing.T) {
	const group = "dashboard.grafana.app"
	current := []string{"v0alpha1", "v1beta1", "v1", "v2"}
	older := []string{"v0alpha1", "v1beta1"}

	tests := []struct {
		name        string
		served      []string
		manifest    string
		flag        string
		wantVersion string
		wantWarning bool
	}{
		{name: "v1beta1 manifest on a v2 server", served: current, manifest: group + "/v1beta1", wantVersion: "v1beta1"},
		{name: "v2 manifest on a v2 server", served: current, manifest: group + "/v2", wantVersion: "v2"},
		{name: "manifest without apiVersion", served: current, wantVersion: "v2"},
		{name: "flag wins over manifest", served: current, manifest: group + "/v1beta1", flag: group + "/v1", wantVersion: "v1"},
		{name: "older server keeps manifest version", served: older, manifest: group + "/v0alpha1", wantVersion: "v0alpha1"},
		{name: "v2 manifest on an older server falls back", served: older, manifest: group + "/v2", wantVersion: "v1beta1", wantWarning: true},
	}

	commands := []struct {
		name       string
		newCommand func(dashboards.GrafanaConfigLoader) *cobra.Command
		args       []string
		wantWrite  func(version string) string
	}{
		{
			name:       "create",
			newCommand: dashboards.NewTestCreateCommandWithLoader,
			wantWrite: func(version string) string {
				return "POST /apis/" + group + "/" + version + "/namespaces/default/dashboards"
			},
		},
		{
			name:       "update",
			newCommand: dashboards.NewTestUpdateCommandWithLoader,
			args:       []string{"my-dash"},
			wantWrite: func(version string) string {
				return "PUT /apis/" + group + "/" + version + "/namespaces/default/dashboards/my-dash"
			},
		},
	}

	for _, command := range commands {
		for _, tt := range tests {
			t.Run(command.name+"/"+tt.name, func(t *testing.T) {
				agent.SetFlag(false)
				t.Cleanup(agent.ResetForTesting)
				t.Setenv("GCX_DISCOVERY_CACHE_DIR", t.TempDir())

				cfg, writes := versionedDashboardServer(t, tt.served...)
				cmd := command.newCommand(staticLoader{cfg: cfg})
				var stdout, stderr bytes.Buffer
				cmd.SetOut(&stdout)
				cmd.SetErr(&stderr)
				cmd.SilenceUsage, cmd.SilenceErrors = true, true
				cmd.SetContext(context.Background())
				args := append([]string{}, command.args...)
				args = append(args, "-f", writeDashboardManifest(t, tt.manifest))
				if tt.flag != "" {
					args = append(args, "--api-version", tt.flag)
				}
				cmd.SetArgs(args)

				require.NoError(t, cmd.Execute())
				assert.Equal(t, []string{command.wantWrite(tt.wantVersion)}, writes())
				if tt.wantWarning {
					assert.Contains(t, stderr.String(), "does not serve the manifest's apiVersion "+tt.manifest)
				} else {
					assert.NotContains(t, stderr.String(), "does not serve")
				}
			})
		}
	}
}
