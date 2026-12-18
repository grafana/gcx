package azure

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/grafana/gcx/internal/datasources/onboard/flow"
)

// PlanVersion is the version of the plan file format.
const PlanVersion = 1

// Roles the datasource can use. Monitoring Reader is the default: it covers
// metrics and the Azure Monitor APIs without granting read on resource data.
const (
	RoleMonitoringReader   = "Monitoring Reader"
	RoleLogAnalyticsReader = "Log Analytics Reader"
)

// ServiceMonitor is the Azure Monitor datasource.
const ServiceMonitor = "monitor"

// ScopeKind is the kind of resource a role is assigned on.
type ScopeKind string

// The scope kinds a grant can target. Resource groups are the default;
// subscriptions need an explicit opt-in on the plan.
const (
	ScopeResourceGroup ScopeKind = "resourceGroup"
	ScopeSubscription  ScopeKind = "subscription"
)

var (
	guidPattern  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	groupPattern = regexp.MustCompile(`^[A-Za-z0-9_()-][A-Za-z0-9_().-]{0,89}$`)
	namePattern  = regexp.MustCompile(`^[a-z][a-z0-9-]{4,58}[a-z0-9]$`)
)

// Scope identifies where a role is assigned.
type Scope struct {
	Kind          ScopeKind `json:"kind"`
	Subscription  string    `json:"subscription"`
	ResourceGroup string    `json:"resourceGroup,omitempty"`
}

// ID returns the Azure resource ID of the scope.
func (s Scope) ID() string {
	id := "/subscriptions/" + s.Subscription
	if s.Kind == ScopeResourceGroup {
		id += "/resourceGroups/" + s.ResourceGroup
	}
	return id
}

func (s Scope) validate() error {
	if !guidPattern.MatchString(s.Subscription) {
		return fmt.Errorf("invalid subscription ID %q: expected a lowercase GUID", s.Subscription)
	}
	switch s.Kind {
	case ScopeSubscription:
		if s.ResourceGroup != "" {
			return errors.New("a subscription scope must not name a resource group")
		}
	case ScopeResourceGroup:
		if !groupPattern.MatchString(s.ResourceGroup) || strings.HasSuffix(s.ResourceGroup, ".") {
			return fmt.Errorf("invalid resource group name %q", s.ResourceGroup)
		}
	default:
		return fmt.Errorf("unknown scope kind %q", s.Kind)
	}
	return nil
}

// Grant is one role assigned on one scope.
type Grant struct {
	Role  string `json:"role"`
	Scope Scope  `json:"scope"`
}

// Account is an app registration with a service principal and the roles it
// needs. One account serves one subscription.
type Account struct {
	// Name is the app registration display name.
	Name         string  `json:"name"`
	Subscription string  `json:"subscription"`
	Grants       []Grant `json:"grants"`
}

// Datasource is a datasource the plan will create.
type Datasource struct {
	Service string `json:"service"`
	// Account is the Name of the account whose credential the datasource uses.
	Account      string `json:"account"`
	Subscription string `json:"subscription"`
}

// Plan is the file written by a dry run and handed to an administrator. It
// never contains credentials.
type Plan struct {
	Version   int    `json:"version"`
	WrittenBy string `json:"writtenBy"`
	Tenant    string `json:"tenant"`
	// AllowSubscriptionScope records the person's explicit opt-in to grants on
	// a whole subscription. Without it, such a grant makes the plan invalid.
	AllowSubscriptionScope bool         `json:"allowSubscriptionScope,omitempty"`
	Accounts               []Account    `json:"accounts"`
	Datasources            []Datasource `json:"datasources"`
}

// Validate reports the first problem that would make the plan unsafe to apply.
// Identifiers are checked strictly because they are printed into commands for
// an administrator to run.
func (p Plan) Validate() error {
	if p.Version != PlanVersion {
		return fmt.Errorf("unsupported plan version %d (expected %d)", p.Version, PlanVersion)
	}
	if !guidPattern.MatchString(p.Tenant) {
		return fmt.Errorf("invalid tenant ID %q: expected a lowercase GUID", p.Tenant)
	}
	if len(p.Accounts) == 0 {
		return errors.New("plan has no accounts")
	}
	names := make(map[string]string, len(p.Accounts))
	for _, a := range p.Accounts {
		if !namePattern.MatchString(a.Name) {
			return fmt.Errorf("invalid account name %q: use 6-60 lowercase letters, digits and hyphens", a.Name)
		}
		if !guidPattern.MatchString(a.Subscription) {
			return fmt.Errorf("account %q: invalid subscription ID %q", a.Name, a.Subscription)
		}
		if _, dup := names[a.Name]; dup {
			return fmt.Errorf("duplicate account %q", a.Name)
		}
		names[a.Name] = a.Subscription
		if len(a.Grants) == 0 {
			return fmt.Errorf("account %q has no grants", a.Name)
		}
		for _, g := range a.Grants {
			if err := p.validateGrant(a, g); err != nil {
				return fmt.Errorf("account %q: %w", a.Name, err)
			}
		}
	}
	for _, d := range p.Datasources {
		if d.Service != ServiceMonitor {
			return fmt.Errorf("unknown datasource service %q", d.Service)
		}
		sub, ok := names[d.Account]
		if !ok {
			return fmt.Errorf("datasource %q refers to unknown account %q", d.Service, d.Account)
		}
		if d.Subscription != sub {
			return fmt.Errorf("datasource %q for account %q names a different subscription", d.Service, d.Account)
		}
	}
	return nil
}

func (p Plan) validateGrant(a Account, g Grant) error {
	if g.Role != RoleMonitoringReader && g.Role != RoleLogAnalyticsReader {
		return fmt.Errorf("unknown role %q", g.Role)
	}
	if err := g.Scope.validate(); err != nil {
		return err
	}
	if g.Scope.Subscription != a.Subscription {
		return errors.New("a grant must stay within the account's own subscription")
	}
	if g.Scope.Kind == ScopeSubscription && !p.AllowSubscriptionScope {
		return errors.New("a grant on a whole subscription needs the explicit subscription-scope opt-in")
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

// ParsePlan decodes and validates a plan file. Unknown fields are rejected.
func ParsePlan(data []byte) (Plan, error) {
	var p Plan
	if err := flow.DecodeStrict(data, &p); err != nil {
		return Plan{}, err
	}
	if err := p.Validate(); err != nil {
		return Plan{}, err
	}
	return p, nil
}

// AdminCommands returns the az commands that create the app registrations and
// assign their roles, for an administrator who holds the rights the person
// lacks. Client secrets are not included: they are created for Grafana, not for
// a handoff. Every argument is shell-quoted.
func (p Plan) AdminCommands() ([]string, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	accounts := append([]Account(nil), p.Accounts...)
	sort.Slice(accounts, func(i, j int) bool { return accounts[i].Name < accounts[j].Name })
	var cmds []string
	for i, a := range accounts {
		v := fmt.Sprintf("APP_ID_%d", i+1)
		cmds = append(cmds,
			fmt.Sprintf("%s=$(az ad app create --display-name %s --query appId -o tsv)", v, flow.ShellQuote(a.Name)),
			fmt.Sprintf("az ad sp create --id \"$%s\"", v))
		for _, g := range a.Grants {
			cmds = append(cmds, fmt.Sprintf("az role assignment create --assignee \"$%s\" --role %s --scope %s",
				v, flow.ShellQuote(g.Role), flow.ShellQuote(g.Scope.ID())))
		}
	}
	return cmds, nil
}
