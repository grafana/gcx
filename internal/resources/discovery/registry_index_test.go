package discovery_test

import (
	"testing"

	"github.com/grafana/gcx/internal/assistant/mcpserver"
	"github.com/grafana/gcx/internal/assistant/watcher"
	"github.com/grafana/gcx/internal/resources"
	"github.com/grafana/gcx/internal/resources/discovery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestRegistryIndex_GetDescriptors(t *testing.T) {
	tests := []struct {
		name      string
		discovery func() ([]*metav1.APIGroup, []*metav1.APIResourceList)
		want      resources.Descriptors
	}{
		{
			name:      "empty registry returns empty descriptors",
			discovery: getEmptyDiscovery,
			want:      resources.Descriptors{},
		},
		{
			name:      "registry with resources returns descriptors",
			discovery: getSingleVersionDiscovery,
			want: resources.Descriptors{
				{
					Kind:     "Dashboard",
					Plural:   "dashboards",
					Singular: "dashboard",
					GroupVersion: schema.GroupVersion{
						Group:   "dashboard.grafana.app",
						Version: "v1",
					},
				},
				{
					Kind:     "Folder",
					Plural:   "folders",
					Singular: "folder",
					GroupVersion: schema.GroupVersion{
						Group:   "folder.grafana.app",
						Version: "v1",
					},
				},
			},
		},
		{
			name:      "registry with multiple versions returns all descriptors",
			discovery: getMultipleVersionsDiscovery,
			want: resources.Descriptors{
				{
					Kind:     "Dashboard",
					Plural:   "dashboards",
					Singular: "dashboard",
					GroupVersion: schema.GroupVersion{
						Group:   "dashboard.grafana.app",
						Version: "v1",
					},
				},
				{
					Kind:     "Dashboard",
					Plural:   "dashboards",
					Singular: "dashboard",
					GroupVersion: schema.GroupVersion{
						Group:   "dashboard.grafana.app",
						Version: "v2",
					},
				},
			},
		},
		{
			name:      "registry with mixed versions returns all descriptors",
			discovery: getMixedVersionsDiscovery,
			want: resources.Descriptors{
				{
					Kind:     "Dashboard",
					Plural:   "dashboards",
					Singular: "dashboard",
					GroupVersion: schema.GroupVersion{
						Group:   "dashboard.grafana.app",
						Version: "v1",
					},
				},
				{
					Kind:     "Dashboard",
					Plural:   "dashboards",
					Singular: "dashboard",
					GroupVersion: schema.GroupVersion{
						Group:   "dashboard.grafana.app",
						Version: "v2",
					},
				},
				{
					Kind:     "Folder",
					Plural:   "folders",
					Singular: "folder",
					GroupVersion: schema.GroupVersion{
						Group:   "folder.grafana.app",
						Version: "v1",
					},
				},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			registryIndex := discovery.NewRegistryIndex()
			groups, resources := test.discovery()
			require.NoError(t, registryIndex.Update(t.Context(), groups, resources))
			assert.ElementsMatch(t, test.want, registryIndex.GetDescriptors())
		})
	}
}

func TestRegistryIndex_GetPreferredVersions(t *testing.T) {
	tests := []struct {
		name      string
		discovery func() ([]*metav1.APIGroup, []*metav1.APIResourceList)
		want      resources.Descriptors
	}{
		{
			name:      "empty registry returns empty descriptors",
			discovery: getEmptyDiscovery,
			want:      resources.Descriptors{},
		},
		{
			name:      "registry with single version returns that version",
			discovery: getSingleVersionDiscovery,
			want: resources.Descriptors{
				{
					Kind:     "Dashboard",
					Plural:   "dashboards",
					Singular: "dashboard",
					GroupVersion: schema.GroupVersion{
						Group:   "dashboard.grafana.app",
						Version: "v1",
					},
				},
				{
					Kind:     "Folder",
					Plural:   "folders",
					Singular: "folder",
					GroupVersion: schema.GroupVersion{
						Group:   "folder.grafana.app",
						Version: "v1",
					},
				},
			},
		},
		{
			name:      "registry with multiple versions returns preferred versions",
			discovery: getMultipleVersionsDiscovery,
			want: resources.Descriptors{
				{
					Kind:     "Dashboard",
					Plural:   "dashboards",
					Singular: "dashboard",
					GroupVersion: schema.GroupVersion{
						Group:   "dashboard.grafana.app",
						Version: "v2",
					},
				},
			},
		},
		{
			name:      "registry with mixed versions returns preferred versions",
			discovery: getMixedVersionsDiscovery,
			want: resources.Descriptors{
				{
					Kind:     "Dashboard",
					Plural:   "dashboards",
					Singular: "dashboard",
					GroupVersion: schema.GroupVersion{
						Group:   "dashboard.grafana.app",
						Version: "v2",
					},
				},
				{
					Kind:     "Folder",
					Plural:   "folders",
					Singular: "folder",
					GroupVersion: schema.GroupVersion{
						Group:   "folder.grafana.app",
						Version: "v1",
					},
				},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			registryIndex := discovery.NewRegistryIndex()
			groups, resources := test.discovery()
			require.NoError(t, registryIndex.Update(t.Context(), groups, resources))
			assert.ElementsMatch(t, test.want, registryIndex.GetPreferredVersions())
		})
	}
}

