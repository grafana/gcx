package onboard

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/grafana/gcx/internal/agent"
	cmdconfig "github.com/grafana/gcx/cmd/gcx/config"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/datasources/onboard/azure"
	dsclient "github.com/grafana/gcx/internal/datasources"
	"github.com/grafana/gcx/internal/format"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/term"
)

// prompter provides test injection points for user interaction.
type azurePrompter struct {
	canPrompt      func() bool
	promptNumber   func(format string, limit int) (int, error)
	promptString   func(format string) (string, error)
	promptConfirm  func(title string) (bool, error)
}

// defaultPrompter returns the standard prompter that asks for input at a terminal.
func defaultAzurePrompter() *azurePrompter {
	return &azurePrompter{
		canPrompt: func() bool {
			return term.IsTerminal(int(os.Stdin.Fd())) && !agent.IsAgentMode()
		},
		promptNumber: func(format string, limit int) (int, error) {
			reader := bufio.NewReader(os.Stdin)
			for {
				msg := fmt.Sprintf(format, limit)
				fmt.Printf("%s: ", msg)
				input, _ := reader.ReadString('\n')
				input = strings.TrimSpace(input)
				n, err := strconv.Atoi(input)
				if err != nil || n < 1 || n > limit {
					fmt.Printf("Please enter a number between 1 and %d\n", limit)
					continue
				}
				return n, nil
			}
		},
		promptString: func(format string) (string, error) {
			reader := bufio.NewReader(os.Stdin)
			fmt.Printf("%s: ", format)
			input, _ := reader.ReadString('\n')
			return strings.TrimSpace(input), nil
		},
		promptConfirm: func(title string) (bool, error) {
			reader := bufio.NewReader(os.Stdin)
			fmt.Printf("%s (y/n): ", title)
			input, _ := reader.ReadString('\n')
			response := strings.TrimSpace(strings.ToLower(input))
			return response == "y" || response == "yes", nil
		},
	}
}

type azureOpts struct {
	IO                 cmdio.Options
	Subscription       string
	KeyFile            string
	AppName            string
	GrantSubscriptions []string
	DryRun             bool
	Adopt              bool
	Yes                bool
	prompter           *azurePrompter
}

func (o *azureOpts) setup(fs *pflag.FlagSet) {
	fs.StringVar(&o.AppName, "app-name", "Grafana Datasources",
		"Name of the app registration in Azure AD")
	fs.StringSliceVar(&o.GrantSubscriptions, "grant-subscription", nil,
		"Additional subscriptions to grant access to (repeatable or comma-separated)")
	fs.StringVar(&o.Subscription, "subscription", "",
		"Azure subscription name or ID. If omitted and ≤15 subscriptions available, shows a menu.")
	fs.StringVar(&o.KeyFile, "key-file", "",
		"Path to service principal credential JSON file. Required for discovery and datasource creation.")
	fs.BoolVar(&o.DryRun, "dry-run", false,
		"Preview what would be created without actually creating datasources.")
	fs.BoolVar(&o.Adopt, "adopt", false,
		"Update (adopt) existing datasources instead of creating new ones.")
	fs.BoolVarP(&o.Yes, "yes", "y", false,
		"Skip confirmation prompts and automatically answer yes")
	
	// People get readable text; -o json/yaml and agent mode get the document.
	o.IO.RegisterCustomCodec("text", &azureTextCodec{})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(fs)
}

// confirm returns true if --yes is set, otherwise prompts the user.
func (o *azureOpts) confirm(title string) (bool, error) {
	if o.Yes {
		return true, nil
	}
	return o.prompter.promptConfirm(title)
}

func (opts *azureOpts) Validate() error {
	if opts.DryRun && opts.KeyFile == "" {
		return errors.New("--dry-run requires --key-file")
	}
	return nil
}

