package irm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/resources/adapter"
	"github.com/grafana/gcx/internal/style"
	"github.com/grafana/gcx/internal/terminal"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// ---------------------------------------------------------------------------
// Resource group command builder
// ---------------------------------------------------------------------------

type listOpts struct {
	IO       cmdio.Options
	Resource string
}

func (o *listOpts) setup(flags *pflag.FlagSet, resource string) {
	o.Resource = resource
	// Every OnCall resource command built here defaults to the `table`
	// codec; the switch below registers the matching table/wide codecs per
	// resource type.
	switch resource {
	case "personal-notification-rules":
		cmdio.RegisterTable(&o.IO, personalNotificationRuleTable())
	case "integrations":
		cmdio.RegisterTable(&o.IO, integrationTable())
	case "escalation-chains":
		cmdio.RegisterTable(&o.IO, escalationChainTable())
	case "escalation-policies":
		cmdio.RegisterTable(&o.IO, escalationPolicyTable())
	case "schedules":
		cmdio.RegisterTable(&o.IO, scheduleTable())
	case "shifts":
		cmdio.RegisterTable(&o.IO, shiftTable())
	case "routes":
		cmdio.RegisterTable(&o.IO, routeTable())
	case "webhooks":
		cmdio.RegisterTable(&o.IO, webhookTable())
	case "alert-groups":
		o.IO.RegisterCustomCodec("table", &alertGroupTableCodec{})
		o.IO.RegisterCustomCodec("wide", &alertGroupTableCodec{Wide: true})
	case "users":
		cmdio.RegisterTable(&o.IO, userTable())
	case "teams":
		cmdio.RegisterTable(&o.IO, teamTable())
	case "user-groups":
		cmdio.RegisterTable(&o.IO, userGroupTable())
	case "slack-channels":
		cmdio.RegisterTable(&o.IO, slackChannelTable())
	case "alerts":
		// `alert-groups list-alerts <group-id>` dispatches via this case.
		o.IO.RegisterCustomCodec("table", &alertTableCodec{})
		o.IO.RegisterCustomCodec("wide", &alertTableCodec{Wide: true})
	case "organizations":
		cmdio.RegisterTable(&o.IO, organizationTable())
	case "resolution-notes":
		cmdio.RegisterTable(&o.IO, resolutionNoteTable())
	case "shift-swaps":
		cmdio.RegisterTable(&o.IO, shiftSwapTable())
	}
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
}

type getOpts struct {
	IO cmdio.Options
}

func (o *getOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
}

type mutateOpts struct {
	IO   cmdio.Options
	File string
}

func (o *mutateOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
	flags.StringVarP(&o.File, "filename", "f", "", "File containing the resource definition (JSON/YAML, use - for stdin)")
}

type deleteOpts struct {
	IO    cmdio.Options
	Force bool
}

func (o *deleteOpts) setup(flags *pflag.FlagSet, label string) {
	flags.BoolVar(&o.Force, "force", false, "Skip confirmation prompt")
	// The delete result is a SingleMutation document through the codec
	// system: the default text codec reproduces the familiar
	// "Deleted <label> <id>" line byte-for-byte; agent mode and explicit
	// -o json/yaml get the structured document.
	o.IO.RegisterCustomCodec("text", &mutationResultTextCodec[cmdio.SingleMutation]{
		render: func(w io.Writer, m cmdio.SingleMutation) {
			cmdio.Success(w, "Deleted %s %s", label, m.Target.ID)
		},
	})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
}

// noListFn is a stub list function for TypedCRUD instances built by verbs
// that never list (get/create/update/delete).
func noListFn[T adapter.ResourceNamer](_ context.Context, _ OnCallAPI) ([]T, error) {
	return nil, nil
}

// newListSubcommand creates a "list" subcommand using TypedCRUD.
func newListSubcommand[T adapter.ResourceNamer](
	loader OnCallConfigLoader, resource, kind, short string, idField string,
	listFn func(ctx context.Context, client OnCallAPI) ([]T, error),
	getFn func(ctx context.Context, client OnCallAPI, name string) (*T, error),
	opts ...crudOption[T],
) *cobra.Command {
	lo := &listOpts{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: short,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := lo.IO.Validate(); err != nil {
				return err
			}

			ctx := cmd.Context()
			crud, namespace, err := newTypedCRUD(ctx, loader, listFn, getFn, opts...)
			if err != nil {
				return err
			}

			typedObjs, err := crud.List(ctx, 0)
			if err != nil {
				return err
			}

			specs := make([]T, len(typedObjs))
			for i, obj := range typedObjs {
				specs[i] = obj.Spec
			}
			objs, err := itemsToUnstructured(specs, kind, idField, namespace)
			if err != nil {
				return err
			}

			lo.IO.ErrWriter = cmd.ErrOrStderr()
			return lo.IO.Encode(cmd.OutOrStdout(), objs)
		},
	}
	// The command emits unstructured resource envelopes, but T declares the
	// fields below spec. Use that declared shape so a leaf name such as
	// username gets a warning with spec.username as the correction.
	lo.IO.SetJSONFieldValidator(makeListFieldValidator[T](idField))
	lo.setup(cmd.Flags(), resource)
	return cmd
}

// makeListFieldValidator accounts for itemsToUnstructured moving the provider
// identity field from spec to metadata.name. The declared provider type still
// carries that field under spec, but the emitted resource does not.
func makeListFieldValidator[T adapter.ResourceNamer](idField string) func(fields []string) error {
	// Match the fields that itemsToUnstructured emits. ObjectMeta would also
	// advertise fields such as uid and labels that these lists do not emit.
	type listItem struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Metadata   struct {
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
		} `json:"metadata"`
		Spec T `json:"spec"`
	}
	validate := cmdio.MakeFieldValidator(listItem{})
	return func(fields []string) error {
		err := validate(fields)
		if _, ok := errors.AsType[cmdio.ArrayPathSelectionError](err); ok {
			return err
		}

		var fieldErr cmdio.UnknownFieldSelectionError
		if err != nil && !errors.As(err, &fieldErr) {
			return err
		}

		unknown := make(map[string]bool, len(fieldErr.Fields)+2)
		for _, field := range fieldErr.Fields {
			unknown[field] = true
		}
		identityPath := "spec." + idField
		for _, field := range fields {
			if field == idField || field == identityPath {
				unknown[field] = true
			}
		}
		if len(unknown) == 0 {
			return nil
		}

		ordered := make([]string, 0, len(unknown))
		candidates := make(map[string][]string, len(fieldErr.Candidates)+2)
		maps.Copy(candidates, fieldErr.Candidates)
		for _, field := range fields {
			if !unknown[field] {
				continue
			}
			ordered = append(ordered, field)
			if field == idField || field == identityPath {
				candidates[field] = []string{"metadata.name"}
			}
		}

		return cmdio.UnknownFieldSelectionError{
			Fields:     ordered,
			Candidates: candidates,
		}
	}
}

// newGetSubcommand creates a "get <id>" subcommand using TypedCRUD.
func newGetSubcommand[T adapter.ResourceNamer](
	loader OnCallConfigLoader, short string,
	getFn func(ctx context.Context, client OnCallAPI, name string) (*T, error),
) *cobra.Command {
	go2 := &getOpts{}
	cmd := &cobra.Command{
		Use:   "get <id>",
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := go2.IO.Validate(); err != nil {
				return err
			}

			ctx := cmd.Context()
			crud, _, err := newTypedCRUD(ctx, loader, noListFn[T], getFn)
			if err != nil {
				return err
			}

			typedObj, err := crud.Get(ctx, args[0])
			if err != nil {
				return err
			}

			go2.IO.ErrWriter = cmd.ErrOrStderr()
			return go2.IO.Encode(cmd.OutOrStdout(), typedObj.Spec)
		},
	}
	go2.setup(cmd.Flags())
	return cmd
}