func TestRegistryIndex_LookupPartialGVK(t *testing.T) {
	tests := []struct {
		name      string
		discovery func() ([]*metav1.APIGroup, []*metav1.APIResourceList)
		gvk       resources.PartialGVK
		want      resources.Descriptor
		wantOK    bool
	}{
		{
			name:      "lookup with empty GVK returns not found",
			discovery: getSingleVersionDiscovery,
			gvk:       resources.PartialGVK{},
			want:      resources.Descriptor{},
			wantOK:    false,
		},
		{
			name:      "lookup with non-existent resource returns not found",
			discovery: getSingleVersionDiscovery,
			gvk: resources.PartialGVK{
				Resource: "nonexistent",
			},
			want:   resources.Descriptor{},
			wantOK: false,
		},
		{
			name:      "lookup with existing resource returns descriptor",
			discovery: getSingleVersionDiscovery,
			gvk: resources.PartialGVK{
				Resource: "dashboards",
			},
			want: resources.Descriptor{
				Kind:     "Dashboard",
				Plural:   "dashboards",
				Singular: "dashboard",
				GroupVersion: schema.GroupVersion{
					Group:   "dashboard.grafana.app",
					Version: "v1",
				},
			},
			wantOK: true,
		},
		{
			name:      "lookup with non-existent group returns not found",
			discovery: getSingleVersionDiscovery,
			gvk: resources.PartialGVK{
				Resource: "dashboards",
				Group:    "v1alpha1",
			},
			want:   resources.Descriptor{},
			wantOK: false,
		},
		{
			name:      "lookup with resource and group returns descriptor",
			discovery: getSingleVersionDiscovery,
			gvk: resources.PartialGVK{
				Resource: "folders",
				Group:    "folder.grafana.app",
			},
			want: resources.Descriptor{
				Kind:     "Folder",
				Plural:   "folders",
				Singular: "folder",
				GroupVersion: schema.GroupVersion{
					Group:   "folder.grafana.app",
					Version: "v1",
				},
			},
			wantOK: true,
		},
		{
			name:      "lookup with resource, group and version returns descriptor",
			discovery: getMultipleVersionsDiscovery,
			gvk: resources.PartialGVK{
				Resource: "dashboards",
				Group:    "dashboard.grafana.app",
				Version:  "v1",
			},
			want: resources.Descriptor{
				Kind:     "Dashboard",
				Plural:   "dashboards",
				Singular: "dashboard",
				GroupVersion: schema.GroupVersion{
					Group:   "dashboard.grafana.app",
					Version: "v1",
				},
			},
			wantOK: true,
		},
		{
			name:      "lookup with resource and group returns preferred version",
			discovery: getMixedVersionsDiscovery,
			gvk: resources.PartialGVK{
				Resource: "dashboards",
				Group:    "dashboard.grafana.app",
			},
			want: resources.Descriptor{
				Kind:     "Dashboard",
				Plural:   "dashboards",
				Singular: "dashboard",
				GroupVersion: schema.GroupVersion{
					Group:   "dashboard.grafana.app",
					Version: "v2",
				},
			},
			wantOK: true,
		},
		{
			name:      "lookup with resource, group and specific version returns that version",
			discovery: getMixedVersionsDiscovery,
			gvk: resources.PartialGVK{
				Resource: "dashboards",
				Group:    "dashboard.grafana.app",
				Version:  "v1",
			},
			want: resources.Descriptor{
				Kind:     "Dashboard",
				Plural:   "dashboards",
				Singular: "dashboard",
				GroupVersion: schema.GroupVersion{
					Group:   "dashboard.grafana.app",
					Version: "v1",
				},
			},
			wantOK: true,
		},
		{
			name:      "version-only lookup skips candidate groups that do not serve that version",
			discovery: getVersionSkewDiscovery,
			gvk: resources.PartialGVK{
				Resource: "widgets",
				Version:  "v2",
			},
			want: resources.Descriptor{
				Kind:     "Widget",
				Plural:   "widgets",
				Singular: "widget",
				GroupVersion: schema.GroupVersion{
					Group:   "b.grafana.app",
					Version: "v2",
				},
			},
			wantOK: true,
		},
		{
			name:      "version-only lookup resolves to the first candidate group serving that version",
			discovery: getVersionSkewDiscovery,
			gvk: resources.PartialGVK{
				Resource: "widgets",
				Version:  "v1",
			},
			want: resources.Descriptor{
				Kind:     "Widget",
				Plural:   "widgets",
				Singular: "widget",
				GroupVersion: schema.GroupVersion{
					Group:   "a.grafana.app",
					Version: "v1",
				},
			},
			wantOK: true,
		},
		{
			name:      "bare lookup with shared plural resolves to the first candidate group's preferred version",
			discovery: getVersionSkewDiscovery,
			gvk: resources.PartialGVK{
				Resource: "widgets",
			},
			want: resources.Descriptor{
				Kind:     "Widget",
				Plural:   "widgets",
				Singular: "widget",
				GroupVersion: schema.GroupVersion{
					Group:   "a.grafana.app",
					Version: "v1",
				},
			},
			wantOK: true,
		},
		{
			name:      "version-only lookup with unserved version returns not found",
			discovery: getVersionSkewDiscovery,
			gvk: resources.PartialGVK{
				Resource: "widgets",
				Version:  "v3",
			},
			want:   resources.Descriptor{},
			wantOK: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			registryIndex := discovery.NewRegistryIndex()
			groups, resources := test.discovery()
			require.NoError(t, registryIndex.Update(t.Context(), groups, resources))

			actual, ok := registryIndex.LookupPartialGVK(test.gvk)
			assert.Equal(t, test.want, actual)
			assert.Equal(t, test.wantOK, ok)
		})
	}
}

