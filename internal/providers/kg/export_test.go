package kg

import (
	"context"
	"io"

	internalconfig "github.com/grafana/gcx/internal/config"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/query/prometheus"
	"github.com/spf13/cobra"
)

// ScopeFlags is an exported alias for scopeFlags, used only in tests.
type ScopeFlags = scopeFlags

// NewTestScopeFlags constructs a ScopeFlags for use in tests.
func NewTestScopeFlags(env, site, namespace string) ScopeFlags {
	return ScopeFlags{env: env, site: site, namespace: namespace}
}

// ValidateScopes wraps the unexported validateScopes method for testing.
func (f ScopeFlags) ValidateScopes(ctx context.Context, c *Client) error {
	return f.validateScopes(ctx, c)
}

// InsightMatcher is an exported alias for the unexported insightMatcher type,
// used by tests.
type InsightMatcher = insightMatcher

// ParseInsightFlag wraps the unexported parseInsightFlag for testing.
func ParseInsightFlag(s string) (InsightMatcher, error) {
	return parseInsightFlag(s)
}

// ParsePropertyFlag wraps the unexported parsePropertyFlag for testing.
func ParsePropertyFlag(s string) (PropertyMatcher, error) {
	return parsePropertyFlag(s)
}

// FilterByInsightMatchers wraps the unexported filterByInsightMatchers for testing.
func FilterByInsightMatchers(results []SearchResult, matchers []InsightMatcher) []SearchResult {
	return filterByInsightMatchers(results, matchers)
}

// RunDiagnose wraps the unexported runDiagnose function for testing.
// Pass nil promClient and empty datasourceUID to skip metric checks.
func RunDiagnose(ctx context.Context, client *Client, scope *ScopeFlags, promClient *prometheus.Client, datasourceUID string) DiagnoseResult {
	return runDiagnose(ctx, client, scope, promClient, datasourceUID)
}

// CheckQuality wraps the unexported checkQuality function for testing.
func CheckQuality(ctx context.Context, client *Client, scope *ScopeFlags) (CheckResult, *QualityCheckSummary) {
	return checkQuality(ctx, client, scope)
}

// RunServiceDiagnose wraps the unexported runServiceDiagnose function for testing.
func RunServiceDiagnose(ctx context.Context, client *Client, serviceName string, scope *ScopeFlags, promClient *prometheus.Client, datasourceUID string) ServiceDiagnoseResult {
	return runServiceDiagnose(ctx, client, serviceName, scope, promClient, datasourceUID)
}

// InterpretServiceResults wraps the unexported interpretServiceResults function for testing.
func InterpretServiceResults(r *ServiceDiagnoseResult) ([]string, []string) {
	return interpretServiceResults(r)
}

// ComputeServiceSummary wraps ServiceDiagnoseResult.computeSummary for testing.
func ComputeServiceSummary(r *ServiceDiagnoseResult) {
	r.computeSummary()
}

// RunLabelsDiagnose wraps the unexported runLabelsDiagnose function for testing.
func RunLabelsDiagnose(ctx context.Context, client *Client, promClient *prometheus.Client, datasourceUID string) LabelsDiagnoseResult {
	return runLabelsDiagnose(ctx, client, promClient, datasourceUID)
}

// --- Orientation test entry points ---

// ComputeOrientation wraps the unexported computeOrientation function for testing.
func ComputeOrientation(in OrientationInput, scope *ScopeFlags) Orientation {
	return computeOrientation(in, scope)
}

// EntitiesSummary is an exported alias for the `kg stats` entities block.
type EntitiesSummary = entitiesSummary

// EntityCount is an exported alias for entityCount.
type EntityCount = entityCount

// SummarizeEntityCounts wraps the unexported summarizeEntityCounts for testing.
func SummarizeEntityCounts(counts map[string]int64, listed map[string]bool) EntitiesSummary {
	return summarizeEntityCounts(counts, listed)
}

// ListedSchemaTypes wraps the unexported listedSchemaTypes for testing.
func ListedSchemaTypes(resp GraphSchemaResponse) map[string]bool {
	return listedSchemaTypes(resp)
}

// IsCatalogType wraps the unexported isCatalogType for testing.
func IsCatalogType(t string, listed map[string]bool) bool {
	return isCatalogType(t, listed)
}

// BuildEntityOverview wraps the unexported buildEntityOverview function for testing.
func BuildEntityOverview(in OrientationInput) EntityOverview {
	return buildEntityOverview(in)
}

// BuildScopeSummary wraps the unexported buildScopeSummary function for testing.
func BuildScopeSummary(in OrientationInput, scope *ScopeFlags) ScopeSummary {
	return buildScopeSummary(in, scope)
}

// DetectNoEntities wraps the unexported detectNoEntities function for testing.
func DetectNoEntities(in OrientationInput, overview EntityOverview) *MatchedScenario {
	return detectNoEntities(in, overview)
}