// newCreateSubcommand creates a "create" subcommand. It reads the resource
// from -f/--filename (or stdin when "-") as a bare object or as a K8s
// envelope, dispatches through the same TypedCRUD wiring the resource adapter
// uses, and emits the created object.
func newCreateSubcommand[T adapter.ResourceNamer](
	loader OnCallConfigLoader, short string, crudOpts []crudOption[T],
) *cobra.Command {
	mo := &mutateOpts{}
	cmd := &cobra.Command{
		Use:   "create",
		Short: short,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := mo.IO.Validate(); err != nil {
				return err
			}

			var item T
			if err := providers.ReadFileOrStdin(mo.File, cmd.InOrStdin(), &item); err != nil {
				return err
			}

			ctx := cmd.Context()
			crud, _, err := newTypedCRUD(ctx, loader, noListFn[T], nil, crudOpts...)
			if err != nil {
				return err
			}

			result, err := crud.Create(ctx, &adapter.TypedObject[T]{Spec: item})
			if err != nil {
				return err
			}

			mo.IO.ErrWriter = cmd.ErrOrStderr()
			return mo.IO.Encode(cmd.OutOrStdout(), result.Spec)
		},
	}
	mo.setup(cmd.Flags())
	return cmd
}

// newUpdateSubcommand creates an "update <id>" subcommand that reads the new
// resource definition from -f/--filename, as a bare object or as a K8s
// envelope.
func newUpdateSubcommand[T adapter.ResourceNamer](
	loader OnCallConfigLoader, short string, crudOpts []crudOption[T],
) *cobra.Command {
	mo := &mutateOpts{}
	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := mo.IO.Validate(); err != nil {
				return err
			}

			var item T
			if err := providers.ReadFileOrStdin(mo.File, cmd.InOrStdin(), &item); err != nil {
				return err
			}

			ctx := cmd.Context()
			crud, _, err := newTypedCRUD(ctx, loader, noListFn[T], nil, crudOpts...)
			if err != nil {
				return err
			}

			result, err := crud.Update(ctx, args[0], &adapter.TypedObject[T]{Spec: item})
			if err != nil {
				return err
			}

			mo.IO.ErrWriter = cmd.ErrOrStderr()
			return mo.IO.Encode(cmd.OutOrStdout(), result.Spec)
		},
	}
	mo.setup(cmd.Flags())
	return cmd
}

// newDeleteSubcommand creates a "delete <id>" subcommand with a confirmation
// prompt unless --force is set. kind is the machine-facing resource kind
// carried in the structured result (matching the K8s envelope kind used by
// list); label is the human noun used in the prompt and the text one-liner.
func newDeleteSubcommand[T adapter.ResourceNamer](
	loader OnCallConfigLoader, short, kind, label string, crudOpts []crudOption[T],
) *cobra.Command {
	do := &deleteOpts{}
	cmd := &cobra.Command{
		Use:   "delete <id>",
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := do.IO.Validate(); err != nil {
				return err
			}

			id := args[0]

			// The prompt and abort notice are diagnostics, not the result —
			// stderr keeps them out of the stdout document.
			ok, err := providers.ConfirmDestructive(cmd.InOrStdin(), cmd.ErrOrStderr(), do.Force,
				fmt.Sprintf("Delete %s %s?", label, id))
			if err != nil {
				return err
			}
			if !ok {
				return nil
			}

			ctx := cmd.Context()
			crud, _, err := newTypedCRUD(ctx, loader, noListFn[T], nil, crudOpts...)
			if err != nil {
				return err
			}

			if err := crud.Delete(ctx, id); err != nil {
				return err
			}

			result := cmdio.NewSingleMutation("deleted", cmdio.MutationTarget{Kind: kind, ID: id})
			changed := true
			result.Changed = &changed
			do.IO.ErrWriter = cmd.ErrOrStderr()
			return do.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	do.setup(cmd.Flags(), label)
	return cmd
}

// crudOption configures optional CRUD operations on a TypedCRUD instance.
// Alias of the shared adapter option type so the per-resource *CRUDOpts()
// helpers feed both the noun-command verbs and adapter.BuildRegistration.
type crudOption[T adapter.ResourceNamer] = adapter.CRUDOption[T, OnCallAPI]

func newTypedCRUD[T adapter.ResourceNamer](
	ctx context.Context,
	loader OnCallConfigLoader,
	listFn func(ctx context.Context, client OnCallAPI) ([]T, error),
	getFn func(ctx context.Context, client OnCallAPI, name string) (*T, error),
	opts ...crudOption[T],
) (*adapter.TypedCRUD[T], string, error) {
	client, namespace, err := loader.LoadOnCallClient(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("failed to load IRM OnCall config: %w", err)
	}

	crud := &adapter.TypedCRUD[T]{
		ListFn:      adapter.LimitedListFn(func(ctx context.Context) ([]T, error) { return listFn(ctx, client) }),
		StripFields: DefaultStripFields,
		Namespace:   namespace,
	}

	if getFn != nil {
		crud.GetFn = func(ctx context.Context, name string) (*T, error) { return getFn(ctx, client, name) }
	} else {
		crud.GetFn = func(_ context.Context, _ string) (*T, error) { return nil, errors.ErrUnsupported }
	}

	for _, opt := range opts {
		opt(client, crud)
	}

	return crud, namespace, nil
}

// ---------------------------------------------------------------------------
// Per-resource group commands: oncall <resource> list|get|...
// ---------------------------------------------------------------------------

func newIntegrationsCmd(loader OnCallConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "integrations",
		Short:   "Manage OnCall integrations.",
		Aliases: []string{"integration"},
	}
	cmd.AddCommand(
		newListSubcommand(loader, "integrations", "Integration", "List OnCall integrations.", "id",
			func(ctx context.Context, c OnCallAPI) ([]Integration, error) { return c.ListIntegrations(ctx) },
			func(ctx context.Context, c OnCallAPI, name string) (*Integration, error) {
				return c.GetIntegration(ctx, name)
			}),
		newGetSubcommand(loader, "Get an integration by ID.",
			func(ctx context.Context, c OnCallAPI, name string) (*Integration, error) {
				return c.GetIntegration(ctx, name)
			}),
		newCreateSubcommand(loader, "Create an integration.", integrationCRUDOpts()),
		newUpdateSubcommand(loader, "Update an integration by ID.", integrationCRUDOpts()),
		newDeleteSubcommand(loader, "Delete an integration by ID.", "Integration", "integration", integrationCRUDOpts()),
		newIntegrationGetTemplatesCmd(loader),
		newIntegrationUpdateTemplatesCmd(loader),
		newIntegrationStartMaintenanceCmd(loader),
		newIntegrationStopMaintenanceCmd(loader),
	)
	return cmd
}

//nolint:dupl // Each noun builder follows the same CRUD wiring pattern; structural duplication is intentional.
func newEscalationChainsCmd(loader OnCallConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "escalation-chains",
		Short:   "Manage escalation chains.",
		Aliases: []string{"escalation-chain", "ec"},
	}
	cmd.AddCommand(
		newListSubcommand(loader, "escalation-chains", "EscalationChain", "List escalation chains.", "id",
			func(ctx context.Context, c OnCallAPI) ([]EscalationChain, error) {
				return c.ListEscalationChains(ctx)
			},
			func(ctx context.Context, c OnCallAPI, name string) (*EscalationChain, error) {
				return c.GetEscalationChain(ctx, name)
			}),
		newGetSubcommand(loader, "Get an escalation chain by ID.",
			func(ctx context.Context, c OnCallAPI, name string) (*EscalationChain, error) {
				return c.GetEscalationChain(ctx, name)
			}),
		newCreateSubcommand(loader, "Create an escalation chain.", escalationChainCRUDOpts()),
		newUpdateSubcommand(loader, "Update an escalation chain by ID.", escalationChainCRUDOpts()),
		newDeleteSubcommand(loader, "Delete an escalation chain by ID.", "EscalationChain", "escalation chain", escalationChainCRUDOpts()),
	)
	return cmd
}

