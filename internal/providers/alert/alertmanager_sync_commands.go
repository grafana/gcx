package alert

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/providers/native"
	"github.com/grafana/gcx/internal/resources"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	alertmanagerSyncName      = "default"
	alertmanagerSyncField     = "externalAlertmanagerSync"
	alertmanagerSyncCondition = "ExternalAlertmanagerSynced"
	alertmanagerSyncGet       = "gcx alert alertmanager-sync get"
	alertmanagerSyncOperator  = "The operator setting unified_alerting.external_alertmanager_uid still controls sync."
)

func alertmanagerSyncCommands(loader GrafanaConfigLoader) *cobra.Command {
	return newAlertmanagerSyncCommand(native.Bind(loader, native.Config{Group: routingTreesGroup, Resource: "configs"}))
}

func newAlertmanagerSyncCommand(binding native.Binding) *cobra.Command {
	cmd := &cobra.Command{
		Use:         "alertmanager-sync",
		Short:       "[experimental] Manage external Alertmanager auto-sync.",
		Long:        experimentalPreamble + "\n\nManage the auto-sync setting (Config default, spec.externalAlertmanagerSync).",
		Annotations: experimentalAnnotations(),
	}
	cmd.AddCommand(newAlertmanagerSyncGetCommand(binding), newAlertmanagerSyncUpdateCommand(binding), newAlertmanagerSyncDeleteCommand(binding))
	return cmd
}

func newAlertmanagerSyncGetCommand(binding native.Binding) *cobra.Command {
	opts := &cmdio.Options{}
	cmd := &cobra.Command{
		Use:   "get",
		Short: "[experimental] Get the auto-sync setting and status.",
		Long: experimentalPreamble + `

Get the auto-sync setting (Config default, spec.externalAlertmanagerSync) and its server-reported status.
Use JSON or YAML to read the full Config object.`,
		Annotations: experimentalAnnotations(),
		Args:        cobra.NoArgs,
		Example: `  # Show the auto-sync setting and status
  gcx alert alertmanager-sync get

  # Read the full Config as JSON
  gcx alert alertmanager-sync get -o json

  # Read the full Config as YAML
  gcx alert alertmanager-sync get -o yaml`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "invalid output options", err)
			}
			access, err := loadAlertmanagerSync(cmd.Context(), binding)
			if err != nil {
				return err
			}
			obj, err := getAlertmanagerSync(cmd.Context(), access)
			if err != nil {
				return err
			}
			return opts.Encode(cmd.OutOrStdout(), obj)
		},
	}
	opts.RegisterCustomCodec(cmdio.FormatTable, alertmanagerSyncTable().Codec(cmdio.FormatTable))
	opts.DefaultFormat(cmdio.FormatTable)
	opts.BindFlags(cmd.Flags())
	return cmd
}

func newAlertmanagerSyncUpdateCommand(binding native.Binding) *cobra.Command {
	opts := &alertmanagerSyncWriteOptions{}
	cmd := &cobra.Command{
		Use:   "update --datasource UID",
		Short: "[experimental] Set the Alertmanager auto-sync source.",
		Long: experimentalPreamble + `

Set the auto-sync setting (Config default, spec.externalAlertmanagerSync) to a datasource UID.
Confirm before changing an existing source, or use --force to skip confirmation.
Sync runs asynchronously. Use gcx alert alertmanager-sync get to check its status.
Use --dry-run to run Grafana admission without prompting or saving the setting.`,
		Annotations: experimentalAnnotations(),
		Args:        cobra.NoArgs,
		Example: `  # Set the auto-sync source
  gcx alert alertmanager-sync update --datasource mimir-alertmanager

  # Check whether Grafana accepts a new source without saving it
  gcx alert alertmanager-sync update --datasource another-alertmanager --dry-run

  # Replace a source without a prompt
  gcx alert alertmanager-sync update --datasource another-alertmanager --force`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(cmd); err != nil {
				return err
			}
			return opts.run(cmd, binding)
		},
	}
	opts.setup(cmd.Flags(), true)
	return cmd
}

