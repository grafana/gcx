package accesspolicies

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/cloud"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const (
	policyKind        = "AccessPolicy"
	policyListCommand = "gcx cloud access-policies list"
)

type policyListResult struct {
	Items    []cloud.AccessPolicy `json:"items" yaml:"items"`
	ListMeta *cmdio.ListMeta      `json:"list_meta,omitempty" yaml:"list_meta,omitempty"`
}

func policyListTable() cmdio.TableAdapter[policyListResult, cloud.AccessPolicy] {
	return cmdio.TableAdapter[policyListResult, cloud.AccessPolicy]{
		Table: cmdio.Table[cloud.AccessPolicy]{Columns: []cmdio.Column[cloud.AccessPolicy]{
			{Header: "ID", Content: func(p cloud.AccessPolicy) string { return p.ID }},
			{Header: "NAME", Content: func(p cloud.AccessPolicy) string { return p.Name }},
			{Header: "STATUS", Content: func(p cloud.AccessPolicy) string { return p.Status }},
			{Header: "REALMS", Content: func(p cloud.AccessPolicy) string {
				realms := make([]string, 0, len(p.Realms))
				for _, r := range p.Realms {
					realms = append(realms, r.Type+":"+r.Identifier)
				}
				return strings.Join(realms, ",")
			}},
			{Header: "SCOPES", Content: func(p cloud.AccessPolicy) string { return strings.Join(p.Scopes, ",") }},
			{Header: "DISPLAY NAME", Visible: cmdio.WideOnly, Content: func(p cloud.AccessPolicy) string { return p.DisplayName }},
			{Header: "CREATED", Visible: cmdio.WideOnly, Content: func(p cloud.AccessPolicy) string { return p.CreatedAt }},
		}},
		Rows: func(r policyListResult) ([]cloud.AccessPolicy, error) { return r.Items, nil },
	}
}

// ---------------------------------------------------------------------------
// list
// ---------------------------------------------------------------------------

type listOpts struct {
	IO     cmdio.Options
	Loc    locationFlags
	Filter cloud.AccessPolicyFilter
	Limit  int
}

func (o *listOpts) setup(flags *pflag.FlagSet) {
	adapter := policyListTable()
	o.IO.RegisterCustomCodec(cmdio.FormatTable, adapter.Codec(cmdio.FormatTable))
	o.IO.RegisterCustomCodec(cmdio.FormatWide, adapter.Codec(cmdio.FormatWide))
	o.IO.DefaultFormat(cmdio.FormatTable)
	o.IO.BindFlags(flags)
	o.IO.BindListLimit(flags, &o.Limit, "access policies", 50)
	o.Loc.bind(flags)
	flags.StringVar(&o.Filter.Name, "name", "", "Filter by policy name; omit to list all")
	flags.StringVar(&o.Filter.RealmType, "realm-type", "", "Only list policies with a realm of this type: org or stack; omit to list all")
	flags.StringVar(&o.Filter.RealmIdentifier, "realm-identifier", "", "Only list policies with a realm of this ID, an org ID or a stack ID (requires --realm-type)")
	flags.StringVar(&o.Filter.Status, "status", "", "Only list policies with this status: active or inactive; omit to list all")
}

func (o *listOpts) Validate(flags *pflag.FlagSet) error {
	if err := o.Loc.validate(); err != nil {
		return err
	}
	for _, name := range []string{"name", "realm-type", "realm-identifier", "status"} {
		if flags.Changed(name) && strings.TrimSpace(flags.Lookup(name).Value.String()) == "" {
			return fmt.Errorf("--%s must not be empty: omit the flag to list all policies", name)
		}
	}
	if err := validateOneOf("--realm-type", o.Filter.RealmType, "org", "stack"); err != nil {
		return err
	}
	if err := validateOneOf("--status", o.Filter.Status, "active", "inactive"); err != nil {
		return err
	}
	if o.Filter.RealmIdentifier != "" && o.Filter.RealmType == "" {
		return errors.New("--realm-identifier requires --realm-type: use --realm-type stack --realm-identifier <stack-id>")
	}
	return o.IO.Validate()
}

func newListCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &listOpts{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List access policies in a region.",
		Long: `List the access policies of your organisation in one region.

Filter by name, realm or status. The API is read until --limit policies are in
hand; --limit 0 reads every page.`,
		Example: `  # List access policies in a region
  gcx cloud access-policies list --region prod-us-central-0

  # List access policies when signed in with gcx cloud login
  gcx cloud access-policies list --region prod-us-central-0 --org my-org

  # List policies that grant access to one stack
  gcx cloud access-policies list --region prod-us-central-0 --realm-type stack --realm-identifier 123456

  # Find a policy ID by name
  gcx cloud access-policies list --region prod-us-central-0 --name my-policy --json id`,
		Args: cobra.NoArgs,
		Annotations: map[string]string{
			agent.AnnotationRequiredScope: "accesspolicies:read",
			agent.AnnotationTokenCost:     "medium",
			agent.AnnotationLLMHint:       "Lists policies with their scopes and realms. Narrow with --name, --realm-type/--realm-identifier or --status, and use --json id,name to drop scopes and realms. --region is required, and so is --org when signed in with gcx cloud login.",
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(cmd.Flags()); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}
			client, loc, err := opts.Loc.load(cmd, loader)
			if err != nil {
				return err
			}
			policies, hasMore, err := client.ListAccessPolicies(cmd.Context(), loc, opts.Filter, opts.Limit)
			if err != nil {
				return fmt.Errorf("failed to list access policies: %w", err)
			}
			policies, meta := truncateList(policies, opts.Limit, hasMore)
			result := policyListResult{Items: policies, ListMeta: cmdio.AttachListMeta(meta, os.Args)}
			if err := opts.IO.Encode(cmd.OutOrStdout(), result); err != nil {
				return err
			}
			cmdio.EmitListTruncationHint(cmd.ErrOrStderr(), meta)
			return nil
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// ---------------------------------------------------------------------------
// get
// ---------------------------------------------------------------------------

type getOpts struct {
	IO  cmdio.Options
	Loc locationFlags
}

func (o *getOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
	o.Loc.bind(flags)
}

func (o *getOpts) Validate() error {
	if err := o.Loc.validate(); err != nil {
		return err
	}
	return o.IO.Validate()
}

func newGetCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &getOpts{}
	cmd := &cobra.Command{
		Use:   "get <access-policy-id>",
		Short: "Get an access policy.",
		Long: `Get an access policy by ID, including its scopes, realms, label policies and
allowed subnets.

The YAML output can be edited and passed to gcx cloud access-policies update -f.`,
		Example: `  # Show an access policy
  gcx cloud access-policies get <access-policy-id> --region prod-us-central-0

  # Save it for editing
  gcx cloud access-policies get <access-policy-id> --region prod-us-central-0 > policy.yaml`,
		Args: cobra.ExactArgs(1),
		Annotations: map[string]string{
			agent.AnnotationRequiredScope: "accesspolicies:read",
			agent.AnnotationTokenCost:     "small",
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}
			if err := validateID("access policy", args[0], policyListCommand); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}
			client, loc, err := opts.Loc.load(cmd, loader)
			if err != nil {
				return err
			}
			policy, err := client.GetAccessPolicy(cmd.Context(), loc, args[0])
			if err != nil {
				return fmt.Errorf("failed to get access policy: %w", err)
			}
			return opts.IO.Encode(cmd.OutOrStdout(), policy)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// ---------------------------------------------------------------------------
// create
// ---------------------------------------------------------------------------

type writeOpts struct {
	IO     cmdio.Options
	Loc    locationFlags
	File   string
	DryRun bool
}

func (o *writeOpts) setup(flags *pflag.FlagSet) {
	bindMutationOutput(&o.IO, flags)
	o.Loc.bind(flags)
	flags.StringVarP(&o.File, "filename", "f", "", "File containing the access policy as JSON or YAML (required; - for stdin)")
	flags.BoolVar(&o.DryRun, "dry-run", false, "Validate the policy locally without sending a request")
}

func (o *writeOpts) Validate() error {
	if err := o.Loc.validate(); err != nil {
		return err
	}
	if strings.TrimSpace(o.File) == "" {
		return errors.New("--filename must not be empty: use -f policy.yaml, or -f - for stdin")
	}
	return o.IO.Validate()
}

// readPolicy reports a file that cannot be opened as is, so it keeps its own
// error class, and a policy that does not parse or validate as a usage error.
func (o *writeOpts) readPolicy(cmd *cobra.Command) (cloud.AccessPolicy, error) {
	var policy cloud.AccessPolicy
	if err := providers.ReadFileOrStdinStrict(o.File, cmd.InOrStdin(), &policy); err != nil {
		if _, ok := errors.AsType[*fs.PathError](err); ok {
			return policy, err
		}
		return policy, gcxerrors.NewCommandUsageError(cmd, "", err)
	}
	if err := validatePolicyBody(policy); err != nil {
		return policy, gcxerrors.NewCommandUsageError(cmd, "", err)
	}
	return policy, nil
}

// validatePolicyBody checks what the API would reject, so a mistake fails
// before a request is sent.
func validatePolicyBody(p cloud.AccessPolicy) error {
	if len(p.Scopes) == 0 {
		return errors.New("policy has no scopes: add scopes, for example scopes: [metrics:read]")
	}
	if len(p.Realms) == 0 {
		return errors.New("policy has no realms: add realms, for example realms: [{type: stack, identifier: \"123456\"}]")
	}
	for i, r := range p.Realms {
		if r.Type != "org" && r.Type != "stack" {
			return fmt.Errorf("realms[%d] has invalid type %q: use org or stack", i, r.Type)
		}
		if strings.TrimSpace(r.Identifier) == "" {
			return fmt.Errorf("realms[%d] has no identifier: use the org ID (gcx cloud orgs list --json slug,id) or stack ID", i)
		}
	}
	return validateOneOf("status", p.Status, "active", "inactive")
}

const policyFileExample = `name: my-policy
displayName: My policy
scopes: [metrics:read, logs:read]
realms:
  - type: stack
    identifier: "123456"
    labelPolicies:
      - selector: '{env="prod"}'
conditions:
  allowedSubnets: [10.0.0.0/8]`

func newCreateCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &writeOpts{}
	cmd := &cobra.Command{
		Use:   "create -f <file>",
		Short: "Create an access policy from a file.",
		Long: `Create an access policy from a JSON or YAML file. The file needs name, scopes
and realms; displayName, labelPolicies and conditions are optional:

` + policyFileExample + `

Names use lowercase letters, digits, hyphens and underscores. A realm identifier
is an org ID or a stack ID. --dry-run validates the file locally and sends no
request.`,
		Example: `  # Check a policy file without creating it
  gcx cloud access-policies create -f policy.yaml --region prod-us-central-0 --dry-run

  # Create the policy
  gcx cloud access-policies create -f policy.yaml --region prod-us-central-0

  # Create a policy from stdin and keep its ID
  cat policy.json | gcx cloud access-policies create -f - --region prod-us-central-0 --json target.id`,
		Args: cobra.NoArgs,
		Annotations: map[string]string{
			agent.AnnotationRequiredScope: "accesspolicies:write",
			agent.AnnotationTokenCost:     "small",
			agent.AnnotationLLMHint:       "Creates a policy that grants the listed scopes on the listed realms. Confirm scopes and realms with the user, and run --dry-run first. The new ID is target.id in the result.",
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}
			policy, err := opts.readPolicy(cmd)
			if err != nil {
				return err
			}
			if err := validateName("policy", policy.Name); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}
			if policy.Status != "" {
				return gcxerrors.NewCommandUsageError(cmd, "status cannot be set on create: remove it from the file, then set it with gcx cloud access-policies update", nil)
			}
			result := cmdio.NewSingleMutation("created", cmdio.MutationTarget{Kind: policyKind, Name: policy.Name})
			if opts.DryRun {
				result.DryRun = true
				return opts.IO.Encode(cmd.OutOrStdout(), result)
			}
			client, loc, err := opts.Loc.load(cmd, loader)
			if err != nil {
				return err
			}
			created, err := client.CreateAccessPolicy(cmd.Context(), loc, policy)
			if err != nil {
				return fmt.Errorf("failed to create access policy: %w", err)
			}
			result.Target.ID = created.ID
			result.Changed = changed()
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// ---------------------------------------------------------------------------
// update
// ---------------------------------------------------------------------------

func newUpdateCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &writeOpts{}
	cmd := &cobra.Command{
		Use:   "update <access-policy-id> -f <file>",
		Short: "Replace an access policy's scopes, realms and conditions from a file.",
		Long: `Replace an access policy's scopes, realms and conditions from a JSON or YAML
file, such as the edited output of gcx cloud access-policies get. displayName and
status change when set in the file.

The file replaces scopes, realms and conditions, so a scope or realm left out of
it is removed, and omitting conditions removes any allowed subnets. The name
cannot be changed, and id, name, orgId and timestamps in the file are ignored;
an id that differs from the argument is rejected. --dry-run validates the file locally and sends no
request.`,
		Example: `  # Edit a policy
  gcx cloud access-policies get <access-policy-id> --region prod-us-central-0 > policy.yaml
  gcx cloud access-policies update <access-policy-id> -f policy.yaml --region prod-us-central-0

  # Check the edited file without sending it
  gcx cloud access-policies update <access-policy-id> -f policy.yaml --region prod-us-central-0 --dry-run`,
		Args: cobra.ExactArgs(1),
		Annotations: map[string]string{
			agent.AnnotationRequiredScope: "accesspolicies:write",
			agent.AnnotationTokenCost:     "small",
			agent.AnnotationLLMHint:       "Replaces scopes, realms and conditions: start from gcx cloud access-policies get <id> -o yaml so nothing is dropped. Changes apply to every token issued for the policy. Confirm with the user and run --dry-run first.",
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}
			id := args[0]
			if err := validateID("access policy", id, policyListCommand); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}
			policy, err := opts.readPolicy(cmd)
			if err != nil {
				return err
			}
			if policy.ID != "" && policy.ID != id {
				return gcxerrors.NewCommandUsageError(cmd, fmt.Sprintf("the file is for access policy %q, not %q: remove id from the file or pass the matching ID", policy.ID, id), nil)
			}
			// The file's name is ignored, so the name is only reported once the
			// API returns it.
			result := cmdio.NewSingleMutation("updated", cmdio.MutationTarget{Kind: policyKind, ID: id})
			if opts.DryRun {
				result.DryRun = true
				return opts.IO.Encode(cmd.OutOrStdout(), result)
			}
			client, loc, err := opts.Loc.load(cmd, loader)
			if err != nil {
				return err
			}
			conditions := policy.Conditions
			if conditions == nil {
				// The API documents an empty object as removing conditions.
				conditions = &cloud.AccessPolicyConditions{}
			}
			updated, err := client.UpdateAccessPolicy(cmd.Context(), loc, id, cloud.UpdateAccessPolicyRequest{
				DisplayName: policy.DisplayName,
				Scopes:      policy.Scopes,
				Realms:      policy.Realms,
				Conditions:  conditions,
				Status:      policy.Status,
			})
			if err != nil {
				return fmt.Errorf("failed to update access policy: %w", err)
			}
			result.Target.Name = updated.Name
			result.Changed = changed()
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// ---------------------------------------------------------------------------
// delete
// ---------------------------------------------------------------------------

type deleteOpts struct {
	IO     cmdio.Options
	Loc    locationFlags
	Force  bool
	DryRun bool
}

func (o *deleteOpts) setup(flags *pflag.FlagSet) {
	bindMutationOutput(&o.IO, flags)
	o.Loc.bind(flags)
	flags.BoolVar(&o.Force, "force", false, "Skip the confirmation prompt")
	flags.BoolVar(&o.DryRun, "dry-run", false, "Show the deletion without sending a request")
}

func (o *deleteOpts) Validate() error {
	if err := o.Loc.validate(); err != nil {
		return err
	}
	return o.IO.Validate()
}

func newDeleteCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &deleteOpts{}
	cmd := &cobra.Command{
		Use:   "delete <access-policy-id>",
		Short: "Delete an access policy and all its tokens.",
		Long: `Delete an access policy. Every token issued for the policy stops working, so
anything authenticating with those tokens loses access. This cannot be undone.

Prompts for confirmation unless --force is passed. --dry-run sends no request.`,
		Example: `  # Delete a policy after confirming
  gcx cloud access-policies delete <access-policy-id> --region prod-us-central-0

  # Delete without a prompt, for scripts
  gcx cloud access-policies delete <access-policy-id> --region prod-us-central-0 --force`,
		Args: cobra.ExactArgs(1),
		Annotations: map[string]string{
			agent.AnnotationRequiredScope: "accesspolicies:delete",
			agent.AnnotationTokenCost:     "small",
			agent.AnnotationLLMHint:       "Irreversibly deletes the policy and revokes all its tokens. Confirm the policy ID and name with the user before passing --force.",
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}
			id := args[0]
			if err := validateID("access policy", id, policyListCommand); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}
			result := cmdio.NewSingleMutation("deleted", cmdio.MutationTarget{Kind: policyKind, ID: id})
			if opts.DryRun {
				result.DryRun = true
				return opts.IO.Encode(cmd.OutOrStdout(), result)
			}
			if err := confirmDelete(cmd, opts.Force, fmt.Sprintf("Delete access policy %s and revoke all its tokens?", id)); err != nil {
				return err
			}
			client, loc, err := opts.Loc.load(cmd, loader)
			if err != nil {
				return err
			}
			if err := client.DeleteAccessPolicy(cmd.Context(), loc, id); err != nil {
				return fmt.Errorf("failed to delete access policy: %w", err)
			}
			result.Changed = changed()
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

func confirmDelete(cmd *cobra.Command, force bool, prompt string) error {
	proceed, err := providers.ConfirmDestructive(cmd.InOrStdin(), cmd.ErrOrStderr(), force, prompt)
	if err != nil {
		return err
	}
	if !proceed {
		code := gcxerrors.ExitCancelled
		return &gcxerrors.DetailedError{Summary: gcxerrors.SummaryOperationCancelled, ExitCode: &code}
	}
	return nil
}
