package alert

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/grafana/gcx/internal/datasources/query"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/prometheus/common/model"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/net/http/httpguts"
)

const ruleImportKind = "rule-import-namespace"

// ruleImportsCommands returns the rule-imports command group.
func ruleImportsCommands(loader GrafanaConfigLoader) *cobra.Command {
	return ruleImportsCommandsWithFileLimit(loader, ruleImportFileLimit)
}

func ruleImportsCommandsWithFileLimit(loader GrafanaConfigLoader, fileLimit int64) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "rule-imports",
		Short: "[experimental] Convert Prometheus-compatible rules into Grafana-managed alert rules.",
		Long: experimentalPreamble + `

Import Prometheus, Mimir or Loki alerting and recording rules and convert them
into Grafana-managed alert rules.

Use "gcx alert ruler" instead for rules that remain stored and managed in the
datasource ruler.`,
		Annotations: experimentalAnnotations(),
	}
	cmd.AddCommand(
		newRuleImportsUpsertCommand(loader, fileLimit),
		newRuleImportsGetCommand(loader),
		newRuleImportsDeleteCommand(loader),
	)
	return cmd
}

type ruleImportsUpsertOpts struct {
	IO                   cmdio.Options
	File                 string
	FromDatasource       string
	Group                string
	Datasource           string
	TargetDatasource     string
	FolderUID            string
	PauseAlertRules      bool
	PauseRecordingRules  bool
	ExtraLabels          []string
	Notifications        ruleImportNotifications
	NotificationSettings string
	ExecErrState         string
	VersionMessage       string
	DryRun               bool
}

func (o *ruleImportsUpsertOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("text", silentTextCodec{})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
	flags.StringVarP(&o.File, "filename", "f", "", "File containing rule groups (YAML/JSON, use - for stdin)")
	flags.StringVar(&o.FromDatasource, "from-datasource", "", "Import rules from the ruler of this datasource UID")
	flags.StringVar(&o.Group, "group", "", "Import only this group (requires NAMESPACE and --from-datasource)")
	flags.StringVar(&o.Datasource, "datasource", "", "Query datasource UID for the converted rules")
	flags.StringVar(&o.TargetDatasource, "target-datasource", "", "Datasource UID where recording rules write")
	flags.StringVar(&o.FolderUID, "folder-uid", "", "Parent folder UID for imported namespaces")
	flags.BoolVar(&o.PauseAlertRules, "pause-alert-rules", false, "Create imported alert rules paused")
	flags.BoolVar(&o.PauseRecordingRules, "pause-recording-rules", false, "Create imported recording rules paused")
	flags.StringArrayVar(&o.ExtraLabels, "extra-label", nil, "Extra label in k=v form (repeatable)")
	o.Notifications.setup(flags)
	flags.StringVar(&o.ExecErrState, "exec-err-state", "", "Execution error state: OK, Alerting, Error, or KeepLast")
	flags.StringVar(&o.VersionMessage, "version-message", "", "Rule version message (at most 500 bytes after trimming)")
	flags.BoolVar(&o.DryRun, "dry-run", false, "Parse and validate on the client without sending rules to Grafana")
}

