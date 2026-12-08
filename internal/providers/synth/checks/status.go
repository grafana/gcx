package checks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/datasources"
	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/graph"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers/synth/probes"
	"github.com/grafana/gcx/internal/providers/synth/smcfg"
	"github.com/grafana/gcx/internal/query/prometheus"
	"github.com/grafana/gcx/internal/query/synth"
	"github.com/grafana/gcx/internal/style"
	"github.com/grafana/grafana-app-sdk/logging"
	"github.com/grafana/promql-builder/go/promql"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/sync/errgroup"
	"k8s.io/client-go/rest"
)

// ---------------------------------------------------------------------------
// Types
// ---------------------------------------------------------------------------

// CheckStatusResult holds merged check + metric data for a single check.
type CheckStatusResult struct {
	ID     int64  `json:"id"`
	Job    string `json:"job"`
	Target string `json:"target"`
	Type   string `json:"type"`
	// Success is reachability (the app's check list card value). The JSON key
	// predates that definition and is kept for compatibility.
	Success     *float64 `json:"success,omitempty"`
	ProbesUp    int      `json:"probesUp"`
	ProbesTotal int      `json:"probesTotal"`
	LatencyMs   *float64 `json:"latencyMs,omitempty"`
	ProbeNames  []string `json:"probeNames,omitempty"`
	Status      string   `json:"status"`
}

// CheckTimelinePayload is passed to timeline codecs for encoding.
type CheckTimelinePayload struct {
	Check  Check
	Series []TimelineSeries
	Start  time.Time
	End    time.Time
}

// TimelineSeries holds time series data for a single probe.
type TimelineSeries struct {
	Probe  string
	Points []TimelinePoint
}

// TimelinePoint represents a single data point in the timeline.
type TimelinePoint struct {
	Time  time.Time
	Value float64
}

// ---------------------------------------------------------------------------
// status command
// ---------------------------------------------------------------------------

type statusOpts struct {
	IO            cmdio.Options
	DatasourceUID string
	Labels        []string
	JobPattern    string
	StatusFilter  string
}

func (o *statusOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterTable(&o.IO, StatusTable())
	o.IO.RegisterCustomCodec("graph", &StatusGraphCodec{})
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)

	flags.StringVar(&o.DatasourceUID, "datasource-uid", "", "Ignored: status is read from the Synthetic Monitoring datasource")
	// Hidden rather than deprecated: pflag prints the deprecation notice on
	// stdout, ahead of the JSON value. RunE warns on stderr instead.
	_ = flags.MarkHidden("datasource-uid")
	flags.StringArrayVar(&o.Labels, "label", nil, "Filter by label key=value (repeatable, e.g. --label env=prod)")
	flags.StringVar(&o.JobPattern, "job", "", "Filter by job name glob pattern (e.g. --job 'shopk8s-*')")
	flags.StringVar(&o.StatusFilter, "status", "", "Filter results by status: OK, FAILING, or NODATA")
}

