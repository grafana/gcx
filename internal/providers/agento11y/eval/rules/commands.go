package rules

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/goccy/go-yaml"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/providers/agento11y/agento11yhttp"
	"github.com/grafana/gcx/internal/providers/agento11y/commandutil"
	"github.com/grafana/gcx/internal/providers/agento11y/eval"
	"github.com/grafana/gcx/internal/providers/agento11y/scores"
	"github.com/grafana/gcx/internal/resources/adapter"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Commands returns the rules command group.
func Commands(loader *providers.ConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "rules",
		Short: "Manage rules that route generations to evaluators.",
	}
	cmd.AddCommand(
		newListCommand(loader),
		newGetCommand(loader),
		newCreateCommand(loader),
		newUpdateCommand(loader),
		newDeleteCommand(loader),
		scores.NewListRuleScoresCommand(loader),
		actionsCommand(loader),
	)
	return cmd
}

// --- list ---

type listOpts struct {
	IO    cmdio.Options
	Limit int64
}

func (o *listOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterTable(&o.IO, Table())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
	flags.Int64Var(&o.Limit, "limit", 50, "Maximum number of rules to return (0 for no limit)")
}

func newListCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &listOpts{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List evaluation rules.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}

			ctx := cmd.Context()
			crud, namespace, err := NewTypedCRUD(ctx, loader)
			if err != nil {
				return err
			}

			typedObjs, err := crud.List(ctx, opts.Limit)
			if err != nil {
				return err
			}

			specs := make([]eval.RuleDefinition, len(typedObjs))
			actionClient, err := NewClientForLoader(ctx, loader)
			if err != nil {
				return err
			}
			for i := range typedObjs {
				specs[i] = typedObjs[i].Spec
			}
			if err := attachActions(ctx, actionClient, specs, cmd.ErrOrStderr()); err != nil {
				return err
			}

			if opts.IO.OutputFormat == "table" || opts.IO.OutputFormat == "wide" {
				return opts.IO.Encode(cmd.OutOrStdout(), specs)
			}

			objs := make([]unstructured.Unstructured, 0, len(specs))
			for _, spec := range specs {
				u, err := specToUnstructured(spec, namespace)
				if err != nil {
					return err
				}
				objs = append(objs, u)
			}
			return opts.IO.Encode(cmd.OutOrStdout(), objs)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// --- get ---

type getOpts struct {
	IO cmdio.Options
}

func (o *getOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
}

func newGetCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &getOpts{}
	cmd := &cobra.Command{
		Use:   "get <rule-id>",
		Short: "Get a single evaluation rule.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}

			ctx := cmd.Context()
			crud, namespace, err := NewTypedCRUD(ctx, loader)
			if err != nil {
				return err
			}

			typedObj, err := crud.Get(ctx, args[0])
			if err != nil {
				return err
			}

			actionClient, err := NewClientForLoader(ctx, loader)
			if err != nil {
				return err
			}
			actions, err := actionClient.ListActions(ctx, typedObj.Spec.RuleID)
			if err != nil {
				if ctx.Err() != nil {
					return err
				}
				warnActionsUnavailable(cmd.ErrOrStderr(), 1, typedObj.Spec.RuleID, err)
			} else {
				typedObj.Spec.Actions = &actions
			}
			u, err := specToUnstructured(typedObj.Spec, namespace)
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), &u)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// --- create ---

type createOpts struct {
	File              string
	IO                cmdio.Options
	OnPassCollections []string
	OnFailCollections []string
}

func (o *createOpts) setup(flags *pflag.FlagSet) {
	flags.StringVarP(&o.File, "filename", "f", "", "File containing the rule definition (use - for stdin)")
	flags.StringSliceVar(&o.OnPassCollections, "on-pass-collection", nil, "Collection ID to add matching conversations to when all evaluators pass (repeatable)")
	flags.StringSliceVar(&o.OnFailCollections, "on-fail-collection", nil, "Collection ID to add matching conversations to when all evaluators fail (repeatable)")
	o.IO.DefaultFormat("json")
	o.IO.BindFlags(flags)
}

func (o *createOpts) Validate() error {
	if o.File == "" {
		return errors.New("--filename/-f is required")
	}
	return o.IO.Validate()
}

func newCreateCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &createOpts{}
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create an evaluation rule from a file.",
		Long: `Create an evaluation rule from a file.

When the file omits enabled, the server creates the rule enabled. When the file omits sample_rate, the server uses its default sample rate. An action in the file's actions list that omits enabled is created enabled.`,
		Example: `  # Create a rule from a YAML file.
  gcx agento11y rules create -f rule.yaml

  # Create from stdin.
  gcx agento11y rules create -f -

  # Create and output as YAML.
  gcx agento11y rules create -f rule.json -o yaml`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}

			rule, err := ReadRuleFile(opts.File, cmd.InOrStdin())
			if err != nil {
				return err
			}
			if err := applyActionFlags(rule, opts.OnPassCollections, opts.OnFailCollections); err != nil {
				return err
			}

			ctx := cmd.Context()
			crud, _, err := NewTypedCRUD(ctx, loader)
			if err != nil {
				return err
			}

			typedObj := &adapter.TypedObject[eval.RuleDefinition]{Spec: *rule}
			created, err := crud.Create(ctx, typedObj)
			if err != nil {
				return err
			}

			actionClient, err := NewClientForLoader(ctx, loader)
			if err != nil {
				return err
			}
			if rule.Actions != nil {
				actions, err := reconcileActions(ctx, actionClient, created.Spec.RuleID, *rule.Actions, reconcileOpts{})
				if err != nil {
					return fmt.Errorf("rule %s was created but its actions were not: %w; do not retry create, use 'gcx agento11y rules update %s' or 'gcx agento11y rules actions create %s'",
						created.Spec.RuleID, err, created.Spec.RuleID, created.Spec.RuleID)
				}
				created.Spec.Actions = &actions
			}
			cmdio.Success(cmd.ErrOrStderr(), "Rule %s created", created.Spec.RuleID)
			return opts.IO.Encode(cmd.OutOrStdout(), created.Spec)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// --- update ---

type updateOpts struct {
	File              string
	IO                cmdio.Options
	OnPassCollections []string
	OnFailCollections []string
	Prune             bool
}

func (o *updateOpts) setup(flags *pflag.FlagSet) {
	flags.StringVarP(&o.File, "filename", "f", "", "File containing the full rule definition (use - for stdin)")
	flags.StringSliceVar(&o.OnPassCollections, "on-pass-collection", nil, "Collection ID to add matching conversations to when all evaluators pass (repeatable)")
	flags.StringSliceVar(&o.OnFailCollections, "on-fail-collection", nil, "Collection ID to add matching conversations to when all evaluators fail (repeatable)")
	flags.BoolVar(&o.Prune, "prune", false, "Delete existing actions that are not listed in the file's actions")
	o.IO.DefaultFormat("json")
	o.IO.BindFlags(flags)
}

func (o *updateOpts) Validate() error {
	if o.File == "" {
		return errors.New("--filename/-f is required")
	}
	if o.Prune && (len(o.OnPassCollections) > 0 || len(o.OnFailCollections) > 0) {
		return errors.New("--prune cannot be combined with --on-pass-collection or --on-fail-collection")
	}
	return o.IO.Validate()
}

func newUpdateCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &updateOpts{}
	cmd := &cobra.Command{
		Use:   "update <rule-id>",
		Short: "Update an evaluation rule from a file.",
		Long: `Update an evaluation rule from a file.

Actions in the file's actions list are created, or updated when they carry an action_id. Existing actions that the file does not list are left in place; pass --prune to delete them. --on-pass-collection and --on-fail-collection add or update only the action they describe and never delete others.

When the file omits enabled or sample_rate, the stored values are left unchanged. A listed action that omits enabled keeps its stored state, or is created enabled when it is new.`,
		Example: `  # Update a rule from a YAML file.
  gcx agento11y rules update my-rule -f rule.yaml`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}

			rule, err := ReadRuleFile(opts.File, cmd.InOrStdin())
			if err != nil {
				return err
			}
			if err := applyActionFlags(rule, opts.OnPassCollections, opts.OnFailCollections); err != nil {
				return err
			}

			ctx := cmd.Context()
			crud, _, err := NewTypedCRUD(ctx, loader)
			if err != nil {
				return err
			}

			typedObj := &adapter.TypedObject[eval.RuleDefinition]{Spec: *rule}
			updated, err := crud.Update(ctx, args[0], typedObj)
			if err != nil {
				return err
			}

			actionClient, err := NewClientForLoader(ctx, loader)
			if err != nil {
				return err
			}
			switch {
			case rule.Actions != nil:
				actions, err := reconcileActions(ctx, actionClient, args[0], *rule.Actions,
					reconcileOpts{Prune: opts.Prune, MatchByCondition: len(opts.OnPassCollections)+len(opts.OnFailCollections) > 0})
				if err != nil {
					return err
				}
				updated.Spec.Actions = &actions
			default:
				if actions, err := actionClient.ListActions(ctx, args[0]); err != nil {
					if ctx.Err() != nil {
						return err
					}
					warnActionsUnavailable(cmd.ErrOrStderr(), 1, args[0], err)
				} else {
					updated.Spec.Actions = &actions
				}
			}
			cmdio.Success(cmd.ErrOrStderr(), "Rule %s updated", updated.Spec.RuleID)
			return opts.IO.Encode(cmd.OutOrStdout(), updated.Spec)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// --- delete ---