func azureCmd() *cobra.Command {
	configOpts := &cmdconfig.Options{}
	opts := &azureOpts{}

	cmd := &cobra.Command{
		Use:   "azure",
		Short: "Create Azure Monitor and Log Analytics datasources for a service principal",
		Long: `Discover which Azure services a service principal can access, then create
Grafana datasources for them. Supported services: Azure Monitor (metrics) and
Log Analytics (logs).

gcx calls the Azure Resource Manager API directly with the credential, so
discovery also checks that the datasource credentials work. One datasource per
service covers every subscription the service principal can see: plugins pick
the subscription per query, and --subscription only sets the default.

Re-running is safe. Datasources created by this command are updated. If another
datasource of the same type already uses the service principal, it is skipped.
--adopt updates it instead, replacing its credentials with the credential.

Without --key-file, gcx prints the one-time setup steps (enable APIs, create app
registration, grant roles, create secret). With --yes, it runs those steps
using the Azure CLI (you must save the credential manually). With --key-file, it
discovers access and creates datasources. After a run, nextSteps lists anything
left to do.`,
		Example: `
	# Print the Azure setup steps for a subscription
	gcx datasources onboard azure --subscription "My Subscription"

	# Execute the setup steps (you must save the credential file manually)
	gcx datasources onboard azure --subscription "My Subscription" --yes

	# Preview the plan with an existing credential
	gcx datasources onboard azure --key-file ~/.config/gcx/keys/azure-sp.json --dry-run

	# Create the datasources with an existing credential
	gcx datasources onboard azure --key-file ~/.config/gcx/keys/azure-sp.json

	# Take over datasources set up elsewhere with the same service principal
	gcx datasources onboard azure --key-file ~/.config/gcx/keys/azure-sp.json --adopt`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.prompter = defaultAzurePrompter()
			if err := opts.Validate(); err != nil {
				return err
			}
			ctx := cmd.Context()
			stderr := cmd.ErrOrStderr()

			// If no key file, handle the setup path (which calls onboarding internally).
			if opts.KeyFile == "" {
				return opts.handleSetup(ctx, cmd, configOpts)
			}

			// If we have a key file, handle the onboarding path.
			return opts.handleOnboarding(ctx, stderr, cmd.OutOrStdout(), configOpts)
		},
		Annotations: map[string]string{
			"agent.token_cost": "medium",
			"agent.llm_hint":   "Use --subscription to specify the Azure subscription. Use --yes to run setup steps automatically with Azure CLI. Use --key-file with an existing service principal credential to create datasources.",
		},
	}

	configOpts.BindFlags(cmd.Flags())
	opts.setup(cmd.Flags())
	return cmd
}

