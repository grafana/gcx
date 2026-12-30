package azure_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/datasources/onboard/azure"
)

func TestClientCredentialsSource(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.URL.Path != "/"+tenantID+"/oauth2/v2.0/token" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if r.Form.Get("grant_type") != "client_credentials" || r.Form.Get("client_id") != appClientID ||
			r.Form.Get("scope") != "https://management.azure.com/.default" || r.Form.Get("client_secret") != "fake-client-secret-value" {
			t.Errorf("unexpected form %v", r.Form)
		}
		writeJSON(w, map[string]string{"access_token": "sa-token"})
	}))
	t.Cleanup(srv.Close)
	src := azure.ClientCredentialsSource{HTTP: srv.Client(), LoginURL: srv.URL}
	token, err := src.Token(context.Background(), tenantID, appClientID, azure.SecretValue("fake-client-secret-value"))
	if err != nil || token != "sa-token" {
		t.Fatalf("token %q err %v", token, err)
	}
}

func TestClientCredentialsSourceErrors(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid_client","error_description":"echoed-secret-detail"}`))
	}))
	t.Cleanup(srv.Close)
	src := azure.ClientCredentialsSource{HTTP: srv.Client(), LoginURL: srv.URL}
	_, err := src.Token(context.Background(), tenantID, appClientID, azure.SecretValue("fake-client-secret-value"))
	if err == nil || !strings.Contains(err.Error(), "invalid_client") || strings.Contains(err.Error(), "echoed-secret-detail") || strings.Contains(err.Error(), "fake-client-secret-value") {
		t.Errorf("error should carry only the OAuth error code, got %v", err)
	}
	if _, err := src.Token(context.Background(), "../x", appClientID, "s"); err == nil {
		t.Error("an invalid tenant must be refused before any request")
	}
}
