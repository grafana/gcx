package onboard

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExtractAzError(t *testing.T) {
	t.Run("extracts ERROR line", func(t *testing.T) {
		output := `Some output
ERROR: InvalidAuthenticationToken: Authentication failed
More output`
		msg := extractAzError(output)
		assert.Contains(t, msg, "InvalidAuthenticationToken")
	})

	t.Run("extracts error line", func(t *testing.T) {
		output := `error: Subscription not found`
		msg := extractAzError(output)
		assert.Contains(t, msg, "not found")
	})

	t.Run("empty output", func(t *testing.T) {
		msg := extractAzError("")
		assert.Contains(t, msg, "Unknown")
	})

	t.Run("no error marker", func(t *testing.T) {
		output := "some output"
		msg := extractAzError(output)
		assert.Equal(t, "some output", msg)
	})
}

func TestAzureExecutor_GetActiveAccount(t *testing.T) {
	ctx := context.Background()
	executor := &AzureExecutor{
		ctx:    ctx,
		stderr: io.Discard,
		execCommand: func(ctx context.Context, name string, args ...string) (string, error) {
			return `{
				"id": "/subscriptions/sub-uuid-123",
				"tenantId": "tenant-uuid-456",
				"name": "My Subscription",
				"state": "Enabled",
				"user": {
					"name": "user@example.com",
					"type": "user"
				}
			}`, nil
		},
	}

	account, err := executor.GetActiveAccount()
	require.NoError(t, err)
	assert.Equal(t, "tenant-uuid-456", account.TenantID)
	assert.Equal(t, "/subscriptions/sub-uuid-123", account.SubscriptionID)
	assert.Equal(t, "My Subscription", account.Name)
	assert.Equal(t, "user@example.com", account.User)
}

func TestAzureExecutor_CreateClientSecret(t *testing.T) {
	ctx := context.Background()
	executor := &AzureExecutor{
		ctx:    ctx,
		stderr: io.Discard,
		execCommand: func(ctx context.Context, name string, args ...string) (string, error) {
			return `{
				"appId": "app-id",
				"password": "secret-value-12345",
				"displayName": "Grafana",
				"endDate": "2027-12-14T00:00:00Z"
			}`, nil
		},
	}

	secret, err := executor.CreateClientSecret("app-id")
	require.NoError(t, err)
	assert.Equal(t, "secret-value-12345", secret)
}

func TestAzureExecutor_CreateServicePrincipal(t *testing.T) {
	ctx := context.Background()
	executor := &AzureExecutor{
		ctx:    ctx,
		stderr: io.Discard,
		execCommand: func(ctx context.Context, name string, args ...string) (string, error) {
			return `{
				"appId": "app-id-uuid",
				"displayName": "Grafana Datasources",
				"id": "object-id"
			}`, nil
		},
	}

	appID, err := executor.CreateServicePrincipal("Grafana Datasources")
	require.NoError(t, err)
	assert.Equal(t, "app-id-uuid", appID)
}

func TestAzureExecutor_GetServicePrincipalID(t *testing.T) {
	ctx := context.Background()
	executor := &AzureExecutor{
		ctx:    ctx,
		stderr: io.Discard,
		execCommand: func(ctx context.Context, name string, args ...string) (string, error) {
			return `[{
				"id": "sp-object-id",
				"appId": "app-id-uuid"
			}]`, nil
		},
	}

	spID, err := executor.GetServicePrincipalID("app-id-uuid")
	require.NoError(t, err)
	assert.Equal(t, "sp-object-id", spID)
}

func TestAzureExecutor_ListResources(t *testing.T) {
	ctx := context.Background()
	executor := &AzureExecutor{
		ctx:    ctx,
		stderr: io.Discard,
		execCommand: func(ctx context.Context, name string, args ...string) (string, error) {
			switch {
			case strings.Contains(fmt.Sprint(args), "account show"):
				return `{
					"id": "/subscriptions/sub-uuid-123",
					"tenantId": "tenant-uuid-456",
					"name": "My Subscription",
					"state": "Enabled",
					"user": {
						"name": "user@example.com",
						"type": "user"
					}
				}`, nil
			default:
				return `[
					{
						"id": "/subscriptions/sub-1",
						"subscriptionId": "sub-1",
						"tenantId": "tenant-uuid-456",
						"name": "Subscription 1",
						"state": "Enabled"
					},
					{
						"id": "/subscriptions/sub-2",
						"subscriptionId": "sub-2",
						"tenantId": "tenant-uuid-456",
						"name": "Subscription 2",
						"state": "Enabled"
					}
				]`, nil
			}
		},
	}

	subs, err := executor.ListResources()
	require.NoError(t, err)
	require.Len(t, subs, 2)
	assert.Equal(t, "sub-1", subs[0].SubscriptionID)
	assert.Equal(t, "Subscription 1", subs[0].DisplayName)
}