func newAlertmanagerSyncDeleteCommand(binding native.Binding) *cobra.Command {
	opts := &alertmanagerSyncWriteOptions{}
	cmd := &cobra.Command{
		Use:   "delete",
		Short: "[experimental] Clear the Alertmanager auto-sync setting.",
		Long: experimentalPreamble + `

Clear only the auto-sync setting (Config default, spec.externalAlertmanagerSync).
This command does not delete the Config, the staged configuration, or any imported resources.
Sync stops asynchronously. Use gcx alert alertmanager-sync get to check its status.
This command does not support --dry-run.`,
		Annotations: experimentalAnnotations(),
		Args:        cobra.NoArgs,
		Example: `  # Clear the auto-sync setting after confirmation
  gcx alert alertmanager-sync delete

  # Clear the setting without a prompt
  gcx alert alertmanager-sync delete --force

  # Return the result as JSON
  gcx alert alertmanager-sync delete -o json`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(cmd); err != nil {
				return err
			}
			return opts.run(cmd, binding)
		},
	}
	opts.setup(cmd.Flags(), false)
	return cmd
}

type alertmanagerSyncWriteOptions struct {
	IO            cmdio.Options
	DatasourceUID string
	Force, DryRun bool
}

func (o *alertmanagerSyncWriteOptions) setup(flags *pflag.FlagSet, update bool) {
	o.IO.RegisterCustomCodec(cmdio.FormatText, &singleMutationTextCodec{line: alertmanagerSyncMutationLine})
	o.IO.DefaultFormat(cmdio.FormatText)
	o.IO.BindFlags(flags)
	flags.BoolVar(&o.Force, "force", false, "Skip confirmation when changing or clearing an existing source")
	if update {
		flags.StringVar(&o.DatasourceUID, "datasource", "", "UID of the Alertmanager datasource (required)")
		flags.BoolVar(&o.DryRun, "dry-run", false, "Run server validation without saving the setting")
	}
}

func (o *alertmanagerSyncWriteOptions) Validate(cmd *cobra.Command) error {
	if cmd.Flags().Lookup("datasource") != nil {
		if !cmd.Flags().Changed("datasource") {
			return gcxerrors.NewCommandUsageError(cmd, "--datasource UID is required", nil)
		}
		o.DatasourceUID = strings.TrimSpace(o.DatasourceUID)
		if o.DatasourceUID == "" {
			return gcxerrors.NewCommandUsageError(cmd, "--datasource UID must not be empty", nil)
		}
	}
	if err := o.IO.Validate(); err != nil {
		return gcxerrors.NewCommandUsageError(cmd, "invalid output options", err)
	}
	return nil
}

func (o *alertmanagerSyncWriteOptions) run(cmd *cobra.Command, binding native.Binding) error {
	ctx := cmd.Context()
	access, err := loadAlertmanagerSync(ctx, binding)
	if err != nil {
		return err
	}
	obj, err := getAlertmanagerSync(ctx, access)
	if err != nil {
		return err
	}
	original, oldUID, err := alertmanagerSyncSource(obj)
	if err != nil {
		return err
	}
	result := cmdio.NewSingleMutation("updated", cmdio.MutationTarget{Kind: "Config", Name: alertmanagerSyncName, Namespace: obj.GetNamespace()})
	if o.DatasourceUID == "" && oldUID == "" {
		result.Action = "unchanged"
		result.Changed = new(false)
		warnAlertmanagerSyncOperator(cmd, obj)
		return o.IO.Encode(cmd.OutOrStdout(), result)
	}
	if err := checkAlertmanagerSyncResourceVersion(obj); err != nil {
		return err
	}
	if err := o.confirm(cmd, oldUID); err != nil {
		return err
	}
	updated, err := o.update(ctx, access, obj, original)
	if err != nil {
		return err
	}
	if o.DatasourceUID == "" {
		result.Action = "cleared"
		warnAlertmanagerSyncOperator(cmd, updated)
	}
	result.DryRun = o.DryRun
	return o.IO.Encode(cmd.OutOrStdout(), result)
}

