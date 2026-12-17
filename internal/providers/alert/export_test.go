package alert

import (
	"io"

	"github.com/grafana/gcx/internal/providers/native"
	"github.com/spf13/cobra"
)

// Exported command constructors for external test packages only. Commands
// bind their output flags (and resolve the agent-mode default format) at
// construction time, so tests must set agent mode BEFORE calling these.

// NewGroupsStatusCommandForTest wraps newGroupsStatusCommand.
func NewGroupsStatusCommandForTest(loader GrafanaConfigLoader) *cobra.Command {
	return newGroupsStatusCommand(loader)
}

// NewInstancesListCommandForTest wraps newInstancesListCommand.
func NewInstancesListCommandForTest(loader GrafanaConfigLoader) *cobra.Command {
	return newInstancesListCommand(loader)
}

// NewStateHistoryListCommandForTest wraps newStateHistoryListCommand.
func NewStateHistoryListCommandForTest(loader GrafanaConfigLoader) *cobra.Command {
	return newStateHistoryListCommand(loader)
}

// NewContactPointsDeleteCommandForTest wraps newContactPointsDeleteCommand.
func NewContactPointsDeleteCommandForTest(loader GrafanaConfigLoader) *cobra.Command {
	return newContactPointsDeleteCommand(loader)
}

func NewContactPointsCreateCommandForTest(loader GrafanaConfigLoader) *cobra.Command {
	return newContactPointsCreateCommand(loader)
}

func NewContactPointsUpdateCommandForTest(loader GrafanaConfigLoader) *cobra.Command {
	return newContactPointsUpdateCommand(loader)
}

// NewMuteTimingsDeleteCommandForTest wraps newMuteTimingsDeleteCommand.
func NewMuteTimingsDeleteCommandForTest(loader GrafanaConfigLoader) *cobra.Command {
	return newMuteTimingsDeleteCommand(loader)
}

func NewMuteTimingsCreateCommandForTest(loader GrafanaConfigLoader) *cobra.Command {
	return newMuteTimingsCreateCommand(loader)
}

func NewMuteTimingsUpdateCommandForTest(loader GrafanaConfigLoader) *cobra.Command {
	return newMuteTimingsUpdateCommand(loader)
}

// NewTemplatesDeleteCommandForTest wraps newTemplatesDeleteCommand.
func NewTemplatesDeleteCommandForTest(loader GrafanaConfigLoader) *cobra.Command {
	return newTemplatesDeleteCommand(loader)
}

func NewTemplatesUpsertCommandForTest(loader GrafanaConfigLoader) *cobra.Command {
	return newTemplatesUpsertCommand(loader)
}

// NewNotificationPoliciesSetCommandForTest wraps newNotificationPoliciesSetCommand.
func NewNotificationPoliciesSetCommandForTest(loader GrafanaConfigLoader) *cobra.Command {
	return newNotificationPoliciesSetCommand(loader)
}

// NewNotificationPoliciesResetCommandForTest wraps newNotificationPoliciesResetCommand.
func NewNotificationPoliciesResetCommandForTest(loader GrafanaConfigLoader) *cobra.Command {
	return newNotificationPoliciesResetCommand(loader)
}

// NewNotificationHistoryListCommandForTest wraps newNotificationHistoryListCommand.
func NewNotificationHistoryListCommandForTest(loader GrafanaConfigLoader) *cobra.Command {
	return newNotificationHistoryListCommand(loader)
}

// NewNotificationHistoryAlertsCommandForTest wraps newNotificationHistoryAlertsCommand.
func NewNotificationHistoryAlertsCommandForTest(loader GrafanaConfigLoader) *cobra.Command {
	return newNotificationHistoryAlertsCommand(loader)
}

// RulerSubtypeForDatasourceType exposes the subtype mapping to tests.
func RulerSubtypeForDatasourceType(dsType string) (string, error) {
	return rulerSubtypeForDatasourceType(dsType)
}

// RulerCommands exposes the ruler command tree to tests.
func RulerCommands(loader GrafanaConfigLoader) *cobra.Command {
	return rulerCommands(loader)
}

// NewAlertmanagerImportsCommandsForTest wraps alertmanagerImportsCommands.
func NewAlertmanagerImportsCommandsForTest(loader GrafanaConfigLoader) *cobra.Command {
	return alertmanagerImportsCommands(loader)
}

// RuleImportInput exposes the import-only decoder to tests.
type RuleImportInput = ruleImportInput

// NewRuleImportsCommandsForTest wraps ruleImportsCommands.
func NewRuleImportsCommandsForTest(loader GrafanaConfigLoader) *cobra.Command {
	return ruleImportsCommands(loader)
}

// NewRuleImportsCommandsWithFileLimitForTest sets the file budget for command tests.
func NewRuleImportsCommandsWithFileLimitForTest(loader GrafanaConfigLoader, limit int64) *cobra.Command {
	return ruleImportsCommandsWithFileLimit(loader, limit)
}

// ReadAlertmanagerUserConfig exposes the import input parser to tests.
func ReadAlertmanagerUserConfig(file string, stdin io.Reader, templatePaths []string) (AlertmanagerUserConfig, error) {
	return readAlertmanagerUserConfig(file, stdin, templatePaths)
}

// AlertmanagerImportIdentifierFromDatasourceName exposes identifier derivation to tests.
func AlertmanagerImportIdentifierFromDatasourceName(name string) string {
	return alertmanagerImportIdentifierFromDatasourceName(name)
}

// NewRoutingTreesCommandForTest wraps newRoutingTreesCommand so tests can
// inject a native binding (native.Fixed / native.Func).
func NewRoutingTreesCommandForTest(binding native.Binding) *cobra.Command {
	return newRoutingTreesCommand(binding)
}

// NewTemplatesListCommandForTest wraps newTemplatesListCommand.
func NewTemplatesListCommandForTest(loader GrafanaConfigLoader) *cobra.Command {
	return newTemplatesListCommand(loader)
}

// NewContactPointsListCommandForTest wraps newContactPointsListCommand.
func NewContactPointsListCommandForTest(loader GrafanaConfigLoader) *cobra.Command {
	return newContactPointsListCommand(loader)
}

// NewMuteTimingsListCommandForTest wraps newMuteTimingsListCommand.
func NewMuteTimingsListCommandForTest(loader GrafanaConfigLoader) *cobra.Command {
	return newMuteTimingsListCommand(loader)
}

// NewGroupsListCommandForTest wraps newGroupsListCommand.
func NewGroupsListCommandForTest(loader GrafanaConfigLoader) *cobra.Command {
	return newGroupsListCommand(loader)
}

// NewRulesListCommandForTest wraps newRulesListCommand.
func NewRulesListCommandForTest(loader GrafanaConfigLoader) *cobra.Command {
	return newRulesListCommand(loader)
}