func TestRegistryIndex_LookupAllVersionsForPartialGVK(t *testing.T) {
	tests := []struct {
		name      string
		discovery func() ([]*metav1.APIGroup, []*metav1.APIResourceList)
		gvk       resources.PartialGVK
		want      resources.Descriptors
		wantOK    bool
	}{
		{
			name:      "lookup with empty GVK returns not found",
			discovery: getSingleVersionDiscovery,
			gvk:       resources.PartialGVK{},
			want:      nil,
			wantOK:    false,
		},
		{
			name:      "lookup with non-existent resource returns not found",
			discovery: getSingleVersionDiscovery,
			gvk: resources.PartialGVK{
				Resource: "nonexistent",
			},
			want:   nil,
			wantOK: false,
		},
		{
			name:      "lookup with existing resource returns all versions",
			discovery: getMultipleVersionsDiscovery,
			gvk: resources.PartialGVK{
				Resource: "dashboards",
			},
			want: resources.Descriptors{
				{
					Kind:     "Dashboard",
					Plural:   "dashboards",
					Singular: "dashboard",
					GroupVersion: schema.GroupVersion{
						Group:   "dashboard.grafana.app",
						Version: "v1",
					},
				},
				{
					Kind:     "Dashboard",
					Plural:   "dashboards",
					Singular: "dashboard",
					GroupVersion: schema.GroupVersion{
						Group:   "dashboard.grafana.app",
						Version: "v2",
					},
				},
			},
			wantOK: true,
		},
		{
			name:      "lookup with resource and group returns all versions for that group",
			discovery: getMixedVersionsDiscovery,
			gvk: resources.PartialGVK{
				Resource: "dashboards",
				Group:    "dashboard.grafana.app",
			},
			want: resources.Descriptors{
				{
					Kind:     "Dashboard",
					Plural:   "dashboards",
					Singular: "dashboard",
					GroupVersion: schema.GroupVersion{
						Group:   "dashboard.grafana.app",
						Version: "v1",
					},
				},
				{
					Kind:     "Dashboard",
					Plural:   "dashboards",
					Singular: "dashboard",
					GroupVersion: schema.GroupVersion{
						Group:   "dashboard.grafana.app",
						Version: "v2",
					},
				},
			},
			wantOK: true,
		},
		{
			name:      "lookup with resource, group and version returns only that version",
			discovery: getMixedVersionsDiscovery,
			gvk: resources.PartialGVK{
				Resource: "dashboards",
				Group:    "dashboard.grafana.app",
				Version:  "v1",
			},
			want: resources.Descriptors{
				{
					Kind:     "Dashboard",
					Plural:   "dashboards",
					Singular: "dashboard",
					GroupVersion: schema.GroupVersion{
						Group:   "dashboard.grafana.app",
						Version: "v1",
					},
				},
			},
			wantOK: true,
		},
		{
			name:      "lookup with single version resource returns that version",
			discovery: getSingleVersionDiscovery,
			gvk: resources.PartialGVK{
				Resource: "dashboards",
			},
			want: resources.Descriptors{
				{
					Kind:     "Dashboard",
					Plural:   "dashboards",
					Singular: "dashboard",
					GroupVersion: schema.GroupVersion{
						Group:   "dashboard.grafana.app",
						Version: "v1",
					},
				},
			},
			wantOK: true,
		},
		{
			name:      "lookup with mixed discovery returns all versions from all groups",
			discovery: getMixedVersionsDiscovery,
			gvk: resources.PartialGVK{
				Resource: "dashboards",
			},
			want: resources.Descriptors{
				{
					Kind:     "Dashboard",
					Plural:   "dashboards",
					Singular: "dashboard",
					GroupVersion: schema.GroupVersion{
						Group:   "dashboard.grafana.app",
						Version: "v1",
					},
				},
				{
					Kind:     "Dashboard",
					Plural:   "dashboards",
					Singular: "dashboard",
					GroupVersion: schema.GroupVersion{
						Group:   "dashboard.grafana.app",
						Version: "v2",
					},
				},
			},
			wantOK: true,
		},
		{
			name:      "lookup with kind instead of resource returns all versions",
			discovery: getMultipleVersionsDiscovery,
			gvk: resources.PartialGVK{
				Resource: "Dashboard",
			},
			want: resources.Descriptors{
				{
					Kind:     "Dashboard",
					Plural:   "dashboards",
					Singular: "dashboard",
					GroupVersion: schema.GroupVersion{
						Group:   "dashboard.grafana.app",
						Version: "v1",
					},
				},
				{
					Kind:     "Dashboard",
					Plural:   "dashboards",
					Singular: "dashboard",
					GroupVersion: schema.GroupVersion{
						Group:   "dashboard.grafana.app",
						Version: "v2",
					},
				},
			},
			wantOK: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			registryIndex := discovery.NewRegistryIndex()
			groups, resources := test.discovery()
			require.NoError(t, registryIndex.Update(t.Context(), groups, resources))

			actual, ok := registryIndex.LookupAllVersionsForPartialGVK(test.gvk)
			assert.ElementsMatch(t, test.want, actual)
			assert.Equal(t, test.wantOK, ok)
		})
	}
}

func TestRegistryIndex_GroupAliases(t *testing.T) {
	canonical := resources.Descriptor{
		GroupVersion: schema.GroupVersion{Group: "current.alias-test.app", Version: "v1"},
		Kind:         "Widget", Singular: "widget", Plural: "widgets",
	}
	resources.RegisterGroupAliases(canonical.GroupVersionKind(), []string{"legacy.alias-test.app"})
	v2 := canonical
	v2.GroupVersion.Version = "v2"
	unrelated := canonical
	unrelated.Kind, unrelated.Singular, unrelated.Plural = "Other", "other", "others"
	index := discovery.NewRegistryIndex()
	for _, desc := range []resources.Descriptor{canonical, v2, unrelated} {
		index.RegisterStatic(desc, nil)
	}
	for _, tt := range []struct {
		name    string
		partial resources.PartialGVK
		want    resources.Descriptors
	}{
		{"short", resources.PartialGVK{Resource: "widgets", Group: "legacy"}, resources.Descriptors{canonical}},
		{"long", resources.PartialGVK{Resource: "widgets", Group: "legacy.alias-test.app"}, resources.Descriptors{canonical}},
		{"exact version", resources.PartialGVK{Resource: "widgets", Group: "legacy", Version: "v1"}, resources.Descriptors{canonical}},
		{"unaliased version", resources.PartialGVK{Resource: "widgets", Group: "legacy", Version: "v2"}, nil},
		{"unrelated kind", resources.PartialGVK{Resource: "others", Group: "legacy"}, nil},
		{"unrelated group", resources.PartialGVK{Resource: "widgets", Group: "unknown"}, nil},
		{"unqualified", resources.PartialGVK{Resource: "widgets"}, resources.Descriptors{canonical, v2}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := index.LookupAllVersionsForPartialGVK(tt.partial)
			require.Equal(t, len(tt.want) > 0, ok)
			assert.ElementsMatch(t, tt.want, got)
			preferred, ok := index.LookupPartialGVK(tt.partial)
			require.Equal(t, len(tt.want) > 0, ok)
			if ok {
				assert.Equal(t, canonical, preferred)
			}
		})
	}
	assert.Len(t, index.GetDescriptors(), 3)
}

