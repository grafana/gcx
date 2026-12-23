package gcp

import (
	"fmt"
	"io"
	"os/exec"
	"strings"

	"github.com/grafana/gcx/internal/datasources/onboard"
)

// CheckGCloud verifies that gcloud CLI is installed and accessible
func CheckGCloud() (bool, string) {
	cmd := exec.Command("gcloud", "--version")
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return false, "Google Cloud SDK (gcloud) is not installed or not in PATH. Install from: https://cloud.google.com/sdk/docs/install"
	}
	return true, "Google Cloud SDK installed"
}

// CheckGCloudLogin verifies that the user is logged into GCP
func CheckGCloudLogin() (bool, string) {
	cmd := exec.Command("gcloud", "auth", "list", "--filter=status:ACTIVE", "--format=value(account)")
	output, err := cmd.Output()
	if err != nil {
		return false, "Not logged into GCP. Run: gcloud auth login"
	}
	account := strings.TrimSpace(string(output))
	if account == "" {
		return false, "Not logged into GCP. Run: gcloud auth login"
	}
	return true, fmt.Sprintf("Logged in as: %s", account)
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

// Prerequisites returns the list of GCP prerequisite checks
func Prerequisites() []onboard.PrerequisiteChecker {
	return []onboard.PrerequisiteChecker{
		{
			Name:        "Google Cloud SDK",
			Description: "Required to execute GCP setup steps",
			Check:       CheckGCloud,
		},
		{
			Name:        "GCP Login",
			Description: "Required to access GCP resources",
			Check:       CheckGCloudLogin,
		},
		{
			Name:        "jq",
			Description: "Required for JSON parsing",
			Check:       CheckJQ,
		},
	}
}
