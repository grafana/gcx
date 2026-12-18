package azure

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const (
	// armAPIVersion is the Azure Resource Manager API version.
	armAPIVersion = "2021-04-01"
)

var (
	// armBaseURL is the Azure Resource Manager API base URL.
	armBaseURL = "https://management.azure.com"
)

// Discovery represents the results of discovering Azure datasources.
type Discovery struct {
	SubscriptionID string
	SubscriptionName string
	AzureMonitorAvailable bool
	LogAnalyticsAvailable bool
	WorkspaceCount int
}

// Discover queries Azure ARM API to check for available datasources.
// subscriptions is a list of additional subscriptions to query (not currently used for Azure).
// Returns nil if no datasources are available.
func Discover(ctx context.Context, client *http.Client, cred *ServicePrincipalCredential, subscriptions []string) (*Discovery, error) {
	subID := cred.SubscriptionID()
	discovery := &Discovery{
		SubscriptionID: subID,
	}

	// Get subscription details
	subName, err := getSubscriptionName(ctx, client, subID)
	if err != nil {
		return nil, fmt.Errorf("get subscription name: %w", err)
	}
	discovery.SubscriptionName = subName

	// Check for Azure Monitor (Insights provider)
	monitorAvailable, err := checkResourceProvider(ctx, client, subID, "Microsoft.Insights")
	if err != nil {
		return nil, fmt.Errorf("check Azure Monitor: %w", err)
	}
	discovery.AzureMonitorAvailable = monitorAvailable

	// Check for Log Analytics (OperationalInsights provider)
	logsAvailable, err := checkResourceProvider(ctx, client, subID, "Microsoft.OperationalInsights")
	if err != nil {
		return nil, fmt.Errorf("check Log Analytics: %w", err)
	}
	discovery.LogAnalyticsAvailable = logsAvailable

	// Count Log Analytics workspaces
	if logsAvailable {
		count, err := countLogAnalyticsWorkspaces(ctx, client, subID)
		if err != nil {
			return nil, fmt.Errorf("count Log Analytics workspaces: %w", err)
		}
		discovery.WorkspaceCount = count
	}

	return discovery, nil
}

// getSubscriptionName retrieves the display name of a subscription.
func getSubscriptionName(ctx context.Context, client *http.Client, subscriptionID string) (string, error) {
	url := fmt.Sprintf("%s/subscriptions/%s?api-version=%s", armBaseURL, subscriptionID, armAPIVersion)
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return "", fmt.Errorf("create request: %w", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("call API: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("API error (%d): %s", resp.StatusCode, string(body))
	}

	var subResp struct {
		DisplayName string `json:"displayName"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&subResp); err != nil {
		return "", fmt.Errorf("parse response: %w", err)
	}

	return subResp.DisplayName, nil
}

// checkResourceProvider checks if a resource provider is registered in a subscription.
func checkResourceProvider(ctx context.Context, client *http.Client, subscriptionID, provider string) (bool, error) {
	url := fmt.Sprintf("%s/subscriptions/%s/providers/%s?api-version=%s", 
		armBaseURL, subscriptionID, provider, armAPIVersion)
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return false, fmt.Errorf("create request: %w", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return false, fmt.Errorf("call API: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return false, nil // Not available or not registered
	}

	var provResp struct {
		RegistrationState string `json:"registrationState"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&provResp); err != nil {
		return false, fmt.Errorf("parse response: %w", err)
	}

	return provResp.RegistrationState == "Registered", nil
}

// countLogAnalyticsWorkspaces counts the number of Log Analytics workspaces in a subscription.
func countLogAnalyticsWorkspaces(ctx context.Context, client *http.Client, subscriptionID string) (int, error) {
	url := fmt.Sprintf("%s/subscriptions/%s/providers/Microsoft.OperationalInsights/workspaces?api-version=%s",
		armBaseURL, subscriptionID, "2021-06-01")
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return 0, fmt.Errorf("create request: %w", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("call API: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return 0, nil // No workspaces
	}

	var workspaceResp struct {
		Value []struct{} `json:"value"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&workspaceResp); err != nil {
		return 0, fmt.Errorf("parse response: %w", err)
	}

	return len(workspaceResp.Value), nil
}

// ListSubscriptions retrieves all subscriptions accessible to the credential.
func ListSubscriptions(ctx context.Context, client *http.Client) ([]Subscription, error) {
	url := fmt.Sprintf("%s/subscriptions?api-version=%s", armBaseURL, armAPIVersion)
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call API: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("API error (%d): %s", resp.StatusCode, string(body))
	}

	var subListResp struct {
		Value []Subscription `json:"value"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&subListResp); err != nil {
		return nil, fmt.Errorf("parse response: %w", err)
	}

	return subListResp.Value, nil
}

// Subscription represents an Azure subscription.
type Subscription struct {
	ID            string `json:"id"`
	SubscriptionID string `json:"subscriptionId"`
	TenantID      string `json:"tenantId"`
	DisplayName   string `json:"name"`
	State         string `json:"state"`
}

// IDOnly returns just the subscription ID part (without /subscriptions/ prefix).
func (s *Subscription) IDOnly() string {
	if s.SubscriptionID != "" {
		return s.SubscriptionID
	}
	// Extract from id field if subscriptionId is not set
	// id format: /subscriptions/{subscription-id}
	parts := strings.Split(s.ID, "/")
	if len(parts) >= 3 {
		return parts[2]
	}
	return s.ID
}