func TestRegistryIndex_RegisterStatic(t *testing.T) {
	sloDesc := resources.Descriptor{
		GroupVersion: schema.GroupVersion{Group: "slo.ext.grafana.app", Version: "v1alpha1"},
		Kind:         "SLO",
		Singular:     "slo",
		Plural:       "slos",
	}

	t.Run("LookupPartialGVK resolves by alias", func(t *testing.T) {
		idx := discovery.NewRegistryIndex()
		idx.RegisterStatic(sloDesc, []string{"slo"})

		desc, ok := idx.LookupPartialGVK(resources.PartialGVK{Resource: "slo"})
		require.True(t, ok, "expected alias 'slo' to resolve")
		assert.Equal(t, sloDesc, desc)
	})

	t.Run("LookupPartialGVK resolves by kind", func(t *testing.T) {
		idx := discovery.NewRegistryIndex()
		idx.RegisterStatic(sloDesc, []string{"slo"})

		desc, ok := idx.LookupPartialGVK(resources.PartialGVK{Resource: "SLO"})
		require.True(t, ok, "expected kind 'SLO' to resolve")
		assert.Equal(t, sloDesc, desc)
	})

	t.Run("LookupPartialGVK resolves by plural", func(t *testing.T) {
		idx := discovery.NewRegistryIndex()
		idx.RegisterStatic(sloDesc, []string{"slo"})

		desc, ok := idx.LookupPartialGVK(resources.PartialGVK{Resource: "slos"})
		require.True(t, ok, "expected plural 'slos' to resolve")
		assert.Equal(t, sloDesc, desc)
	})

	t.Run("LookupPartialGVK resolves by short group", func(t *testing.T) {
		idx := discovery.NewRegistryIndex()
		idx.RegisterStatic(sloDesc, []string{"slo"})

		desc, ok := idx.LookupPartialGVK(resources.PartialGVK{
			Resource: "slo",
			Group:    "slo",
		})
		require.True(t, ok, "expected short group 'slo' to resolve")
		assert.Equal(t, sloDesc, desc)
	})

	t.Run("GetDescriptors includes static descriptors", func(t *testing.T) {
		idx := discovery.NewRegistryIndex()
		idx.RegisterStatic(sloDesc, []string{"slo"})

		descs := idx.GetDescriptors()
		assert.Contains(t, descs, sloDesc)
	})

	t.Run("GetPreferredVersions includes static descriptors", func(t *testing.T) {
		idx := discovery.NewRegistryIndex()
		idx.RegisterStatic(sloDesc, []string{"slo"})

		preferred := idx.GetPreferredVersions()
		assert.Contains(t, preferred, sloDesc)
	})

	t.Run("static and dynamic descriptors coexist", func(t *testing.T) {
		idx := discovery.NewRegistryIndex()

		// Register dynamic discovery first.
		groups, res := getSingleVersionDiscovery()
		require.NoError(t, idx.Update(t.Context(), groups, res))

		// Then register static.
		idx.RegisterStatic(sloDesc, []string{"slo"})

		// Native resource still resolves.
		dashDesc, ok := idx.LookupPartialGVK(resources.PartialGVK{Resource: "dashboards"})
		require.True(t, ok)
		assert.Equal(t, "Dashboard", dashDesc.Kind)

		// Static resource also resolves.
		sloFound, ok := idx.LookupPartialGVK(resources.PartialGVK{Resource: "slo"})
		require.True(t, ok)
		assert.Equal(t, "SLO", sloFound.Kind)
	})

	t.Run("version-aware lookup skips a static group that does not serve the version", func(t *testing.T) {
		idx := discovery.NewRegistryIndex()

		// Discovered group serves the plural at v0alpha1 only.
		groups := []*metav1.APIGroup{{
			Name: "rules.alerting.grafana.app",
			Versions: []metav1.GroupVersionForDiscovery{
				{GroupVersion: "rules.alerting.grafana.app/v0alpha1", Version: "v0alpha1"},
			},
			PreferredVersion: metav1.GroupVersionForDiscovery{
				GroupVersion: "rules.alerting.grafana.app/v0alpha1", Version: "v0alpha1",
			},
		}}
		res := []*metav1.APIResourceList{{
			GroupVersion: "rules.alerting.grafana.app/v0alpha1",
			APIResources: []metav1.APIResource{
				{Name: "alertrules", SingularName: "alertrule", Kind: "AlertRule", Namespaced: true},
			},
		}}
		require.NoError(t, idx.Update(t.Context(), groups, res))

		// Static descriptor claims the same plural under a synthetic group at v1alpha1.
		staticDesc := resources.Descriptor{
			GroupVersion: schema.GroupVersion{Group: "alerting.ext.grafana.app", Version: "v1alpha1"},
			Kind:         "AlertRule",
			Singular:     "alertrule",
			Plural:       "alertrules",
		}
		idx.RegisterStatic(staticDesc, nil)

		// A version-qualified lookup must resolve to the group that serves it,
		// not fail after committing to whichever candidate comes first.
		desc, ok := idx.LookupPartialGVK(resources.PartialGVK{Resource: "alertrules", Version: "v0alpha1"})
		require.True(t, ok, "expected v0alpha1 lookup to resolve to the discovered group")
		assert.Equal(t, "rules.alerting.grafana.app", desc.GroupVersion.Group)

		desc, ok = idx.LookupPartialGVK(resources.PartialGVK{Resource: "alertrules", Version: "v1alpha1"})
		require.True(t, ok, "expected v1alpha1 lookup to resolve to the static group")
		assert.Equal(t, "alerting.ext.grafana.app", desc.GroupVersion.Group)
	})

	t.Run("no regression for native resource lookup when no static registered", func(t *testing.T) {
		idx := discovery.NewRegistryIndex()
		groups, res := getSingleVersionDiscovery()
		require.NoError(t, idx.Update(t.Context(), groups, res))

		desc, ok := idx.LookupPartialGVK(resources.PartialGVK{Resource: "dashboards"})
		require.True(t, ok)
		assert.Equal(t, "Dashboard", desc.Kind)
	})
}