func newStatusCommand(loader smcfg.StatusLoader) *cobra.Command {
	opts := &statusOpts{}
	cmd := &cobra.Command{
		Use:   "status [ID]",
		Short: "Show pass/fail status of Synthetic Monitoring checks.",
		Long: `Show pass/fail status by combining the SM API with the Synthetic Monitoring app's named queries.

Displays reachability (the value on the app's check list card, over the last
3 hours), average latency, number of probes reporting, and health status for
each check. The values come from the Synthetic Monitoring datasource, so no
Prometheus datasource is needed; the stack must run a Synthetic Monitoring app
version that serves the checks_reachability, checks_probe_count and
checks_latency queries. Unlike 'checks timeline', which still queries a
Prometheus datasource, the values here come only from the app.`,
		Example: `  # Show status of all checks.
  gcx synthetic-monitoring checks status

  # Show status of a specific check by ID.
  gcx synthetic-monitoring checks status 42

  # Filter by job name glob.
  gcx synthetic-monitoring checks status --job 'shopk8s-*'

  # Filter by label and status.
  gcx synthetic-monitoring checks status --label env=prod --status FAILING

  # Output as JSON for scripting.
  gcx synthetic-monitoring checks status -o json`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}

			ctx := cmd.Context()

			if opts.DatasourceUID != "" {
				cmdio.Warning(cmd.ErrOrStderr(), "--datasource-uid is ignored: status is read from the Synthetic Monitoring datasource")
			}

			// Build check filter from flag values.
			labelMap, err := ParseLabelFlags(opts.Labels)
			if err != nil {
				return err
			}
			filter := &CheckFilter{
				Labels:     labelMap,
				JobPattern: opts.JobPattern,
				StatusStr:  opts.StatusFilter,
			}
			if err := filter.Validate(); err != nil {
				return err
			}

			// Load SM proxy config — needed by the check/probe branches below.
			smRestCfg, smDSUID, _, err := loader.LoadSMProxyConfig(ctx)
			if err != nil {
				return err
			}

			smClient, err := NewClient(smRestCfg, smDSUID, loader)
			if err != nil {
				return err
			}
			smProbesClient, err := probes.NewClient(smRestCfg, smDSUID, loader)
			if err != nil {
				return err
			}

			// Parse optional check ID arg before launching goroutines.
			var filterID int64
			if len(args) == 1 {
				filterID, err = strconv.ParseInt(args[0], 10, 64)
				if err != nil {
					return fmt.Errorf("invalid check ID %q: must be a number", args[0])
				}
			}

			// Fan-out: fetch checks and probes in parallel.
			var (
				checkList    []Check
				probeNameMap = map[int64]string{}
			)

			initG, initCtx := errgroup.WithContext(ctx)

			initG.Go(func() error {
				if filterID != 0 {
					c, err := smClient.Get(initCtx, filterID)
					if err != nil {
						return err
					}
					checkList = []Check{*c}
				} else {
					var listErr error
					checkList, listErr = smClient.List(initCtx)
					return listErr
				}
				return nil
			})

			initG.Go(func() error {
				probeList, err := smProbesClient.List(initCtx)
				if err == nil {
					probeNameMap = buildProbeNameMap(probeList)
				}
				return nil // best-effort
			})

			if err := initG.Wait(); err != nil {
				return err
			}

			// Apply the job glob and label filters first, to reduce query scope.
			var filtered []Check
			for _, c := range checkList {
				if filter.MatchCheck(c) {
					filtered = append(filtered, c)
				}
			}

			if len(filtered) == 0 {
				if opts.IO.OutputFormat == "graph" {
					cmdio.Info(cmd.OutOrStdout(), "No checks found.")
					return nil
				}
				return opts.IO.Encode(cmd.OutOrStdout(), []CheckStatusResult{})
			}

			if smDSUID == "" {
				return errNoSMDatasource
			}

			// The SM backend owns the expressions: reachability and probe count are
			// one tenant-wide call each, latency one per distinct check type.
			smQueryClient, err := synth.NewBackendDatasourceClient(smRestCfg)
			if err != nil {
				return err
			}

			metrics := fetchStatusMetrics(ctx, smQueryClient, smDSUID, filtered, time.Now())
			if metrics.reachabilityFailed {
				// Status is computed from reachability alone, so every check would
				// read NODATA: "the check has no data" when the truth is "the
				// backend could not be asked".
				return fmt.Errorf("could not read check status from the Synthetic Monitoring datasource: %w", errors.Join(metrics.distinctFailures()...))
			}
			// Partial failure: the columns that did resolve are still shown, and
			// each warning names the query so an empty column is not read as "no
			// data".
			for _, failure := range metrics.distinctFailures() {
				cmdio.Warning(cmd.ErrOrStderr(), "status column unavailable: %v", failure)
			}

			results := BuildCheckStatusResults(filtered, metrics.success, metrics.probeCount, metrics.latency, probeNameMap)

			// Apply the status filter, which needs the computed status.
			if filter.StatusStr != "" {
				var statusFiltered []CheckStatusResult
				for _, r := range results {
					if filter.MatchResult(r) {
						statusFiltered = append(statusFiltered, r)
					}
				}
				results = statusFiltered
			}

			return opts.IO.Encode(cmd.OutOrStdout(), results)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// ---------------------------------------------------------------------------
// timeline command
// ---------------------------------------------------------------------------

type timelineOpts struct {
	IO            cmdio.Options
	DatasourceUID string
	From          string
	To            string
	Since         string
}

func (o *timelineOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("table", &TimelineTableCodec{})
	o.IO.RegisterCustomCodec("graph", &TimelineGraphCodec{})
	o.IO.DefaultFormat("graph")
	o.IO.BindFlags(flags)

	flags.StringVar(&o.DatasourceUID, "datasource-uid", "", "UID of the Prometheus datasource to query")
	flags.StringVar(&o.From, "from", "", "Start of the time range (e.g. now-6h, now-24h, RFC3339, Unix timestamp)")
	flags.StringVar(&o.To, "to", "", "End of the time range (e.g. now, RFC3339, Unix timestamp)")
	flags.StringVar(&o.Since, "since", "6h", "Duration before now to display (e.g. 1h, 6h, 24h, 7d)")
}

func newTimelineCommand(loader smcfg.StatusLoader) *cobra.Command {
	opts := &timelineOpts{}
	cmd := &cobra.Command{
		Use:   "timeline ID",
		Short: "Render probe_success over time as a terminal line chart.",
		Long: `Render probe_success values over time as a line chart by executing a range
query against the Prometheus datasource.

Each probe reporting for the check is rendered as a separate series.
Requires a Prometheus datasource containing SM metrics.`,
		Example: `  # Render timeline for a check over the past 6 hours (default).
  gcx synthetic-monitoring checks timeline 42

  # Custom duration.
  gcx synthetic-monitoring checks timeline 42 --since 24h

  # Explicit time range.
  gcx synthetic-monitoring checks timeline 42 --from now-24h --to now

  # Output timeline data as a table.
  gcx synthetic-monitoring checks timeline 42 -o table

  # Specify the Prometheus datasource.
  gcx synthetic-monitoring checks timeline 42 --datasource-uid my-prometheus`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}

			// Validate flag combinations.
			sinceSet := cmd.Flags().Changed("since")
			fromToSet := cmd.Flags().Changed("from") || cmd.Flags().Changed("to")
			if sinceSet && fromToSet {
				return errors.New("--since and --from/--to are mutually exclusive")
			}

			ctx := cmd.Context()

			// Parse check ID.
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return fmt.Errorf("invalid check ID %q: must be a number", args[0])
			}

			// Load SM proxy config and get the check.
			smRestCfg, smDSUID, _, err := loader.LoadSMProxyConfig(ctx)
			if err != nil {
				return err
			}

			client, err := NewClient(smRestCfg, smDSUID, loader)
			if err != nil {
				return err
			}

			c, err := client.Get(ctx, id)
			if err != nil {
				return err
			}

			// Compute time range from --from/--to or --since.
			now := time.Now()
			var start, end time.Time

			var clamped bool
			start, end, clamped, err = ParseCheckTimeRange(fromToSet, opts.From, opts.To, opts.Since, now, c.Created)
			if clamped {
				// Progress note, not the result — stderr keeps it out of the
				// stdout document (and the graph/table rendering).
				age := now.Sub(time.Unix(int64(c.Created), 0)).Round(time.Minute)
				cmdio.Info(cmd.ErrOrStderr(), "Check was created %s ago — window adjusted to match", age)
			}
			if err != nil {
				return err
			}
			step := autoStep(start, end)

			// Resolve datasource UID.
			dsUID, err := resolveDataSourceUID(ctx, opts.DatasourceUID, loader)
			if err != nil {
				return err
			}

			// Load REST config and create Prometheus client.
			restCfg, err := loader.LoadGrafanaConfig(ctx)
			if err != nil {
				return err
			}

			promClient, err := prometheus.NewClient(restCfg)
			if err != nil {
				return err
			}

			// Range query for probe_success.
			q, err := BuildTimelineQuery(c.Job, c.Target)
			if err != nil {
				return fmt.Errorf("building timeline query: %w", err)
			}

			resp, err := promClient.Query(ctx, dsUID, prometheus.QueryRequest{
				Query: q,
				Start: start,
				End:   end,
				Step:  step,
			})
			if err != nil {
				return fmt.Errorf("querying timeline metrics: %w", err)
			}

			// Build series from response: one series per probe label value.
			series := buildTimelineSeries(resp)

			if len(series) == 0 {
				// Prose formats keep the historical notice; structured
				// formats (json/yaml/agents) fall through and encode the
				// (empty) payload so stdout still carries one document.
				if opts.IO.OutputFormat == "graph" || opts.IO.OutputFormat == "table" {
					cmdio.Info(cmd.OutOrStdout(), "No time-series data available for check %d.", id)
					return nil
				}
				series = []TimelineSeries{}
			}

			return opts.IO.Encode(cmd.OutOrStdout(), CheckTimelinePayload{
				Check:  *c,
				Series: series,
				Start:  start,
				End:    end,
			})
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// ---------------------------------------------------------------------------
// PromQL query builders
// ---------------------------------------------------------------------------

// BuildTimelineQuery builds a PromQL query for raw probe_success values.
func BuildTimelineQuery(job, instance string) (string, error) {
	expr, err := promql.Vector("probe_success").
		Label("job", job).
		Label("instance", instance).
		Build()
	if err != nil {
		return "", err
	}
	return expr.String(), nil
}

// ---------------------------------------------------------------------------
// Metric fetching helpers
// ---------------------------------------------------------------------------

// buildTimelineSeries converts a Prometheus query response into timeline series,
// one per distinct "probe" label value.
func buildTimelineSeries(resp *prometheus.QueryResponse) []TimelineSeries {
	if resp == nil || resp.Status != "success" {
		return nil
	}

	var result []TimelineSeries
	for _, sample := range resp.Data.Result {
		probeName := sample.Metric["probe"]
		if probeName == "" {
			probeName = "unknown"
		}

		var points []TimelinePoint
		for _, vals := range sample.Values {
			if len(vals) < 2 {
				continue
			}

			ts, ok := vals[0].(float64)
			if !ok {
				continue
			}

			val, err := parseMatrixValue(vals[1])
			if err != nil {
				continue
			}

			points = append(points, TimelinePoint{
				Time:  time.Unix(int64(ts), 0),
				Value: val,
			})
		}

		if len(points) > 0 {
			result = append(result, TimelineSeries{
				Probe:  probeName,
				Points: points,
			})
		}
	}

	return result
}

// parseMatrixValue extracts a float64 value from an any (string or float64).
func parseMatrixValue(raw any) (float64, error) {
	var val float64

	switch v := raw.(type) {
	case string:
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return 0, err
		}
		val = f
	case float64:
		val = v
	default:
		return 0, fmt.Errorf("unexpected value type %T", raw)
	}

	if math.IsNaN(val) || math.IsInf(val, 0) {
		return 0, errors.New("value is NaN or Inf")
	}

	return val, nil
}

