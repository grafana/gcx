package onboard

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"os"
	"strings"

	"github.com/grafana/gcx/internal/datasources/onboard/azure"
)

// AzureExecutor runs Azure CLI (`az`) commands and captures output.
type AzureExecutor struct {
	ctx         context.Context
	stderr      io.Writer
	execCommand func(ctx context.Context, name string, args ...string) (string, error)
}

// NewAzureExecutor creates a new Azure CLI executor using real system commands.
func NewAzureExecutor(ctx context.Context, stderr io.Writer) *AzureExecutor {
	return &AzureExecutor{
		ctx:         ctx,
		stderr:      stderr,
		execCommand: execAzCommand,
	}
}

// execAzCommand executes an `az` CLI command and returns its output.
func execAzCommand(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		// Extract first ERROR line from stderr for user-friendly messages
		errMsg := extractAzError(string(output))
		return "", fmt.Errorf("%s", errMsg)
	}
	return string(output), nil
}

// extractAzError parses Azure CLI error output and returns a friendly message.
// Azure CLI errors typically contain "ERROR: ..." lines.
func extractAzError(output string) string {
	lines := strings.Split(output, "\n")
	for _, line := range lines {
		if strings.Contains(line, "ERROR") || strings.Contains(line, "error") {
			// Clean up the error message
			line = strings.TrimSpace(line)
			line = strings.TrimPrefix(line, "ERROR: ")
			line = strings.TrimPrefix(line, "error: ")
			// Return first line of the error
			if idx := strings.Index(line, "\n"); idx > 0 {
				line = line[:idx]
			}
			if line != "" {
				return line
			}
		}
	}
	// If no ERROR line found, return raw output (first few lines)
	if output == "" {
		return "Unknown Azure CLI error"
	}
	lines = strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) > 0 {
		return lines[0]
	}
	return "Unknown Azure CLI error"
}

// EnableResourceProviders registers required Azure resource providers.
func (ae *AzureExecutor) EnableResourceProviders(subscriptionID string) error {
	providers := []string{"Microsoft.Insights", "Microsoft.OperationalInsights"}
	for _, provider := range providers {
		_, err := ae.execCommand(ae.ctx, "az", "provider", "register",
			"--namespace", provider,
			"--subscription", subscriptionID)
		if err != nil {
			// If authorization failed, skip and provide guidance
			if strings.Contains(err.Error(), "AuthorizationFailed") || strings.Contains(err.Error(), "not have authorization") {
				fmt.Fprintf(ae.stderr, "⚠️  Skipped %s registration (insufficient permissions)\n", provider)
				fmt.Fprintf(ae.stderr, "   Please register manually with admin account:\n")
				fmt.Fprintf(ae.stderr, "   az provider register --namespace %s --subscription %s\n\n", provider, subscriptionID)
				continue
			}
			return fmt.Errorf("register provider %s: %w", provider, err)
		}
		if err != nil {
			// If authorization failed, skip and provide guidance
			if strings.Contains(err.Error(), "AuthorizationFailed") || strings.Contains(err.Error(), "not have authorization") {
				fmt.Fprintf(ae.stderr, "⚠️  Skipped %s registration (insufficient permissions)\n", provider)
				fmt.Fprintf(ae.stderr, "   Please register manually with admin account:\n")
				fmt.Fprintf(ae.stderr, "   az provider register --namespace %s --subscription %s\n\n", provider, subscriptionID)
				continue
			}
			return fmt.Errorf("register provider %s: %w", provider, err)
		}
		if err != nil {
			// If authorization failed, skip and provide guidance
			if strings.Contains(err.Error(), "AuthorizationFailed") || strings.Contains(err.Error(), "not have authorization") {
				fmt.Fprintf(ae.stderr, "⚠️  Skipped %s registration (insufficient permissions)\n", provider)
				fmt.Fprintf(ae.stderr, "   Please register manually with admin account:\n")
				fmt.Fprintf(ae.stderr, "   az provider register --namespace %s --subscription %s\n\n", provider, subscriptionID)
				continue
			}
			return fmt.Errorf("register provider %s: %w", provider, err)
		}
	}
	return nil
}