func newEscalationPoliciesCmd(loader OnCallConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "escalation-policies",
		Short:   "Manage escalation policies.",
		Aliases: []string{"escalation-policy", "ep"},
	}
	cmd.AddCommand(
		newListSubcommand(loader, "escalation-policies", "EscalationPolicy", "List escalation policies.", "id",
			func(ctx context.Context, c OnCallAPI) ([]EscalationPolicy, error) {
				return c.ListEscalationPolicies(ctx, "")
			},
			func(ctx context.Context, c OnCallAPI, name string) (*EscalationPolicy, error) {
				return c.GetEscalationPolicy(ctx, name)
			}),
		newGetSubcommand(loader, "Get an escalation policy by ID.",
			func(ctx context.Context, c OnCallAPI, name string) (*EscalationPolicy, error) {
				return c.GetEscalationPolicy(ctx, name)
			}),
		newCreateSubcommand(loader, "Create an escalation policy.", escalationPolicyCRUDOpts()),
		newUpdateSubcommand(loader, "Update an escalation policy by ID.", escalationPolicyCRUDOpts()),
		newDeleteSubcommand(loader, "Delete an escalation policy by ID.", "EscalationPolicy", "escalation policy", escalationPolicyCRUDOpts()),
		newEscalationPolicyUpdatePositionCommand(loader),
	)
	cmd.AddCommand(newEscalationStepCmds(loader)...)
	return cmd
}

func newSchedulesCmd(loader OnCallConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "schedules",
		Short:   "Manage OnCall schedules.",
		Aliases: []string{"schedule"},
	}
	listCmd := newListSubcommand(loader, "schedules", "Schedule", "List OnCall schedules.", "id",
		func(ctx context.Context, c OnCallAPI) ([]Schedule, error) { return c.ListSchedules(ctx) },
		func(ctx context.Context, c OnCallAPI, name string) (*Schedule, error) {
			return c.GetSchedule(ctx, name)
		})
	listCmd.Long = `List OnCall schedules and their current assignees.

JSON output includes current assignees in spec.on_call_now, with usernames
available directly without a separate users lookup.
Use --jq to filter the returned schedules by name and select only the fields you need.
For coverage over a date range or handover times, use schedules list-final-shifts
with the schedule ID from metadata.name; on_call_now describes only the current moment.`
	listCmd.Example = `  # List schedules and current assignees
  gcx irm oncall schedules list

  # Show only schedule names and current usernames
  gcx irm oncall schedules list --jq '[.[] | {name: .spec.name, on_call_now: [.spec.on_call_now[]? | .username]}]'

  # Find Payments schedules in a known context (name match, case-insensitive)
  gcx --context prod irm oncall schedules list --jq '[.[] | select(.spec.name | test("payments"; "i")) | {id: .metadata.name, name: .spec.name, on_call_now: [.spec.on_call_now[]? | .username]}]'`
	cmd.AddCommand(
		listCmd,
		newGetSubcommand(loader, "Get a schedule by ID.",
			func(ctx context.Context, c OnCallAPI, name string) (*Schedule, error) {
				return c.GetSchedule(ctx, name)
			}),
		newCreateSubcommand(loader, "Create a schedule.", scheduleCRUDOpts()),
		newUpdateSubcommand(loader, "Update a schedule by ID.", scheduleCRUDOpts()),
		newDeleteSubcommand(loader, "Delete a schedule by ID.", "Schedule", "schedule", scheduleCRUDOpts()),
		newScheduleListFinalShiftsCommand(loader),
	)
	return cmd
}

func newShiftsCmd(loader OnCallConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "shifts",
		Short:   "Manage OnCall shifts.",
		Aliases: []string{"shift"},
	}
	cmd.AddCommand(
		newListSubcommand(loader, "shifts", "Shift", "List OnCall shifts.", "id",
			func(ctx context.Context, c OnCallAPI) ([]Shift, error) { return c.ListShifts(ctx) },
			func(ctx context.Context, c OnCallAPI, name string) (*Shift, error) { return c.GetShift(ctx, name) }),
		newGetSubcommand(loader, "Get a shift by ID.",
			func(ctx context.Context, c OnCallAPI, name string) (*Shift, error) { return c.GetShift(ctx, name) }),
		newCreateSubcommand(loader, "Create a shift.", shiftCRUDOpts()),
		newUpdateSubcommand(loader, "Update a shift by ID.", shiftCRUDOpts()),
		newDeleteSubcommand(loader, "Delete a shift by ID.", "Shift", "shift", shiftCRUDOpts()),
	)
	return cmd
}

func newRoutesCmd(loader OnCallConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "routes",
		Short:   "Manage OnCall routes.",
		Aliases: []string{"route"},
	}
	cmd.AddCommand(
		newListSubcommand(loader, "routes", "Route", "List OnCall routes.", "id",
			func(ctx context.Context, c OnCallAPI) ([]Route, error) { return c.ListRoutes(ctx, "") },
			func(ctx context.Context, c OnCallAPI, name string) (*Route, error) { return c.GetRoute(ctx, name) }),
		newGetSubcommand(loader, "Get a route by ID.",
			func(ctx context.Context, c OnCallAPI, name string) (*Route, error) { return c.GetRoute(ctx, name) }),
		newCreateSubcommand(loader, "Create a route.", routeCRUDOpts()),
		newUpdateSubcommand(loader, "Update a route by ID.", routeCRUDOpts()),
		newDeleteSubcommand(loader, "Delete a route by ID.", "Route", "route", routeCRUDOpts()),
		newRouteUpdatePositionCommand(loader),
	)
	cmd.AddCommand(newRouteFilterTypeCmds(loader)...)
	return cmd
}

func newWebhooksCmd(loader OnCallConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "webhooks",
		Short:   "Manage outgoing webhooks.",
		Aliases: []string{"webhook"},
	}
	cmd.AddCommand(
		newListSubcommand(loader, "webhooks", "Webhook", "List outgoing webhooks.", "id",
			func(ctx context.Context, c OnCallAPI) ([]Webhook, error) { return c.ListWebhooks(ctx) },
			func(ctx context.Context, c OnCallAPI, name string) (*Webhook, error) {
				return c.GetWebhook(ctx, name)
			}),
		newGetSubcommand(loader, "Get an outgoing webhook by ID.",
			func(ctx context.Context, c OnCallAPI, name string) (*Webhook, error) {
				return c.GetWebhook(ctx, name)
			}),
		newCreateSubcommand(loader, "Create an outgoing webhook.", webhookCRUDOpts()),
		newUpdateSubcommand(loader, "Update an outgoing webhook by ID.", webhookCRUDOpts()),
		newDeleteSubcommand(loader, "Delete an outgoing webhook by ID.", "Webhook", "webhook", webhookCRUDOpts()),
	)
	cmd.AddCommand(newWebhookTriggerCmds(loader)...)
	cmd.AddCommand(newWebhookPresetCmds(loader)...)
	return cmd
}

func newTeamsCmd(loader OnCallConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "teams",
		Short:   "Manage OnCall teams.",
		Aliases: []string{"team"},
	}
	cmd.AddCommand(
		newListSubcommand(loader, "teams", "Team", "List OnCall teams.", "id",
			func(ctx context.Context, c OnCallAPI) ([]Team, error) { return c.ListTeams(ctx) },
			func(ctx context.Context, c OnCallAPI, name string) (*Team, error) { return c.GetTeam(ctx, name) }),
		newGetSubcommand(loader, "Get a team by ID.",
			func(ctx context.Context, c OnCallAPI, name string) (*Team, error) { return c.GetTeam(ctx, name) }),
		newTeamGetHoursCmd(loader),
		newTeamUpdateHoursCmd(loader),
	)
	return cmd
}

