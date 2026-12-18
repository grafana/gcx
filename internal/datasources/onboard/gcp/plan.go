package gcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// PlanVersion is the version of the plan file format.
const PlanVersion = 1

// Roles used by the datasources. Browser is optional: it only enables project
// search.
const (
	RoleMonitoringViewer = "roles/monitoring.viewer"
	RoleBigQueryViewer   = "roles/bigquery.dataViewer"
	RoleBigQueryJobUser  = "roles/bigquery.jobUser"
	RoleBrowser          = "roles/browser"
)

// Datasource service names.
const (
	ServiceMonitoring = "monitoring"
	ServiceBigQuery   = "bigquery"
)

// ScopeKind is the kind of node a role is granted on.
type ScopeKind string

// The node kinds a grant can target.
const (
	ScopeProject      ScopeKind = "project"
	ScopeFolder       ScopeKind = "folder"
	ScopeOrganization ScopeKind = "organization"
)

var (
	projectIDPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	numericPattern   = regexp.MustCompile(`^[0-9]{1,20}$`)
	accountPattern   = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
)

// Scope identifies the node a grant is made on.
type Scope struct {
	Kind ScopeKind `json:"kind"`
	ID   string    `json:"id"`
}

func (s Scope) validate() error {
	switch s.Kind {
	case ScopeProject:
		if !projectIDPattern.MatchString(s.ID) {
			return fmt.Errorf("invalid project ID %q: use the project ID, not its number or display name", s.ID)
		}
	case ScopeFolder, ScopeOrganization:
		if !numericPattern.MatchString(s.ID) {
			return fmt.Errorf("invalid %s ID %q: expected digits", s.Kind, s.ID)
		}
	default:
		return fmt.Errorf("unknown scope kind %q", s.Kind)
	}
	return nil
}

// Grant is one role on one scope. Reach lists the project IDs the grant covers
// when it is above project level, so the plan can show its blast radius.
type Grant struct {
	Role  string   `json:"role"`
	Scope Scope    `json:"scope"`
	Reach []string `json:"reach,omitempty"`
}

// Account is a service account to create, with the roles it needs.
type Account struct {
	// Name is the service account ID, the part of the email before the @.
	Name string `json:"name"`
	// Project is the project the account lives in.
	Project string  `json:"project"`
	Grants  []Grant `json:"grants"`
}

// Email returns the service account email address.
func (a Account) Email() string {
	return a.Name + "@" + a.Project + ".iam.gserviceaccount.com"
}

// Datasource is a datasource the plan will create or update.
type Datasource struct {
	// Service is ServiceMonitoring or ServiceBigQuery.
	Service string `json:"service"`
	// Account is the Email of the account whose key the datasource uses.
	Account string `json:"account"`
	// DefaultProject is where queries run and are billed.
	DefaultProject string `json:"defaultProject"`
}

// Plan is the file written by a dry run and handed to an administrator. It
// never contains credentials.
type Plan struct {
	Version     int          `json:"version"`
	WrittenBy   string       `json:"writtenBy"`
	Accounts    []Account    `json:"accounts"`
	Datasources []Datasource `json:"datasources"`
}

// Validate reports the first problem that would make the plan unsafe to apply.
// Identifiers are checked strictly because they are printed into commands for
// an administrator to run.
func (p Plan) Validate() error {
	if p.Version != PlanVersion {
		return fmt.Errorf("unsupported plan version %d (expected %d)", p.Version, PlanVersion)
	}
	if len(p.Accounts) == 0 {
		return errors.New("plan has no accounts")
	}
	names := make(map[string]bool, len(p.Accounts))
	for _, a := range p.Accounts {
		if !accountPattern.MatchString(a.Name) {
			return fmt.Errorf("invalid account name %q: use 6-30 lowercase letters, digits and hyphens", a.Name)
		}
		if !projectIDPattern.MatchString(a.Project) {
			return fmt.Errorf("account %q: invalid project ID %q", a.Name, a.Project)
		}
		if names[a.Email()] {
			return fmt.Errorf("duplicate account %q", a.Email())
		}
		names[a.Email()] = true
		for _, g := range a.Grants {
			if !isKnownRole(g.Role) {
				return fmt.Errorf("account %q: unknown role %q", a.Name, g.Role)
			}
			if err := g.Scope.validate(); err != nil {
				return fmt.Errorf("account %q: %w", a.Name, err)
			}
		}
	}
	for _, d := range p.Datasources {
		if !isKnownService(d.Service) {
			return fmt.Errorf("unknown datasource service %q", d.Service)
		}
		if !names[d.Account] {
			return fmt.Errorf("datasource %q refers to unknown account %q", d.Service, d.Account)
		}
		if !projectIDPattern.MatchString(d.DefaultProject) {
			return fmt.Errorf("datasource %q: invalid default project %q", d.Service, d.DefaultProject)
		}
	}
	return nil
}

// Marshal encodes the plan as indented JSON after validating it.
func (p Plan) Marshal() ([]byte, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return json.MarshalIndent(p, "", "  ")
}

// ParsePlan decodes and validates a plan file. Unknown fields are rejected so
// a plan written by a newer gcx is not silently half-applied.
func ParsePlan(data []byte) (Plan, error) {
	var p Plan
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return Plan{}, fmt.Errorf("reading plan: %w", err)
	}
	if err := p.Validate(); err != nil {
		return Plan{}, err
	}
	return p, nil
}

// AdminCommands returns the gcloud commands that apply the plan's setup and
// grants, for an administrator who holds the rights the person lacks. Keys are
// not included: they are created for Grafana, not for a handoff. The plan must
// be valid, which keeps every identifier shell-safe.
func (p Plan) AdminCommands() ([]string, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	projects := map[string]bool{}
	for _, a := range p.Accounts {
		projects[a.Project] = true
	}
	for _, d := range p.Datasources {
		projects[d.DefaultProject] = true
	}
	ids := make([]string, 0, len(projects))
	for id := range projects {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	var cmds []string
	for _, id := range ids {
		cmds = append(cmds,
			"gcloud services enable monitoring.googleapis.com bigquery.googleapis.com cloudresourcemanager.googleapis.com --project="+id)
	}
	for _, a := range p.Accounts {
		cmds = append(cmds, fmt.Sprintf(
			"gcloud iam service-accounts create %s --project=%s --display-name=Grafana", a.Name, a.Project))
		for _, g := range a.Grants {
			cmds = append(cmds, bindingCommand(g, a.Email()))
		}
	}
	return cmds, nil
}

func bindingCommand(g Grant, email string) string {
	member := "--member=serviceAccount:" + email
	role := "--role=" + g.Role
	switch g.Scope.Kind {
	case ScopeFolder:
		return fmt.Sprintf("gcloud resource-manager folders add-iam-policy-binding %s %s %s", g.Scope.ID, member, role)
	case ScopeOrganization:
		return fmt.Sprintf("gcloud organizations add-iam-policy-binding %s %s %s", g.Scope.ID, member, role)
	default:
		return fmt.Sprintf("gcloud projects add-iam-policy-binding %s %s %s", g.Scope.ID, member, role)
	}
}

func isKnownRole(role string) bool {
	switch role {
	case RoleMonitoringViewer, RoleBigQueryViewer, RoleBigQueryJobUser, RoleBrowser:
		return true
	}
	return false
}

func isKnownService(service string) bool {
	return service == ServiceMonitoring || service == ServiceBigQuery
}
