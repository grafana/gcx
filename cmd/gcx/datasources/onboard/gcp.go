package onboard

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"path/filepath"
	"strings"
	"time"

	cmdconfig "github.com/grafana/gcx/cmd/gcx/config"
	"github.com/grafana/gcx/internal/agent"
	dsclient "github.com/grafana/gcx/internal/datasources"
	"github.com/grafana/gcx/internal/datasources/onboard/gcp"
	"github.com/grafana/gcx/internal/format"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/term"
)

// prompter provides test injection points for user interaction.
type gcpPrompter struct {
	canPrompt      func() bool
	promptString   func(format string) (string, error)
	promptNumber   func(format string, limit int) (int, error)
	promptConfirm  func(title string) (bool, error)
}

// defaultPrompter returns the standard prompter that asks for input at a terminal.
func defaultGCPPrompter() *gcpPrompter {
	return &gcpPrompter{
		canPrompt: func() bool {
			return term.IsTerminal(int(os.Stdin.Fd())) && !agent.IsAgentMode()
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

type gcpOpts struct {
	IO             cmdio.Options
	Project        string
	KeyFile        string
	ServiceAccount string
	GrantProjects  []string
	DryRun         bool
	Adopt          bool
	Yes            bool
	prompter       *gcpPrompter
}

func (o *gcpOpts) setup(flags *pflag.FlagSet) {
	flags.StringVar(&o.Project, "project", "", "Default GCP project of the datasources (defaults to the key's project)")
	flags.StringVar(&o.KeyFile, "key-file", "", "Path to a GCP service account JSON key. Without it, gcx prints the setup steps that create one")
	flags.StringSliceVar(&o.GrantProjects, "grant-project", nil, "Another project the datasources should query (repeatable or comma-separated). Without --project, the first one is where the service account lives")
	flags.StringVar(&o.ServiceAccount, "service-account", gcp.DefaultServiceAccountName, "Service account name used in the printed setup steps")
	flags.BoolVar(&o.DryRun, "dry-run", false, "Discover and show the plan without changing any datasource")
	flags.BoolVar(&o.Adopt, "adopt", false, "Update existing datasources that use this service account or default project instead of skipping them (replaces their credentials)")
	flags.BoolVarP(&o.Yes, "yes", "y", false,
		"Skip confirmation prompts and automatically answer yes")
	// People get readable text; -o json/yaml and agent mode get the document.
	o.IO.RegisterCustomCodec("text", &gcpTextCodec{})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
}

// walkthrough reports whether to show setup steps interactively.
func (o *gcpOpts) walkthrough() bool {
	return (o.IO.OutputFormat == "" || o.IO.OutputFormat == "text") && o.prompter.canPrompt()
}

// confirm returns true if --yes is set, otherwise prompts the user.
func (o *gcpOpts) confirm(title string) (bool, error) {
	if o.Yes {
		return true, nil
	}
	return o.prompter.promptConfirm(title)
}

func (o *gcpOpts) Validate() error {
	if o.DryRun && o.KeyFile == "" {
		return errors.New("--dry-run requires --key-file")
	}
	return o.IO.Validate()
}

// handleSetup processes the GCP setup flow: printing or walking through setup steps.
// If --yes is set, it also runs onboarding with the created key.
func (o *gcpOpts) handleSetup(ctx context.Context, cmd *cobra.Command, configOpts *cmdconfig.Options) error {
	stderr := cmd.ErrOrStderr()

	// Step 0: Prerequisite checks
	if err := RunPrerequisiteChecks(stderr, gcp.Prerequisites()); err != nil {
		return err
	}

	// Special handling for --yes: get account and list projects before requiring project selection
	var project string
	var err error

	//nolint:nestif // --yes flow has multiple nested checks for account, project, confirmation
	executor := newGcloudExecutor(ctx, stderr)

	// Step 1: Account verification
	cmdio.Info(stderr, "Verifying GCP account...")
	account, err := executor.GetActiveAccount()
	if err != nil {
		return fmt.Errorf("could not verify gcloud account: %w", err)
	}

	cmdio.Info(stderr, "You are logged in as: %s", account)
	
	// Show current project if set
	currentProject, _ := executor.GetCurrentProject()
	if currentProject != "" {
		cmdio.Info(stderr, "Current project: %s", currentProject)
	}

	// Step 2: Project selection (if not provided)
	if o.Project != "" {
		project = o.Project
	} else {
		var selectErr error
		project, selectErr = o.selectProjectForAuto(stderr, executor)
		if selectErr != nil {
			return selectErr
		}
	}

	projects, err := gcp.Projects(project, o.GrantProjects)
	if err != nil {
		return err
	}

	keyFile := gcp.DefaultKeyFile(project, o.ServiceAccount)
	steps := gcp.SetupSteps(projects, o.ServiceAccount, keyFile)

	// Step 3: Display setup steps with descriptions
	fmt.Fprintf(stderr, "\n")
	for i, step := range steps {
		cmdio.Info(stderr, "Step %d: %s", i+1, step.Issue)
		for _, cmdStr := range step.Commands {
			fmt.Fprintf(stderr, "  $ %s\n", cmdStr)
		}
		fmt.Fprintf(stderr, "\n")
	}

	// Step 4: Confirmation and execution
	var confirmed bool
	if !o.Yes {
		// Ask for confirmation
		fmt.Fprintf(stderr, "Execute setup? This will:\n")
		fmt.Fprintf(stderr, "  - Enable 3 APIs (Cloud Monitoring, BigQuery, Cloud Resource Manager)\n")
		fmt.Fprintf(stderr, "  - Create 1 service account '%s' in project %s\n", o.ServiceAccount, project)
		fmt.Fprintf(stderr, "  - Grant 4 read-only roles (Monitoring Viewer, BigQuery Viewer, Browser, BigQuery Job User)\n")
		fmt.Fprintf(stderr, "  - Create 1 service account key (saved to ~/.config/gcx/keys/)\n")
		fmt.Fprintf(stderr, "  - Discover and create datasources (Cloud Monitoring, BigQuery)\n")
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
	if confirmed {

		if err := executor.ExecuteSetupSteps(steps); err != nil {
			returnGCPSetupError(stderr, err, project)
			return err
		}

		cmdio.Success(stderr, "Setup complete. Key created at %s", keyFile)

		// Verify the key file exists before onboarding
		path, err := expandHome(keyFile)
		if err != nil {
			return err
		}

		if err := verifyKeyFile(path); err != nil {
			cmdio.Info(stderr, "")
			cmdio.Info(stderr, "⚠ Key file verification failed: %v", err)
			return err
		}

		cmdio.Info(stderr, "Starting onboarding with the new key...")
		select {
		case <-time.After(2 * time.Second):
		case <-ctx.Done():
			return ctx.Err()
		}

		// Call onboarding directly for --yes (don't set o.KeyFile to avoid double execution in main RunE)
		onboardingOpts := *o
		onboardingOpts.KeyFile = path
		onboardingOpts.DryRun = false
		if err := onboardingOpts.handleOnboarding(ctx, stderr, cmd.OutOrStdout(), configOpts); err != nil {
			// If JWT signature error, provide helpful troubleshooting
			if strings.Contains(err.Error(), "Invalid JWT Signature") || strings.Contains(err.Error(), "invalid_grant") {
				cmdio.Info(stderr, "")
				cmdio.Info(stderr, "⚠ JWT signature error detected. This usually means:")
				cmdio.Info(stderr, "")
				cmdio.Info(stderr, "1. Your system clock might be wrong:")
				cmdio.Info(stderr, "   date")
				cmdio.Info(stderr, "")
				cmdio.Info(stderr, "2. The key might not have propagated yet. Try again in a moment:")
				cmdio.Info(stderr, "   ./gcx datasources onboard gcp --key-file %s --project %s", path, project)
				cmdio.Info(stderr, "")
				cmdio.Info(stderr, "3. Verify the key file is valid:")
				cmdio.Info(stderr, "   cat %s | jq .", path)
			}
			return err
		}
		return nil
	}

	if !o.walkthrough() {
		cmdio.Info(stderr, "No --key-file given. Run these steps in GCP (gcx runs none of them), then onboard with the key.")
		return o.IO.Encode(cmd.OutOrStdout(), gcpResult{Setup: steps, NextSteps: []gcp.NextStep{}})
	}

	// Ask for confirmation
	fmt.Fprintf(stderr, "Execute setup? This will:\n")
	for i, step := range steps {
		fmt.Fprintf(stderr, "  %d. %s\n", i+1, step.Issue)
	}
	fmt.Fprintf(stderr, "\n")

	var walkErr error
	confirmed, walkErr = o.confirm("Continue?")
	if walkErr != nil || !confirmed {
		return errors.New("setup cancelled")
	}

	// Execute setup steps
	path, err := expandHome(keyFile)
	if err != nil {
		return err
	}

	if err := executor.ExecuteSetupSteps(steps); err != nil {
		returnGCPSetupError(stderr, err, project)
		return err
	}

	cmdio.Success(stderr, "Setup complete. Key created at %s", keyFile)

	// Verify the key file exists before onboarding
	if err := verifyKeyFile(path); err != nil {
		cmdio.Info(stderr, "")
		cmdio.Info(stderr, "⚠ Key file verification failed: %v", err)
		return err
	}

	cmdio.Info(stderr, "Starting onboarding with the new key...")
	select {
	case <-time.After(2 * time.Second):
	case <-ctx.Done():
		return ctx.Err()
	}

	// Continue with onboarding using the new key
	o.KeyFile, o.Project, o.DryRun = path, project, true
	return nil
}

// handleOnboarding processes the onboarding flow with an existing key.
func (o *gcpOpts) handleOnboarding(ctx context.Context, stderr, stdout io.Writer, configOpts *cmdconfig.Options) error {
	key, err := gcp.LoadServiceAccountKey(o.KeyFile)
	if err != nil {
		return err
	}

	project, err := o.resolveProject(o.Project, key.ProjectID(), "--project is required: the key has no project_id")
	if err != nil {
		return err
	}

	projects, err := gcp.Projects(project, o.GrantProjects)
	if err != nil {
		return err
	}

	discovery, err := gcp.Discover(ctx, key, project, projects[1:], gcp.DefaultEndpoints())
	if err != nil {
		return fmt.Errorf("discover GCP services: %w", err)
	}

	result := gcpResult{
		Discovery: discovery, DryRun: o.DryRun, Datasources: []gcpDatasourceResult{},
		NextSteps: gcp.FollowUps(discovery, key.Identity()),
	}

	if discovery.Projects.Error == "" && discovery.Projects.Count > 0 {
		cmdio.Info(stderr, "%s can see %s project(s); one datasource per service queries all of them.",
			key.Identity(), discovery.Projects)
	}

	manifests := gcp.BuildManifests(discovery, key)
	if len(manifests) == 0 {
		cmdio.Warning(stderr, "%s cannot use any supported service in project %q; no datasources created.", key.Identity(), project)
		if len(result.NextSteps) == 0 && !o.DryRun {
			cmdio.Success(stderr, "Onboarding complete; nothing left to do.")
		}
		return o.IO.Encode(stdout, result)
	}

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
		return fmt.Errorf("list datasources: %w", err)
	}

	for _, step := range gcp.Plan(manifests, existing, key, o.Adopt) {
		r := gcpDatasourceResult{UID: step.UID, Type: step.Manifest.PluginType(), Action: step.Action, Reason: step.Reason}
		if step.Action != gcp.ActionSkip && !o.DryRun {
			if err := apply(ctx, transport, step, &r); err != nil {
				return err
			}
		}
		if next := gcp.ResultFollowUp(step, r.Health, r.Message); next != nil {
			result.NextSteps = append(result.NextSteps, *next)
		}
		result.Datasources = append(result.Datasources, r)
	}

	if len(result.NextSteps) == 0 && !o.DryRun {
		cmdio.Success(stderr, "Onboarding complete; nothing left to do.")
	}

	return o.IO.Encode(stdout, result)
}

// gcpResult is the command's output document.
type gcpResult struct {
	Discovery   *gcp.Discovery        `json:"discovery,omitempty" yaml:"discovery,omitempty"`
	DryRun      bool                  `json:"dryRun,omitempty" yaml:"dryRun,omitempty"`
	Datasources []gcpDatasourceResult `json:"datasources,omitempty" yaml:"datasources,omitempty"`
	// Setup is the one-time GCP setup, printed when no key is given.
	Setup []gcp.NextStep `json:"setup,omitempty" yaml:"setup,omitempty"`
	// NextSteps are what is left to do: missing access, skipped datasources,
	// failed health checks. Empty when onboarding is complete.
	NextSteps []gcp.NextStep `json:"nextSteps" yaml:"nextSteps"`
}

type gcpDatasourceResult struct {
	UID    string     `json:"uid" yaml:"uid"`
	Type   string     `json:"type" yaml:"type"`
	Action gcp.Action `json:"action" yaml:"action"`
	Reason string     `json:"reason,omitempty" yaml:"reason,omitempty"`
	Health string     `json:"health,omitempty" yaml:"health,omitempty"`
	// Message is the health check message.
	Message string `json:"message,omitempty" yaml:"message,omitempty"`
}

func gcpCmd() *cobra.Command {
	configOpts := &cmdconfig.Options{}
	opts := &gcpOpts{}

	cmd := &cobra.Command{
		Use:   "gcp",
		Short: "Create Cloud Monitoring and BigQuery datasources for a GCP service account",
		Long: `Discover which GCP services a service account can use, then create one
Grafana datasource per service.

gcx calls the GCP APIs directly with the key, so discovery also checks that
the datasource credentials work. Supported services: Cloud Monitoring and
BigQuery. The private key is stored only as a datasource secure value.

One datasource per service covers every project the service account can see:
these plugins pick the project per query, and --project only sets the default.
Grant the service account viewer roles on a folder or the organization to
query many projects. Nothing is created per project.

Re-running is safe. Datasources created by this command are updated. If
another datasource of the same type already uses the service account or the
same default project, it is skipped. --adopt updates it instead, replacing its
credentials with the key.

Without --key-file, gcx prints the one-time setup steps (enable APIs, create
a service account, grant read-only roles). With --yes, it runs those steps
using gcloud (you create the key manually). With --key-file, it discovers
access and creates datasources. After a run, nextSteps lists anything left to do.`,
		Example: `
	# Print the GCP setup steps for a project
	gcx datasources onboard gcp --project my-project

	# Execute the setup steps (you must create the key manually afterward)
	gcx datasources onboard gcp --project my-project --yes

	# Setup for several projects with execution
	gcx datasources onboard gcp --grant-project team-a --grant-project team-b --yes

	# Preview the plan with an existing key
	gcx datasources onboard gcp --key-file sa.json --dry-run

	# Create the datasources with an existing key
	gcx datasources onboard gcp --key-file sa.json --project my-project

	# Take over datasources set up elsewhere with the same service account
	gcx datasources onboard gcp --key-file sa.json --adopt`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.prompter = defaultGCPPrompter()
			if err := opts.Validate(); err != nil {
				return err
			}
			ctx := cmd.Context()
			stderr := cmd.ErrOrStderr()

			// If no key file, handle the setup path.
			if opts.KeyFile == "" {
				if err := opts.handleSetup(ctx, cmd, configOpts); err != nil {
					return err
				}
			}

			// If we have a key file, handle the onboarding path.
			if opts.KeyFile != "" {
				return opts.handleOnboarding(ctx, stderr, cmd.OutOrStdout(), configOpts)
			}

			return nil
		},
		Annotations: map[string]string{
			"agent.token_cost": "medium",
			"agent.llm_hint":   "Use --project to specify the GCP project. Use --yes to run setup steps automatically with gcloud. Use --key-file with an existing service account key to create datasources.",
		},
	}

	configOpts.BindFlags(cmd.Flags())
	opts.setup(cmd.Flags())
	return cmd
}

// apply executes one planned step, then runs the datasource health check.
func apply(ctx context.Context, t dsclient.Transport, step gcp.Step, r *gcpDatasourceResult) error {
	ds := step.Manifest.ToDatasource()
	switch step.Action {
	case gcp.ActionCreate:
		if _, err := t.Create(ctx, ds); err != nil {
			return fmt.Errorf("create datasource %q: %w", step.UID, err)
		}
	case gcp.ActionUpdate, gcp.ActionAdopt:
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

// gcpTextCodec renders a gcpResult for people: the setup steps, or the
// datasources and what is left to do, with commands ready to copy.
type gcpTextCodec struct{}

func (c *gcpTextCodec) Format() format.Format { return "text" }

func (c *gcpTextCodec) Decode(io.Reader, any) error {
	return errors.New("onboard gcp text codec does not support decoding")
}

func (c *gcpTextCodec) Encode(w io.Writer, value any) error {
	r, ok := value.(gcpResult)
	if !ok {
		return errors.New("invalid data type for onboard gcp text codec: expected gcpResult")
	}
	if len(r.Setup) > 0 {
		writeSteps(w, "Setup", r.Setup, 1)
		return nil
	}
	if len(r.Datasources) > 0 {
		fmt.Fprintln(w, "Datasources:")
		for _, d := range r.Datasources {
			line := fmt.Sprintf("  %-7s %s (%s)", d.Action, d.UID, d.Type)
			if d.Health != "" {
				line += "  health: " + d.Health
			}
			fmt.Fprintln(w, line)
		}
	}
	if len(r.NextSteps) > 0 {
		writeSteps(w, "Next steps", r.NextSteps, 1)
	}
	return nil
}

// writeSteps writes numbered steps, starting at first.
func writeSteps(w io.Writer, title string, steps []gcp.NextStep, first int) {
	fmt.Fprintf(w, "\n%s:\n", title)
	for i, s := range steps {
		fmt.Fprintf(w, "  %d. %s\n", first+i, s.Issue)
		for _, c := range s.Commands {
			fmt.Fprintf(w, "       %s\n", c)
		}
	}
}

// resolveProject returns flag, else fallback, else prompts the user.
func (o *gcpOpts) resolveProject(flag, fallback, missing string) (string, error) {
	if flag != "" {
		return flag, gcp.ValidateProjectID(flag)
	}
	if fallback != "" {
		return fallback, gcp.ValidateProjectID(fallback)
	}
	if !o.prompter.canPrompt() {
		return "", errors.New(missing)
	}
	project, err := o.prompter.promptString("Enter GCP project ID")
	if err != nil {
		return "", err
	}
	if err := gcp.ValidateProjectID(strings.TrimSpace(project)); err != nil {
		return "", err
	}
	return strings.TrimSpace(project), nil
}

// promptProjectSelection shows available projects and lets user pick one.
// Accepts project ID, name, or number (1-indexed).
func (o *gcpOpts) promptProjectSelection(projects []ProjectInfo, currentProject string) (string, error) {
	if len(projects) == 0 {
		return "", nil
	}

	// If only one project, auto-select it
	if len(projects) == 1 {
		return projects[0].ID, nil
	}

	// Show projects with helpful context
	fmt.Fprintf(os.Stderr, "\n")
	cmdio.Info(os.Stderr, "GCP Project")
	cmdio.Info(os.Stderr, "The project the service account lives in and the datasources default to.\nFind it with: gcloud projects list --format=\"value(projectId)\"")
	fmt.Fprintf(os.Stderr, "\n")
	cmdio.Info(os.Stderr, "Found %d projects:", len(projects))
	for i, proj := range projects {
		label := proj.ID
		if proj.Name != "" {
			label = fmt.Sprintf("%s (%s)", proj.ID, proj.Name)
		}
		fmt.Fprintf(os.Stderr, "  %d. %s\n", i+1, label)
	}

	// Accept project ID, name, or number (1-indexed)
	input, err := o.prompter.promptString("Enter project ID, name, or number")
	if err != nil {
		return "", fmt.Errorf("select project: %w", err)
	}

	input = strings.TrimSpace(input)

	// Try to parse as a number first (for menu selection)
	if idx, err := strconv.Atoi(input); err == nil {
		if idx >= 1 && idx <= len(projects) {
			return projects[idx-1].ID, nil
		}
		return "", fmt.Errorf("invalid selection: number must be between 1 and %d", len(projects))
	}

	// Try to match by project ID or name
	for _, proj := range projects {
		if proj.ID == input || proj.Name == input {
			return proj.ID, nil
		}
	}

	return "", fmt.Errorf("project not found: %s", input)
}

// selectProjectForAuto handles project selection for --yes flag.
func (o *gcpOpts) selectProjectForAuto(stderr io.Writer, executor *gcloudExecutor) (string, error) {
	// Try to list available projects
	availableProjects, _ := executor.ListProjects(15)
	switch {
	case len(availableProjects) > 0 && len(availableProjects) <= 15:
		selected, err := o.promptProjectSelection(availableProjects, "")
		if err != nil {
			return "", err
		}
		return selected, nil
	case len(availableProjects) > 15:
		project, err := o.prompter.promptString("Enter GCP project ID")
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(project), nil
	default:
		project, err := o.prompter.promptString("Enter GCP project ID")
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(project), nil
	}
}

// expandHome turns a leading ~/ into the home directory, as the shell does
// for the printed commands.
func expandHome(p string) (string, error) {
	rest, ok := strings.CutPrefix(p, "~/")
	if !ok {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, rest), nil
}

// verifyKeyFile checks that the key file exists, is readable, and contains valid JSON.
func verifyKeyFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("key file does not exist at %s", path)
		}
		return fmt.Errorf("cannot access key file at %s: %w", path, err)
	}

	if info.IsDir() {
		return fmt.Errorf("key path is a directory, not a file: %s", path)
	}

	if info.Size() == 0 {
		return fmt.Errorf("key file is empty: %s", path)
	}

	// Try to read and parse the key file as JSON
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("cannot read key file: %w", err)
	}

	var keyData map[string]any
	if err := json.Unmarshal(data, &keyData); err != nil {
		return fmt.Errorf("key file is not valid JSON: %w", err)
	}

	// Check for required JWT fields
	requiredFields := []string{"type", "private_key", "client_email", "token_uri"}
	for _, field := range requiredFields {
		if _, ok := keyData[field]; !ok {
			return fmt.Errorf("key file missing required field: %s", field)
		}
	}

	return nil
}