func newUserGroupsCmd(loader OnCallConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "user-groups",
		Short:   "List user groups.",
		Aliases: []string{"user-group"},
	}
	cmd.AddCommand(
		newListSubcommand[UserGroup](loader, "user-groups", "UserGroup", "List user groups.", "id",
			func(ctx context.Context, c OnCallAPI) ([]UserGroup, error) { return c.ListUserGroups(ctx) },
			nil),
	)
	return cmd
}

func newSlackChannelsCmd(loader OnCallConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "slack-channels",
		Short:   "List Slack channels.",
		Aliases: []string{"slack-channel"},
	}
	cmd.AddCommand(
		newListSubcommand[SlackChannel](loader, "slack-channels", "SlackChannel", "List Slack channels.", "id",
			func(ctx context.Context, c OnCallAPI) ([]SlackChannel, error) { return c.ListSlackChannels(ctx) },
			nil),
	)
	return cmd
}

func newOrganizationsCmd(loader OnCallConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "organizations",
		Short:   "View organization info.",
		Aliases: []string{"organization", "org"},
	}
	opts := &getOpts{}
	getCmd := &cobra.Command{
		Use:   "get",
		Short: "Get organization info.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			client, _, err := loader.LoadOnCallClient(cmd.Context())
			if err != nil {
				return err
			}
			org, err := client.GetOrganization(cmd.Context())
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), org)
		},
	}
	opts.setup(getCmd.Flags())
	cmd.AddCommand(getCmd)
	return cmd
}

const resolutionNoteListDefaultLimit = 50

type resolutionNoteListOpts struct {
	listOpts

	AlertGroup    string
	alertGroupSet bool
	Limit         int
}

func (o *resolutionNoteListOpts) setup(flags *pflag.FlagSet) {
	o.listOpts.setup(flags, "resolution-notes")
	flags.StringVar(&o.AlertGroup, "alert-group", "", "Filter by alert group ID (must not be blank when set)")
	o.IO.BindListLimit(flags, &o.Limit, "resolution notes", resolutionNoteListDefaultLimit)
}

func (o *resolutionNoteListOpts) Validate() error {
	o.AlertGroup = strings.TrimSpace(o.AlertGroup)
	if o.alertGroupSet && o.AlertGroup == "" {
		return &gcxerrors.UsageError{
			Message:     "--alert-group must not be blank: provide an alert group ID or omit the flag to list across alert groups",
			Suggestions: []string{"Find alert group IDs: gcx irm oncall alert-groups list"},
		}
	}
	return nil
}

func newResolutionNoteListSubcommand(loader OnCallConfigLoader) *cobra.Command {
	opts := &resolutionNoteListOpts{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List resolution notes.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.alertGroupSet = cmd.Flags().Changed("alert-group")
			if err := opts.Validate(); err != nil {
				return err
			}
			if err := opts.IO.Validate(); err != nil {
				return err
			}

			ctx := cmd.Context()
			fetchLimit := opts.Limit
			if opts.Limit > 0 {
				// Over-fetch by one so TruncatePagedList can detect whether more notes exist.
				fetchLimit = opts.Limit + 1
			}
			crud, namespace, err := newTypedCRUD(
				ctx,
				loader,
				func(ctx context.Context, c OnCallAPI) ([]ResolutionNote, error) {
					return c.ListResolutionNotes(ctx, opts.AlertGroup, WithLimit(fetchLimit))
				},
				func(ctx context.Context, c OnCallAPI, name string) (*ResolutionNote, error) {
					return c.GetResolutionNote(ctx, name)
				},
			)
			if err != nil {
				return err
			}

			typedObjs, err := crud.List(ctx, 0)
			if err != nil {
				return err
			}

			specs := make([]ResolutionNote, len(typedObjs))
			for i, obj := range typedObjs {
				specs[i] = obj.Spec
			}
			specs, meta := cmdio.TruncatePagedList(specs, opts.Limit)
			meta = cmdio.AttachListMeta(meta, os.Args)

			objs, err := itemsToUnstructured(specs, "ResolutionNote", "id", namespace)
			if err != nil {
				return err
			}

			opts.IO.ErrWriter = cmd.ErrOrStderr()
			if err := opts.IO.Encode(cmd.OutOrStdout(), objs); err != nil {
				return err
			}
			cmdio.EmitListTruncationHint(cmd.ErrOrStderr(), meta)
			return nil
		},
	}
	opts.IO.SetJSONFieldValidator(makeListFieldValidator[ResolutionNote]("id"))
	opts.setup(cmd.Flags())
	return cmd
}

func newResolutionNotesCmd(loader OnCallConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "resolution-notes",
		Short:   "Manage resolution notes.",
		Aliases: []string{"resolution-note", "rn"},
	}
	cmd.AddCommand(
		newResolutionNoteListSubcommand(loader),
		newGetSubcommand(loader, "Get a resolution note by ID.",
			func(ctx context.Context, c OnCallAPI, name string) (*ResolutionNote, error) {
				return c.GetResolutionNote(ctx, name)
			}),
		newCreateSubcommand(loader, "Create a resolution note.", resolutionNoteCRUDOpts()),
		newUpdateSubcommand(loader, "Update a resolution note by ID.", resolutionNoteCRUDOpts()),
		newDeleteSubcommand(loader, "Delete a resolution note by ID.", "ResolutionNote", "resolution note", resolutionNoteCRUDOpts()),
	)
	return cmd
}

//nolint:dupl // Each noun builder follows the same CRUD wiring pattern; structural duplication is intentional.
func newShiftSwapsCmd(loader OnCallConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "shift-swaps",
		Short:   "Manage shift swaps.",
		Aliases: []string{"shift-swap", "ss"},
	}
	cmd.AddCommand(
		newListSubcommand(loader, "shift-swaps", "ShiftSwap", "List shift swaps.", "id",
			func(ctx context.Context, c OnCallAPI) ([]ShiftSwap, error) { return c.ListShiftSwaps(ctx) },
			func(ctx context.Context, c OnCallAPI, name string) (*ShiftSwap, error) {
				return c.GetShiftSwap(ctx, name)
			}),
		newGetSubcommand(loader, "Get a shift swap by ID.",
			func(ctx context.Context, c OnCallAPI, name string) (*ShiftSwap, error) {
				return c.GetShiftSwap(ctx, name)
			}),
		newCreateSubcommand(loader, "Create a shift swap.", shiftSwapCRUDOpts()),
		newUpdateSubcommand(loader, "Update a shift swap by ID.", shiftSwapCRUDOpts()),
		newDeleteSubcommand(loader, "Delete a shift swap by ID.", "ShiftSwap", "shift swap", shiftSwapCRUDOpts()),
	)
	return cmd
}

// ---------------------------------------------------------------------------
// Table codecs — accept []unstructured.Unstructured (Pattern 13 compliant)
// ---------------------------------------------------------------------------

// noDecodeCodec is embedded in all table codecs to provide the shared
// Decode stub — table format is output-only.
type noDecodeCodec struct{}

func (noDecodeCodec) Decode(_ io.Reader, _ any) error {
	return errors.New("table format does not support decoding")
}

func specStr(obj unstructured.Unstructured, key string) string {
	spec, ok := obj.Object["spec"].(map[string]any)
	if !ok {
		return ""
	}
	v, ok := spec[key]
	if !ok || v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func specInt(obj unstructured.Unstructured, key string) int {
	spec, ok := obj.Object["spec"].(map[string]any)
	if !ok {
		return 0
	}
	v, ok := spec[key]
	if !ok {
		return 0
	}
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	default:
		return 0
	}
}