func warnAlertmanagerSyncOperator(cmd *cobra.Command, obj *unstructured.Unstructured) {
	origin, _, _ := unstructured.NestedString(obj.Object, "status", alertmanagerSyncField, "origin")
	if origin == "ini" {
		cmdio.Warning(cmd.ErrOrStderr(), "%s", alertmanagerSyncOperator)
	}
}

func (o *alertmanagerSyncWriteOptions) confirm(cmd *cobra.Command, oldUID string) error {
	if o.DryRun || oldUID == "" || oldUID == o.DatasourceUID {
		return nil
	}
	prompt := fmt.Sprintf("Stop auto-sync from %q? The staged configuration stays in Grafana.", oldUID)
	if o.DatasourceUID != "" {
		prompt = fmt.Sprintf("Replace auto-sync source %q with %q? The staged configuration that sync keeps is replaced.", oldUID, o.DatasourceUID)
	}
	proceed, err := providers.ConfirmDestructive(cmd.InOrStdin(), cmd.ErrOrStderr(), o.Force, prompt)
	if err != nil {
		return err
	}
	if !proceed {
		return &gcxerrors.DetailedError{Summary: gcxerrors.SummaryOperationCancelled, ExitCode: new(gcxerrors.ExitCancelled)}
	}
	return nil
}

func (o *alertmanagerSyncWriteOptions) update(ctx context.Context, access native.Access, obj *unstructured.Unstructured, original map[string]any) (*unstructured.Unstructured, error) {
	source := map[string]any{}
	if o.DatasourceUID != "" {
		source["datasourceUid"] = o.DatasourceUID
	}
	var updateOpts metav1.UpdateOptions
	if o.DryRun {
		updateOpts.DryRun = []string{metav1.DryRunAll}
	}
	const attempts = 3
	for attempt := 1; ; attempt++ {
		proposed := obj.DeepCopy()
		unstructured.RemoveNestedField(proposed.Object, "status")
		if err := unstructured.SetNestedMap(proposed.Object, source, "spec", alertmanagerSyncField); err != nil {
			return nil, fmt.Errorf("set auto-sync source: %w", err)
		}
		updated, err := access.Client.Update(ctx, access.Descriptor, proposed, updateOpts)
		if !apierrors.IsConflict(err) {
			return updated, alertmanagerSyncAPIError(err)
		}
		conflict := err
		obj, err = getAlertmanagerSync(ctx, access)
		if err != nil {
			return nil, errors.Join(err, conflict)
		}
		current, _, err := alertmanagerSyncSource(obj)
		if err != nil {
			return nil, err
		}
		if !reflect.DeepEqual(current, original) {
			return nil, fmt.Errorf("%w; auto-sync configuration changed concurrently; run '%s' and try again", conflict, alertmanagerSyncGet)
		}
		if attempt == attempts {
			return nil, fmt.Errorf("%w; auto-sync configuration update still conflicts after %d attempts; run '%s' and try again", conflict, attempts, alertmanagerSyncGet)
		}
		if err := checkAlertmanagerSyncResourceVersion(obj); err != nil {
			return nil, err
		}
	}
}

func checkAlertmanagerSyncResourceVersion(obj *unstructured.Unstructured) error {
	if obj.GetResourceVersion() == "" {
		return errors.New("auto-sync configuration has no resource version; the update is unsafe")
	}
	return nil
}

func alertmanagerSyncSource(obj *unstructured.Unstructured) (map[string]any, string, error) {
	source, _, err := unstructured.NestedMap(obj.Object, "spec", alertmanagerSyncField)
	if err != nil {
		return nil, "", errors.New("invalid auto-sync configuration: expected spec.externalAlertmanagerSync to be an object")
	}
	uid, _, err := unstructured.NestedString(source, "datasourceUid")
	if err != nil {
		return nil, "", errors.New("invalid auto-sync configuration: expected datasourceUid to be a string")
	}
	return source, uid, nil
}

