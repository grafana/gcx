package descriptor_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/providers/dashboards/descriptor"
	"github.com/grafana/gcx/internal/resources"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
)

func TestResolve(t *testing.T) {
	const group = "dashboard.grafana.app"
	const fallbackGroup = "v3.dashboard.grafana.app"
	versions := []string{"v0alpha1", "v1beta1", "v1", "v2"}
	groupVersions := make([]metav1.GroupVersionForDiscovery, 0, len(versions))
	for _, version := range versions {
		groupVersions = append(groupVersions, metav1.GroupVersionForDiscovery{
			GroupVersion: group + "/" + version,
			Version:      version,
		})
	}
	fallbackVersion := metav1.GroupVersionForDiscovery{GroupVersion: fallbackGroup + "/v1", Version: "v1"}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var response any
		switch r.URL.Path {
		case "/api":
			response = metav1.APIVersions{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "APIVersions"},
				Versions: []string{},
			}
		case "/apis":
			response = metav1.APIGroupList{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "APIGroupList"},
				Groups: []metav1.APIGroup{
					{
						Name:             group,
						Versions:         groupVersions,
						PreferredVersion: groupVersions[len(groupVersions)-1],
					},
					{
						// Explicit group/version input must not fall back to this group.
						Name:             fallbackGroup,
						Versions:         []metav1.GroupVersionForDiscovery{fallbackVersion},
						PreferredVersion: fallbackVersion,
					},
				},
			}
		default:
			version, ok := strings.CutPrefix(r.URL.Path, "/apis/"+group+"/")
			resourceGroup := group
			if !ok {
				version, ok = strings.CutPrefix(r.URL.Path, "/apis/"+fallbackGroup+"/")
				resourceGroup = fallbackGroup
			}
			if !ok {
				http.NotFound(w, r)
				return
			}
			response = metav1.APIResourceList{
				TypeMeta:     metav1.TypeMeta{APIVersion: "v1", Kind: "APIResourceList"},
				GroupVersion: resourceGroup + "/" + version,
				APIResources: []metav1.APIResource{{
					Name:         "dashboards",
					SingularName: "dashboard",
					Namespaced:   true,
					Kind:         "Dashboard",
					Verbs:        metav1.Verbs{"get", "list"},
				}},
			}
		}
		if err := json.NewEncoder(w).Encode(response); err != nil {
			t.Errorf("encode discovery response: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	cfg := config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}, Namespace: "default"}

	tests := []struct {
		name        string
		apiVersion  string
		wantVersion string
		wantErr     string
	}{
		{name: "preferred default", wantVersion: "v2"},
		{name: "bare stable", apiVersion: "v1", wantVersion: "v1"},
		{name: "bare alpha", apiVersion: "v0alpha1", wantVersion: "v0alpha1"},
		{name: "bare beta", apiVersion: "v1beta1", wantVersion: "v1beta1"},
		{name: "qualified stable", apiVersion: group + "/v1", wantVersion: "v1"},
		{name: "qualified beta", apiVersion: group + "/v1beta1", wantVersion: "v1beta1"},
		{name: "unsupported bare", apiVersion: "v3", wantErr: "server does not support dashboards resource"},
		{name: "unsupported qualified", apiVersion: group + "/v3", wantErr: "server does not support dashboards resource"},
		{name: "unsupported group", apiVersion: "other.grafana.app/v1", wantErr: "server does not support dashboards resource"},
		{name: "invalid group version", apiVersion: group + "/v1/extra", wantErr: "invalid --api-version"},
		{name: "qualified empty version", apiVersion: group + "/", wantErr: "invalid --api-version"},
		{name: "empty group and version", apiVersion: "/", wantErr: "invalid --api-version"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("GCX_DISCOVERY_CACHE_DIR", t.TempDir())
			got, err := descriptor.Resolve(t.Context(), cfg, tt.apiVersion)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, resources.Descriptor{
				GroupVersion: schema.GroupVersion{Group: group, Version: tt.wantVersion},
				Kind:         "Dashboard",
				Singular:     "dashboard",
				Plural:       "dashboards",
			}, got)
		})
	}
}

func TestResolve_ServerWithoutDashboards(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var response any
		switch r.URL.Path {
		case "/api":
			response = metav1.APIVersions{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "APIVersions"}, Versions: []string{}}
		case "/apis":
			response = metav1.APIGroupList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "APIGroupList"}, Groups: []metav1.APIGroup{}}
		default:
			http.NotFound(w, r)
			return
		}
		if err := json.NewEncoder(w).Encode(response); err != nil {
			t.Errorf("encode discovery: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	for _, version := range []string{"", "v99"} {
		t.Run("api-version="+version, func(t *testing.T) {
			t.Setenv("GCX_DISCOVERY_CACHE_DIR", t.TempDir())
			cfg := config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}, Namespace: "default"}
			_, err := descriptor.Resolve(t.Context(), cfg, version)
			var unsupported *resources.UnsupportedResourceError
			require.ErrorAs(t, err, &unsupported)
			require.Contains(t, unsupported.Selector, "dashboards")
			var invalid resources.InvalidSelectorError
			require.NotErrorAs(t, err, &invalid)
		})
	}
}