// handleSetup prints setup instructions without executing them, unless --yes is set.
func (o *azureOpts) handleSetup(ctx context.Context, cmd *cobra.Command, configOpts *cmdconfig.Options) error {
	stderr := cmd.ErrOrStderr()

	// Step 0: Prerequisite checks
	if err := RunPrerequisiteChecks(stderr, azure.Prerequisites()); err != nil {
		return err
	}

	executor := NewAzureExecutor(ctx, stderr)

	// Step 1: Account verification
	cmdio.Info(stderr, "Verifying Azure account...")
	account, err := executor.GetActiveAccount()
	if err != nil {
		return fmt.Errorf("get Azure account: %w", err)
	}

	cmdio.Info(stderr, "You are logged in as: %s", account.User)
	cmdio.Info(stderr, "Current subscription: %s (%s)", account.Name, account.SubscriptionID)
	cmdio.Info(stderr, "Current tenant: %s", account.TenantID)

	// Step 2: Subscription selection (if not provided)
	subID := o.Subscription
	if subID == "" {
		subs, err := executor.ListResources()
		if err != nil {
			return fmt.Errorf("list subscriptions: %w", err)
		}

		if len(subs) == 0 {
			return errors.New("no subscriptions found")
		}

		// Show subscriptions with helpful context
		fmt.Fprintf(stderr, "\n")
		cmdio.Info(stderr, "Azure Subscription")
		cmdio.Info(stderr, "The subscription where the datasources will be created and billed.\n"+
			"Find it with: az account list --output table")
		fmt.Fprintf(stderr, "\n")

		if len(subs) <= 15 {
			cmdio.Info(stderr, "Found %d subscriptions in this tenant:", len(subs))
			for i, sub := range subs {
				fmt.Fprintf(stderr, "  %d. %s (%s)\n", i+1, sub.DisplayName, sub.IDOnly())
			}
		}

		// Accept subscription ID, name, or number (1-indexed)
		input, err := o.prompter.promptString("Enter subscription ID, name, or number")
		if err != nil {
			return fmt.Errorf("select subscription: %w", err)
		}

		input = strings.TrimSpace(input)

		// Try to parse as a number first (for menu selection)
		if idx, err := strconv.Atoi(input); err == nil {
			if idx >= 1 && idx <= len(subs) {
				subID = subs[idx-1].IDOnly()
			} else {
				return fmt.Errorf("invalid selection: number must be between 1 and %d", len(subs))
			}
		} else {
			// Try to match by subscription ID or name
			matched := false
			for _, sub := range subs {
				if sub.IDOnly() == input || sub.DisplayName == input {
					subID = sub.IDOnly()
					matched = true
					break
				}
			}
			if !matched {
				return fmt.Errorf("subscription not found: %s", input)
			}
		}
	}

	if err := azure.ValidateSubscriptionID(subID); err != nil {
		return fmt.Errorf("validate subscription ID: %w", err)
	}

	// Step 3: Print setup steps
	appName := o.AppName
	steps := azure.GenerateSetupSteps(subID, appName)
	fmt.Fprint(stderr, azure.FormatSetupSteps(steps))

	// Step 4: Confirmation
	var confirmed bool
	if !o.Yes {
		// Ask for confirmation
		fmt.Fprintf(stderr, "Execute setup? This will:\n")
		fmt.Fprintf(stderr, "  - Enable 2 resource providers (Insights, OperationalInsights)\n")
		fmt.Fprintf(stderr, "  - Create 1 app registration in Azure AD\n")
		fmt.Fprintf(stderr, "  - Create 1 service principal (identity for Grafana)\n")
		fmt.Fprintf(stderr, "  - Grant 2 RBAC roles (Monitoring Reader, Log Analytics Reader)\n")
		fmt.Fprintf(stderr, "  - Create 1 client secret (saved to ~/.config/gcx/keys/azure-sp.json)\n")
		fmt.Fprintf(stderr, "\n")

		var confirmErr error
		confirmed, confirmErr = o.confirm("Continue?")
		if confirmErr != nil || !confirmed {
			return errors.New("setup cancelled")
		}
	} else {
		// When --yes is set, automatically proceed
		confirmed = true
	}

	// Step 5: Execute setup steps
	
	// Step 1: Enable resource providers
	cmdio.Info(stderr, "Step 1: Enable resource providers")
	if err := executor.EnableResourceProviders(subID); err != nil {
		returnAzureSetupError(stderr, err, "enable resource providers", subID)
		return err
	}
	cmdio.Success(stderr, "Step 1 complete.")

	// Step 2: Create service principal
	cmdio.Info(stderr, "Step 2: Create app registration (service principal)")
	appID, err := executor.CreateServicePrincipal(appName)
	if err != nil {
		returnAzureSetupError(stderr, err, "create app registration", subID)
		return err
	}
	
	// Get service principal ID (may need retry if SP hasn't synced yet)
	spID, err := executor.GetServicePrincipalID(appID)
	if err != nil {
		// If SP not found immediately, wait a bit and retry (Azure sync delay)
		cmdio.Info(stderr, "Service principal not synced yet, retrying in 2 seconds...")
		time.Sleep(2 * time.Second)
		spID, err = executor.GetServicePrincipalID(appID)
	}
	if err != nil {
		returnAzureSetupError(stderr, err, "get service principal", subID)
		return err
	}
	cmdio.Success(stderr, "Step 2 complete.")

	// Step 3: Grant roles
	cmdio.Info(stderr, "Step 3: Grant RBAC roles")
	scope := fmt.Sprintf("/subscriptions/%s", subID)
	for _, role := range []string{"Monitoring Reader", "Log Analytics Reader"} {
		if err := executor.GrantRBACRole(role, spID, scope); err != nil {
			returnAzureSetupError(stderr, err, fmt.Sprintf("grant %s role", role), subID)
			return err
		}
	}
	cmdio.Success(stderr, "Step 3 complete.")

	// Step 4: Create client secret
	cmdio.Info(stderr, "Step 4: Create client secret")
	secret, err := executor.CreateClientSecret(appID)
	if err != nil {
		returnAzureSetupError(stderr, err, "create client secret", subID)
		return err
	}
	cmdio.Success(stderr, "Step 4 complete.")
	cmdio.Info(stderr, "Waiting for credential propagation...")
	time.Sleep(3 * time.Second)

	// Automatically save credential and discover/create datasources
	// Step 5: Save credential
	cmdio.Info(stderr, "Step 5: Save credential to ~/.config/gcx/keys/")
	
	credData := map[string]string{
		"tenantId":       account.TenantID,
		"clientId":       appID,
		"clientSecret":   secret,
		"subscriptionId": subID,
		"type":           "servicePrincipal",
	}

	// Save credential file
	keyDir := filepath.Join(os.Getenv("HOME"), ".config", "gcx", "keys")
	if err := os.MkdirAll(keyDir, 0700); err != nil {
		returnAzureSetupError(stderr, err, "create key directory", subID)
		return err
	}

	keyFile := filepath.Join(keyDir, "azure-sp.json")
	credJSON, _ := json.MarshalIndent(credData, "", "  ")
	if err := os.WriteFile(keyFile, credJSON, 0600); err != nil {
		returnAzureSetupError(stderr, err, "save credential file", subID)
		return err
	}
	cmdio.Success(stderr, "Step 5 complete.")

	// Now automatically discover and create datasources
	cmdio.Info(stderr, "\nDiscovering and creating datasources...")
	o.KeyFile = keyFile  // Set the credential file path for discovery
	if err := o.handleOnboarding(ctx, stderr, cmd.OutOrStdout(), configOpts); err != nil {
		return fmt.Errorf("discover and create datasources: %w", err)
	}

	cmdio.Success(stderr, "\n✨ Azure onboarding complete! Datasources ready in Grafana.")
	return nil
}