func TestRegistryIndex_LookupPreferredPerGroup(t *testing.T) {
	tests := []struct {
		name      string
		discovery func() ([]*metav1.APIGroup, []*metav1.APIResourceList)
		gvk       resources.PartialGVK
		want      resources.Descriptors
		wantOK    bool
	}{
		{
			name:      "no group returns preferred version from every group",
			discovery: getMultiGroupSameResourceDiscovery,
			gvk:       resources.PartialGVK{Resource: "datasource"},
			want: resources.Descriptors{
				{
					Kind:     "DataSource",
					Plural:   "datasources",
					Singular: "datasource",
					GroupVersion: schema.GroupVersion{
						Group:   "prometheus.datasource.grafana.app",
						Version: "v0alpha1",
					},
				},
				{
					Kind:     "DataSource",
					Plural:   "datasources",
					Singular: "datasource",
					GroupVersion: schema.GroupVersion{
						Group:   "loki.datasource.grafana.app",
						Version: "v0alpha1",
					},
				},
				{
					Kind:     "DataSource",
					Plural:   "datasources",
					Singular: "datasource",
					GroupVersion: schema.GroupVersion{
						Group:   "tempo.datasource.grafana.app",
						Version: "v0alpha1",
					},
				},
			},
			wantOK: true,
		},
		{
			name:      "with group returns only that group",
			discovery: getMultiGroupSameResourceDiscovery,
			gvk: resources.PartialGVK{
				Resource: "datasource",
				Group:    "loki.datasource.grafana.app",
			},
			want: resources.Descriptors{
				{
					Kind:     "DataSource",
					Plural:   "datasources",
					Singular: "datasource",
					GroupVersion: schema.GroupVersion{
						Group:   "loki.datasource.grafana.app",
						Version: "v0alpha1",
					},
				},
			},
			wantOK: true,
		},
		{
			name:      "single group resource returns one descriptor",
			discovery: getSingleVersionDiscovery,
			gvk:       resources.PartialGVK{Resource: "dashboard"},
			want: resources.Descriptors{
				{
					Kind:     "Dashboard",
					Plural:   "dashboards",
					Singular: "dashboard",
					GroupVersion: schema.GroupVersion{
						Group:   "dashboard.grafana.app",
						Version: "v1",
					},
				},
			},
			wantOK: true,
		},
		{
			name:      "multi-version single group returns preferred version only",
			discovery: getMultipleVersionsDiscovery,
			gvk:       resources.PartialGVK{Resource: "dashboard"},
			want: resources.Descriptors{
				{
					Kind:     "Dashboard",
					Plural:   "dashboards",
					Singular: "dashboard",
					GroupVersion: schema.GroupVersion{
						Group:   "dashboard.grafana.app",
						Version: "v2",
					},
				},
			},
			wantOK: true,
		},
		{
			name:      "non-existent resource returns not found",
			discovery: getSingleVersionDiscovery,
			gvk:       resources.PartialGVK{Resource: "nonexistent"},
			want:      nil,
			wantOK:    false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			registryIndex := discovery.NewRegistryIndex()
			groups, resources := test.discovery()
			require.NoError(t, registryIndex.Update(t.Context(), groups, resources))

			actual, ok := registryIndex.LookupPreferredPerGroup(test.gvk)
			assert.ElementsMatch(t, test.want, actual)
			assert.Equal(t, test.wantOK, ok)
		})
	}
}

func getEmptyDiscovery() ([]*metav1.APIGroup, []*metav1.APIResourceList) {
	return []*metav1.APIGroup{}, []*metav1.APIResourceList{}
}

func getSingleVersionDiscovery() ([]*metav1.APIGroup, []*metav1.APIResourceList) {
	groups := []*metav1.APIGroup{
		{
			Name: "dashboard.grafana.app",
			Versions: []metav1.GroupVersionForDiscovery{
				{
					GroupVersion: "dashboard.grafana.app/v1",
					Version:      "v1",
				},
			},
			PreferredVersion: metav1.GroupVersionForDiscovery{
				GroupVersion: "dashboard.grafana.app/v1",
				Version:      "v1",
			},
		},
		{
			Name: "folder.grafana.app",
			Versions: []metav1.GroupVersionForDiscovery{
				{
					GroupVersion: "folder.grafana.app/v1",
					Version:      "v1",
				},
			},
			PreferredVersion: metav1.GroupVersionForDiscovery{
				GroupVersion: "folder.grafana.app/v1",
				Version:      "v1",
			},
		},
	}

	resources := []*metav1.APIResourceList{
		{
			GroupVersion: "dashboard.grafana.app/v1",
			APIResources: []metav1.APIResource{
				{
					Name:         "dashboards",
					SingularName: "dashboard",
					Kind:         "Dashboard",
					Namespaced:   true,
				},
			},
		},
		{
			GroupVersion: "folder.grafana.app/v1",
			APIResources: []metav1.APIResource{
				{
					Name:         "folders",
					SingularName: "folder",
					Kind:         "Folder",
					Namespaced:   true,
				},
			},
		},
	}

	return groups, resources
}

func getMultipleVersionsDiscovery() ([]*metav1.APIGroup, []*metav1.APIResourceList) {
	groups := []*metav1.APIGroup{
		{
			Name: "dashboard.grafana.app",
			Versions: []metav1.GroupVersionForDiscovery{
				{
					GroupVersion: "dashboard.grafana.app/v1",
					Version:      "v1",
				},
				{
					GroupVersion: "dashboard.grafana.app/v2",
					Version:      "v2",
				},
			},
			PreferredVersion: metav1.GroupVersionForDiscovery{
				GroupVersion: "dashboard.grafana.app/v2",
				Version:      "v2",
			},
		},
	}

	resources := []*metav1.APIResourceList{
		{
			GroupVersion: "dashboard.grafana.app/v1",
			APIResources: []metav1.APIResource{
				{
					Name:         "dashboards",
					SingularName: "dashboard",
					Kind:         "Dashboard",
					Namespaced:   true,
				},
			},
		},
		{
			GroupVersion: "dashboard.grafana.app/v2",
			APIResources: []metav1.APIResource{
				{
					Name:         "dashboards",
					SingularName: "dashboard",
					Kind:         "Dashboard",
					Namespaced:   true,
				},
			},
		},
	}

	return groups, resources
}