func specBool(obj unstructured.Unstructured, key string) bool {
	spec, ok := obj.Object["spec"].(map[string]any)
	if !ok {
		return false
	}
	v, _ := spec[key].(bool)
	return v
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func truncate(s string, maxLen int) string {
	if utf8.RuneCountInString(s) > maxLen {
		return string([]rune(s)[:maxLen-3]) + "..."
	}
	return s
}

// --- Integration codec (internal: verbal_name, integration, team) ---

func integrationTable() cmdio.Table[unstructured.Unstructured] {
	return cmdio.Table[unstructured.Unstructured]{
		Columns: []cmdio.Column[unstructured.Unstructured]{
			{Header: "ID", Content: func(o unstructured.Unstructured) string { return o.GetName() }},
			{Header: "NAME", Visible: cmdio.NarrowOnly, Content: func(o unstructured.Unstructured) string {
				return truncate(specStr(o, "verbal_name"), 50)
			}},
			{Header: "NAME", Visible: cmdio.WideOnly, Content: func(o unstructured.Unstructured) string {
				return specStr(o, "verbal_name")
			}},
			{Header: "TYPE", Content: func(o unstructured.Unstructured) string { return specStr(o, "integration") }},
			{Header: "TEAM", Visible: cmdio.WideOnly, Content: func(o unstructured.Unstructured) string {
				return orDash(specStr(o, "team"))
			}},
			{Header: "URL", Visible: cmdio.WideOnly, Content: func(o unstructured.Unstructured) string {
				return orDash(specStr(o, "integration_url"))
			}},
		},
	}
}

// --- EscalationChain codec ---

func escalationChainTable() cmdio.Table[unstructured.Unstructured] {
	return cmdio.Table[unstructured.Unstructured]{
		Columns: []cmdio.Column[unstructured.Unstructured]{
			{Header: "ID", Content: func(o unstructured.Unstructured) string { return o.GetName() }},
			{Header: "NAME", Content: func(o unstructured.Unstructured) string { return specStr(o, "name") }},
			{Header: "TEAM", Content: func(o unstructured.Unstructured) string { return orDash(specStr(o, "team")) }},
		},
	}
}

// --- EscalationPolicy codec (internal: step, wait_delay, escalation_chain) ---

func escalationPolicyTable() cmdio.Table[unstructured.Unstructured] {
	return cmdio.Table[unstructured.Unstructured]{
		Columns: []cmdio.Column[unstructured.Unstructured]{
			{Header: "ID", Content: func(o unstructured.Unstructured) string { return o.GetName() }},
			{Header: "CHAIN", Content: func(o unstructured.Unstructured) string { return specStr(o, "escalation_chain") }},
			{Header: "STEP", Content: func(o unstructured.Unstructured) string { return specStr(o, "step") }},
			{Header: "WAIT-DELAY", Content: func(o unstructured.Unstructured) string {
				return orDash(specStr(o, "wait_delay"))
			}},
			{Header: "IMPORTANT", Visible: cmdio.WideOnly, Content: func(o unstructured.Unstructured) string {
				return strconv.FormatBool(specBool(o, "important"))
			}},
			{Header: "NOTIFY-SCHEDULE", Visible: cmdio.WideOnly, Content: func(o unstructured.Unstructured) string {
				return orDash(specStr(o, "notify_schedule"))
			}},
		},
	}
}

// --- Schedule codec ---

func scheduleTable() cmdio.Table[unstructured.Unstructured] {
	return cmdio.Table[unstructured.Unstructured]{
		Columns: []cmdio.Column[unstructured.Unstructured]{
			{Header: "ID", Content: func(o unstructured.Unstructured) string { return o.GetName() }},
			{Header: "NAME", Content: func(o unstructured.Unstructured) string { return specStr(o, "name") }},
			{Header: "TYPE", Content: func(o unstructured.Unstructured) string { return specStr(o, "type") }},
			{Header: "TIMEZONE", Content: func(o unstructured.Unstructured) string {
				return orDash(specStr(o, "time_zone"))
			}},
			{Header: "TEAM", Visible: cmdio.WideOnly, Content: func(o unstructured.Unstructured) string {
				return orDash(specStr(o, "team"))
			}},
		},
	}
}

// --- Shift codec (internal: shift_start, shift_end, priority_level) ---

func shiftTable() cmdio.Table[unstructured.Unstructured] {
	return cmdio.Table[unstructured.Unstructured]{
		Columns: []cmdio.Column[unstructured.Unstructured]{
			{Header: "ID", Content: func(o unstructured.Unstructured) string { return o.GetName() }},
			{Header: "NAME", Content: func(o unstructured.Unstructured) string { return specStr(o, "name") }},
			{Header: "TYPE", Content: func(o unstructured.Unstructured) string { return specStr(o, "type") }},
			{Header: "START", Content: func(o unstructured.Unstructured) string {
				return orDash(specStr(o, "shift_start"))
			}},
			{Header: "END", Content: func(o unstructured.Unstructured) string { return orDash(specStr(o, "shift_end")) }},
			{Header: "FREQUENCY", Visible: cmdio.WideOnly, Content: func(o unstructured.Unstructured) string {
				return orDash(specStr(o, "frequency"))
			}},
			{Header: "INTERVAL", Visible: cmdio.WideOnly, Content: func(o unstructured.Unstructured) string {
				return strconv.Itoa(specInt(o, "interval"))
			}},
		},
	}
}

// --- Route codec (internal: alert_receive_channel, escalation_chain, filtering_term) ---

func routeTable() cmdio.Table[unstructured.Unstructured] {
	return cmdio.Table[unstructured.Unstructured]{
		Columns: []cmdio.Column[unstructured.Unstructured]{
			{Header: "ID", Content: func(o unstructured.Unstructured) string { return o.GetName() }},
			{Header: "INTEGRATION", Content: func(o unstructured.Unstructured) string {
				return specStr(o, "alert_receive_channel")
			}},
			{Header: "CHAIN", Content: func(o unstructured.Unstructured) string {
				return orDash(specStr(o, "escalation_chain"))
			}},
			{Header: "FILTER-TYPE", Content: func(o unstructured.Unstructured) string {
				return orDash(specStr(o, "filtering_term_type"))
			}},
			{Header: "FILTER", Visible: cmdio.WideOnly, Content: func(o unstructured.Unstructured) string {
				return truncate(orDash(specStr(o, "filtering_term")), 40)
			}},
			{Header: "DEFAULT", Visible: cmdio.WideOnly, Content: func(o unstructured.Unstructured) string {
				return strconv.FormatBool(specBool(o, "is_default"))
			}},
		},
	}
}

// --- Webhook codec ---

func webhookTable() cmdio.Table[unstructured.Unstructured] {
	return cmdio.Table[unstructured.Unstructured]{
		Columns: []cmdio.Column[unstructured.Unstructured]{
			{Header: "ID", Content: func(o unstructured.Unstructured) string { return o.GetName() }},
			{Header: "NAME", Content: func(o unstructured.Unstructured) string { return specStr(o, "name") }},
			{Header: "URL", Visible: cmdio.WideOnly, Content: func(o unstructured.Unstructured) string {
				return orDash(specStr(o, "url"))
			}},
			{Header: "METHOD", Visible: cmdio.WideOnly, Content: func(o unstructured.Unstructured) string {
				return orDash(specStr(o, "http_method"))
			}},
			{Header: "TRIGGER", Content: func(o unstructured.Unstructured) string { return specStr(o, "trigger_type") }},
			{Header: "ENABLED", Content: func(o unstructured.Unstructured) string {
				return strconv.FormatBool(specBool(o, "is_webhook_enabled"))
			}},
		},
	}
}

// --- AlertGroup codec (typed: accepts []alertGroupEnvelope) ---
//
// The list path emits typed envelopes (not unstructured.Unstructured) so JSON
// and YAML output preserve the deliberate field order under status (title,
// summary, severity, state, runbookURL, subject, timestamps, links,
// alertsCount, raw) defined on oncalltypes.AlertGroupStatus.
// The table codec below mirrors the locked SRE-persona column shape for
// `irm oncall alert-groups list` (see alert-group RFC §6).

// SubjectLabelPriority is the column-rendering priority for AlertGroup
// subject labels: keys present in this list are picked first (in order);
// remaining keys fall back to alphabetical order.
//
//nolint:gochecknoglobals // stable shape, configured per alert-group RFC §6.
var SubjectLabelPriority = []string{
	"service",
	"job",
	"workload",
	"app",
	"deployment",
	"component",
	"namespace",
	"cluster",
	"container",
}

// DimensionsLabelPriority is the column-rendering priority for per-Alert
// dimensions labels (`pod` is the dominant single-row discriminator).
//
//nolint:gochecknoglobals // stable shape, configured per alert-group RFC §6.
var DimensionsLabelPriority = []string{
	"pod",
	"instance",
	"tenant",
	"slug",
	"name",
	"container",
	"deployment",
}

// pickLabelByPriority returns the (key, value) pair whose key has the
// highest-priority match in `priority` (earliest occurrence wins). When no
// priority key is present in `labels`, falls back to the alphabetically
// first key. Returns ("", "") when `labels` is empty.
func pickLabelByPriority(labels map[string]string, priority []string) (string, string) {
	if len(labels) == 0 {
		return "", ""
	}
	for _, k := range priority {
		if v, ok := labels[k]; ok {
			return k, v
		}
	}
	// Alphabetical fallback.
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return "", ""
	}
	return keys[0], labels[keys[0]]
}

