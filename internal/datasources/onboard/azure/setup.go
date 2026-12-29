package azure

import (
	"fmt"
	"strings"
)

// SetupStep represents a step in the Azure setup process.
type SetupStep struct {
	Title       string   // Human-readable title
	Description string   // Explanation of what this step does
	Commands    []string // `az` CLI commands to run
}

// FollowUp represents a recommended follow-up action after setup.
type FollowUp struct {
	Title       string // Human-readable title
	Description string // Explanation
	Command     string // Suggested command to run
}

// GenerateSetupSteps creates human-readable setup instructions for Azure CLI.
// The steps must be executed manually or with --execute flag.
func GenerateSetupSteps(subscriptionID string, appName string) []*SetupStep {
	steps := make([]*SetupStep, 0)

	// Step 1: Enable resource providers
	steps = append(steps, &SetupStep{
		Title:       "Enable resource providers",
		Description: "Enable Azure Monitor (Insights) and Log Analytics (OperationalInsights) in your subscription",
		Commands: []string{
			fmt.Sprintf("az provider register --namespace Microsoft.Insights --subscription %s", subscriptionID),
			fmt.Sprintf("az provider register --namespace Microsoft.OperationalInsights --subscription %s", subscriptionID),
		},
	})

	// Step 2: Create app registration
	steps = append(steps, &SetupStep{
		Title:       "Create app registration (service principal)",
		Description: "Register a new application in Azure AD to act as the Grafana datasource identity",
		Commands: []string{
			fmt.Sprintf("az ad app create --display-name \"%s\"", appName),
			"# Note the appId from output, then run:",
			"az ad service principal create --id <appId>",
		},
	})

	// Step 3: Grant RBAC roles
	steps = append(steps, &SetupStep{
		Title:       "Grant RBAC roles",
		Description: "Give the service principal permission to read Azure Monitor metrics and Log Analytics logs",
		Commands: []string{
			fmt.Sprintf("az role assignment create --role \"Monitoring Reader\" --assignee <servicePrincipalId> --scope /subscriptions/%s", subscriptionID),
			fmt.Sprintf("az role assignment create --role \"Log Analytics Reader\" --assignee <servicePrincipalId> --scope /subscriptions/%s", subscriptionID),
		},
	})

	// Step 4: Create client secret
	steps = append(steps, &SetupStep{
		Title:       "Create client secret",
		Description: "Generate a secret that Grafana will use to authenticate. Store this securely.",
		Commands: []string{
			"az ad app credential create --id <appId> --display-name \"Grafana\" --years 1",
			"# Save the returned password value securely",
		},
	})

	// Step 5: Save credential
	steps = append(steps, &SetupStep{
		Title:       "Save credential to ~/.config/gcx/keys/",
		Description: "Create a JSON file with the service principal credentials for gcx to use",
		Commands: []string{
			"mkdir -p ~/.config/gcx/keys",
			"cat > ~/.config/gcx/keys/azure-sp.json << 'EOF'\n" +
			"{\n" +
			"  \"tenantId\": \"<tenantId>\",\n" +
			"  \"clientId\": \"<appId>\",\n" +
			"  \"clientSecret\": \"<password>\",\n" +
			"  \"subscriptionId\": \"" + subscriptionID + "\",\n" +
			"  \"type\": \"servicePrincipal\"\n" +
			"}\n" +
			"EOF",
		},
	})

	return steps
}

// FormatSetupSteps formats setup steps as human-readable output.
func FormatSetupSteps(steps []*SetupStep) string {
	var sb strings.Builder

	for i, step := range steps {
		sb.WriteString(fmt.Sprintf("🛈 Step %d: %s\n", i+1, step.Title))
		sb.WriteString(fmt.Sprintf("🛈   %s\n", step.Description))

		for _, cmd := range step.Commands {
			if strings.HasPrefix(cmd, "#") {
				// Comment
				sb.WriteString(fmt.Sprintf("🛈   %s\n", cmd))
			} else if strings.Contains(cmd, "<<") {
				// Multi-line heredoc - format specially
				sb.WriteString(fmt.Sprintf("🛈   $ %s\n", cmd))
			} else {
				sb.WriteString(fmt.Sprintf("🛈   $ %s\n", cmd))
			}
		}
		sb.WriteString("\n")
	}

	return sb.String()
}

// ValidateSubscriptionID checks if a subscription ID is in valid format.
func ValidateSubscriptionID(id string) error {
	// Azure subscription IDs are UUIDs (36 chars with hyphens)
	if len(id) != 36 {
		return fmt.Errorf("subscription ID should be a UUID format (36 chars), got %d chars", len(id))
	}
	// Basic UUID pattern check
	parts := strings.Split(id, "-")
	if len(parts) != 5 {
		return fmt.Errorf("subscription ID should be in UUID format (xxxx-xxxx-xxxx-xxxx-xxxx)")
	}
	return nil
}