func getMixedVersionsDiscovery() ([]*metav1.APIGroup, []*metav1.APIResourceList) {
	groups := []*metav1.APIGroup{
		{
			Name: "dashboard.grafana.app",
			Versions: []metav1.GroupVersionForDiscovery{
				{
					GroupVersion: "dashboard.grafana.app/v1",
					Version:      "v1",
				},
				{
					GroupVersion: "dashboard.grafana.app/v2",
					Version:      "v2",
				},
			},
			PreferredVersion: metav1.GroupVersionForDiscovery{
				GroupVersion: "dashboard.grafana.app/v2",
				Version:      "v2",
			},
		},
		{
			Name: "folder.grafana.app",
			Versions: []metav1.GroupVersionForDiscovery{
				{
					GroupVersion: "folder.grafana.app/v1",
					Version:      "v1",
				},
			},
			PreferredVersion: metav1.GroupVersionForDiscovery{
				GroupVersion: "folder.grafana.app/v1",
				Version:      "v1",
			},
		},
	}

	resources := []*metav1.APIResourceList{
		{
			GroupVersion: "dashboard.grafana.app/v1",
			APIResources: []metav1.APIResource{
				{
					Name:         "dashboards",
					SingularName: "dashboard",
					Kind:         "Dashboard",
					Namespaced:   true,
				},
			},
		},
		{
			GroupVersion: "dashboard.grafana.app/v2",
			APIResources: []metav1.APIResource{
				{
					Name:         "dashboards",
					SingularName: "dashboard",
					Kind:         "Dashboard",
					Namespaced:   true,
				},
			},
		},
		{
			GroupVersion: "folder.grafana.app/v1",
			APIResources: []metav1.APIResource{
				{
					Name:         "folders",
					SingularName: "folder",
					Kind:         "Folder",
					Namespaced:   true,
				},
			},
		},
	}

	return groups, resources
}

// getVersionSkewDiscovery returns two groups sharing the plural "widgets" where
// each group serves a different version: a.grafana.app only v1, b.grafana.app only v2.
func getVersionSkewDiscovery() ([]*metav1.APIGroup, []*metav1.APIResourceList) {
	groups := []*metav1.APIGroup{
		{
			Name: "a.grafana.app",
			Versions: []metav1.GroupVersionForDiscovery{
				{GroupVersion: "a.grafana.app/v1", Version: "v1"},
			},
			PreferredVersion: metav1.GroupVersionForDiscovery{
				GroupVersion: "a.grafana.app/v1", Version: "v1",
			},
		},
		{
			Name: "b.grafana.app",
			Versions: []metav1.GroupVersionForDiscovery{
				{GroupVersion: "b.grafana.app/v2", Version: "v2"},
			},
			PreferredVersion: metav1.GroupVersionForDiscovery{
				GroupVersion: "b.grafana.app/v2", Version: "v2",
			},
		},
	}

	resources := []*metav1.APIResourceList{
		{
			GroupVersion: "a.grafana.app/v1",
			APIResources: []metav1.APIResource{
				{Name: "widgets", SingularName: "widget", Kind: "Widget", Namespaced: true},
			},
		},
		{
			GroupVersion: "b.grafana.app/v2",
			APIResources: []metav1.APIResource{
				{Name: "widgets", SingularName: "widget", Kind: "Widget", Namespaced: true},
			},
		},
	}

	return groups, resources
}

// getMultiGroupSameResourceDiscovery simulates the datasource scenario where
// the same resource name ("datasource"/"datasources") appears across multiple
// API groups (one per datasource plugin type).
func getMultiGroupSameResourceDiscovery() ([]*metav1.APIGroup, []*metav1.APIResourceList) {
	groups := []*metav1.APIGroup{
		{
			Name: "prometheus.datasource.grafana.app",
			Versions: []metav1.GroupVersionForDiscovery{
				{GroupVersion: "prometheus.datasource.grafana.app/v0alpha1", Version: "v0alpha1"},
			},
			PreferredVersion: metav1.GroupVersionForDiscovery{
				GroupVersion: "prometheus.datasource.grafana.app/v0alpha1", Version: "v0alpha1",
			},
		},
		{
			Name: "loki.datasource.grafana.app",
			Versions: []metav1.GroupVersionForDiscovery{
				{GroupVersion: "loki.datasource.grafana.app/v0alpha1", Version: "v0alpha1"},
			},
			PreferredVersion: metav1.GroupVersionForDiscovery{
				GroupVersion: "loki.datasource.grafana.app/v0alpha1", Version: "v0alpha1",
			},
		},
		{
			Name: "tempo.datasource.grafana.app",
			Versions: []metav1.GroupVersionForDiscovery{
				{GroupVersion: "tempo.datasource.grafana.app/v0alpha1", Version: "v0alpha1"},
			},
			PreferredVersion: metav1.GroupVersionForDiscovery{
				GroupVersion: "tempo.datasource.grafana.app/v0alpha1", Version: "v0alpha1",
			},
		},
	}

	resources := []*metav1.APIResourceList{
		{
			GroupVersion: "prometheus.datasource.grafana.app/v0alpha1",
			APIResources: []metav1.APIResource{
				{Name: "datasources", SingularName: "datasource", Kind: "DataSource", Namespaced: true},
			},
		},
		{
			GroupVersion: "loki.datasource.grafana.app/v0alpha1",
			APIResources: []metav1.APIResource{
				{Name: "datasources", SingularName: "datasource", Kind: "DataSource", Namespaced: true},
			},
		},
		{
			GroupVersion: "tempo.datasource.grafana.app/v0alpha1",
			APIResources: []metav1.APIResource{
				{Name: "datasources", SingularName: "datasource", Kind: "DataSource", Namespaced: true},
			},
		},
	}

	return groups, resources
}

func assistantMixedVersionDiscovery() ([]*metav1.APIGroup, []*metav1.APIResourceList, resources.Descriptor) {
	page := resources.Descriptor{
		GroupVersion: schema.GroupVersion{Group: watcher.WatcherAPIGroup, Version: "v0alpha1"},
		Kind:         "Page", Singular: "page", Plural: "pages",
	}
	version := metav1.GroupVersionForDiscovery{GroupVersion: page.GroupVersion.String(), Version: page.GroupVersion.Version}
	groups := []*metav1.APIGroup{{Name: page.GroupVersion.Group, Versions: []metav1.GroupVersionForDiscovery{version}, PreferredVersion: version}}
	lists := []*metav1.APIResourceList{{
		GroupVersion: page.GroupVersion.String(),
		APIResources: []metav1.APIResource{{Name: page.Plural, SingularName: page.Singular, Kind: page.Kind, Namespaced: true}},
	}}
	return groups, lists, page
}

