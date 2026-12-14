package azure

import (
	"fmt"
	"io"
	"os/exec"
	"strings"

	"github.com/grafana/gcx/internal/datasources/onboard"
)

// CheckAzureCLI verifies that the Azure CLI is installed and accessible
func CheckAzureCLI() (bool, string) {
	cmd := exec.Command("az", "--version")
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return false, "Azure CLI (az) is not installed or not in PATH. Install from: https://learn.microsoft.com/en-us/cli/azure/install-azure-cli"
	}
	return true, "Azure CLI installed"
}

// CheckAzureLogin verifies that the user is logged into Azure
func CheckAzureLogin() (bool, string) {
	cmd := exec.Command("az", "account", "show", "--query", "user.name", "-o", "tsv")
	output, err := cmd.Output()
	if err != nil {
		return false, "Not logged into Azure. Run: az login"
	}
	user := strings.TrimSpace(string(output))
	if user == "" {
		return false, "Not logged into Azure. Run: az login"
	}
	return true, fmt.Sprintf("Logged in as: %s", user)
}

// CheckJQ verifies that jq is installed (used for JSON parsing)
func CheckJQ() (bool, string) {
	cmd := exec.Command("jq", "--version")
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return false, "jq is not installed or not in PATH. Install from: https://jqlang.github.io/jq/download/"
	}
	return true, "jq installed"
}

// Prerequisites returns the list of Azure prerequisite checks
func Prerequisites() []onboard.PrerequisiteChecker {
	return []onboard.PrerequisiteChecker{
		{
			Name:        "Azure CLI",
			Description: "Required to execute Azure setup steps",
			Check:       CheckAzureCLI,
		},
		{
			Name:        "Azure Login",
			Description: "Required to access Azure resources",
			Check:       CheckAzureLogin,
		},
		{
			Name:        "jq",
			Description: "Required for JSON parsing",
			Check:       CheckJQ,
		},
	}
}