// DetectEntitiesNoEdges wraps the unexported detectEntitiesNoEdges function for testing.
func DetectEntitiesNoEdges(in OrientationInput, overview EntityOverview, scope *ScopeFlags) *MatchedScenario {
	return detectEntitiesNoEdges(in, overview, scope)
}

// DetectCantFilter wraps the unexported detectCantFilter function for testing.
func DetectCantFilter(in OrientationInput, scope *ScopeFlags) *MatchedScenario {
	return detectCantFilter(in, scope)
}

// DetectMissingEntities wraps the unexported detectMissingEntities function for testing.
func DetectMissingEntities(in OrientationInput, scope *ScopeFlags) *MatchedScenario {
	return detectMissingEntities(in, scope)
}

// BuildStartingPoints wraps the unexported buildStartingPoints function for testing.
func BuildStartingPoints(scope ScopeSummary) []StartingPoint {
	return buildStartingPoints(scope)
}

// PipelineHealthFromSummary wraps the unexported pipelineHealthFromSummary
// function for testing.
func PipelineHealthFromSummary(s DiagnoseSummary) PipelineHealth {
	return pipelineHealthFromSummary(s)
}

// PipelineHealthFromChecks wraps the unexported pipelineHealthFromChecks
// function for testing.
func PipelineHealthFromChecks(checks []CheckResult) PipelineHealth {
	return pipelineHealthFromChecks(checks)
}

// --- KG write-flag helper test entry points ---

func ParseEntityRefToken(token string) (EntityRef, error) { return parseEntityRefToken(token) }
func ParseTTL(s string) (int64, error)                    { return parseTTL(s) }
func ValidateWritableDomain(d string) error               { return validateWritableDomain(d) }
func ValidateDomain(d string) error                       { return validateDomain(d) }
func ValidateIdentifier(s, field string) error            { return validateIdentifier(s, field) }

// FakeWriteLoader is a RESTConfigLoader test double for write-command tests.
type FakeWriteLoader struct {
	Cfg    internalconfig.NamespacedRESTConfig
	CfgErr error
	// SavedDatasources records kind=uid pairs that datasource resolution saved.
	SavedDatasources []string
}

func (f *FakeWriteLoader) LoadGrafanaConfig(_ context.Context) (internalconfig.NamespacedRESTConfig, error) {
	return f.Cfg, f.CfgErr
}

// --- KG write-command test entry points ---

func NewEntitiesCreateCommand(loader RESTConfigLoader) *cobra.Command {
	return newEntitiesCreateCommand(loader)
}

func NewEntitiesDeleteCommand(loader RESTConfigLoader) *cobra.Command {
	return newEntitiesDeleteCommand(loader)
}

func BuildEntityWriteRequest(domain, entityType, name string, scope, property map[string]string, ttl string) (EntityWriteRequest, error) {
	return buildEntityWriteRequest(domain, entityType, name, scope, property, ttl)
}

func NewRelationshipsCreateCommand(loader RESTConfigLoader) *cobra.Command {
	return newRelationshipsCreateCommand(loader)
}

// NewSuppressionsCommand exposes the suppressions command group for tests.
func NewSuppressionsCommand(loader RESTConfigLoader) *cobra.Command {
	return newSuppressionsCommand(loader)
}

// NewCorrelateCommand exposes the entities correlate command for tests.
func NewCorrelateCommand(loader RESTConfigLoader) *cobra.Command {
	return newCorrelateCommand(loader)
}

// ParseAlertLabelSet wraps the unexported parseAlertLabelSet for testing.
func ParseAlertLabelSet(raw string) (map[string]string, error) {
	return parseAlertLabelSet(raw)
}

// ParseAlertmanagerLabels wraps the unexported parseAlertmanagerLabels for testing.
func ParseAlertmanagerLabels(data []byte) ([]map[string]string, error) {
	return parseAlertmanagerLabels(data)
}

// NewModelRulesCommand exposes the model-rules command group for tests.
func NewModelRulesCommand(loader RESTConfigLoader) *cobra.Command {
	return newModelRulesCommand(loader)
}

// NewPromRulesCommand exposes the prom-rules command group for tests.
func NewPromRulesCommand(loader RESTConfigLoader) *cobra.Command {
	return newRulesCommand(loader)
}

// NewNotificationsCommand exposes the notifications command group for tests.
func NewNotificationsCommand(loader RESTConfigLoader) *cobra.Command {
	return newNotificationsCommand(loader)
}

// NewThresholdsCommand exposes the thresholds command group for tests.
func NewThresholdsCommand(loader RESTConfigLoader) *cobra.Command {
	return newThresholdsCommand(loader)
}

func NewRelationshipsDeleteCommand(loader RESTConfigLoader) *cobra.Command {
	return newRelationshipsDeleteCommand(loader)
}

