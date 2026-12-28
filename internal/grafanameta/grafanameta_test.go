package grafanameta_test

import (
	"testing"

	"github.com/grafana/gcx/internal/grafanameta"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestManagerProperties(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{}}
	obj.SetAnnotations(map[string]string{"grafana.app/repoName": "legacy"})
	acc, err := grafanameta.MetaAccessor(obj)
	require.NoError(t, err)

	// The older key still reads as a repo manager.
	got, ok := acc.GetManagerProperties()
	assert.True(t, ok)
	assert.Equal(t, grafanameta.ManagerProperties{Kind: grafanameta.ManagerKindRepo, Identity: "legacy"}, got)

	want := grafanameta.ManagerProperties{Kind: grafanameta.ManagerKindKubectl, Identity: "gcx", Suspended: true}
	acc.SetManagerProperties(want)
	got, ok = acc.GetManagerProperties()
	assert.True(t, ok)
	assert.Equal(t, want, got)
	// Written to the object itself, zero fields left out, the older key dropped.
	assert.Equal(t, map[string]string{
		grafanameta.AnnoKeyManagerKind:      "kubectl",
		grafanameta.AnnoKeyManagerIdentity:  "gcx",
		grafanameta.AnnoKeyManagerSuspended: "true",
	}, obj.GetAnnotations())

	acc.SetManagerProperties(grafanameta.ManagerProperties{})
	_, ok = acc.GetManagerProperties()
	assert.False(t, ok)
	assert.Empty(t, obj.GetAnnotations())

	obj.SetAnnotations(map[string]string{grafanameta.AnnoKeyManagerIdentity: "x", grafanameta.AnnoKeyManagerKind: "other"})
	got, _ = acc.GetManagerProperties()
	assert.Equal(t, grafanameta.ManagerKindUnknown, got.Kind)
}

func TestSourcePropertiesAndSpec(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"name": "n"}}}
	acc, err := grafanameta.MetaAccessor(obj)
	require.NoError(t, err)

	acc.SetSourceProperties(grafanameta.SourceProperties{Path: "a.yaml", TimestampMillis: 42})
	assert.Equal(t, map[string]string{
		grafanameta.AnnoKeySourcePath:      "a.yaml",
		grafanameta.AnnoKeySourceTimestamp: "42",
	}, obj.GetAnnotations())

	assert.Equal(t, "n", acc.FindTitle("default"))
	require.NoError(t, unstructured.SetNestedField(obj.Object, "t", "spec", "title"))
	assert.Equal(t, "t", acc.FindTitle("default"))

	_, err = acc.GetStatus()
	require.Error(t, err)
	_, err = grafanameta.MetaAccessor(nil)
	require.Error(t, err)
}

func TestGrantCreatorPermissions(t *testing.T) {
	const key = "grafana.app/grant-permissions"
	mk := func(apiVersion, kind string, annos map[string]any) *unstructured.Unstructured {
		meta := map[string]any{"name": "x"}
		if annos != nil {
			meta["annotations"] = annos
		}
		return &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": meta}}
	}
	tests := []struct {
		name    string
		obj     *unstructured.Unstructured
		want    string
		wantSet bool
	}{
		{"dashboard", mk("dashboard.grafana.app/v1", "Dashboard", nil), "default", true},
		{"folder", mk("folder.grafana.app/v1beta1", "Folder", nil), "default", true},
		{"library panel", mk("dashboard.grafana.app/v1", "LibraryPanel", nil), "", false},
		{"snapshot", mk("dashboard.grafana.app/v1", "Snapshot", nil), "", false},
		{"other group", mk("other.grafana.app/v1", "Dashboard", nil), "", false},
		{"preset empty kept", mk("dashboard.grafana.app/v1", "Dashboard", map[string]any{key: ""}), "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			grafanameta.GrantCreatorPermissions(tt.obj)
			got, ok := tt.obj.GetAnnotations()[key]
			if ok != tt.wantSet || got != tt.want {
				t.Fatalf("annotation = %q (present=%v), want %q (present=%v)", got, ok, tt.want, tt.wantSet)
			}
		})
	}
}

func TestMarkDraft(t *testing.T) {
	const key = "grafana.app/lifecycle"
	mk := func(apiVersion, kind string, labels map[string]any) *unstructured.Unstructured {
		meta := map[string]any{"name": "x"}
		if labels != nil {
			meta["labels"] = labels
		}
		return &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": meta}}
	}
	tests := []struct {
		name    string
		obj     *unstructured.Unstructured
		wantErr bool
	}{
		{"dashboard without labels", mk("dashboard.grafana.app/v1", "Dashboard", nil), false},
		{"dashboard v2 keeps other labels", mk("dashboard.grafana.app/v2", "Dashboard", map[string]any{"team": "a"}), false},
		{"preset draft kept", mk("dashboard.grafana.app/v1", "Dashboard", map[string]any{key: "draft"}), false},
		{"preset other value rejected", mk("dashboard.grafana.app/v1", "Dashboard", map[string]any{key: ""}), true},
		{"folder", mk("folder.grafana.app/v1beta1", "Folder", nil), true},
		{"library panel", mk("dashboard.grafana.app/v1", "LibraryPanel", nil), true},
		{"other group", mk("other.grafana.app/v1", "Dashboard", nil), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := tt.obj.GetLabels()
			err := grafanameta.MarkDraft(tt.obj)
			if tt.wantErr {
				require.Error(t, err)
				assert.Equal(t, before, tt.obj.GetLabels(), "labels must not change on error")
				return
			}
			require.NoError(t, err)
			assert.True(t, grafanameta.IsDraft(tt.obj))
			for k, v := range before {
				if k != key {
					assert.Equal(t, v, tt.obj.GetLabels()[k], "label %q must be kept", k)
				}
			}
		})
	}
}
