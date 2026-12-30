package kg

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

func sampleClient(t *testing.T, body string) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/v1/search/sample") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	c, err := NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}, Namespace: "stack-123"})
	require.NoError(t, err)
	return c
}

func TestInspectScopeHintSkipsRequestedScope(t *testing.T) {
	// The stored env is a number. A retry with its text form is the scope
	// that just failed, so suggesting it would loop.
	c := sampleClient(t, `{"entities":[{"type":"Service","name":"a","scope":{"env":1797494140487,"namespace":"pulse"}}]}`)
	got := inspectScopeHint(t.Context(), c, "Service", "a", map[string]string{"env": "1797494140487", "namespace": "pulse"}, 0, 1)
	assert.NotContains(t, got, "gcx kg entities inspect")
	assert.Contains(t, got, "Search finds Service/a in this scope")
	assert.Contains(t, got, "This can happen when a scope value is not text, such as a number.")
	assert.NotContains(t, got, "This happens when")
	assert.Contains(t, got, "gcx kg entities list --type Service --property name=a")
}

func TestInspectScopeHintNoMatch(t *testing.T) {
	c := sampleClient(t, `{"entities":[]}`)
	assert.Empty(t, inspectScopeHint(t.Context(), c, "Service", "a", nil, 0, 1))
}

func TestInspectScopeHintListsOtherScopes(t *testing.T) {
	c := sampleClient(t, `{"entities":[
		{"type":"Service","name":"a","scope":{"env":"prod","namespace":"ns1"}},
		{"type":"Service","name":"a","scope":{"env":"dev","namespace":"ns1"}}
	]}`)
	got := inspectScopeHint(t.Context(), c, "Service", "a", map[string]string{"env": "prod", "namespace": "ns1"}, 0, 1)
	assert.Equal(t, "Found 1 matching Service entry in other scopes — retry with:\n  gcx kg entities inspect Service--a --env dev --namespace ns1", got)
}

func TestInspectScopeHintStaysNeutralForTextScope(t *testing.T) {
	// Every scope value is text, so a non-text value cannot explain the missing summary.
	c := sampleClient(t, `{"entities":[{"type":"Service","name":"a","scope":{"env":"prod","namespace":"ns1"}}]}`)
	got := inspectScopeHint(t.Context(), c, "Service", "a", map[string]string{"env": "prod", "namespace": "ns1"}, 0, 1)
	assert.Contains(t, got, "Search finds Service/a in this scope, but the server returns no summary for it.")
	assert.NotContains(t, got, "not text")
	assert.Contains(t, got, "gcx kg entities list --type Service --property name=a")
}

func TestInspectScopeHintStaysNeutralForEmptyScope(t *testing.T) {
	c := sampleClient(t, `{"entities":[{"type":"Service","name":"a","scope":{}}]}`)
	got := inspectScopeHint(t.Context(), c, "Service", "a", map[string]string{}, 0, 1)
	assert.NotContains(t, got, "not text")
	assert.Contains(t, got, "gcx kg entities list --type Service --property name=a")
}

func TestInspectScopeHintNamesABooleanScopeValue(t *testing.T) {
	c := sampleClient(t, `{"entities":[{"type":"Service","name":"a","scope":{"env":true}}]}`)
	got := inspectScopeHint(t.Context(), c, "Service", "a", map[string]string{"env": "true"}, 0, 1)
	assert.Contains(t, got, "This can happen when a scope value is not text")
}