func BuildRelationshipWriteRequest(domain, relType, from string, fromScope map[string]string, to string, toScope, property map[string]string, ttl string) (RelationshipWriteRequest, error) {
	return buildRelationshipWriteRequest(domain, relType, from, fromScope, to, toScope, property, ttl)
}

// DiscoverEntityScope wraps the unexported discoverEntityScope for testing.
// It builds a throwaway cobra command to satisfy the context/stderr deps.
func DiscoverEntityScope(client *Client, entityType, name, domain string, startMs, endMs int64) (map[string]string, error) {
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	return discoverEntityScope(cmd, client, entityType, name, domain, startMs, endMs)
}

// --- Agent output contract test entry points ---

// NewRulesCommand exposes the prom-rules command group for tests.
func NewRulesCommand(loader RESTConfigLoader) *cobra.Command { return newRulesCommand(loader) }

// NewRelabelRulesCommand exposes the relabel-rules command group for tests.
func NewRelabelRulesCommand(loader RESTConfigLoader) *cobra.Command {
	return newRelabelRulesCommand(loader)
}

// NewInsightsCommand exposes the insights command group for tests.
func NewInsightsCommand(loader RESTConfigLoader) *cobra.Command {
	return newAssertionsCommand(loader)
}

// NewDescribeAllCommand exposes `kg meta all` for tests.
func NewDescribeAllCommand(loader RESTConfigLoader) *cobra.Command {
	return newDescribeAllCmd(loader)
}

// NewDescribeLogsCommand exposes `kg meta logs` for tests.
func NewDescribeLogsCommand(loader RESTConfigLoader) *cobra.Command {
	return newDescribeLogsCmd(loader)
}

// NewDescribeTracesCommand exposes `kg meta traces` for tests.
func NewDescribeTracesCommand(loader RESTConfigLoader) *cobra.Command {
	return newDescribeTracesCmd(loader)
}

// NewDescribeProfilesCommand exposes `kg meta profiles` for tests.
func NewDescribeProfilesCommand(loader RESTConfigLoader) *cobra.Command {
	return newDescribeProfilesCmd(loader)
}

// EncodeDiagnoseResult wraps encodeDiagnoseResult for testing.
func EncodeDiagnoseResult(w io.Writer, ioOpts *cmdio.Options, result any, failed, total int) error {
	return encodeDiagnoseResult(w, ioOpts, result, failed, total)
}

// NewKGOpenLinkForTest wraps newKGOpenLink for encoding-level tests (the full
// command is not executed in tests because it would launch a host browser).
func NewKGOpenLinkForTest(url string) any { return newKGOpenLink(url) }

// RcaWorkbenchURLForTest wraps rcaWorkbenchURL for tests.
func RcaWorkbenchURLForTest(host, entityType, name string, scope map[string]string, startMs, endMs int64, since string) string {
	return rcaWorkbenchURL(host, entityType, name, scope, startMs, endMs, since)
}

func NewCypherCommand(loader RESTConfigLoader) *cobra.Command { return newCypherCommand(loader) }

func NewGraphQueryCommand(loader RESTConfigLoader) *cobra.Command {
	return newGraphQueryCommand(loader)
}

// InsightsSummary is an exported alias for the `kg stats` insights block.
type InsightsSummary = insightsSummary

// InsightGroup is an exported alias for insightGroup.
type InsightGroup = insightGroup

// SummarizeInsights wraps the unexported summarizeInsights for testing.
func SummarizeInsights(results []SearchResult) InsightsSummary {
	return summarizeInsights(results)
}

// NewSummaryCommand exposes the `kg stats` command for testing.
func NewSummaryCommand(loader RESTConfigLoader) *cobra.Command {
	return newSummaryCommand(loader)
}

// SetStatsMaxSearchPages lowers the per-type page bound of the `kg stats`
// insight search for a test and returns a function that restores it.
func SetStatsMaxSearchPages(n int) func() {
	old := statsMaxSearchPages
	statsMaxSearchPages = n
	return func() { statsMaxSearchPages = old }
}

// ScopesFromMap exposes scopesFromMap for tests.
func ScopesFromMap(m map[string][]string) []Scope { return scopesFromMap(m) }

// --- KPI command test entry points ---

func (f *FakeWriteLoader) LoadFullConfig(_ context.Context) (*internalconfig.Config, error) {
	return &internalconfig.Config{}, nil
}

func (f *FakeWriteLoader) SaveDatasourceUID(_ context.Context, kind, uid string) error {
	f.SavedDatasources = append(f.SavedDatasources, kind+"="+uid)
	return nil
}

func NewKPICommand(loader KPILoader) *cobra.Command { return newKPICommand(loader) }

// NewDashboardsCommand exposes the dashboards command group for tests.
func NewDashboardsCommand(loader RESTConfigLoader) *cobra.Command {
	return newDashboardsCommand(loader)
}

// NewQualityListCommand exposes the quality list command for tests.
func NewQualityListCommand(loader RESTConfigLoader) *cobra.Command {
	return newQualityListCommand(loader)
}