// ---------------------------------------------------------------------------
// Result building
// ---------------------------------------------------------------------------

// BuildCheckStatusResults merges check definitions with metric data.
// latencyMap maps "job/instance" to the latency the SM backend reports, in seconds
// (converted to ms).
// probeNames maps probe ID to display name (e.g. "Oregon" or "Paris (offline)").
// Pass nil or an empty map if probe names are unavailable.
func BuildCheckStatusResults(checks []Check, successMap, probeCountMap, latencyMap map[string]float64, probeNames map[int64]string) []CheckStatusResult {
	results := make([]CheckStatusResult, 0, len(checks))

	for _, c := range checks {
		key := checkKey(c.Job, c.Target)

		r := CheckStatusResult{
			ID:          c.ID,
			Job:         c.Job,
			Target:      c.Target,
			Type:        c.Settings.CheckType(),
			ProbesTotal: len(c.Probes),
		}

		if val, ok := successMap[key]; ok {
			s := val
			r.Success = &s
		}

		if cnt, ok := probeCountMap[key]; ok {
			r.ProbesUp = int(cnt)
		}

		if sec, ok := latencyMap[key]; ok {
			ms := sec * 1000
			r.LatencyMs = &ms
		}

		for _, pid := range c.Probes {
			if name, ok := probeNames[pid]; ok {
				r.ProbeNames = append(r.ProbeNames, name)
			}
		}

		r.Status = computeCheckStatus(r.Success, c.AlertSensitivity)
		results = append(results, r)
	}

	return results
}

