package gcp

import (
	"errors"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"strings"
)

// DefaultServiceAccountName is the account the setup steps create.
const DefaultServiceAccountName = "grafana-datasources"

// Roles the service account needs, per purpose.
const (
	RoleMonitoringViewer = "roles/monitoring.viewer"
	RoleBigQueryViewer   = "roles/bigquery.dataViewer"
	RoleBigQueryJobUser  = "roles/bigquery.jobUser"
	RoleBrowser          = "roles/browser"
)

// APIs the datasources and discovery call.
const (
	APIMonitoring      = "monitoring.googleapis.com"
	APIBigQuery        = "bigquery.googleapis.com"
	APIResourceManager = "cloudresourcemanager.googleapis.com"
)

// NextStep is one thing the user has to do, with the commands that do it.
// gcx never runs them: they change GCP and are run by someone with the rights.
type NextStep struct {
	Issue    string   `json:"issue" yaml:"issue"`
	Commands []string `json:"commands,omitempty" yaml:"commands,omitempty"`
}

// KeyDir is where the printed setup stores keys: private, next to the gcx
// config, and outside any repository or temporary directory.
const KeyDir = "~/.config/gcx/keys"

// DefaultKeyFile is the key path the printed setup uses. The project is in the
// name so keys for different projects do not overwrite each other.
func DefaultKeyFile(project, saName string) string {
	return KeyDir + "/" + saName + "-" + project + ".json"
}

// MaxProjects bounds --grant-project. Beyond it, grant roles on a folder.
const MaxProjects = 50

// Projects returns the default project followed by the other projects to
// grant access in, validated, without duplicates, and bounded by MaxProjects.
func Projects(defaultProject string, others []string) ([]string, error) {
	if err := ValidateProjectID(defaultProject); err != nil {
		return nil, fmt.Errorf("project %q: %w", defaultProject, err)
	}
	out := []string{defaultProject}
	seen := map[string]bool{defaultProject: true}
	for _, p := range others {
		p = strings.TrimSpace(p)
		if seen[p] {
			continue
		}
		if err := ValidateProjectID(p); err != nil {
			return nil, fmt.Errorf("--grant-project %q: %w", p, err)
		}
		seen[p] = true
		out = append(out, p)
	}
	if len(out) > MaxProjects {
		return nil, fmt.Errorf("%d projects is more than the limit of %d; grant the roles on a folder or the organization instead", len(out), MaxProjects)
	}
	return out, nil
}

// SetupSteps are the one-time GCP steps that produce a key for onboarding.
// projects[0] is where the service account lives and what queries are billed
// to; every project gets read access.
func SetupSteps(projects []string, saName, keyFile string) []NextStep {
	home := projects[0]
	email := ServiceAccountEmail(saName, home)
	grants := make([]string, 0, 3*len(projects)+1)
	for _, p := range projects {
		for _, role := range []string{RoleMonitoringViewer, RoleBigQueryViewer, RoleBrowser} {
			grants = append(grants, grantRole(p, email, role))
		}
	}
	// Queries run as jobs billed to the default project only.
	grants = append(grants, grantRole(home, email, RoleBigQueryJobUser))

	grantIssue := fmt.Sprintf("Grant it read-only roles in %s (BigQuery queries are billed to %s)", strings.Join(projects, ", "), home)
	enableIssue := "Enable the APIs the datasources call"
	if len(projects) > 1 {
		enableIssue += fmt.Sprintf(" in %s, which API calls are billed to; discovery reports any other project that needs them", home)
	}
	var runCmd strings.Builder
	fmt.Fprintf(&runCmd, "gcx datasources onboard gcp --key-file %s --project %s", keyFile, home)
	for _, p := range projects[1:] {
		fmt.Fprintf(&runCmd, " --grant-project %s", p)
	}
	run := runCmd.String()
	return []NextStep{
		{Issue: enableIssue,
			Commands: []string{fmt.Sprintf("gcloud services enable %s %s %s --project %s", APIMonitoring, APIBigQuery, APIResourceManager, home)}},
		{Issue: fmt.Sprintf("Create a service account for Grafana in project %s (skipped if it already exists)", home),
			Commands: []string{fmt.Sprintf("gcloud iam service-accounts describe %s --project %s >/dev/null 2>&1 || gcloud iam service-accounts create %s --project %s --display-name %q",
				email, home, saName, home, "Grafana datasources")}},
		{Issue: grantIssue, Commands: grants},
		{Issue: "Create a key. Each run adds a new key, so reuse an existing key file if you have one, and delete keys you no longer have (blocked where the org policy iam.disableServiceAccountKeyCreation is set)",
			Commands: []string{
				fmt.Sprintf("gcloud iam service-accounts keys list --iam-account %s --managed-by user", email),
				"mkdir -p -m 700 " + path.Dir(keyFile),
				fmt.Sprintf("gcloud iam service-accounts keys create %s --iam-account %s", keyFile, email),
				"chmod 600 " + keyFile,
			}},
		{Issue: "Save the key and run onboarding (role changes can take a few minutes to apply)",
			Commands: []string{run + " --dry-run"}},
	}
}

var projectIDPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)

