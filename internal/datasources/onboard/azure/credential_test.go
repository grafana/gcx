package azure

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	dsclient "github.com/grafana/gcx/internal/datasources"
)

func TestParseServicePrincipalCredential(t *testing.T) {
	t.Run("valid credential", func(t *testing.T) {
		data := []byte(`{
			"tenantId": "tenant-uuid",
			"clientId": "client-uuid",
			"clientSecret": "secret-value",
			"subscriptionId": "sub-uuid",
			"type": "servicePrincipal"
		}`)
		cred, err := ParseServicePrincipalCredential(data)
		require.NoError(t, err)
		assert.Equal(t, "tenant-uuid", cred.TenantID())
		assert.Equal(t, "client-uuid", cred.Identity()[:len("client-uuid")])
		assert.Equal(t, "sub-uuid", cred.SubscriptionID())
	})

	t.Run("missing tenantId", func(t *testing.T) {
		data := []byte(`{
			"clientId": "client-uuid",
			"clientSecret": "secret-value"
		}`)
		_, err := ParseServicePrincipalCredential(data)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "tenantId")
	})

	t.Run("missing clientId", func(t *testing.T) {
		data := []byte(`{
			"tenantId": "tenant-uuid",
			"clientSecret": "secret-value"
		}`)
		_, err := ParseServicePrincipalCredential(data)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "clientId")
	})

	t.Run("missing clientSecret", func(t *testing.T) {
		data := []byte(`{
			"tenantId": "tenant-uuid",
			"clientId": "client-uuid"
		}`)
		_, err := ParseServicePrincipalCredential(data)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "clientSecret")
	})

	t.Run("invalid JSON", func(t *testing.T) {
		data := []byte(`{not valid json}`)
		_, err := ParseServicePrincipalCredential(data)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not valid JSON")
	})

	t.Run("wrong type", func(t *testing.T) {
		data := []byte(`{
			"tenantId": "tenant-uuid",
			"clientId": "client-uuid",
			"clientSecret": "secret-value",
			"type": "wrongType"
		}`)
		_, err := ParseServicePrincipalCredential(data)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "wrong")
	})
}

func TestServicePrincipalCredentialIdentity(t *testing.T) {
	cred, _ := ParseServicePrincipalCredential([]byte(`{
		"tenantId": "tenant-uuid",
		"clientId": "client-uuid",
		"clientSecret": "secret"
	}`))
	assert.Equal(t, "client-uuid@tenant-uuid", cred.Identity())
}

func TestServicePrincipalCredentialOwns(t *testing.T) {
	cred, _ := ParseServicePrincipalCredential([]byte(`{
		"tenantId": "tenant-uuid",
		"clientId": "client-uuid",
		"clientSecret": "secret"
	}`))

	t.Run("owns datasource with same credentials", func(t *testing.T) {
		ds := &dsclient.Datasource{
			JSONData: map[string]any{
				"clientId": "client-uuid",
				"tenantId": "tenant-uuid",
			},
		}
		assert.True(t, cred.Owns(ds))
	})

	t.Run("does not own datasource with different clientId", func(t *testing.T) {
		ds := &dsclient.Datasource{
			JSONData: map[string]any{
				"clientId": "different-uuid",
				"tenantId": "tenant-uuid",
			},
		}
		assert.False(t, cred.Owns(ds))
	})

	t.Run("does not own datasource with no JSONData", func(t *testing.T) {
		ds := &dsclient.Datasource{}
		assert.False(t, cred.Owns(ds))
	})
}

func TestServicePrincipalCredentialHTTPClient(t *testing.T) {
	t.Run("successful token fetch", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "POST", r.Method)
			require.NoError(t, r.ParseForm())
			
			assert.Equal(t, "client-uuid", r.Form.Get("client_id"))
			assert.Equal(t, "secret-value", r.Form.Get("client_secret"))
			assert.Equal(t, "client_credentials", r.Form.Get("grant_type"))
			assert.Equal(t, armScope, r.Form.Get("scope"))

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{
				"access_token": "mock-token-abc123",
				"token_type": "Bearer",
				"expires_in": 3600
			}`))
		}))
		defer server.Close()

		cred, _ := ParseServicePrincipalCredential([]byte(`{
			"tenantId": "tenant-uuid",
			"clientId": "client-uuid",
			"clientSecret": "secret-value"
		}`))

		oldEndpointFmt := defaultTokenEndpoint
		defaultTokenEndpoint = server.URL + "/%s/oauth2/v2.0/token"
		defer func() { defaultTokenEndpoint = oldEndpointFmt }()

		client, err := cred.HTTPClient(context.Background(), http.DefaultClient)
		require.NoError(t, err)
		assert.NotNil(t, client)
	})

	t.Run("token endpoint error", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{
				"error": "invalid_client",
				"error_description": "Client authentication failed"
			}`))
		}))
		defer server.Close()

		cred, _ := ParseServicePrincipalCredential([]byte(`{
			"tenantId": "tenant-uuid",
			"clientId": "invalid-client",
			"clientSecret": "wrong-secret"
		}`))

		oldEndpointFmt := defaultTokenEndpoint
		defaultTokenEndpoint = server.URL + "/%s/oauth2/v2.0/token"
		defer func() { defaultTokenEndpoint = oldEndpointFmt }()

		_, err := cred.HTTPClient(context.Background(), http.DefaultClient)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid_client")
	})
}

func TestServicePrincipalCredentialApply(t *testing.T) {
	cred, _ := ParseServicePrincipalCredential([]byte(`{
		"tenantId": "tenant-uuid",
		"clientId": "client-uuid",
		"clientSecret": "secret-value",
		"subscriptionId": "sub-uuid"
	}`))

	manifest := &dsclient.DataSourceManifest{}
	cred.Apply(manifest)

	// Check JSON data
	require.NotNil(t, manifest.Spec.JSONData)
	assert.Equal(t, "servicePrincipal", manifest.Spec.JSONData["authenticationType"])
	assert.Equal(t, "client-uuid", manifest.Spec.JSONData["clientId"])
	assert.Equal(t, "tenant-uuid", manifest.Spec.JSONData["tenantId"])
	assert.Equal(t, "sub-uuid", manifest.Spec.JSONData["subscriptionId"])

	// Check secure values
	require.NotNil(t, manifest.Secure)
	assert.Equal(t, dsclient.SecureValue{Create: "secret-value"}, manifest.Secure["clientSecret"])
}
