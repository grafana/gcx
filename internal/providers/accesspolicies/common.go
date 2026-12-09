package accesspolicies

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/spf13/pflag"
)

// nameRe matches the names the API accepts for policies and tokens.
var nameRe = regexp.MustCompile(`^[a-z0-9_-]{1,255}$`)

const regionHelp = "Region of the access policy, for example prod-us-central-0 or us (required; list with gcx cloud stacks list-regions)"

func bindRegion(flags *pflag.FlagSet, region *string) {
	flags.StringVar(region, "region", "", regionHelp)
}

func validateRegion(region *string) error {
	*region = strings.TrimSpace(*region)
	if *region == "" {
		return errors.New("--region must not be empty: use --region prod-us-central-0, or list regions with gcx cloud stacks list-regions")
	}
	return nil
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
