package accesspolicies

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/grafana/gcx/internal/cloud"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// nameRe matches the names the API accepts for policies and tokens.
var nameRe = regexp.MustCompile(`^[a-z0-9_-]{1,255}$`)

const (
	regionHelp = "Region of the access policy, for example prod-us-central-0 or us (required; list with gcx cloud stacks list-regions)"
	orgHelp    = "Organisation slug, required when signed in with gcx cloud login; omit with an access policy token (list with gcx cloud orgs list)"
)

// locationFlags are the --region and --org flags every command takes.
type locationFlags struct {
	Region  string
	Org     string
	orgFlag *pflag.Flag
}

func (l *locationFlags) bind(flags *pflag.FlagSet) {
	flags.StringVar(&l.Region, "region", "", regionHelp)
	flags.StringVar(&l.Org, "org", "", orgHelp)
	l.orgFlag = flags.Lookup("org")
}

func (l *locationFlags) validate() error {
	l.Region = strings.TrimSpace(l.Region)
	l.Org = strings.TrimSpace(l.Org)
	if l.Region == "" {
		return errors.New("--region must not be empty: use --region prod-us-central-0, or list regions with gcx cloud stacks list-regions")
	}
	if l.Org == "" && l.orgFlag.Changed {
		return errors.New("--org must not be empty: use --org <org-slug>, or omit it with an access policy token")
	}
	return nil
}

// load returns the cloud client and the location to send requests to. The API
// takes a numeric org ID, so --org is resolved through the user's org
// memberships.
func (l *locationFlags) load(cmd *cobra.Command, loader *providers.ConfigLoader) (*cloud.GCOMClient, cloud.AccessPolicyLocation, error) {
	loc := cloud.AccessPolicyLocation{Region: l.Region}
	cfg, err := loader.LoadCloudTokenConfig(cmd.Context())
	if err != nil {
		return nil, loc, err
	}
	if l.Org == "" {
		return cfg.Client, loc, nil
	}
	orgs, err := cfg.Client.ListOrgs(cmd.Context())
	if errors.Is(err, cloud.ErrUserOAuthRequired) {
		return nil, loc, gcxerrors.NewCommandUsageError(cmd, "--org needs a sign-in with gcx cloud login: an access policy token belongs to one organisation, so omit --org", nil)
	}
	if err != nil {
		return nil, loc, fmt.Errorf("failed to list cloud organisations: %w", err)
	}
	for _, org := range orgs {
		if org.Slug == l.Org {
			if org.ID <= 0 {
				return nil, loc, fmt.Errorf("the organisation list returned %q without an ID, so --org cannot be resolved: use an access policy token until Grafana Cloud returns organisation IDs", l.Org)
			}
			loc.OrgID = org.ID
			return cfg.Client, loc, nil
		}
	}
	return nil, loc, gcxerrors.NewCommandUsageError(cmd, fmt.Sprintf("you are not a member of organisation %q: list your organisations with gcx cloud orgs list", l.Org), nil)
}

func validateName(kind, name string) error {
	if !nameRe.MatchString(name) {
		return fmt.Errorf("invalid %s name %q: use 1-255 lowercase letters, digits, hyphens or underscores, for example my-%s", kind, name, kind)
	}
	return nil
}

func validateID(kind, id, listCommand string) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("%s ID must not be empty: find it with %s --region <region> --json id,name", kind, listCommand)
	}
	return nil
}

// truncateList applies --limit and discloses partial results: the total is
// known when every page was read, and unknown when pages remain.
func truncateList[T any](items []T, limit int, hasMore bool) ([]T, *cmdio.ListMeta) {
	if !hasMore {
		return cmdio.TruncateCompleteList(items, limit)
	}
	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}
	return items, cmdio.PagedListMeta(len(items), limit, true, 0)
}

func validateOneOf(flag, value string, allowed ...string) error {
	if value == "" || slices.Contains(allowed, value) {
		return nil
	}
	return fmt.Errorf("invalid %s %q: use one of %s", flag, value, strings.Join(allowed, ", "))
}

func mutationTable() cmdio.TableAdapter[cmdio.SingleMutation, cmdio.SingleMutation] {
	return cmdio.TableAdapter[cmdio.SingleMutation, cmdio.SingleMutation]{
		Table: cmdio.Table[cmdio.SingleMutation]{Columns: []cmdio.Column[cmdio.SingleMutation]{
			{Header: "ACTION", Content: func(m cmdio.SingleMutation) string { return m.Action }},
			{Header: "KIND", Content: func(m cmdio.SingleMutation) string { return m.Target.Kind }},
			{Header: "ID", Content: func(m cmdio.SingleMutation) string { return m.Target.ID }},
			{Header: "NAME", Content: func(m cmdio.SingleMutation) string { return m.Target.Name }},
			{Header: "DRY RUN", Content: func(m cmdio.SingleMutation) string { return strconv.FormatBool(m.DryRun) }},
		}},
		Rows: func(m cmdio.SingleMutation) ([]cmdio.SingleMutation, error) { return []cmdio.SingleMutation{m}, nil },
	}
}

func bindMutationOutput(o *cmdio.Options, flags *pflag.FlagSet) {
	o.RegisterCustomCodec(cmdio.FormatTable, mutationTable().Codec(cmdio.FormatTable))
	o.DefaultFormat(cmdio.FormatTable)
	o.BindFlags(flags)
}

func changed() *bool {
	c := true
	return &c
}
