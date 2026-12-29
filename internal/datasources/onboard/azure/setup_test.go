package azure

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGenerateSetupSteps(t *testing.T) {
	steps := GenerateSetupSteps("sub-uuid-123", "Grafana Datasources")
	
	require.Len(t, steps, 5)
	
	// Check step titles
	assert.Equal(t, "Enable resource providers", steps[0].Title)
	assert.Equal(t, "Create app registration (service principal)", steps[1].Title)
	assert.Equal(t, "Grant RBAC roles", steps[2].Title)
	assert.Equal(t, "Create client secret", steps[3].Title)
	assert.Equal(t, "Save credential to ~/.config/gcx/keys/", steps[4].Title)
	
	// Check that each step has commands
	for i, step := range steps {
		assert.NotEmpty(t, step.Commands, "Step %d should have commands", i)
	}
}

func TestGenerateSetupSteps_ContainsSubscriptionID(t *testing.T) {
	subID := "12345678-1234-1234-1234-123456789abc"
	steps := GenerateSetupSteps(subID, "Grafana")
	
	// Subscription ID should appear in RBAC role assignment commands and credential file
	allCommands := make([]string, 0)
	for _, step := range steps {
		allCommands = append(allCommands, step.Commands...)
	}
	
	commandsText := strings.Join(allCommands, "\n")
	assert.Contains(t, commandsText, subID)
}

func TestGenerateSetupSteps_ContainsAppName(t *testing.T) {
	appName := "My Custom App Name"
	steps := GenerateSetupSteps("sub-uuid", appName)
	
	// App name should be in the app creation command
	assert.Contains(t, steps[1].Commands[0], appName)
}

func TestFormatSetupSteps(t *testing.T) {
	steps := []*SetupStep{
		{
			Title:       "Enable APIs",
			Description: "This enables the required APIs",
			Commands:    []string{"az provider register --namespace Microsoft.Insights"},
		},
	}
	
	output := FormatSetupSteps(steps)
	
	assert.Contains(t, output, "Step 1: Enable APIs")
	assert.Contains(t, output, "This enables the required APIs")
	assert.Contains(t, output, "$ az provider register --namespace Microsoft.Insights")
	assert.Contains(t, output, "🛈")
}

func TestValidateSubscriptionID(t *testing.T) {
	t.Run("valid UUID", func(t *testing.T) {
		err := ValidateSubscriptionID("12345678-1234-1234-1234-123456789abc")
		assert.NoError(t, err)
	})
	
	t.Run("invalid length", func(t *testing.T) {
		err := ValidateSubscriptionID("short")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "36 chars")
	})
	
	t.Run("invalid format", func(t *testing.T) {
		err := ValidateSubscriptionID("12345678123412341234123456789abc")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "UUID format")
	})
}