// RenderLabelCell renders a labels map as a single-line table cell:
//
//	"key=value (+N)"
//
// The picked key follows `priority`-then-alphabetical order; `(+N)` is the
// count of OTHER non-noise labels not shown. The result is run-truncated to
// `budget` runes (via truncateRunes); pass 0 for no truncation. Returns
// "-" when the input is empty or all labels are denylisted.
//
// Note: the input is expected to be already filtered (see filterLabels) on
// the data-model side; this helper applies the denylist defensively so it
// can be called with raw maps too.
func RenderLabelCell(labels map[string]string, priority []string, budget int) string {
	filtered := filterLabels(labels)
	if len(filtered) == 0 {
		return "-"
	}
	k, v := pickLabelByPriority(filtered, priority)
	if k == "" {
		return "-"
	}
	rendered := k + "=" + v
	remaining := len(filtered) - 1
	if remaining > 0 {
		rendered = fmt.Sprintf("%s (+%d)", rendered, remaining)
	}
	return truncateRunes(rendered, budget)
}

// formatTeamCell renders the TEAM column cell as `<name> (<id>)` while
// preserving the team ID intact when the cell overflows the available
// budget. Team IDs are needed for copy-paste into other gcx commands
// (e.g. `--team-id=...`), so the truncation point falls on the NAME, not
// the ID.
//
// Width regimes:
//
//  1. budget <= 0 OR `<name> (<id>)` fits in budget → render verbatim.
//  2. budget tight, name+id+wrapper overflows → truncate the name, keep the
//     full id: `<name-truncated…> (<id>)`. The minimum visible name segment
//     is one rune plus the ellipsis (so `n… (<id>)`).
//  3. budget so tight that even `… (<id>)` doesn't fit → fall back to
//     `(<id>)` alone (no name) so the ID is always preserved. Last-resort
//     for narrow terminals.
//
// Empty inputs return "-" (when both name and id are empty) or the id alone
// when only the id is set, mirroring the pre-existing `<name> (<id>)` shape.
func formatTeamCell(name, id string, budget int) string {
	if name == "" && id == "" {
		return "-"
	}
	if name == "" {
		// Pre-existing shape was `<name> (<id>)` with name="" rendering as
		// ` (<id>)`; keep parity by stripping the leading space and just
		// emitting `(<id>)`.
		return "(" + id + ")"
	}
	if id == "" {
		// No ID to preserve — fall back to name truncation.
		return truncateRunes(name, budget)
	}

	full := name + " (" + id + ")"
	if budget <= 0 || utf8.RuneCountInString(full) <= budget {
		return full
	}

	// id-with-wrapper takes `(<id>)` runes — that's len(id)+2.
	idRunes := utf8.RuneCountInString(id)
	wrapperRunes := idRunes + 2
	// Reserve at least 1 rune for ellipsis + 1 space separator before
	// `(<id>)` (so total = 2 fixed + idRunes overhead).
	const minNameWithEllipsis = 1 // smallest meaningful name slice rendered

	// nameBudget = budget - (space + wrapperRunes). The truncated name
	// will end in '…' (consumes 1 rune from the name budget).
	nameBudget := budget - wrapperRunes - 1 // subtract space separator
	if nameBudget < minNameWithEllipsis+1 {
		// Even `… (<id>)` doesn't fit — last resort: drop the name entirely
		// to preserve the ID.
		return "(" + id + ")"
	}
	truncatedName := truncateRunes(name, nameBudget)
	return truncatedName + " (" + id + ")"
}