// buildProbeNameMap builds a probe ID → display name map.
// Offline probes get a "(offline)" suffix.
func buildProbeNameMap(ps []probes.Probe) map[int64]string {
	m := make(map[int64]string, len(ps))
	for _, p := range ps {
		name := p.Name
		if !p.Online {
			name += " (offline)"
		}
		m[p.ID] = name
	}
	return m
}

// computeCheckStatus determines the display status for a check based on the
// reachability and the check's alertSensitivity setting. Thresholds match the
// Grafana Synthetic Monitoring alerting defaults: high=95%, medium=90%, low=75%.
func computeCheckStatus(success *float64, sensitivity string) string {
	if success == nil {
		return "NODATA"
	}
	threshold := 0.90 // default (medium)
	switch sensitivity {
	case "high":
		threshold = 0.95
	case "low":
		threshold = 0.75
	}
	if *success >= threshold {
		return "OK"
	}
	return "FAILING"
}

// ---------------------------------------------------------------------------
// Datasource resolution
// ---------------------------------------------------------------------------

// resolveDataSourceUID resolves the Prometheus datasource UID from:
// 1. Explicit flag value (highest priority).
// 2. Shared config resolver: datasources.prometheus.
// 3. SM provider cache: providers.synth.sm-metrics-datasource-uid.
// 4. Auto-discover via SM plugin settings — result saved to SM cache for next run.
func resolveDataSourceUID(ctx context.Context, flagUID string, loader smcfg.StatusLoader) (string, error) {
	return resolveTieredDatasourceUID(ctx, flagUID, loader, tieredDatasourceConfig{
		Kind:     "prometheus",
		FlagName: "--datasource-uid",
		CacheKey: "sm-metrics-datasource-uid",
		Discover: discoverPrometheusDatasource,
		Save:     loader.SaveMetricsDatasourceUID,
	})
}