// handleOnboarding discovers Azure datasources and creates them.
func (opts *azureOpts) handleOnboarding(ctx context.Context, stderr io.Writer, stdout io.Writer, configOpts *cmdconfig.Options) error {
	// Load credential
	cred, err := azure.LoadServicePrincipalCredential(opts.KeyFile)
	if err != nil {
		return fmt.Errorf("load credential: %w", err)
	}

	// Get authenticated HTTP client
	client, err := cred.HTTPClient(ctx, &http.Client{})
	if err != nil {
		return fmt.Errorf("create HTTP client: %w", err)
	}

	// Discover datasources
	cmdio.Info(stderr, "Discovering Azure datasources...")
	subscriptions := append([]string{}, opts.GrantSubscriptions...)
	discovery, err := azure.Discover(ctx, client, cred, subscriptions)
	if err != nil {
		return fmt.Errorf("discover datasources: %w", err)
	}

	if !discovery.AzureMonitorAvailable && !discovery.LogAnalyticsAvailable {
		cmdio.Info(stderr, "No Azure datasources available in subscription %s", cred.SubscriptionID())
		return nil
	}

	cmdio.Success(stderr, "Discovery complete.")

	// Get existing datasources from Grafana
	restCfg, err := configOpts.LoadGrafanaConfig(ctx)
	if err != nil {
		return err
	}

	transport, err := dsclient.NewTransport(restCfg)
	if err != nil {
		return err
	}

	existing, err := transport.List(ctx)
	if err != nil {
		return fmt.Errorf("list existing datasources: %w", err)
	}

	// Build manifest and plan
	plan := azure.BuildManifests(discovery, cred, subscriptions, existing)

	if len(plan.Steps) == 0 {
		cmdio.Success(stderr, "Onboarding complete; nothing left to do.")
		return nil
	}

	// Apply steps
	for _, step := range plan.Steps {
		// Skip steps that have no manifest (already exist or should be skipped)
		if step.Action == azure.ActionSkip || step.Manifest == nil {
			cmdio.Info(stderr, "Skipping %s", step.Name)
			continue
		}

		if opts.DryRun {
			cmdio.Info(stderr, "Would %s: %s", step.Action, step.Name)
			continue
		}

		result := &azureResult{
			UID:     step.UID,
			Name:    step.Name,
			Type:    step.Manifest.Spec.Type,
			Action:  step.Action,
			Health:  "unknown",
			Message: "pending",
		}

		if err := applyAzureStep(ctx, transport, step, result); err != nil {
			result.Health = "error"
			result.Message = err.Error()
		} else {
			result.Health = "OK"
			switch step.Action {
			case azure.ActionCreate:
				result.Message = "Created"
			case azure.ActionUpdate:
				result.Message = "Updated"
			case azure.ActionAdopt:
				result.Message = "Adopted"
			default:
				result.Message = "Applied"
			}
		}

		if result.Health == "error" {
			cmdio.Error(stderr, "%s (%s): %s", step.Name, result.Health, result.Message)
		} else {
			cmdio.Success(stderr, "%s (%s)", step.Name, result.Health)
		}
	}

	cmdio.Success(stderr, "Onboarding complete.")
	return nil
}