func TestRegistryIndex_StaticKindsOutsideNativePreferredVersion(t *testing.T) {
	idx := discovery.NewRegistryIndex()
	groups, lists, page := assistantMixedVersionDiscovery()
	require.NoError(t, idx.Update(t.Context(), groups, lists))
	watch := watcher.WatcherDescriptor()
	mcp := mcpserver.MCPServerDescriptor()
	idx.RegisterStatic(watch, nil)
	idx.RegisterStatic(mcp, nil)

	for _, want := range []resources.Descriptor{watch, mcp, page} {
		for _, resource := range []string{want.Kind, want.Singular, want.Plural} {
			for _, group := range []string{"", "assistant", watcher.WatcherAPIGroup} {
				t.Run(resource+"/"+group, func(t *testing.T) {
					gvk := resources.PartialGVK{Resource: resource, Group: group}
					desc, ok := idx.LookupPartialGVK(gvk)
					require.True(t, ok)
					assert.Equal(t, want, desc)
					descs, ok := idx.LookupPreferredPerGroup(gvk)
					require.True(t, ok)
					assert.Equal(t, resources.Descriptors{want}, descs)
				})
			}
		}
		gvk := resources.PartialGVK{Resource: want.Plural, Group: want.GroupVersion.Group, Version: want.GroupVersion.Version}
		desc, ok := idx.LookupPartialGVK(gvk)
		require.True(t, ok)
		assert.Equal(t, want, desc)
	}
	assert.ElementsMatch(t, resources.Descriptors{page, watch, mcp}, idx.GetPreferredVersions())

	for _, want := range []resources.Descriptor{watch, mcp} {
		for _, version := range []string{"v0alpha1", "v9"} {
			gvk := resources.PartialGVK{Resource: want.Plural, Group: want.GroupVersion.Group, Version: version}
			_, ok := idx.LookupPartialGVK(gvk)
			assert.False(t, ok, "an explicit unsupported version must not use a static fallback")
			_, ok = idx.LookupPreferredPerGroup(gvk)
			assert.False(t, ok)
			_, ok = idx.LookupAllVersionsForPartialGVK(gvk)
			assert.False(t, ok)
		}
	}
}

func TestRegistryIndex_StaticFallbackPreservesNativeKindPreference(t *testing.T) {
	idx := discovery.NewRegistryIndex()
	groups, lists, native := assistantMixedVersionDiscovery()
	require.NoError(t, idx.Update(t.Context(), groups, lists))
	alternate := native
	alternate.GroupVersion.Version = "v1alpha1"
	idx.RegisterStatic(alternate, nil)

	gvk := resources.PartialGVK{Resource: native.Plural}
	desc, ok := idx.LookupPartialGVK(gvk)
	require.True(t, ok)
	assert.Equal(t, native, desc)
	descs, ok := idx.LookupPreferredPerGroup(gvk)
	require.True(t, ok)
	assert.Equal(t, resources.Descriptors{native}, descs)
	assert.Equal(t, resources.Descriptors{native}, idx.GetPreferredVersions())

	gvk.Version = alternate.GroupVersion.Version
	desc, ok = idx.LookupPartialGVK(gvk)
	require.True(t, ok)
	assert.Equal(t, alternate, desc)
}

func TestRegistryIndex_StaticFallbackFirstRegistrationWins(t *testing.T) {
	idx := discovery.NewRegistryIndex()
	groups, lists, page := assistantMixedVersionDiscovery()
	require.NoError(t, idx.Update(t.Context(), groups, lists))
	first := watcher.WatcherDescriptor()
	second := first
	second.GroupVersion.Version = "v2alpha1"
	idx.RegisterStatic(first, nil)
	idx.RegisterStatic(second, nil)

	gvk := resources.PartialGVK{Resource: first.Plural}
	desc, ok := idx.LookupPartialGVK(gvk)
	require.True(t, ok)
	assert.Equal(t, first, desc)
	descs, ok := idx.LookupPreferredPerGroup(gvk)
	require.True(t, ok)
	assert.Equal(t, resources.Descriptors{first}, descs)
	assert.ElementsMatch(t, resources.Descriptors{page, first}, idx.GetPreferredVersions())

	gvk.Version = second.GroupVersion.Version
	desc, ok = idx.LookupPartialGVK(gvk)
	require.True(t, ok)
	assert.Equal(t, second, desc)
	gvk.Version = ""
	all, ok := idx.LookupAllVersionsForPartialGVK(gvk)
	require.True(t, ok)
	assert.ElementsMatch(t, resources.Descriptors{first, second}, all)
}

func TestRegistryIndex_QualifiedGroupPrecedence(t *testing.T) {
	for _, tt := range []struct {
		name        string
		group       string
		version     string
		descriptors resources.Descriptors
	}{
		{
			name: "unknown group does not match empty group", group: "unknown", version: "v1",
			descriptors: resources.Descriptors{
				{GroupVersion: schema.GroupVersion{Version: "v1"}, Kind: "Widget", Plural: "widgets"},
			},
		},
		{
			name: "known group does not fall through to another kind", group: "example.app", version: "v2",
			descriptors: resources.Descriptors{
				{GroupVersion: schema.GroupVersion{Group: "example.app", Version: "v1"}, Kind: "Widget", Plural: "widgets"},
				{GroupVersion: schema.GroupVersion{Group: "example.app", Version: "v2"}, Kind: "OtherWidget", Plural: "widgets"},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			index := discovery.NewRegistryIndex()
			for _, desc := range tt.descriptors {
				index.RegisterStatic(desc, nil)
			}
			partial := resources.PartialGVK{Resource: "widgets", Group: tt.group, Version: tt.version}
			_, ok := index.LookupPartialGVK(partial)
			assert.False(t, ok)
			_, ok = index.LookupAllVersionsForPartialGVK(partial)
			assert.False(t, ok)
		})
	}
}