// tieredDatasourceConfig parameterizes the four-tier datasource UID
// resolution shared by Prometheus (metrics, resolveDataSourceUID) and Loki
// (logs, resolveLogsDataSourceUID).
type tieredDatasourceConfig struct {
	Kind     string // config.DefaultDatasourceUID kind, e.g. "prometheus" or "loki"
	FlagName string // e.g. "--datasource-uid" or "--logs-datasource-uid", for error text
	CacheKey string // SM provider cache config key, e.g. "sm-metrics-datasource-uid"
	Discover func(ctx context.Context, restCfg config.NamespacedRESTConfig) (string, error)
	Save     func(ctx context.Context, uid string) error
}

// resolveTieredDatasourceUID resolves a datasource UID from:
// 1. Explicit flag value (highest priority).
// 2. Shared config resolver: datasources.<kind>.
// 3. SM provider cache: providers.synth.<cacheKey>.
// 4. Auto-discover via SM plugin settings — result saved to the cache for next run.
func resolveTieredDatasourceUID(ctx context.Context, flagUID string, loader smcfg.StatusLoader, tc tieredDatasourceConfig) (string, error) {
	if flagUID != "" {
		return flagUID, nil
	}

	usageHint := fmt.Sprintf("use %s flag or set contexts.<name>.datasources.%s in config", tc.FlagName, tc.Kind)

	cfg, err := loader.LoadConfig(ctx)
	if err != nil {
		return "", fmt.Errorf("loading config: %w; %s", err, usageHint)
	}

	curCtx := cfg.GetCurrentContext()
	if curCtx == nil {
		return "", fmt.Errorf("datasource UID is required: %s", usageHint)
	}

	// Tier 2: shared config resolver — covers datasources.<kind> (new section)
	// then default-<kind>-datasource (legacy key) in priority order.
	if uid := config.DefaultDatasourceUID(*curCtx, tc.Kind); uid != "" {
		return uid, nil
	}

	// Tier 3: SM provider cache.
	if prov := curCtx.Providers["synth"]; prov != nil {
		if uid := prov[tc.CacheKey]; uid != "" {
			return uid, nil
		}
	}

	// Tier 4: auto-discover via SM plugin settings, then cache for next run.
	restCfg, err := loader.LoadGrafanaConfig(ctx)
	if err != nil {
		return "", fmt.Errorf("loading REST config: %w; %s", err, usageHint)
	}
	uid, err := tc.Discover(ctx, restCfg)
	if err != nil {
		return "", err
	}

	// Best-effort save — don't fail the command if writing config fails.
	if saveErr := tc.Save(ctx, uid); saveErr != nil {
		logging.FromContext(ctx).Warn("could not save discovered datasource UID to config", slog.String("error", saveErr.Error()))
	}

	return uid, nil
}

// discoverPrometheusDatasource queries the Grafana SM plugin settings to find the
// Prometheus datasource configured for Synthetic Monitoring metrics.
func discoverPrometheusDatasource(ctx context.Context, restCfg config.NamespacedRESTConfig) (string, error) {
	// Query SM plugin settings for the metrics datasource name.
	dsName, err := smMetricsDatasourceName(ctx, restCfg)
	if err != nil {
		return "", fmt.Errorf(
			"could not auto-discover SM metrics datasource: %w; use --datasource-uid or set contexts.<name>.datasources.prometheus in config",
			err)
	}

	// Resolve name → UID via the REST-config transport (OAuth proxy-aware).
	dsClient, err := datasources.NewClient(restCfg)
	if err != nil {
		return "", errors.New(
			"datasource UID is required: use --datasource-uid flag or set contexts.<name>.datasources.prometheus in config")
	}
	ds, err := dsClient.GetByName(ctx, dsName)
	if err != nil {
		return "", fmt.Errorf(
			"SM metrics datasource %q not found in Grafana: %w; use --datasource-uid or set contexts.<name>.datasources.prometheus in config",
			dsName, err)
	}

	return ds.UID, nil
}

// smMetricsDatasourceName queries the grafana-synthetic-monitoring-app plugin settings
// and returns the configured metrics datasource name (jsonData.metrics.grafanaName).
func smMetricsDatasourceName(ctx context.Context, restCfg config.NamespacedRESTConfig) (string, error) {
	return smPluginDatasourceName(ctx, restCfg, "metrics")
}