// GetActiveAccount returns the currently logged-in Azure CLI account information.
func (ae *AzureExecutor) GetActiveAccount() (*AzureAccount, error) {
	output, err := ae.execCommand(ae.ctx, "az", "account", "show", "--output", "json")
	if err != nil {
		return nil, fmt.Errorf("get current account: %w", err)
	}

	// Azure CLI may output warnings before the JSON; find where JSON starts
	jsonStart := strings.Index(output, "{")
	if jsonStart < 0 {
		return nil, fmt.Errorf("no JSON found in account output")
	}
	jsonOutput := output[jsonStart:]

	// Parse JSON output (simplified - just extract key fields)
	var account AzureAccount
	
	// Extract tenant ID
	if idx := strings.Index(jsonOutput, "\"tenantId\": \""); idx >= 0 {
		start := idx + len("\"tenantId\": \"")
		if end := strings.Index(jsonOutput[start:], "\""); end >= 0 {
			account.TenantID = jsonOutput[start : start+end]
		}
	}

	// Extract subscription ID
	if idx := strings.Index(jsonOutput, "\"id\": \""); idx >= 0 {
		start := idx + len("\"id\": \"")
		if end := strings.Index(jsonOutput[start:], "\""); end >= 0 {
			account.SubscriptionID = jsonOutput[start : start+end]
		}
	}

	// Extract display name
	if idx := strings.Index(jsonOutput, "\"name\": \""); idx >= 0 {
		start := idx + len("\"name\": \"")
		if end := strings.Index(jsonOutput[start:], "\""); end >= 0 {
			account.Name = jsonOutput[start : start+end]
		}
	}

	// Extract user
	if idx := strings.Index(jsonOutput, "\"user\": {"); idx >= 0 {
		start := idx + len("\"user\": {")
		if nameIdx := strings.Index(jsonOutput[start:], "\"name\": \""); nameIdx >= 0 {
			nameStart := start + nameIdx + len("\"name\": \"")
			if nameEnd := strings.Index(jsonOutput[nameStart:], "\""); nameEnd >= 0 {
				account.User = jsonOutput[nameStart : nameStart+nameEnd]
			}
		}
	}

	if account.SubscriptionID == "" {
		return nil, fmt.Errorf("could not parse Azure account info")
	}

	return &account, nil
}

// ListResources lists all subscriptions accessible to the current user.
func (ae *AzureExecutor) ListResources() ([]*azure.Subscription, error) {
	// Get current account to find the tenant ID
	account, err := ae.GetActiveAccount()
	if err != nil {
		return nil, fmt.Errorf("get current account: %w", err)
	}

	output, err := ae.execCommand(ae.ctx, "az", "account", "list", "--output", "json")
	if err != nil {
		return nil, fmt.Errorf("list subscriptions: %w", err)
	}

	// Azure CLI may output warnings before the JSON; find where JSON starts
	jsonStart := strings.Index(output, "[")
	if jsonStart < 0 {
		jsonStart = strings.Index(output, "{")
	}
	if jsonStart < 0 {
		return nil, fmt.Errorf("no JSON found in subscription list output")
	}
	jsonOutput := output[jsonStart:]

	var allSubs []*azure.Subscription
	if err := json.Unmarshal([]byte(jsonOutput), &allSubs); err != nil {
		return nil, fmt.Errorf("parse subscriptions: %w", err)
	}

	// Filter subscriptions to only those in the current tenant
	var subs []*azure.Subscription
	for _, sub := range allSubs {
		// Check if tenantId matches current tenant, or if tenantId is empty (use current)
		if sub.TenantID == "" || sub.TenantID == account.TenantID {
			subs = append(subs, sub)
		}
	}

	return subs, nil
}

// AzureAccount represents the currently logged-in Azure account.
type AzureAccount struct {
	TenantID       string
	SubscriptionID string
	Name           string
	User           string
}

// CreateServicePrincipal creates an Azure AD app registration (service principal).
func (ae *AzureExecutor) CreateServicePrincipal(appName string) (appID string, err error) {
	output, err := ae.execCommand(ae.ctx, "az", "ad", "app", "create",
		"--display-name", appName,
		"--output", "json")
	if err != nil {
		// Check if app already exists
		if strings.Contains(err.Error(), "already exists") {
			return "", fmt.Errorf("app registration '%s' already exists.\n\n"+
				"To use the existing app:\n"+
				"1. Run: az ad app list --filter \"displayName eq '%s'\" --output json\n"+
				"2. Use the appId from the output to get the SP: az ad sp list --filter \"appId eq '<appId>'\" --output json\n"+
				"3. Then manually create the client secret and credentials file", appName, appName)
		}
		return "", fmt.Errorf("create app registration: %w", err)
	}

	// Azure CLI may output warnings before the JSON; find where JSON starts
	jsonStart := strings.Index(output, "{")
	if jsonStart < 0 {
		return "", fmt.Errorf("no JSON found in app creation output")
	}
	jsonOutput := output[jsonStart:]

	// Extract appId from output
	if idx := strings.Index(jsonOutput, "\"appId\": \""); idx >= 0 {
		start := idx + len("\"appId\": \"")
		if end := strings.Index(jsonOutput[start:], "\""); end >= 0 {
			appID = jsonOutput[start : start+end]
		}
	}

	if appID == "" {
		return "", fmt.Errorf("could not extract appId from response")
	}

	return appID, nil
}

