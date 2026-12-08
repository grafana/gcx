package dashboards_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/dashboards"
	"github.com/grafana/gcx/internal/resources"
	"github.com/grafana/gcx/internal/resources/dynamic"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
)

type fakeSettingGetter struct {
	obj      *unstructured.Unstructured
	err      error
	gotDesc  resources.Descriptor
	gotName  string
	deadline bool
}

func (f *fakeSettingGetter) Get(ctx context.Context, desc resources.Descriptor, name string, _ metav1.GetOptions) (*unstructured.Unstructured, error) {
	f.gotDesc, f.gotName = desc, name
	_, f.deadline = ctx.Deadline()
	return f.obj, f.err
}

func lifecycleSetting(spec map[string]any) *unstructured.Unstructured {
	obj := map[string]any{
		"apiVersion": "dashboardlifecycle.grafana.app/v0alpha1",
		"kind":       "LifecycleSetting",
		"metadata":   map[string]any{"name": "default"},
	}
	if spec != nil {
		obj["spec"] = spec
	}
	return &unstructured.Unstructured{Object: obj}
}

func TestDraftModeEnabled(t *testing.T) {
	gr := schema.GroupResource{Group: "dashboardlifecycle.grafana.app", Resource: "lifecyclesettings"}
	tests := []struct {
		name   string
		getter *fakeSettingGetter
		want   bool
	}{
		{"on", &fakeSettingGetter{obj: lifecycleSetting(map[string]any{"draftMode": true})}, true},
		{"off", &fakeSettingGetter{obj: lifecycleSetting(map[string]any{"draftMode": false})}, false},
		{"empty spec", &fakeSettingGetter{obj: lifecycleSetting(map[string]any{})}, false},
		{"no spec", &fakeSettingGetter{obj: lifecycleSetting(nil)}, false},
		{"wrong type", &fakeSettingGetter{obj: lifecycleSetting(map[string]any{"draftMode": "true"})}, false},
		{"not found", &fakeSettingGetter{err: dynamic.ParseStatusError(apierrors.NewNotFound(gr, "default"))}, false},
		{"forbidden", &fakeSettingGetter{err: dynamic.ParseStatusError(apierrors.NewForbidden(gr, "default", errors.New("draft dashboards are not enabled")))}, false},
		{"other error", &fakeSettingGetter{err: errors.New("connection refused")}, false},
		{"timeout", &fakeSettingGetter{err: context.DeadlineExceeded}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, dashboards.DraftModeEnabled(context.Background(), tt.getter))
			assert.Equal(t, dashboards.LifecycleSettingDescriptor, tt.getter.gotDesc)
			assert.Equal(t, "default", tt.getter.gotName)
			assert.True(t, tt.getter.deadline, "the setting read must be bounded by a timeout")
		})
	}
}

// TestDraftModeEnabled_HTTP checks the exact request path through the real
// dynamic client, and that a 404 (OSS or unlicensed stack) reads as off.
func TestDraftModeEnabled_HTTP(t *testing.T) {
	const wantPath = "/apis/dashboardlifecycle.grafana.app/v0alpha1/namespaces/stacks-12345/lifecyclesettings/default"
	tests := []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"on", http.StatusOK, `{"apiVersion":"dashboardlifecycle.grafana.app/v0alpha1","kind":"LifecycleSetting","metadata":{"name":"default"},"spec":{"draftMode":true}}`, true},
		{"off", http.StatusOK, `{"apiVersion":"dashboardlifecycle.grafana.app/v0alpha1","kind":"LifecycleSetting","metadata":{"name":"default"},"spec":{"draftMode":false}}`, false},
		{"api not served", http.StatusNotFound, `404 page not found`, false},
		{"feature off", http.StatusForbidden, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403,"message":"draft dashboards are not enabled"}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotPath, gotMethod string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath, gotMethod = r.URL.Path, r.Method
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			t.Cleanup(srv.Close)

			client, err := dynamic.NewDefaultNamespacedClient(config.NamespacedRESTConfig{Config: rest.Config{Host: srv.URL}, Namespace: "stacks-12345"})
			require.NoError(t, err)

			assert.Equal(t, tt.want, dashboards.DraftModeEnabled(context.Background(), client))
			assert.Equal(t, http.MethodGet, gotMethod)
			assert.Equal(t, wantPath, gotPath)
		})
	}
}