// smPluginDatasourceName queries the grafana-synthetic-monitoring-app plugin
// settings and returns the configured datasource name for the given section
// (jsonData.<section>.grafanaName) — "metrics" or "logs".
func smPluginDatasourceName(ctx context.Context, restCfg config.NamespacedRESTConfig, section string) (string, error) {
	httpClient, err := rest.HTTPClientFor(&restCfg.Config)
	if err != nil {
		return "", fmt.Errorf("create Grafana client for SM plugin settings: %w", err)
	}

	url := strings.TrimRight(restCfg.Host, "/") +
		"/api/plugins/grafana-synthetic-monitoring-app/settings"

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("plugin settings returned HTTP %d", resp.StatusCode)
	}

	var body struct {
		JSONData struct {
			Metrics struct {
				GrafanaName string `json:"grafanaName"`
			} `json:"metrics"`
			Logs struct {
				GrafanaName string `json:"grafanaName"`
			} `json:"logs"`
		} `json:"jsonData"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", err
	}

	var name string
	switch section {
	case "metrics":
		name = body.JSONData.Metrics.GrafanaName
	case "logs":
		name = body.JSONData.Logs.GrafanaName
	default:
		return "", fmt.Errorf("unknown SM plugin datasource section %q", section)
	}
	if name == "" {
		return "", fmt.Errorf("%s datasource not configured in SM plugin settings", section)
	}

	return name, nil
}

// ---------------------------------------------------------------------------
// Window parsing
// ---------------------------------------------------------------------------

// ParseCheckTimeRange resolves the start/end time range from either --from/--to
// flags or --since shorthand. checkCreated is a Unix timestamp (float64) from
// Check.Created; when non-zero and the user has not set --from explicitly, the
// returned start is clamped to the check's creation time so that the range does
// not extend into the past before the check existed. clamped is true when that
// adjustment was applied.
func ParseCheckTimeRange(fromToSet bool, from, to, since string, now time.Time, checkCreated float64) (time.Time, time.Time, bool, error) {
	if fromToSet {
		start, err := ParseCheckTimelineTime(from, now)
		if err != nil {
			return time.Time{}, time.Time{}, false, fmt.Errorf("invalid --from: %w", err)
		}
		end, err := ParseCheckTimelineTime(to, now)
		if err != nil {
			return time.Time{}, time.Time{}, false, fmt.Errorf("invalid --to: %w", err)
		}
		if !start.Before(end) {
			return time.Time{}, time.Time{}, false, errors.New("--from must be before --to")
		}
		return start, end, false, nil
	}
	w, err := ParseWindow(since)
	if err != nil {
		return time.Time{}, time.Time{}, false, fmt.Errorf("invalid --since: %w", err)
	}
	start := now.Add(-w)
	end := now
	clamped := false

	// Clamp start to check creation time if the check is newer than the window.
	if checkCreated > 0 {
		created := time.Unix(int64(checkCreated), 0)
		if created.After(start) {
			start = created
			clamped = true
		}
	}

	if !start.Before(end) {
		return time.Time{}, time.Time{}, false, errors.New("check was created after the query range ends; try a larger --since")
	}

	return start, end, clamped, nil
}

// ParseCheckTimelineTime parses a time string for the check timeline command.
// Supports "now", "now-Xd", "now-Xh", RFC3339, and Unix timestamps.
func ParseCheckTimelineTime(s string, now time.Time) (time.Time, error) {
	if s == "" {
		return now, nil
	}

	s = strings.TrimSpace(s)

	// Relative time: now, now-1h, now-7d, etc.
	if strings.HasPrefix(s, "now") {
		if s == "now" {
			return now, nil
		}
		// Parse as a window-style offset: "now-6h" → now.Add(-6h).
		rest := s[3:]
		if len(rest) == 0 {
			return now, nil
		}
		sign := 1
		switch rest[0] {
		case '-':
			sign = -1
			rest = rest[1:]
		case '+':
			rest = rest[1:]
		default:
			return time.Time{}, fmt.Errorf("invalid relative time format: %q", s)
		}
		d, err := ParseWindow(rest)
		if err != nil {
			return time.Time{}, fmt.Errorf("invalid relative time format: %q", s)
		}
		return now.Add(d * time.Duration(sign)), nil
	}

	// RFC3339
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}

	// Unix timestamp (integer or float)
	if ts, err := strconv.ParseFloat(s, 64); err == nil {
		sec := int64(ts)
		nsec := int64((ts - float64(sec)) * 1e9)
		return time.Unix(sec, nsec), nil
	}

	return time.Time{}, fmt.Errorf("unable to parse time: %q", s)
}

// ParseWindow parses a positive duration string like "6h", "24h", "7d", "30m".
func ParseWindow(s string) (time.Duration, error) {
	if s == "" {
		return 0, errors.New("window must not be empty")
	}

	// Try standard Go duration first (handles "6h", "30m", "1h30m", etc.).
	if d, err := time.ParseDuration(s); err == nil {
		if d <= 0 {
			return 0, fmt.Errorf("invalid window %q: must be greater than zero", s)
		}
		return d, nil
	}

	// Handle "d" suffix for days.
	if strings.HasSuffix(s, "d") {
		numStr := s[:len(s)-1]
		n, err := strconv.Atoi(numStr)
		if err != nil {
			return 0, fmt.Errorf("invalid window %q: %w", s, err)
		}
		if n <= 0 {
			return 0, fmt.Errorf("invalid window %q: must be greater than zero", s)
		}
		if int64(n) > int64(math.MaxInt64/(24*time.Hour)) {
			return 0, fmt.Errorf("invalid window %q: too large", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}

	return 0, fmt.Errorf("invalid window %q: expected format like 1h, 6h, 24h, 7d", s)
}

// queryCheckStatus retrieves the current execution status string for a single check
// from the Synthetic Monitoring datasource. Returns "NODATA" if no data is available.
// Errors are returned for connectivity or configuration failures — callers should
// degrade gracefully (warn, not fail).
// checkStatusInfo holds the result of a single-check status query.
type checkStatusInfo struct {
	Status  string
	Success *float64 // nil when no data
}

func queryCheckStatus(ctx context.Context, loader smcfg.StatusLoader, job, target, sensitivity string) (checkStatusInfo, error) {
	restCfg, smDSUID, _, err := loader.LoadSMProxyConfig(ctx)
	if err != nil {
		return checkStatusInfo{}, fmt.Errorf("loading Synthetic Monitoring config: %w", err)
	}
	if smDSUID == "" {
		return checkStatusInfo{}, errNoSMDatasource
	}

	client, err := synth.NewBackendDatasourceClient(restCfg)
	if err != nil {
		return checkStatusInfo{}, fmt.Errorf("creating query client: %w", err)
	}

	success, ok, err := fetchCheckSuccess(ctx, client, smDSUID, job, target, time.Now())
	if err != nil {
		return checkStatusInfo{}, err
	}
	if !ok {
		return checkStatusInfo{Status: computeCheckStatus(nil, sensitivity)}, nil
	}

	return checkStatusInfo{Status: computeCheckStatus(&success, sensitivity), Success: &success}, nil
}

// autoStep calculates a reasonable query step for the given time range,
// targeting ~200 data points. The minimum step is 1 minute.
func autoStep(start, end time.Time) time.Duration {
	const targetPoints = 200
	const minStep = time.Minute

	d := end.Sub(start)
	step := max(d/targetPoints, minStep)

	return step.Truncate(time.Minute)
}

// ---------------------------------------------------------------------------
// Status table codec
// ---------------------------------------------------------------------------

// statusDisplayName computes the "slug-id" resource name from a CheckStatusResult.
func statusDisplayName(r CheckStatusResult) string {
	name := slugifyJob(r.Job)
	if r.ID != 0 {
		name += "-" + strconv.FormatInt(r.ID, 10)
	}
	return name
}

// StatusTable declares the narrow and wide columns for check status output.
func StatusTable() cmdio.Table[CheckStatusResult] {
	return cmdio.Table[CheckStatusResult]{
		Columns: []cmdio.Column[CheckStatusResult]{
			{Header: "NAME", Content: statusDisplayName},
			{Header: "JOB", Content: func(r CheckStatusResult) string { return r.Job }},
			{Header: "TARGET", Content: func(r CheckStatusResult) string { return r.Target }},
			{Header: "TYPE", Visible: cmdio.WideOnly, Content: func(r CheckStatusResult) string { return r.Type }},
			{Header: "SUCCESS", Content: func(r CheckStatusResult) string {
				if r.Success == nil {
					return "--"
				}
				return fmt.Sprintf("%.2f%%", *r.Success*100)
			}},
			{Header: "LATENCY", Content: func(r CheckStatusResult) string {
				if r.LatencyMs == nil {
					return "--"
				}
				return fmt.Sprintf("%.0fms", *r.LatencyMs)
			}},
			{Header: "PROBES_UP", Visible: cmdio.WideOnly, Content: func(r CheckStatusResult) string { return strconv.Itoa(r.ProbesUp) }},
			{Header: "PROBES_TOTAL", Visible: cmdio.WideOnly, Content: func(r CheckStatusResult) string { return strconv.Itoa(r.ProbesTotal) }},
			{Header: "PROBES", Visible: cmdio.WideOnly, Content: func(r CheckStatusResult) string { return strings.Join(r.ProbeNames, ", ") }},
			{Header: "STATUS", Content: func(r CheckStatusResult) string { return r.Status }},
		},
		// Keep prose in the table codec so JSON, YAML and agents still encode [].
		Empty: func(w io.Writer) error {
			cmdio.Info(w, "No checks found.")
			return nil
		},
	}
}

// ---------------------------------------------------------------------------
// Timeline graph codec
// ---------------------------------------------------------------------------

type TimelineGraphCodec struct{}

func (c *TimelineGraphCodec) Format() format.Format { return "graph" }

func (c *TimelineGraphCodec) Encode(w io.Writer, v any) error {
	payload, ok := v.(CheckTimelinePayload)
	if !ok {
		return fmt.Errorf("TimelineGraphCodec: expected CheckTimelinePayload, got %T", v)
	}

	if len(payload.Series) == 0 {
		fmt.Fprintln(w, "No time-series data available.")
		return nil
	}

	chartData := &graph.ChartData{
		Title:  fmt.Sprintf("probe_success — %s (%s)", payload.Check.Job, payload.Check.Target),
		Series: make([]graph.Series, 0, len(payload.Series)),
	}

	for _, ts := range payload.Series {
		points := make([]graph.Point, len(ts.Points))
		for i, pt := range ts.Points {
			points[i] = graph.Point{
				Time:  pt.Time,
				Value: pt.Value,
			}
		}
		chartData.Series = append(chartData.Series, graph.Series{
			Name:   ts.Probe,
			Points: points,
		})
	}

	opts := graph.DefaultChartOptions()
	return graph.RenderLineChart(w, chartData, opts)
}

func (c *TimelineGraphCodec) Decode(_ io.Reader, _ any) error {
	return errors.New("TimelineGraphCodec: decode not supported")
}

// ---------------------------------------------------------------------------
// Timeline table codec
// ---------------------------------------------------------------------------

type TimelineTableCodec struct{}

func (c *TimelineTableCodec) Format() format.Format { return "table" }

func (c *TimelineTableCodec) Encode(w io.Writer, v any) error {
	payload, ok := v.(CheckTimelinePayload)
	if !ok {
		return fmt.Errorf("TimelineTableCodec: expected CheckTimelinePayload, got %T", v)
	}

	t := style.NewTable("PROBE", "TIMESTAMP", "SUCCESS")

	for _, ts := range payload.Series {
		for _, pt := range ts.Points {
			t.Row(
				ts.Probe,
				pt.Time.Format(time.RFC3339),
				fmt.Sprintf("%.4f", pt.Value),
			)
		}
	}

	return t.Render(w)
}

func (c *TimelineTableCodec) Decode(_ io.Reader, _ any) error {
	return errors.New("TimelineTableCodec: decode not supported")
}

// ---------------------------------------------------------------------------
// Status graph codec
// ---------------------------------------------------------------------------

type StatusGraphCodec struct{}

func (c *StatusGraphCodec) Format() format.Format { return "graph" }

func (c *StatusGraphCodec) Encode(w io.Writer, v any) error {
	results, ok := v.([]CheckStatusResult)
	if !ok {
		return fmt.Errorf("StatusGraphCodec: expected []CheckStatusResult, got %T", v)
	}

	if len(results) == 0 {
		fmt.Fprintln(w, "No checks found.")
		return nil
	}

	items := make([]graph.PercentageBarItem, 0, len(results))
	for _, r := range results {
		if r.Success == nil {
			continue
		}
		label := statusDisplayName(r)
		items = append(items, graph.PercentageBarItem{
			Name:  label,
			Value: *r.Success * 100,
		})
	}

	if len(items) == 0 {
		fmt.Fprintln(w, "No metric data available for graph rendering.")
		return nil
	}

	opts := graph.DefaultChartOptions()
	return graph.RenderPercentageBars(w, "Synthetic Monitoring Check Success Rate", items, opts)
}

func (c *StatusGraphCodec) Decode(_ io.Reader, _ any) error {
	return errors.New("StatusGraphCodec: decode not supported")
}