func loadAlertmanagerSync(ctx context.Context, binding native.Binding) (native.Access, error) {
	access, err := binding.Load(ctx, native.LoadOptions{})
	return access, alertmanagerSyncAPIError(err)
}

func getAlertmanagerSync(ctx context.Context, access native.Access) (*unstructured.Unstructured, error) {
	obj, err := access.Client.Get(ctx, access.Descriptor, alertmanagerSyncName, metav1.GetOptions{})
	return obj, alertmanagerSyncAPIError(err)
}

func alertmanagerSyncAPIError(err error) error {
	if _, unsupported := errors.AsType[*resources.UnsupportedResourceError](err); unsupported || apierrors.IsNotFound(err) {
		return &gcxerrors.DetailedError{
			Summary: "auto-sync configuration not found: the instance may have alerting.syncExternalAlertmanager disabled, or Grafana has not created it yet",
			Parent:  err,
		}
	}
	return err
}

func alertmanagerSyncTable() cmdio.TableAdapter[*unstructured.Unstructured, alertmanagerSyncStatus] {
	return cmdio.TableAdapter[*unstructured.Unstructured, alertmanagerSyncStatus]{
		Table: cmdio.Table[alertmanagerSyncStatus]{Columns: []cmdio.Column[alertmanagerSyncStatus]{
			{Header: "DATASOURCE", Content: func(s alertmanagerSyncStatus) string { return s.SpecUID }},
			{Header: "SYNCED DATASOURCE", Content: func(s alertmanagerSyncStatus) string { return s.UID }},
			{Header: "ORIGIN", Content: func(s alertmanagerSyncStatus) string { return s.Origin }},
			{Header: "IDENTIFIER", Content: func(s alertmanagerSyncStatus) string { return s.Identifier }},
			{Header: "STATUS", Content: func(s alertmanagerSyncStatus) string { return s.Status }},
			{Header: "REASON", Content: func(s alertmanagerSyncStatus) string { return s.Reason }},
			{Header: "LAST TRANSITION", Content: func(s alertmanagerSyncStatus) string { return s.LastTransition }},
			{Header: "MESSAGE", Content: func(s alertmanagerSyncStatus) string { return s.Message }},
		}},
		Rows: func(obj *unstructured.Unstructured) ([]alertmanagerSyncStatus, error) {
			return []alertmanagerSyncStatus{syncStatusFrom(obj)}, nil
		},
	}
}

type alertmanagerSyncStatus struct {
	SpecUID, UID, Origin, Identifier        string
	Status, Reason, LastTransition, Message string
}

func syncStatusFrom(obj *unstructured.Unstructured) alertmanagerSyncStatus {
	field := func(m map[string]any, path ...string) string {
		value, _, _ := unstructured.NestedString(m, path...)
		return value
	}
	view := alertmanagerSyncStatus{
		SpecUID:    field(obj.Object, "spec", alertmanagerSyncField, "datasourceUid"),
		UID:        field(obj.Object, "status", alertmanagerSyncField, "datasourceUid"),
		Origin:     field(obj.Object, "status", alertmanagerSyncField, "origin"),
		Identifier: field(obj.Object, "status", alertmanagerSyncField, "identifier"),
	}
	conditions, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, entry := range conditions {
		condition, ok := entry.(map[string]any)
		if !ok || field(condition, "type") != alertmanagerSyncCondition {
			continue
		}
		view.Status = field(condition, "status")
		view.Reason = field(condition, "reason")
		view.LastTransition = field(condition, "lastTransitionTime")
		view.Message = field(condition, "message")
		break
	}
	return view
}

func alertmanagerSyncMutationLine(result cmdio.SingleMutation) string {
	switch {
	case result.DryRun:
		return "Grafana validated the auto-sync setting without saving it."
	case result.Action == "unchanged":
		return "auto-sync is not configured"
	case result.Action == "cleared":
		return "Cleared the auto-sync setting. The staged configuration stays in Grafana."
	default:
		return "Updated the auto-sync setting."
	}
}