// GetServicePrincipalID gets the object ID of the auto-created service principal for an app.
// (Azure automatically creates a service principal when you create an app registration)
func (ae *AzureExecutor) GetServicePrincipalID(appID string) (spID string, err error) {
	output, err := ae.execCommand(ae.ctx, "az", "ad", "sp", "list",
		"--filter", fmt.Sprintf("appId eq '%s'", appID),
		"--output", "json")
	if err != nil {
		return "", fmt.Errorf("get service principal: %w", err)
	}

	// Azure CLI may output warnings before the JSON; find where JSON starts
	jsonStart := strings.Index(output, "[")
	if jsonStart < 0 {
		return "", fmt.Errorf("no JSON found in service principal list output")
	}
	jsonOutput := output[jsonStart:]

	// Parse the array to get the first (and only) result
	var results []map[string]interface{}
	if err := json.Unmarshal([]byte(jsonOutput), &results); err != nil {
		return "", fmt.Errorf("parse service principal list: %w", err)
	}

	if len(results) == 0 {
		return "", fmt.Errorf("service principal not found for app %s.\n\n"+
			"This typically means:\n"+
			"1. The app registration was just created (SP may not be synced yet - try again in 10 seconds)\n"+
			"2. The app was manually deleted\n"+
			"3. There's a permissions issue querying the SP\n\n"+
			"To create manually: az ad sp create --id %s", appID, appID)
	}

	// Extract the id (object ID) from the first result
	if id, ok := results[0]["id"].(string); ok && id != "" {
		return id, nil
	}

	return "", fmt.Errorf("could not extract service principal object ID from: %v", results[0])
}

// GrantRBACRole assigns an Azure RBAC role to a service principal at a specific scope.
func (ae *AzureExecutor) GrantRBACRole(role, assignee, scope string) error {
	_, err := ae.execCommand(ae.ctx, "az", "role", "assignment", "create",
		"--role", role,
		"--assignee", assignee,
		"--scope", scope)
	if err != nil {
		return fmt.Errorf("grant role %s: %w", role, err)
	}
	return nil
}

// CreateClientSecret creates a client secret for an app registration.
func (ae *AzureExecutor) CreateClientSecret(appID string) (secret string, err error) {
	// Try the standard command first
	output, err := ae.execCommand(ae.ctx, "az", "ad", "app", "credential", "reset",
		"--id", appID,
		"--display-name", "Grafana",
		"--years", "1",
		"--output", "json")
	
	if err != nil {
		// If the credential create command fails, provide helpful guidance
		if strings.Contains(err.Error(), "misspelled") || strings.Contains(err.Error(), "not recognized") {
			return "", fmt.Errorf("create client secret failed.\n\n"+
				"This command requires Azure CLI version 2.37.0 or later.\n"+
				"Update your Azure CLI with: az upgrade\n\n"+
				"Or manually create a secret in the Azure Portal:\n"+
				"1. Go to Azure AD > App registrations > %s\n"+
				"2. Click Certificates & secrets\n"+
				"3. Click '+ New client secret'\n"+
				"4. Set expiration to 1 year\n"+
				"5. Copy the secret value and pass it with --key-file", appID)
		}
		return "", fmt.Errorf("create client secret: %w", err)
	}

	// Azure CLI may output warnings before the JSON; find where JSON starts
	jsonStart := strings.Index(output, "{")
	if jsonStart < 0 {
		return "", fmt.Errorf("no JSON found in client secret creation output")
	}
	jsonOutput := output[jsonStart:]

	// Parse JSON to extract password field
	var result map[string]interface{}
	if err := json.Unmarshal([]byte(jsonOutput), &result); err != nil {
		return "", fmt.Errorf("parse credential response: %w", err)
	}

	// Extract password from parsed JSON
	pwd, ok := result["password"].(string)
	if !ok || pwd == "" {
		// Debug: show what we got
		fmt.Fprintf(os.Stderr, "⚠️  Warning: password field missing or invalid\n")
		fmt.Fprintf(os.Stderr, "Response fields: %v\n", result)
		return "", fmt.Errorf("password field not found in credential response - check Azure CLI response")
	}

	return pwd, nil
}
