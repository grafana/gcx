package azure

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDiscover(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Route based on path
		if r.URL.Path == "/subscriptions/sub-uuid" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"displayName": "My Subscription"}`)
		} else if r.URL.Path == "/subscriptions/sub-uuid/providers/Microsoft.Insights" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"registrationState": "Registered"}`)
		} else if r.URL.Path == "/subscriptions/sub-uuid/providers/Microsoft.OperationalInsights" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"registrationState": "Registered"}`)
		} else if r.URL.Path == "/subscriptions/sub-uuid/providers/Microsoft.OperationalInsights/workspaces" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"value": [{"id": "ws1"}, {"id": "ws2"}]}`)
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	cred, err := ParseServicePrincipalCredential([]byte(`{
		"tenantId": "tenant-uuid",
		"clientId": "client-uuid",
		"clientSecret": "secret",
		"subscriptionId": "sub-uuid",
		"type": "servicePrincipal"
	}`))
	require.NoError(t, err)

	// Mock the ARM base URL
	oldBaseURL := armBaseURL
	armBaseURL = server.URL
	defer func() { armBaseURL = oldBaseURL }()

	discovery, err := Discover(context.Background(), server.Client(), cred, nil)
	require.NoError(t, err)
	assert.Equal(t, "sub-uuid", discovery.SubscriptionID)
	assert.Equal(t, "My Subscription", discovery.SubscriptionName)
	assert.True(t, discovery.AzureMonitorAvailable)
	assert.True(t, discovery.LogAnalyticsAvailable)
	assert.Equal(t, 2, discovery.WorkspaceCount)
}

func TestListSubscriptions(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/subscriptions" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{
				"value": [
					{
						"id": "/subscriptions/sub-1",
						"subscriptionId": "sub-1",
						"tenantId": "tenant-uuid",
						"name": "Subscription 1",
						"state": "Enabled"
					},
					{
						"id": "/subscriptions/sub-2",
						"subscriptionId": "sub-2",
						"tenantId": "tenant-uuid",
						"name": "Subscription 2",
						"state": "Enabled"
					}
				]
			}`)
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	oldBaseURL := armBaseURL
	armBaseURL = server.URL
	defer func() { armBaseURL = oldBaseURL }()

	subs, err := ListSubscriptions(context.Background(), server.Client())
	require.NoError(t, err)
	require.Len(t, subs, 2)
	
	assert.Equal(t, "sub-1", subs[0].SubscriptionID)
	assert.Equal(t, "Subscription 1", subs[0].DisplayName)
	assert.Equal(t, "sub-2", subs[1].SubscriptionID)
	assert.Equal(t, "Subscription 2", subs[1].DisplayName)
}

func TestListSubscriptionsError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"error": {"code": "InvalidAuthenticationToken"}}`)
	}))
	defer server.Close()

	oldBaseURL := armBaseURL
	armBaseURL = server.URL
	defer func() { armBaseURL = oldBaseURL }()

	_, err := ListSubscriptions(context.Background(), server.Client())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "API error")
}