func (o *ruleImportsUpsertOpts) Validate(cmd *cobra.Command, args []string) error {
	if err := validateRuleImportSelectors(cmd, args, o.FolderUID); err != nil {
		return err
	}
	for _, flag := range []struct{ name, value string }{
		{"from-datasource", o.FromDatasource}, {"datasource", o.Datasource},
		{"target-datasource", o.TargetDatasource}, {"group", o.Group},
	} {
		if cmd.Flags().Changed(flag.name) {
			if err := validateRuleImportName("--"+flag.name, flag.value); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, err.Error(), nil)
			}
			if flag.name != "group" && !httpguts.ValidHeaderFieldValue(flag.value) {
				return gcxerrors.NewCommandUsageError(cmd, "--"+flag.name+" contains an invalid header character", nil)
			}
		}
	}
	fileSet := cmd.Flags().Changed("filename")
	fromDatasourceSet := cmd.Flags().Changed("from-datasource")
	switch {
	case fileSet && fromDatasourceSet:
		return gcxerrors.NewCommandUsageError(cmd, "--from-datasource and --filename / -f are mutually exclusive", nil)
	case !fileSet && !fromDatasourceSet:
		return gcxerrors.NewCommandUsageError(cmd, "--filename / -f or --from-datasource is required", nil)
	case fileSet && o.File == "":
		return gcxerrors.NewCommandUsageError(cmd, "--filename / -f must not be empty", nil)
	case o.Group != "" && !fromDatasourceSet:
		return gcxerrors.NewCommandUsageError(cmd, "--group requires --from-datasource", nil)
	case o.Group != "" && len(args) == 0:
		return gcxerrors.NewCommandUsageError(cmd, "--group requires NAMESPACE", nil)
	}
	if err := validateExtraLabels(o.ExtraLabels); err != nil {
		return gcxerrors.NewCommandUsageError(cmd, err.Error(), err)
	}
	o.ExecErrState = strings.TrimSpace(o.ExecErrState)
	o.VersionMessage = strings.TrimSpace(o.VersionMessage)
	if o.ExecErrState != "" {
		valid := map[string]bool{"OK": true, "Alerting": true, "Error": true, "KeepLast": true}
		if !valid[o.ExecErrState] {
			return gcxerrors.NewCommandUsageError(cmd, "--exec-err-state must be one of: OK, Alerting, Error, KeepLast", nil)
		}
	}
	if len(o.VersionMessage) > 500 {
		return gcxerrors.NewCommandUsageError(cmd, "--version-message must be at most 500 bytes after trimming", nil)
	}
	if !httpguts.ValidHeaderFieldValue(o.VersionMessage) {
		return gcxerrors.NewCommandUsageError(cmd, "--version-message contains an invalid header character", nil)
	}
	if err := o.Notifications.validate(cmd.Flags()); err != nil {
		return gcxerrors.NewCommandUsageError(cmd, err.Error(), nil)
	}
	if o.Notifications.configured() {
		data, err := json.Marshal(o.Notifications.settings)
		if err != nil {
			return err
		}
		o.NotificationSettings = string(data)
	}
	return o.IO.Validate()
}

func validateRuleImportSelectors(cmd *cobra.Command, args []string, folderUID string) error {
	for i, arg := range args {
		if err := validateRuleImportName([2]string{"NAMESPACE", "GROUP"}[i], arg); err != nil {
			return gcxerrors.NewCommandUsageError(cmd, err.Error(), nil)
		}
	}
	if cmd.Flags().Changed("folder-uid") {
		if err := validateRuleImportName("--folder-uid", folderUID); err != nil {
			return gcxerrors.NewCommandUsageError(cmd, err.Error(), nil)
		}
		if !httpguts.ValidHeaderFieldValue(folderUID) {
			return gcxerrors.NewCommandUsageError(cmd, "--folder-uid contains an invalid header character", nil)
		}
	}
	return nil
}

func validateRuleImportName(field, value string) error {
	switch {
	case value == "":
		return fmt.Errorf("%s must not be empty", field)
	case strings.TrimSpace(value) != value:
		return fmt.Errorf("%s must not have leading or trailing whitespace", field)
	}
	return nil
}