// dashboardDiscoveryServer serves discovery for the dashboard group with the
// given versions; the last one is the preferred version.
func dashboardDiscoveryServer(t *testing.T, versions ...string) config.NamespacedRESTConfig {
	t.Helper()
	const group = "dashboard.grafana.app"
	groupVersions := make([]metav1.GroupVersionForDiscovery, 0, len(versions))
	for _, version := range versions {
		groupVersions = append(groupVersions, metav1.GroupVersionForDiscovery{GroupVersion: group + "/" + version, Version: version})
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var response any
		switch r.URL.Path {
		case "/api":
			response = metav1.APIVersions{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "APIVersions"}, Versions: []string{}}
		case "/apis":
			response = metav1.APIGroupList{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "APIGroupList"},
				Groups:   []metav1.APIGroup{{Name: group, Versions: groupVersions, PreferredVersion: groupVersions[len(groupVersions)-1]}},
			}
		default:
			version, ok := strings.CutPrefix(r.URL.Path, "/apis/"+group+"/")
			if !ok {
				http.NotFound(w, r)
				return
			}
			response = metav1.APIResourceList{
				TypeMeta:     metav1.TypeMeta{APIVersion: "v1", Kind: "APIResourceList"},
				GroupVersion: group + "/" + version,
				APIResources: []metav1.APIResource{{Name: "dashboards", SingularName: "dashboard", Namespaced: true, Kind: "Dashboard", Verbs: metav1.Verbs{"get", "list", "create", "update"}}},
			}
		}
		if err := json.NewEncoder(w).Encode(response); err != nil {
			t.Errorf("encode discovery response: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	return config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}, Namespace: "default"}
}

func TestResolveForManifest(t *testing.T) {
	const group = "dashboard.grafana.app"
	current := []string{"v0alpha1", "v1beta1", "v1", "v2"}
	// An older Grafana that serves no v2: its preferred version is v1beta1.
	older := []string{"v0alpha1", "v1beta1"}

	tests := []struct {
		name        string
		served      []string
		apiVersion  string
		manifest    string
		wantVersion string
		wantErr     string
	}{
		{name: "manifest version served", served: current, manifest: group + "/v1beta1", wantVersion: "v1beta1"},
		{name: "manifest v2", served: current, manifest: group + "/v2", wantVersion: "v2"},
		{name: "manifest alpha", served: current, manifest: group + "/v0alpha1", wantVersion: "v0alpha1"},
		{name: "no manifest version uses preferred", served: current, wantVersion: "v2"},
		{name: "manifest version not served falls back to preferred", served: current, manifest: group + "/v2beta1", wantVersion: "v2"},
		{name: "other group uses preferred", served: current, manifest: "folder.grafana.app/v1beta1", wantVersion: "v2"},
		{name: "bare version uses preferred", served: current, manifest: "v1beta1", wantVersion: "v2"},
		{name: "malformed manifest version uses preferred", served: current, manifest: group + "/v1/extra", wantVersion: "v2"},
		{name: "flag wins over manifest", served: current, apiVersion: group + "/v1", manifest: group + "/v1beta1", wantVersion: "v1"},
		{name: "unserved flag does not fall back", served: current, apiVersion: group + "/v3", manifest: group + "/v1beta1", wantErr: "server does not support dashboards resource"},
		{name: "older server keeps manifest version", served: older, manifest: group + "/v0alpha1", wantVersion: "v0alpha1"},
		{name: "older server falls back from v2", served: older, manifest: group + "/v2", wantVersion: "v1beta1"},
		{name: "older server without manifest version", served: older, wantVersion: "v1beta1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("GCX_DISCOVERY_CACHE_DIR", t.TempDir())
			cfg := dashboardDiscoveryServer(t, tt.served...)
			got, err := descriptor.ResolveForManifest(t.Context(), cfg, tt.apiVersion, tt.manifest)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, schema.GroupVersion{Group: group, Version: tt.wantVersion}, got.GroupVersion)
		})
	}
}

func TestResolveForManifest_ServerWithoutDashboards(t *testing.T) {
	t.Setenv("GCX_DISCOVERY_CACHE_DIR", t.TempDir())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api":
			_ = json.NewEncoder(w).Encode(metav1.APIVersions{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "APIVersions"}, Versions: []string{}})
		case "/apis":
			_ = json.NewEncoder(w).Encode(metav1.APIGroupList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "APIGroupList"}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	cfg := config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}, Namespace: "default"}

	_, err := descriptor.ResolveForManifest(t.Context(), cfg, "", "dashboard.grafana.app/v2")
	var unsupported *resources.UnsupportedResourceError
	require.ErrorAs(t, err, &unsupported)
	require.ErrorContains(t, err, "no api-version specified")
}