// ValidateProjectID checks GCP's project ID rules: 6–30 lowercase letters,
// digits, or hyphens, starting with a letter and not ending with a hyphen.
// Project names and numbers are not IDs, so they are rejected with a hint.
func ValidateProjectID(id string) error {
	switch {
	case id == "":
		return errors.New("project ID is required")
	case projectIDPattern.MatchString(id):
		return nil
	case regexp.MustCompile(`^[0-9]+$`).MatchString(id):
		return errors.New("that is a project number; enter the project ID (e.g. my-project-123)")
	default:
		return errors.New("not a project ID: use 6–30 lowercase letters, digits, or hyphens, starting with a letter (the ID, not the display name)")
	}
}

// ServiceAccountEmail is the email of a user-managed service account.
func ServiceAccountEmail(name, project string) string {
	return name + "@" + project + ".iam.gserviceaccount.com"
}

func grantRole(project, member, role string) string {
	return fmt.Sprintf("gcloud projects add-iam-policy-binding %s --member serviceAccount:%s --role %s --condition None", project, member, role)
}

// FollowUps turns discovery failures into the steps that fix them.
func FollowUps(d *Discovery, identity string) []NextStep {
	var out []NextStep
	if s := serviceFollowUp("Cloud Monitoring", d.CloudMonitoring, d.ProjectID, identity, APIMonitoring, RoleMonitoringViewer); s != nil {
		out = append(out, *s)
	}
	if s := serviceFollowUp("BigQuery", d.BigQuery, d.ProjectID, identity, APIBigQuery, RoleBigQueryViewer, RoleBigQueryJobUser); s != nil {
		out = append(out, *s)
	}
	for _, o := range d.OtherProjects {
		if s := serviceFollowUp("Cloud Monitoring", o.CloudMonitoring, o.ProjectID, identity, APIMonitoring, RoleMonitoringViewer); s != nil {
			out = append(out, *s)
		}
		if s := serviceFollowUp("BigQuery", o.BigQuery, o.ProjectID, identity, APIBigQuery, RoleBigQueryViewer); s != nil {
			out = append(out, *s)
		}
	}
	p := d.Projects
	switch {
	case p.Error != "":
		if s := serviceFollowUp("Project count", ServiceStatus{Error: p.Error, Status: p.Status}, d.ProjectID, identity, APIResourceManager, RoleBrowser); s != nil {
			s.Issue += " (optional: the datasources work without it)"
			out = append(out, *s)
		}
	case p.Count == 0:
		out = append(out, NextStep{
			Issue:    "Project search found no projects (optional: the datasources work without it). Grant roles/browser, or wait a few minutes if you just did",
			Commands: []string{grantRole(d.ProjectID, identity, RoleBrowser)},
		})
	}
	return out
}

func serviceFollowUp(name string, s ServiceStatus, project, identity, api string, roles ...string) *NextStep {
	if s.Available || s.Error == "" {
		return nil
	}
	msg := strings.ToLower(s.Error)
	switch {
	case strings.Contains(msg, "has not been used") || strings.Contains(msg, "is disabled") || strings.Contains(msg, "service_disabled"):
		return &NextStep{
			Issue:    fmt.Sprintf("%s: the %s API is disabled in project %s", name, api, project),
			Commands: []string{fmt.Sprintf("gcloud services enable %s --project %s", api, project)},
		}
	case strings.Contains(msg, "insufficient authentication scopes"):
		return &NextStep{Issue: fmt.Sprintf("%s: gcx requested the wrong OAuth scopes; report this as a gcx bug (%s)", name, s.Error)}
	case s.Status == http.StatusForbidden:
		cmds := make([]string, 0, len(roles))
		for _, r := range roles {
			cmds = append(cmds, grantRole(project, identity, r))
		}
		return &NextStep{
			Issue:    fmt.Sprintf("%s: %s lacks access in project %s (%s)", name, identity, project, s.Error),
			Commands: cmds,
		}
	case s.Status == http.StatusNotFound:
		return &NextStep{Issue: fmt.Sprintf("%s: project %s was not found; check --project", name, project)}
	case s.Status == http.StatusUnauthorized:
		return &NextStep{Issue: name + ": GCP rejected the key; it may be deleted or disabled. Create a new one",
			Commands: []string{"gcloud iam service-accounts keys create <new-key.json> --iam-account " + identity}}
	default:
		return &NextStep{Issue: fmt.Sprintf("%s: %s", name, s.Error)}
	}
}

// ResultFollowUp is the step left after applying one planned step: a skipped
// datasource or a failed health check. It returns nil when nothing is left.
func ResultFollowUp(step Step, health, message string) *NextStep {
	if step.Action == ActionSkip {
		return &NextStep{Issue: step.Reason}
	}
	if health == "" || strings.EqualFold(health, "OK") {
		return nil
	}
	issue := fmt.Sprintf("Datasource %s health check is %s: %s", step.UID, health, message)
	if step.Manifest.PluginType() == BigQueryPluginID {
		issue += ". BigQuery queries also need " + RoleBigQueryJobUser + ", which discovery cannot check"
	}
	return &NextStep{Issue: issue, Commands: []string{"gcx datasources health " + step.UID}}
}
