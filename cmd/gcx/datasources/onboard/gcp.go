package onboard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"charm.land/huh/v2"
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
type prompter struct {
	canPrompt       func() bool
	promptProjectID func() (string, error)
}

// defaultPrompter returns the standard prompter that asks for input at a terminal.
func defaultPrompter() *prompter {
	return &prompter{
		canPrompt: func() bool {
			return term.IsTerminal(int(os.Stdin.Fd())) && !agent.IsAgentMode()
		},
		promptProjectID: func() (string, error) {
			var id string
			err := huh.NewForm(huh.NewGroup(
				huh.NewInput().
					Title("GCP project ID").
					Description("The project the service account lives in and the datasources default to.\n" +
						"Find it with: gcloud projects list --format=\"value(projectId)\"").
					Validate(func(s string) error { return gcp.ValidateProjectID(strings.TrimSpace(s)) }).
					Value(&id),
			)).Run()
			return strings.TrimSpace(id), err
		},
	}
}

type gcpOpts struct {
	IO             cmdio.Options
	Project        string
	KeyFile        string
	ServiceAccount string
	GrantProjects  []string
	PrintSetup     bool
	AllSteps       bool
	DryRun         bool
	Adopt          bool
	prompter       *prompter
}

func (o *gcpOpts) setup(flags *pflag.FlagSet) {
	flags.StringVar(&o.Project, "project", "", "Default GCP project of the datasources (defaults to the key's project)")
	flags.StringVar(&o.KeyFile, "key-file", "", "Path to a GCP service account JSON key. Without it, gcx prints the setup steps that create one")
	flags.StringSliceVar(&o.GrantProjects, "grant-project", nil, "Another project the datasources should query (repeatable or comma-separated). Without --project, the first one is where the service account lives")
	flags.StringVar(&o.ServiceAccount, "service-account", gcp.DefaultServiceAccountName, "Service account name used in the printed setup steps")
	flags.BoolVar(&o.AllSteps, "all-steps", false, "Print every setup step at once instead of one at a time at a terminal")
	flags.BoolVar(&o.PrintSetup, "print-setup", false, "Print the GCP setup steps for --project and exit; gcx runs none of them")
	flags.BoolVar(&o.DryRun, "dry-run", false, "Discover and show the plan without changing any datasource")
	flags.BoolVar(&o.Adopt, "adopt", false, "Update existing datasources that use this service account or default project instead of skipping them (replaces their credentials)")
	// People get readable text; -o json/yaml and agent mode get the document.
	o.IO.RegisterCustomCodec("text", &gcpTextCodec{})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
}

// walkthrough reports whether setup is shown one step at a time: a person at
// a terminal asked for the default text output and not for every step.
func (o *gcpOpts) walkthrough() bool {
	return !o.PrintSetup && !o.AllSteps && (o.IO.OutputFormat == "" || o.IO.OutputFormat == "text") && o.prompter.canPrompt()
}

func (o *gcpOpts) Validate() error {
	return o.IO.Validate()
}

// handleSetup processes the GCP setup flow: printing or walking through setup steps.
func (o *gcpOpts) handleSetup(cmd *cobra.Command) error {
	stderr := cmd.ErrOrStderr()

	first := ""
	if len(o.GrantProjects) > 0 {
		first = strings.TrimSpace(o.GrantProjects[0])
	}
	project, err := o.resolveProject(o.Project, first,
		"--project or --grant-project is required to print the setup steps (or pass --key-file to onboard with an existing key)")
	if errors.Is(err, huh.ErrUserAborted) {
		fmt.Fprintln(stderr, "Aborted.")
		return nil
	}
	if err != nil {
		return err
	}

	projects, err := gcp.Projects(project, o.GrantProjects)
	if err != nil {
		return err
	}

	keyFile := gcp.DefaultKeyFile(project, o.ServiceAccount)
	steps := gcp.SetupSteps(projects, o.ServiceAccount, keyFile)

	if !o.walkthrough() {
		if !o.PrintSetup {
			cmdio.Info(stderr, "No --key-file given. Run these steps in GCP (gcx runs none of them), then onboard with the key.")
		}
		return o.IO.Encode(cmd.OutOrStdout(), gcpResult{Setup: steps, NextSteps: []gcp.NextStep{}})
	}

	path, err := expandHome(keyFile)
	if err != nil {
		return err
	}

	runNow, err := walkSetup(stderr, steps, func() error {
		if _, err := os.Stat(path); err != nil {
			return fmt.Errorf("%s does not exist yet. Finish the key step (step 4), then choose Run it now again", keyFile)
		}
		return nil
	}, defaultChooseStep)
	if errors.Is(err, huh.ErrUserAborted) {
		fmt.Fprintln(stderr, "Aborted. Run the command again to resume.")
		return nil
	}
	if err != nil || !runNow {
		return err
	}

	// Continue with the key, as the last step's command would.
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
	if errors.Is(err, huh.ErrUserAborted) {
		fmt.Fprintln(stderr, "Aborted.")
		return nil
	}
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

gcx never changes GCP. Without --key-file it prints the one-time setup steps
(enable APIs, create a service account, grant read-only roles, create a key).
After a run, nextSteps lists anything left to do, such as a missing role or a
disabled API, with the gcloud command that fixes it.`,
		Example: `
	# Print the GCP setup steps for a project
	gcx datasources onboard gcp --project my-project

	# Setup for several projects: the account lives in team-a, no prompt
	gcx datasources onboard gcp --grant-project team-a --grant-project team-b

	# Preview the plan (no datasource is changed; secrets are not printed)
	gcx datasources onboard gcp --key-file sa.json --dry-run

	# Create the datasources
	gcx datasources onboard gcp --key-file sa.json --project my-project

	# Take over datasources set up elsewhere with the same service account
	gcx datasources onboard gcp --key-file sa.json --adopt`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.prompter = defaultPrompter()
			if err := opts.Validate(); err != nil {
				return err
			}
			ctx := cmd.Context()
			stderr := cmd.ErrOrStderr()

			// If no key file or explicit setup request, handle the setup path.
			if opts.PrintSetup || opts.KeyFile == "" {
				if err := opts.handleSetup(cmd); err != nil {
					return err
				}
			}

			// If we have a key file, handle the onboarding path.
			if opts.KeyFile != "" {
				return opts.handleOnboarding(ctx, stderr, cmd.OutOrStdout(), configOpts)
			}

			return nil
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
	return o.prompter.promptProjectID()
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