type deleteOpts struct {
	IO    cmdio.Options
	Force bool
}

func (o *deleteOpts) setup(flags *pflag.FlagSet) {
	flags.BoolVar(&o.Force, "force", false, "Skip confirmation prompt")
	// The delete result is a BatchMutation document through the codec
	// system: the human text default stays silent (per-id receipts go to
	// stderr, as they always have); agent mode and explicit -o json/yaml
	// get the structured document.
	o.IO.RegisterCustomCodec("text", commandutil.SilentTextCodec{})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
}

func newDeleteCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &deleteOpts{}
	cmd := &cobra.Command{
		Use:   "delete ID...",
		Short: "Delete evaluation rules.",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			proceed, err := providers.ConfirmDestructive(cmd.InOrStdin(), cmd.ErrOrStderr(), opts.Force,
				fmt.Sprintf("Delete %d rule(s)?", len(args)))
			if err != nil {
				return err
			}
			if !proceed {
				return nil
			}

			ctx := cmd.Context()
			crud, _, err := NewTypedCRUD(ctx, loader)
			if err != nil {
				return err
			}

			return runDelete(cmd.OutOrStdout(), cmd.ErrOrStderr(), opts, args, func(id string) error {
				return crud.Delete(ctx, id)
			})
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// runDelete performs the delete loop and writes the result document. Split
// from RunE so the output contract is testable without a live plugin API.
func runDelete(stdout, stderr io.Writer, opts *deleteOpts, ids []string, del func(id string) error) error {
	return commandutil.RunBatchDelete(stdout, stderr, &opts.IO,
		"rule", "Deleted rule %s", "deleting rule %s", ids, del)
}

func ReadFile(path string, stdin io.Reader) ([]byte, error) {
	if path == "-" {
		return io.ReadAll(stdin)
	}
	return os.ReadFile(path)
}

func ReadRuleFile(path string, stdin io.Reader) (*eval.RuleDefinition, error) {
	data, err := ReadFile(path, stdin)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}

	var def eval.RuleDefinition
	if err := json.Unmarshal(data, &def); err != nil {
		var yamlDef eval.RuleDefinition
		if yamlErr := yaml.Unmarshal(data, &yamlDef); yamlErr != nil {
			return nil, fmt.Errorf("parsing %s: %w", path, yamlErr)
		}
		return &yamlDef, nil
	}
	return &def, nil
}

func applyActionFlags(rule *eval.RuleDefinition, onPass, onFail []string) error {
	if len(onPass) == 0 && len(onFail) == 0 {
		return nil
	}
	if rule.Actions != nil {
		return errors.New("action flags cannot be combined with actions in the rule file")
	}
	build := func(kind string, ids []string) eval.RuleAction {
		return eval.RuleAction{Condition: eval.RuleActionCondition{Kind: kind}, ActionConfig: eval.RuleActionConfig{Kind: "add_to_collection", CollectionIDs: ids}, Enabled: new(true)}
	}
	actions := make([]eval.RuleAction, 0, 2)
	if len(onPass) > 0 {
		actions = append(actions, build("all_evaluators_pass", onPass))
	}
	if len(onFail) > 0 {
		actions = append(actions, build("all_evaluators_fail", onFail))
	}
	rule.Actions = &actions
	return nil
}

// --- table codec ---

func Table() cmdio.Table[eval.RuleDefinition] {
	return cmdio.Table[eval.RuleDefinition]{Columns: []cmdio.Column[eval.RuleDefinition]{
		{Header: "ID", Content: func(r eval.RuleDefinition) string { return r.RuleID }},
		{Header: "ENABLED", Content: func(r eval.RuleDefinition) string {
			switch {
			case r.Enabled == nil:
				return "-"
			case *r.Enabled:
				return "yes"
			default:
				return "no"
			}
		}},
		{Header: "SELECTOR", Content: func(r eval.RuleDefinition) string { return r.Selector }},
		{Header: "SAMPLE RATE", Content: func(r eval.RuleDefinition) string {
			if r.SampleRate == nil {
				return "-"
			}
			return strconv.FormatFloat(*r.SampleRate, 'f', -1, 64)
		}},
		{Header: "EVALUATORS", Content: func(r eval.RuleDefinition) string { return cmdio.OrDash(strings.Join(r.EvaluatorIDs, ", ")) }},
		{Header: "CREATED BY", Visible: cmdio.WideOnly, Content: func(r eval.RuleDefinition) string { return cmdio.OrDash(r.CreatedBy) }},
		{Header: "CREATED AT", Visible: cmdio.WideOnly, Content: func(r eval.RuleDefinition) string { return agento11yhttp.FormatTime(r.CreatedAt) }},
	}}
}