// renderLabelCellMultiLine renders a labels map as a multi-line table cell:
// one `key=value` per line, in priority-then-alphabetical order, denylisted
// keys filtered out. Used by the wide-mode SUBJECT/DIMENSIONS column. Returns
// "-" when the input is empty.
//
// Newlines are flattened to ", " in the plain (tabwriter) renderer path —
// see `style.TableBuilder.renderPlain`.
func renderLabelCellMultiLine(labels map[string]string, priority []string) string {
	filtered := filterLabels(labels)
	if len(filtered) == 0 {
		return "-"
	}
	// Build ordered key list: priority keys first (in order), then
	// remaining keys alphabetically.
	seen := map[string]bool{}
	ordered := make([]string, 0, len(filtered))
	for _, k := range priority {
		if _, ok := filtered[k]; ok && !seen[k] {
			ordered = append(ordered, k)
			seen[k] = true
		}
	}
	rest := make([]string, 0, len(filtered))
	for k := range filtered {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	ordered = append(ordered, rest...)
	parts := make([]string, 0, len(ordered))
	for _, k := range ordered {
		parts = append(parts, k+"="+filtered[k])
	}
	return strings.Join(parts, "\n")
}

// alertGroupRuleCell returns the RULE cell for the wide alertGroup table: the
// rule URL takes precedence, then the UID, then "-". Extracted from the codec's
// row loop to reduce nesting depth (nestif).
func alertGroupRuleCell(env alertGroupEnvelope) string {
	if env.Status.Links == nil || env.Status.Links.Alert == nil || env.Status.Links.Alert.Rule == nil {
		return "-"
	}
	if u := env.Status.Links.Alert.Rule.URL; u != "" {
		return u
	}
	if uid := env.Status.Links.Alert.Rule.UID; uid != "" {
		return uid
	}
	return "-"
}

type alertGroupTableCodec struct {
	noDecodeCodec

	Wide bool
}

func (c *alertGroupTableCodec) Format() format.Format {
	if c.Wide {
		return "wide"
	}
	return "table"
}

func (c *alertGroupTableCodec) Encode(w io.Writer, v any) error {
	// Accept three shapes:
	//   - `alertGroupItemsEnvelope` — what `alert-groups list` passes
	//     (JSON shape `{"items": [...]}`; the table view renders the items
	//     slice as rows).
	//   - `[]alertGroupEnvelope` — back-compat for callers that pass the
	//     slice directly (kept for tests and the legacy SA-token path).
	//   - `alertGroupEnvelope` — what `alert-groups get` passes; renders as
	//     a single header + data row.
	var envs []alertGroupEnvelope
	switch x := v.(type) {
	case alertGroupItemsEnvelope:
		envs = x.Items
	case []alertGroupEnvelope:
		envs = x
	case alertGroupEnvelope:
		envs = []alertGroupEnvelope{x}
	default:
		return errors.New("invalid data type for table codec: expected alertGroupItemsEnvelope, []alertGroupEnvelope, or alertGroupEnvelope")
	}
	// Locked column widths. Per-column values include lipgloss padding (the
	// styled renderer applies Padding(0,1), which lipgloss counts inside
	// Width()): a 16-wide ID column has 14 chars of content room, enough
	// for a 13-char OnCall PK plus headroom.
	var (
		t              *style.TableBuilder
		colWidths      []int
		fixedColsWidth int
	)
	if c.Wide {
		// Wide layout (alert-group RFC §6): ID, TITLE, TEAM, SEVERITY, STATE, RULE, SUBJECT, ALERTS, AGE
		t = style.NewTable("ID", "TITLE", "TEAM", "SEVERITY", "STATE", "RULE", "SUBJECT", "ALERTS", "AGE")
		colWidths = []int{16, 0, 0, 10, 14, 0, 0, 8, 12}
		t.MultilineCells(true) // SUBJECT cell embeds newlines in wide mode.
	} else {
		// Default layout (alert-group RFC §6): ID, TITLE, SEVERITY, STATE, TEAM, SUBJECT, AGE
		t = style.NewTable("ID", "TITLE", "SEVERITY", "STATE", "TEAM", "SUBJECT", "AGE")
		colWidths = []int{16, 0, 10, 14, 0, 0, 12}
	}
	t.ColumnWidths(colWidths)
	for _, w := range colWidths {
		fixedColsWidth += w
	}
	titleBudget := titleAvailableWidth(len(colWidths), fixedColsWidth)
	for _, env := range envs {
		id := env.Metadata.Name
		title := truncateRunes(orDash(env.Status.Title), titleBudget)
		severity := orDash(env.Status.Severity)
		state := orDash(env.Status.State)
		teamCell := "-"
		if env.Spec.Team != nil {
			// Reuse the title budget as the TEAM column budget — both are
			// auto-sized columns in the alertGroup table layout, so they
			// share the same overflow regime.
			teamCell = formatTeamCell(env.Spec.Team.Name, env.Spec.Team.ID, titleBudget)
		}
		age := formatRelativeAge(env.Metadata.CreationTimestamp)
		subjectLabels := map[string]string{}
		if env.Status.Subject != nil {
			subjectLabels = env.Status.Subject.Labels
		}
		if c.Wide {
			t.Row(id, title, teamCell, severity, state,
				alertGroupRuleCell(env), renderLabelCellMultiLine(subjectLabels, SubjectLabelPriority),
				strconv.Itoa(env.Status.AlertsCount), age)
		} else {
			t.Row(id, title, severity, state, teamCell,
				RenderLabelCell(subjectLabels, SubjectLabelPriority, titleBudget), age)
		}
	}
	return t.Render(w)
}

// titleAvailableWidth computes the column budget left for the flexible TITLE
// cell after subtracting the sum of locked-width columns, per-column lipgloss
// borders, and a small safety margin. Returns 0 when the terminal width is
// unknown (truncateRunes treats 0 as "no truncation"), so piped output and
// agent-mode renderings (both fall through the plain tabwriter path) keep the
// full title intact.
func titleAvailableWidth(nCols, fixedColsWidth int) int {
	w := terminal.StdoutWidth()
	if w <= 0 {
		return 0
	}
	// lipgloss table draws nCols+1 vertical borders (1 char each) between
	// cells. Auto-sized columns (count > 0) need at least 1 column each; we
	// over-subtract conservatively so terminal noise (resize races, tab
	// rounding) doesn't push us into wraps.
	autoCols := 0
	if fixedColsWidth > 0 {
		// nCols includes the title; reserve 4 chars for each non-title
		// auto-sized column (TEAM, INTEGRATION, TARGET.CLUSTER, ...).
		autoCols = countAutoCols(nCols, fixedColsWidth)
	}
	const minAutoCol = 4
	const safetyMargin = 4
	budget := w - fixedColsWidth - (nCols + 1) - autoCols*minAutoCol - safetyMargin
	if budget < minTitleWidth {
		return minTitleWidth
	}
	return budget
}

// countAutoCols returns the number of auto-sized (zero-width) columns in the
// codec layout, derived from nCols and the sum of fixed widths. Used by
// titleAvailableWidth to reserve a minimum width per auto-sized column when
// computing the title cell's budget.
//
// The actual count varies per layout (5 in wide mode: TITLE+TEAM+INTEGRATION+
// TARGET.CLUSTER+TARGET.SERVICE+LINKS.SLO.NAME, 1 in narrow mode: TITLE+TEAM).
// We approximate via nCols minus the count of explicitly non-zero entries —
// this is a structural property of the locked column shape, not data-driven,
// so a fixed-width-count override would belong here if the locked shape
// becomes more dynamic in the future.
func countAutoCols(nCols, _ int) int {
	// Conservative: assume half the columns are auto-sized minus the title.
	// In practice this evaluates to:
	//   - narrow (6 cols): 6/2 = 3 → over-reserves but keeps title finite
	//   - wide  (11 cols): 11/2 = 5 → matches the 5 auto-sized columns
	// The over-reservation in narrow mode is harmless (title is the only
	// long column there).
	return max(nCols/2, 1)
}

// minTitleWidth is the floor under which we don't truncate further — below
// this, even an ellipsis-truncated title is uninformative, so we let the table
// renderer wrap rather than emit "…" alone.
const minTitleWidth = 16

// truncateRunes returns s if its rune count is at most width, else returns the
// first (width-1) runes followed by '…'. width <= 0 is treated as "no
// truncation" so callers that pass 0 (e.g. when the terminal width is unknown)
// preserve the full title.
func truncateRunes(s string, width int) string {
	if width <= 0 {
		return s
	}
	if utf8.RuneCountInString(s) <= width {
		return s
	}
	if width == 1 {
		return "…"
	}
	out := make([]rune, 0, width)
	count := 0
	for _, r := range s {
		if count >= width-1 {
			break
		}
		out = append(out, r)
		count++
	}
	out = append(out, '…')
	return string(out)
}

// --- User codec (internal: pk, avatar, current_team) ---

func userTable() cmdio.Table[unstructured.Unstructured] {
	return cmdio.Table[unstructured.Unstructured]{
		Columns: []cmdio.Column[unstructured.Unstructured]{
			{Header: "ID", Content: func(o unstructured.Unstructured) string { return o.GetName() }},
			{Header: "USERNAME", Content: func(o unstructured.Unstructured) string { return specStr(o, "username") }},
			{Header: "NAME", Content: func(o unstructured.Unstructured) string { return orDash(specStr(o, "name")) }},
			{Header: "EMAIL", Visible: cmdio.WideOnly, Content: func(o unstructured.Unstructured) string {
				return orDash(specStr(o, "email"))
			}},
			{Header: "ROLE", Content: func(o unstructured.Unstructured) string { return orDash(specStr(o, "role")) }},
			{Header: "TIMEZONE", Content: func(o unstructured.Unstructured) string {
				return orDash(specStr(o, "timezone"))
			}},
		},
	}
}

// --- Team codec ---

func teamTable() cmdio.Table[unstructured.Unstructured] {
	return cmdio.Table[unstructured.Unstructured]{
		Columns: []cmdio.Column[unstructured.Unstructured]{
			{Header: "ID", Content: func(o unstructured.Unstructured) string { return o.GetName() }},
			{Header: "NAME", Content: func(o unstructured.Unstructured) string { return specStr(o, "name") }},
			{Header: "EMAIL", Content: func(o unstructured.Unstructured) string { return orDash(specStr(o, "email")) }},
		},
	}
}

// --- UserGroup codec ---

func userGroupTable() cmdio.Table[unstructured.Unstructured] {
	return cmdio.Table[unstructured.Unstructured]{
		Columns: []cmdio.Column[unstructured.Unstructured]{
			{Header: "ID", Content: func(o unstructured.Unstructured) string { return o.GetName() }},
			{Header: "NAME", Content: func(o unstructured.Unstructured) string { return orDash(specStr(o, "name")) }},
			{Header: "HANDLE", Content: func(o unstructured.Unstructured) string {
				return orDash(specStr(o, "handle"))
			}},
		},
	}
}

// --- SlackChannel codec ---

func slackChannelTable() cmdio.Table[unstructured.Unstructured] {
	return cmdio.Table[unstructured.Unstructured]{
		Columns: []cmdio.Column[unstructured.Unstructured]{
			{Header: "ID", Content: func(o unstructured.Unstructured) string { return o.GetName() }},
			{Header: "NAME", Content: func(o unstructured.Unstructured) string {
				return orDash(specStr(o, "display_name"))
			}},
			{Header: "SLACK-ID", Content: func(o unstructured.Unstructured) string {
				return orDash(specStr(o, "slack_id"))
			}},
		},
	}
}

// --- Alert codec (typed: accepts []alertEnvelope) ---
//
// Emitted by `irm oncall alert-groups list-alerts <id>`. Locked column set
// (alert-group RFC §6 + brief): default = ID, STATE, DIMENSIONS, COUNT.
// Wide adds RULE before DIMENSIONS. DIMENSIONS is the per-alert label diff
// vs the parent group's commonLabels; under default collapse mode rows
// represent unique label sets and COUNT is the count of stored alerts that
// mapped to each row (= status.occurrences in the rich envelope). With
// `--history`, COUNT is always 1 and every stored alert renders on its own
// row.
//
// AGE is intentionally absent from the table render: alertAPI.created_at is
// empty in the OnCall response (pre-existing upstream gap), so AGE always
// rendered "-" and added visual noise. status.metadata.creationTimestamp
// stays in the K8s envelope; only the table column is dropped.
//
// JSON/YAML emission is unchanged — the typed envelope carries the full
// status.{dimensions,occurrences,links,...} block.

type alertTableCodec struct {
	noDecodeCodec

	Wide bool
}

func (c *alertTableCodec) Format() format.Format {
	if c.Wide {
		return "wide"
	}
	return "table"
}

// alertRuleCell renders the single-line RULE cell: URL takes precedence,
// falling back to UID, then "-".
func alertRuleCell(env alertEnvelope) string {
	if env.Status.Links == nil || env.Status.Links.Alert == nil || env.Status.Links.Alert.Rule == nil {
		return "-"
	}
	r := env.Status.Links.Alert.Rule
	if r.URL != "" {
		return r.URL
	}
	if r.UID != "" {
		return r.UID
	}
	return "-"
}

func (c *alertTableCodec) Encode(w io.Writer, v any) error {
	// Accept the items envelope for `alert-groups list-alerts` plus
	// the bare slice form (back-compat for tests / legacy callers).
	var envs []alertEnvelope
	switch x := v.(type) {
	case alertItemsEnvelope:
		envs = x.Items
	case []alertEnvelope:
		envs = x
	default:
		return errors.New("invalid data type for table codec: expected alertItemsEnvelope or []alertEnvelope")
	}
	var (
		t              *style.TableBuilder
		colWidths      []int
		fixedColsWidth int
	)
	// Width semantics match alertGroupTableCodec (lipgloss Padding(0,1) frame
	// included in Width()): a 16-wide ID column holds a 13-char OnCall PK
	// plus headroom. COUNT is fixed-width on the right (5-char header
	// "COUNT" + padding fits comfortably in 8). DIMENSIONS is flex on default
	// and flex/multi-line on wide.
	if c.Wide {
		// Wide layout: ID, STATE, RULE, DIMENSIONS, COUNT
		t = style.NewTable("ID", "STATE", "RULE", "DIMENSIONS", "COUNT")
		colWidths = []int{16, 14, 0, 0, 8}
		t.MultilineCells(true) // DIMENSIONS cell embeds newlines in wide mode.
	} else {
		// Default layout: ID, STATE, DIMENSIONS, COUNT
		t = style.NewTable("ID", "STATE", "DIMENSIONS", "COUNT")
		colWidths = []int{16, 14, 0, 8}
	}
	t.ColumnWidths(colWidths)
	for _, w := range colWidths {
		fixedColsWidth += w
	}
	dimsBudget := titleAvailableWidth(len(colWidths), fixedColsWidth)
	for _, env := range envs {
		id := env.Metadata.Name
		state := orDash(env.Status.State)
		dimLabels := map[string]string{}
		if env.Status.Dimensions != nil {
			dimLabels = env.Status.Dimensions.Labels
		}
		occurrences := env.Status.Occurrences
		if occurrences <= 0 {
			occurrences = 1
		}
		if c.Wide {
			dims := renderLabelCellMultiLine(dimLabels, DimensionsLabelPriority)
			t.Row(id, state, alertRuleCell(env), dims, strconv.Itoa(occurrences))
		} else {
			dims := RenderLabelCell(dimLabels, DimensionsLabelPriority, dimsBudget)
			t.Row(id, state, dims, strconv.Itoa(occurrences))
		}
	}
	return t.Render(w)
}

// --- Organization codec ---

func organizationTable() cmdio.Table[unstructured.Unstructured] {
	return cmdio.Table[unstructured.Unstructured]{
		Columns: []cmdio.Column[unstructured.Unstructured]{
			{Header: "ID", Content: func(o unstructured.Unstructured) string { return o.GetName() }},
			{Header: "NAME", Content: func(o unstructured.Unstructured) string { return orDash(specStr(o, "name")) }},
			{Header: "SLUG", Content: func(o unstructured.Unstructured) string {
				return orDash(specStr(o, "stack_slug"))
			}},
		},
	}
}

// --- ResolutionNote codec ---

func resolutionNoteTable() cmdio.Table[unstructured.Unstructured] {
	return cmdio.Table[unstructured.Unstructured]{
		Columns: []cmdio.Column[unstructured.Unstructured]{
			{Header: "ID", Content: func(o unstructured.Unstructured) string { return o.GetName() }},
			{Header: "ALERT-GROUP", Content: func(o unstructured.Unstructured) string {
				return specStr(o, "alert_group")
			}},
			{Header: "SOURCE", Content: func(o unstructured.Unstructured) string { return orDash(specStr(o, "source")) }},
			{Header: "CREATED", Content: func(o unstructured.Unstructured) string {
				return orDash(cutTimestamp(specStr(o, "created_at")))
			}},
			{Header: "TEXT", Visible: cmdio.WideOnly, Content: func(o unstructured.Unstructured) string {
				return orDash(truncate(specStr(o, "text"), 60))
			}},
		},
	}
}

// --- ShiftSwap codec ---

func shiftSwapTable() cmdio.Table[unstructured.Unstructured] {
	return cmdio.Table[unstructured.Unstructured]{
		Columns: []cmdio.Column[unstructured.Unstructured]{
			{Header: "ID", Content: func(o unstructured.Unstructured) string { return o.GetName() }},
			{Header: "SCHEDULE", Content: func(o unstructured.Unstructured) string {
				return orDash(specStr(o, "schedule"))
			}},
			{Header: "STATUS", Content: func(o unstructured.Unstructured) string { return orDash(specStr(o, "status")) }},
			{Header: "START", Content: func(o unstructured.Unstructured) string {
				return orDash(cutTimestamp(specStr(o, "swap_start")))
			}},
			{Header: "END", Content: func(o unstructured.Unstructured) string {
				return orDash(cutTimestamp(specStr(o, "swap_end")))
			}},
			{Header: "BENEFICIARY", Visible: cmdio.WideOnly, Content: func(o unstructured.Unstructured) string {
				return orDash(specStr(o, "beneficiary"))
			}},
			{Header: "BENEFACTOR", Visible: cmdio.WideOnly, Content: func(o unstructured.Unstructured) string {
				return orDash(specStr(o, "benefactor"))
			}},
			{Header: "CREATED", Visible: cmdio.WideOnly, Content: func(o unstructured.Unstructured) string {
				return orDash(cutTimestamp(specStr(o, "created_at")))
			}},
		},
	}
}

// cutTimestamp shortens an ISO timestamp to date and time, dropping seconds
// and any fractional part.
func cutTimestamp(s string) string {
	if len(s) > 16 {
		return s[:16]
	}

	return s
}