func TestRegistryIndex_NonPreferredVersionFallback(t *testing.T) {
	// Group advertises v1alpha1, v1beta1, v1, and v2 with v2 preferred:
	// - Dashboard is in v1 and v2 (preferred v2 must win).
	// - LegacyWidget is only in v1 (unversioned lookup falls back to v1).
	// - PreviewItem is in v1alpha1 and v1beta1 (unversioned lookup deterministically picks v1beta1).
	groups := []*metav1.APIGroup{{
		Name: "beyond.grafana.app",
		Versions: []metav1.GroupVersionForDiscovery{
			{GroupVersion: "beyond.grafana.app/v1alpha1", Version: "v1alpha1"},
			{GroupVersion: "beyond.grafana.app/v1beta1", Version: "v1beta1"},
			{GroupVersion: "beyond.grafana.app/v1", Version: "v1"},
			{GroupVersion: "beyond.grafana.app/v2", Version: "v2"},
		},
		PreferredVersion: metav1.GroupVersionForDiscovery{
			GroupVersion: "beyond.grafana.app/v2", Version: "v2",
		},
	}}
	lists := []*metav1.APIResourceList{
		{
			GroupVersion: "beyond.grafana.app/v1alpha1",
			APIResources: []metav1.APIResource{
				{Name: "previewitems", SingularName: "previewitem", Kind: "PreviewItem", Namespaced: true},
			},
		},
		{
			GroupVersion: "beyond.grafana.app/v1beta1",
			APIResources: []metav1.APIResource{
				{Name: "previewitems", SingularName: "previewitem", Kind: "PreviewItem", Namespaced: true},
			},
		},
		{
			GroupVersion: "beyond.grafana.app/v1",
			APIResources: []metav1.APIResource{
				{Name: "dashboards", SingularName: "dashboard", Kind: "Dashboard", Namespaced: true},
				{Name: "legacywidgets", SingularName: "legacywidget", Kind: "LegacyWidget", Namespaced: true},
			},
		},
		{
			GroupVersion: "beyond.grafana.app/v2",
			APIResources: []metav1.APIResource{
				{Name: "dashboards", SingularName: "dashboard", Kind: "Dashboard", Namespaced: true},
			},
		},
	}

	dashboardV1 := resources.Descriptor{
		GroupVersion: schema.GroupVersion{Group: "beyond.grafana.app", Version: "v1"},
		Kind:         "Dashboard", Singular: "dashboard", Plural: "dashboards",
	}
	dashboardV2 := resources.Descriptor{
		GroupVersion: schema.GroupVersion{Group: "beyond.grafana.app", Version: "v2"},
		Kind:         "Dashboard", Singular: "dashboard", Plural: "dashboards",
	}
	legacyWidgetV1 := resources.Descriptor{
		GroupVersion: schema.GroupVersion{Group: "beyond.grafana.app", Version: "v1"},
		Kind:         "LegacyWidget", Singular: "legacywidget", Plural: "legacywidgets",
	}
	previewItemV1Alpha1 := resources.Descriptor{
		GroupVersion: schema.GroupVersion{Group: "beyond.grafana.app", Version: "v1alpha1"},
		Kind:         "PreviewItem", Singular: "previewitem", Plural: "previewitems",
	}
	previewItemV1Beta1 := resources.Descriptor{
		GroupVersion: schema.GroupVersion{Group: "beyond.grafana.app", Version: "v1beta1"},
		Kind:         "PreviewItem", Singular: "previewitem", Plural: "previewitems",
	}

	idx := discovery.NewRegistryIndex()
	require.NoError(t, idx.Update(t.Context(), groups, lists))

	for _, tt := range []struct {
		name   string
		gvk    resources.PartialGVK
		want   resources.Descriptor
		wantOK bool
	}{
		{
			name:   "unversioned lookup falls back to non-preferred v1",
			gvk:    resources.PartialGVK{Resource: "legacywidgets"},
			want:   legacyWidgetV1,
			wantOK: true,
		},
		{
			name:   "unversioned lookup with short group falls back to non-preferred v1",
			gvk:    resources.PartialGVK{Resource: "LegacyWidget", Group: "beyond"},
			want:   legacyWidgetV1,
			wantOK: true,
		},
		{
			name:   "unversioned lookup with long group falls back to non-preferred v1",
			gvk:    resources.PartialGVK{Resource: "legacywidget", Group: "beyond.grafana.app"},
			want:   legacyWidgetV1,
			wantOK: true,
		},
		{
			name:   "explicit v1 selector resolves legacy kind",
			gvk:    resources.PartialGVK{Resource: "legacywidgets", Group: "beyond.grafana.app", Version: "v1"},
			want:   legacyWidgetV1,
			wantOK: true,
		},
		{
			name:   "explicit v2 selector fails without fallback for v1-only kind",
			gvk:    resources.PartialGVK{Resource: "legacywidgets", Group: "beyond.grafana.app", Version: "v2"},
			wantOK: false,
		},
		{
			name:   "explicit v2 without group fails without fallback for v1-only kind",
			gvk:    resources.PartialGVK{Resource: "legacywidgets", Version: "v2"},
			wantOK: false,
		},
		{
			name:   "preferred v2 retains precedence over v1",
			gvk:    resources.PartialGVK{Resource: "dashboards", Group: "beyond.grafana.app"},
			want:   dashboardV2,
			wantOK: true,
		},
		{
			name:   "explicit v1 selector resolves non-preferred version of multi-version kind",
			gvk:    resources.PartialGVK{Resource: "dashboards", Group: "beyond.grafana.app", Version: "v1"},
			want:   dashboardV1,
			wantOK: true,
		},
		{
			name:   "multiple non-preferred versions resolve deterministically by Kubernetes version priority",
			gvk:    resources.PartialGVK{Resource: "previewitems", Group: "beyond.grafana.app"},
			want:   previewItemV1Beta1,
			wantOK: true,
		},
		{
			name:   "explicit v1alpha1 selector resolves lower-priority non-preferred version",
			gvk:    resources.PartialGVK{Resource: "previewitems", Group: "beyond.grafana.app", Version: "v1alpha1"},
			want:   previewItemV1Alpha1,
			wantOK: true,
		},
		{
			name:   "unavailable kind returns not found",
			gvk:    resources.PartialGVK{Resource: "nonexistent", Group: "beyond.grafana.app"},
			wantOK: false,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := idx.LookupPartialGVK(tt.gvk)
			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.want, got)

			perGroup, ok := idx.LookupPreferredPerGroup(tt.gvk)
			assert.Equal(t, tt.wantOK, ok)
			if tt.wantOK {
				assert.Equal(t, resources.Descriptors{tt.want}, perGroup)
			} else {
				assert.Nil(t, perGroup)
			}
		})
	}

	// GetPreferredVersions must stay consistent with single-resource resolution.
	assert.ElementsMatch(t, resources.Descriptors{
		dashboardV2,
		legacyWidgetV1,
		previewItemV1Beta1,
	}, idx.GetPreferredVersions())
}
