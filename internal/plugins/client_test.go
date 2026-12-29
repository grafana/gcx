package plugins_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/plugins"
	"k8s.io/client-go/rest"
)

func newClient(t *testing.T, handler http.Handler) *plugins.Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	c, err := plugins.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}})
	if err != nil {
		t.Fatalf("failed to create plugins client: %v", err)
	}
	return c
}

func TestIsInstalled_True(t *testing.T) {
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/plugins/grafana-azure-data-explorer-datasource/settings" {
			t.Fatalf("unexpected path %q", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"id":"grafana-azure-data-explorer-datasource","enabled":true,"info":{"version":"5.0.0"}}`))
	}))

	ok, err := c.IsInstalled(context.Background(), "grafana-azure-data-explorer-datasource")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !ok {
		t.Fatal("expected plugin to be reported installed")
	}
}

func TestIsInstalled_FalseOn404(t *testing.T) {
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Plugin not found"}`))
	}))

	ok, err := c.IsInstalled(context.Background(), "missing-plugin")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ok {
		t.Fatal("expected plugin to be reported not installed")
	}
}

func TestGet_ErrorOnNon200(t *testing.T) {
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"forbidden"}`))
	}))

	_, err := c.Get(context.Background(), "x")
	apiErr, ok := errors.AsType[*plugins.APIError](err)
	if !ok {
		t.Fatalf("expected *plugins.APIError, got %T (%v)", err, err)
	}
	if apiErr.HTTPStatusCode() != http.StatusForbidden || apiErr.APIUserMessage() != "forbidden" {
		t.Fatalf("got status %d message %q, want 403 %q", apiErr.HTTPStatusCode(), apiErr.APIUserMessage(), "forbidden")
	}
}

func TestInstall(t *testing.T) {
	var called bool
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if r.Method != http.MethodPost {
			t.Fatalf("expected POST, got %s", r.Method)
		}
		if r.URL.Path != "/api/plugins/grafana-azure-data-explorer-datasource/install" {
			t.Fatalf("unexpected path %q", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	}))

	if err := c.Install(context.Background(), "grafana-azure-data-explorer-datasource", ""); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !called {
		t.Fatal("expected install endpoint to be called")
	}
}

func TestInstall_ErrorSurfaced(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		body        string
		wantMessage string
	}{
		{"json message", http.StatusForbidden, `{"message":"permission denied"}`, "permission denied"},
		{"json error field", http.StatusInternalServerError, `{"error":"license required"}`, "license required"},
		{"message wins over error", http.StatusBadRequest, `{"message":"m","error":"e"}`, "m"},
		{"plain text body", http.StatusBadGateway, "  upstream down \n", "upstream down"},
		{"empty body", http.StatusForbidden, "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))

			err := c.Install(context.Background(), "grafana-azurecosmosdb-datasource", "")
			apiErr, ok := errors.AsType[*plugins.APIError](err)
			if !ok {
				t.Fatalf("expected *plugins.APIError, got %T (%v)", err, err)
			}
			if apiErr.HTTPStatusCode() != tc.status {
				t.Fatalf("status = %d, want %d", apiErr.HTTPStatusCode(), tc.status)
			}
			if apiErr.APIUserMessage() != tc.wantMessage {
				t.Fatalf("message = %q, want %q", apiErr.APIUserMessage(), tc.wantMessage)
			}
			if apiErr.APIServiceName() != "Plugins" {
				t.Fatalf("service = %q, want Plugins", apiErr.APIServiceName())
			}
			if !strings.Contains(err.Error(), `install plugin "grafana-azurecosmosdb-datasource"`) {
				t.Fatalf("error should name the operation and plugin, got %q", err.Error())
			}
		})
	}
}

func TestGet_NotFoundStaysErrNotInstalled(t *testing.T) {
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Plugin not found"}`))
	}))

	if _, err := c.Get(context.Background(), "x"); !errors.Is(err, plugins.ErrNotInstalled) {
		t.Fatalf("404 must stay ErrNotInstalled, got %v", err)
	}
}