func validateExtraLabels(labels []string) error {
	// Match Grafana's parseKeyValuePairs, except each flag carries one pair.
	seen := make(map[string]bool, len(labels))
	for i, label := range labels {
		if strings.Contains(label, ",") {
			return errors.New("--extra-label cannot contain ','")
		}
		key, value, ok := strings.Cut(strings.TrimSpace(label), "=")
		if !ok {
			return errors.New("--extra-label must have the form k=v")
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if key == "" || value == "" {
			return errors.New("--extra-label must not have an empty key or value")
		}
		if seen[key] {
			return fmt.Errorf("duplicate --extra-label key %q", key)
		}
		seen[key] = true
		labels[i] = key + "=" + value
		if !httpguts.ValidHeaderFieldValue(labels[i]) {
			return errors.New("--extra-label contains an invalid header character")
		}
	}
	return nil
}

func (o *ruleImportsUpsertOpts) requestOptions() RuleImportOptions {
	return RuleImportOptions{
		Datasource:           o.Datasource,
		TargetDatasource:     o.TargetDatasource,
		FolderUID:            o.FolderUID,
		PauseAlertRules:      o.PauseAlertRules,
		PauseRecordingRules:  o.PauseRecordingRules,
		ExtraLabels:          strings.Join(o.ExtraLabels, ","),
		NotificationSettings: o.NotificationSettings,
		ExecErrState:         o.ExecErrState,
		VersionMessage:       o.VersionMessage,
	}
}

func (o *ruleImportsUpsertOpts) fileNamespaces(cmd *cobra.Command, namespace string, fileLimit int64) (ruleImportSelection, error) {
	data, err := providers.ReadFileOrStdinBytesLimit(o.File, cmd.InOrStdin(), fileLimit)
	if err != nil {
		return ruleImportSelection{}, err
	}
	documents, err := decodeRuleImportDocuments(data, fileLimit)
	if err != nil {
		return ruleImportSelection{}, err
	}
	selection, err := mergeRuleImportDocuments(documents, namespace)
	if err != nil {
		return ruleImportSelection{}, err
	}
	if documents[0].Namespaces == nil && namespace == "" {
		return ruleImportSelection{}, gcxerrors.NewCommandUsageError(cmd,
			"NAMESPACE is required for a groups file or bare rule group", nil)
	}
	if namespace != "" && len(selection.namespaces) == 0 {
		return ruleImportSelection{}, fmt.Errorf("namespace %q is not present in the input", namespace)
	}
	return selection, nil
}

func (o *ruleImportsUpsertOpts) datasourceNamespaces(
	ctx *cobra.Command,
	loader GrafanaConfigLoader,
	namespace string,
) (map[string][]RulerRuleGroup, string, error) {
	ruler := rulerOpts{Datasource: o.FromDatasource}
	client, dsType, err := ruler.newRulerClient(ctx.Context(), loader)
	if err != nil {
		return nil, "", err
	}
	if o.Group != "" {
		group, err := client.GetGroup(ctx.Context(), namespace, o.Group)
		if err != nil {
			return nil, "", err
		}
		return map[string][]RulerRuleGroup{namespace: {*group}}, dsType, nil
	}
	if namespace != "" {
		namespaces, err := client.ListGroups(ctx.Context(), namespace)
		return namespaces, dsType, err
	}
	namespaces, err := client.ListNamespaces(ctx.Context())
	return namespaces, dsType, err
}

func (s ruleImportSelection) validate(promQL bool) error {
	if len(s.namespaces) == 0 {
		return errors.New("rule import selection is empty")
	}
	for _, namespace := range slices.Sorted(maps.Keys(s.namespaces)) {
		groups := s.namespaces[namespace]
		if namespace == "" {
			return errors.New("rule import namespace must not be empty")
		}
		if len(groups) == 0 {
			return fmt.Errorf("namespace %q has no rule groups", namespace)
		}
		for i, group := range groups {
			if err := validateRuleImportGroup(group, promQL); err != nil {
				if origins := s.origins[namespace]; len(origins) > 0 {
					return fmt.Errorf("document %d: namespace %q: %w", origins[i], namespace, err)
				}
				return fmt.Errorf("namespace %q: %w", namespace, err)
			}
		}
	}
	return nil
}

func validateRuleImportGroup(group RulerRuleGroup, promQL bool) error {
	if group.QueryOffset != "" {
		if _, err := model.ParseDuration(group.QueryOffset); err != nil {
			return fmt.Errorf("rule group %q: invalid query_offset %q: %w", group.Name, group.QueryOffset, err)
		}
	}
	return group.Validate(promQL)
}

func newRuleImportsUpsertCommand(loader GrafanaConfigLoader, fileLimit int64) *cobra.Command {
	opts := &ruleImportsUpsertOpts{}
	cmd := &cobra.Command{
		Use:   "upsert [NAMESPACE] (-f FILE | --from-datasource UID [--group GROUP])",
		Short: "[experimental] Convert and upsert Prometheus-compatible rule groups.",
		Long: experimentalPreamble + `

Convert Prometheus, Mimir or Loki rule groups into Grafana-managed alert rules.

File input can be a Prometheus rules file with a top-level groups list, one
bare group, or a namespace map. A groups file or bare group requires
NAMESPACE. A namespace map can import all namespaces or only NAMESPACE.
YAML files can contain multiple documents. Use namespace maps throughout or
use only groups lists and bare groups. gcx merges groups in document order.

--from-datasource reads datasource-managed rules through "gcx alert ruler".
NAMESPACE limits the selection, and --group selects one group in that
namespace. By default, --datasource uses the --from-datasource UID.
gcx forwards query_offset, limit and group labels when present.

Use --contact-point to send notifications directly to a contact point, or
--routing-tree to select a named routing tree. Grouping and time overrides
require --contact-point. gcx checks these references even during a dry run.
A staged import identifier counts as a routing tree only if Grafana exposes it
through its native API with the alertingImportAlertmanagerAPI feature toggle.

Each namespace is one atomic server request. Different namespaces are
attempted independently. --dry-run is client-side only and sends no import
request.`,
		Example: `  # Import a Prometheus rules file into one namespace
  gcx alert rule-imports upsert production -f rules.yaml

  # Import every namespace from a namespace map
  gcx alert rule-imports upsert -f namespaces.yaml

  # Import one datasource-managed group
  gcx alert rule-imports upsert production --from-datasource mimir --group api-alerts

  # Import below a parent folder and pause new rules
  gcx alert rule-imports upsert production -f rules.yaml --folder-uid imports --pause-alert-rules --pause-recording-rules

  # Send notifications to a contact point with an override
  gcx alert rule-imports upsert production -f rules.yaml --contact-point 'On call' --group-wait 30s

  # Send notifications through a named routing tree
  gcx alert rule-imports upsert production -f rules.yaml --routing-tree platform

  # Validate locally without conversion or writes
  gcx alert rule-imports upsert production -f rules.yaml --datasource prometheus --dry-run`,
		Args:        cobra.MaximumNArgs(1),
		Annotations: experimentalAnnotations(),
		RunE: func(cmd *cobra.Command, args []string) error {
			namespace := ""
			if len(args) == 1 {
				namespace = args[0]
			}
			if err := opts.Validate(cmd, args); err != nil {
				return err
			}

			var selection ruleImportSelection
			var dsType string
			var err error
			if opts.FromDatasource != "" {
				selection.namespaces, dsType, err = opts.datasourceNamespaces(cmd, loader, namespace)
				if opts.Datasource == "" {
					opts.Datasource = opts.FromDatasource
				}
			} else {
				selection, err = opts.fileNamespaces(cmd, namespace, fileLimit)
			}
			if err != nil {
				return err
			}

			if err := selection.validate(false); err != nil {
				return err
			}
			if opts.Datasource != "" && opts.Datasource != opts.FromDatasource {
				cfg, err := loader.LoadGrafanaConfig(cmd.Context())
				if err != nil {
					return err
				}
				dsType, err = query.GetDatasourceType(cmd.Context(), cfg, opts.Datasource)
				if err != nil {
					return err
				}
			}
			if query.NormalizeKind(dsType) == "prometheus" {
				if err := selection.validate(true); err != nil {
					return err
				}
			}
			if err := opts.Notifications.checkReferences(cmd.Context(), loader); err != nil {
				return err
			}

			namespaces := selection.namespaces
			names := slices.Sorted(maps.Keys(namespaces))
			result := cmdio.NewBatchMutation("upserted")
			stderr := cmd.ErrOrStderr()
			if opts.DryRun {
				cmdio.Info(stderr, "dry run is client-side: the server does not validate or convert the rules")
				for _, name := range names {
					groups := namespaces[name]
					cmdio.Info(stderr, "Would import %d group(s) (%d rule(s)) into namespace %q", len(groups), countRulerRules(groups), name)
				}
				result.DryRun = true
				result.Summary.Succeeded = len(names)
				return opts.IO.Encode(cmd.OutOrStdout(), result)
			}

			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			var failures []error
			requestOpts := opts.requestOptions()
			for _, name := range names {
				groups := namespaces[name]
				if err := client.ImportRuleNamespace(cmd.Context(), name, groups, requestOpts); err != nil {
					failures = append(failures, err)
					result.Summary.Failed++
					result.Failures = append(result.Failures, cmdio.MutationFailure{
						Target: cmdio.MutationTarget{Kind: ruleImportKind, Name: name},
						Error:  err.Error(),
					})
					cmdio.Warning(stderr, "failed to import namespace %q: %v", name, err)
					continue
				}
				result.Summary.Succeeded++
				cmdio.Success(stderr, "Imported %d group(s) (%d rule(s)) into namespace %q", len(groups), countRulerRules(groups), name)
			}
			if result.Summary.Failed > 0 {
				failErr := fmt.Errorf("%d of %d namespace(s) failed to import", result.Summary.Failed, len(names))
				if result.Summary.Succeeded == 0 {
					if len(failures) == 1 {
						return failures[0]
					}
					return errors.Join(failures...)
				}
				if err := opts.IO.Encode(cmd.OutOrStdout(), result); err != nil {
					return err
				}
				cmdio.EmitWarn(stderr, failErr.Error())
				return gcxerrors.NewEmittedError(gcxerrors.ExitPartialFailure, failErr)
			}
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

func countRulerRules(groups []RulerRuleGroup) int {
	count := 0
	for _, group := range groups {
		count += len(group.Rules)
	}
	return count
}

// RuleImportGroupView is one row in rule-imports get table output.
type RuleImportGroupView struct {
	Namespace string `json:"namespace"`
	Group     string `json:"group"`
	Interval  string `json:"interval,omitempty"`
	Alerts    int    `json:"alerts"`
	Records   int    `json:"records"`
}

func ruleImportGroupsTable() cmdio.Table[RuleImportGroupView] {
	return cmdio.Table[RuleImportGroupView]{Columns: []cmdio.Column[RuleImportGroupView]{
		{Header: "NAMESPACE", Content: func(row RuleImportGroupView) string { return row.Namespace }},
		{Header: "GROUP", Content: func(row RuleImportGroupView) string { return row.Group }},
		{Header: "INTERVAL", Content: func(row RuleImportGroupView) string { return cmdio.OrDash(row.Interval) }},
		{Header: "ALERTS", Content: func(row RuleImportGroupView) string { return strconv.Itoa(row.Alerts) }},
		{Header: "RECORDS", Content: func(row RuleImportGroupView) string { return strconv.Itoa(row.Records) }},
	}}
}

type ruleImportsGetOpts struct {
	IO        cmdio.Options
	FolderUID string
}

func (o *ruleImportsGetOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterTable(&o.IO, ruleImportGroupsTable())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
	flags.StringVar(&o.FolderUID, "folder-uid", "", "Parent folder UID for imported namespaces")
}

func newRuleImportsGetCommand(loader GrafanaConfigLoader) *cobra.Command {
	opts := &ruleImportsGetOpts{}
	cmd := &cobra.Command{
		Use:   "get [NAMESPACE [GROUP]]",
		Short: "[experimental] Get converted Prometheus-compatible rule groups.",
		Long: experimentalPreamble + `

Get rule groups that the conversion API imported into Grafana-managed
alerting. The default table shows namespace, group, interval, alert count and
recording-rule count. YAML and JSON output use the namespace-map shape that
upsert accepts. A request for one group outputs that group directly.`,
		Example: `  gcx alert rule-imports get
  gcx alert rule-imports get production
  gcx alert rule-imports get production api-alerts
  gcx alert rule-imports get --folder-uid imports -o yaml`,
		Args:        cobra.MaximumNArgs(2),
		Annotations: experimentalAnnotations(),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validateRuleImportSelectors(cmd, args, opts.FolderUID); err != nil {
				return err
			}
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			namespace, group := "", ""
			if len(args) > 0 {
				namespace = args[0]
			}
			if len(args) > 1 {
				group = args[1]
			}
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			value, err := client.GetImportedRules(cmd.Context(), namespace, group, opts.FolderUID)
			if err != nil {
				return err
			}
			if opts.IO.OutputFormat != "table" {
				return opts.IO.Encode(cmd.OutOrStdout(), value)
			}
			views := ruleImportViews(namespace, value)
			return opts.IO.Encode(cmd.OutOrStdout(), views)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

func ruleImportViews(namespace string, value any) []RuleImportGroupView {
	var namespaces map[string][]RulerRuleGroup
	switch typed := value.(type) {
	case *RulerRuleGroup:
		namespaces = map[string][]RulerRuleGroup{namespace: {*typed}}
	case map[string][]RulerRuleGroup:
		namespaces = typed
	default:
		return nil
	}
	var views []RuleImportGroupView
	for ns, groups := range namespaces {
		for _, group := range groups {
			view := RuleImportGroupView{Namespace: ns, Group: group.Name, Interval: group.Interval}
			for _, rule := range group.Rules {
				if rule.Alert != "" {
					view.Alerts++
				}
				if rule.Record != "" {
					view.Records++
				}
			}
			views = append(views, view)
		}
	}
	sort.Slice(views, func(i, j int) bool {
		if views[i].Namespace != views[j].Namespace {
			return views[i].Namespace < views[j].Namespace
		}
		return views[i].Group < views[j].Group
	})
	return views
}

type ruleImportsDeleteOpts struct {
	IO        cmdio.Options
	FolderUID string
	Force     bool
}

func (o *ruleImportsDeleteOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("text", &singleMutationTextCodec{line: func(m cmdio.SingleMutation) string {
		if m.Target.Name == "" {
			return fmt.Sprintf("Deleted imported rule namespace %q", m.Target.Namespace)
		}
		return fmt.Sprintf("Deleted imported rule group %q from namespace %q", m.Target.Name, m.Target.Namespace)
	}})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
	flags.StringVar(&o.FolderUID, "folder-uid", "", "Parent folder UID for imported namespaces")
	flags.BoolVar(&o.Force, "force", false, "Skip confirmation prompt")
}

func newRuleImportsDeleteCommand(loader GrafanaConfigLoader) *cobra.Command {
	opts := &ruleImportsDeleteOpts{}
	cmd := &cobra.Command{
		Use:   "delete NAMESPACE [GROUP]",
		Short: "[experimental] Delete converted Prometheus-compatible rule groups.",
		Long: experimentalPreamble + `

Delete one imported rule group, or all imported rule groups in NAMESPACE.
Only rules created by the conversion API are deleted. The command asks for
confirmation. Use --force to skip the prompt; agent mode requires it.`,
		Example: `  gcx alert rule-imports delete production
  gcx alert rule-imports delete production api-alerts
  gcx alert rule-imports delete production --folder-uid imports --force`,
		Args:        cobra.RangeArgs(1, 2),
		Annotations: experimentalAnnotations(),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validateRuleImportSelectors(cmd, args, opts.FolderUID); err != nil {
				return err
			}
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			namespace, group := args[0], ""
			if len(args) == 2 {
				group = args[1]
			}
			prompt := fmt.Sprintf("Delete all imported rule groups in namespace %q?", namespace)
			if group != "" {
				prompt = fmt.Sprintf("Delete imported rule group %q from namespace %q?", group, namespace)
			}
			ok, err := providers.ConfirmDestructive(cmd.InOrStdin(), cmd.ErrOrStderr(), opts.Force, prompt)
			if err != nil {
				return err
			}
			if !ok {
				return &gcxerrors.DetailedError{
					Summary:  "rule import delete cancelled",
					Details:  "Confirmation prompt was declined; imported rules were not changed.",
					ExitCode: new(gcxerrors.ExitCancelled),
				}
			}
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			if err := client.DeleteImportedRules(cmd.Context(), namespace, group, opts.FolderUID); err != nil {
				return err
			}
			result := cmdio.NewSingleMutation("deleted", cmdio.MutationTarget{
				Kind:      ruleImportKind,
				Namespace: namespace,
				Name:      group,
			})
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}