type azureResult struct {
	Setup       []azure.SetupStep       `json:"setup,omitempty"`
	Discovery   *azure.Discovery        `json:"discovery,omitempty"`
	Datasources []azureDatasourceResult `json:"datasources,omitempty"`
	DryRun      bool                    `json:"dry_run,omitempty"`
	UID         string                  `json:"uid,omitempty"`
	Name        string                  `json:"name,omitempty"`
	Type        string                  `json:"type,omitempty"`
	Action      string                  `json:"action,omitempty"`
	Health      string                  `json:"health,omitempty"`
	Message     string                  `json:"message,omitempty"`
}

type azureDatasourceResult struct {
	UID     string `json:"uid"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	Action  string `json:"action"`
	Health  string `json:"health"`
	Message string `json:"message"`
}

// applyAzureStep executes one planned step, then runs the datasource health check.
func applyAzureStep(ctx context.Context, t dsclient.Transport, step *azure.Step, r *azureResult) error {
	ds := step.Manifest.ToDatasource()
	switch step.Action {
	case azure.ActionCreate:
		if _, err := t.Create(ctx, ds); err != nil {
			return fmt.Errorf("create datasource %q: %w", step.UID, err)
		}
	case azure.ActionUpdate, azure.ActionAdopt:
		ds.UID = step.UID
		if step.Name != "" {
			ds.Name = step.Name
		}
		if _, err := t.Update(ctx, step.UID, ds); err != nil {
			return fmt.Errorf("update datasource %q: %w", step.UID, err)
		}
	default:
		return fmt.Errorf("unexpected action %q", step.Action)
	}

	health, err := t.Health(ctx, step.UID)
	if err != nil {
		r.Health, r.Message = "unknown", err.Error()
		return err
	}
	r.Health, r.Message = health.Status, health.Message
	return nil
}

// azureTextCodec renders an azureResult for people: the setup steps, or the
// datasources and what is left to do, with commands ready to copy.
type azureTextCodec struct{}

func (c *azureTextCodec) Format() format.Format { return "text" }

func (c *azureTextCodec) Decode(io.Reader, any) error {
	return errors.New("onboard azure text codec does not support decoding")
}

func (c *azureTextCodec) Encode(w io.Writer, value any) error {
	r, ok := value.(azureResult)
	if !ok {
		return errors.New("invalid data type for onboard azure text codec: expected azureResult")
	}
	if len(r.Setup) > 0 {
		for _, step := range r.Setup {
			fmt.Fprintf(w, "# %s\n", step.Title)
			fmt.Fprintf(w, "%s\n", step.Description)
			for _, cmd := range step.Commands {
				if strings.HasPrefix(cmd, "#") {
					fmt.Fprintf(w, "%s\n", cmd)
				} else {
					fmt.Fprintf(w, "$ %s\n", cmd)
				}
			}
			fmt.Fprintf(w, "\n")
		}
	}
	if r.Discovery != nil {
		fmt.Fprintf(w, "# Azure Services Discovered\n")
		fmt.Fprintf(w, "Subscription: %s\n", r.Discovery.SubscriptionID)
		if r.Discovery.AzureMonitorAvailable {
			fmt.Fprintf(w, "- Azure Monitor (metrics)\n")
		}
		if r.Discovery.LogAnalyticsAvailable {
			fmt.Fprintf(w, "- Log Analytics (logs)\n")
		}
	}
	if len(r.Datasources) > 0 {
		fmt.Fprintf(w, "# Datasources\n")
		for _, ds := range r.Datasources {
			fmt.Fprintf(w, "%s: %s (%s)\n", ds.Action, ds.Name, ds.Health)
		}
	}
	return nil
}

// returnAzureSetupError prints helpful error messages based on the error type.
func returnAzureSetupError(stderr io.Writer, err error, context string, subID string) {
	errStr := err.Error()

	// Handle throttling/rate limit errors
	if strings.Contains(errStr, "429") || strings.Contains(errStr, "throttled") || strings.Contains(errStr, "too many requests") {
		cmdio.Error(stderr, "⚠ Azure throttling limit exceeded")
		cmdio.Info(stderr, "Wait 1-2 minutes and try again: gcx datasources onboard azure --subscription %s --yes", subID)
		return
	}

	// Handle permission errors
	if strings.Contains(errStr, "Authorization") || strings.Contains(errStr, "RBAC") {
		cmdio.Error(stderr, "⚠ Permission denied")
		cmdio.Info(stderr, "Your account needs Owner or User Access Administrator role on the subscription")
		return
	}

	// Generic error
	cmdio.Error(stderr, "⚠ Failed to %s: %v", context, err)
}