// returnGCPSetupError prints helpful error messages based on the error type.
func returnGCPSetupError(stderr io.Writer, err error, project string) {
	errStr := err.Error()

	// Handle rate limit errors
	if strings.Contains(errStr, "429") || strings.Contains(errStr, "RESOURCE_EXHAUSTED") || strings.Contains(errStr, "Quota exceeded") {
		cmdio.Error(stderr, "⚠ GCP quota limit exceeded")
		cmdio.Info(stderr, "Wait a few minutes and try again: gcx datasources onboard gcp --project %s --yes", project)
		return
	}

	// Handle permission errors
	if strings.Contains(errStr, "Permission denied") || strings.Contains(errStr, "PERMISSION_DENIED") {
		cmdio.Error(stderr, "⚠ Permission denied")
		cmdio.Info(stderr, "Your account needs Editor or Owner role on the project")
		return
	}

	// Handle API not enabled errors
	if strings.Contains(errStr, "API not enabled") || (strings.Contains(errStr, "PERMISSION_DENIED") && strings.Contains(errStr, "has not been used")) {
		cmdio.Error(stderr, "⚠ Required API not enabled")
		cmdio.Info(stderr, "Enable these APIs: gcloud services enable cloudresourcemanager.googleapis.com iam.googleapis.com")
		return
	}

	// Generic error
	cmdio.Error(stderr, "⚠ Setup failed: %v", err)
}
