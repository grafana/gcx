package datasources

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/grafana/gcx/internal/config"
	dsloki "github.com/grafana/gcx/internal/datasources/loki"
	dsquery "github.com/grafana/gcx/internal/datasources/query"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/query/bigquery"
	"github.com/grafana/gcx/internal/query/clickhouse"
	"github.com/grafana/gcx/internal/query/influxdb"
	"github.com/grafana/gcx/internal/query/loki"
	"github.com/grafana/gcx/internal/query/mssql"
	"github.com/grafana/gcx/internal/query/mysql"
	"github.com/grafana/gcx/internal/query/pinot"
	"github.com/grafana/gcx/internal/query/postgres"
	"github.com/grafana/gcx/internal/query/prometheus"
	"github.com/grafana/gcx/internal/query/pyroscope"
)

// Routing policy for the auto-detecting `gcx datasources query`.
//
// A normalized datasource kind is one of exactly three things, and the table
// below is where that is decided:
//
//   - expression-dispatchable — the generic `<uid> <expr>` form carries the
//     query honestly, so the kind has a handler in dispatch;
//   - redirect-only — the query is structured and no single expression can
//     represent it, so the kind has a message in redirects naming the typed
//     command to use instead;
//   - unrouted — neither, and the command reports the kind as unsupported.
//
// Adding a datasource kind is one entry here plus one small handler. It must
// never become another branch in genericQueryOpts.run: that function's control
// flow is fixed, which is what keeps QueryCmd's complexity independent of how
// many kinds gcx supports (#1137).

// genericQueryRequest is everything a dispatch handler needs. It is built once
// by the command, after validation and time parsing, so handlers do no flag
// or argument work of their own.
type genericQueryRequest struct {
	cfg   config.NamespacedRESTConfig
	uid   string
	expr  string
	start time.Time
	end   time.Time
	step  time.Duration

	// Kind-specific inputs the generic command binds as flags. A handler reads
	// only the ones its kind uses.
	profileType string
	maxNodes    int64
	limit       int
	limitSet    bool
	table       string

	// configFile and contextName are the --config and --context values, used
	// to build follow-up commands that target the same Grafana.
	configFile  string
	contextName string

	// warn is the command's stderr. dispatchPostgres and dispatchPinot write
	// LIMIT-cap (and, for Pinot, skip) notices here so they stay off stdout.
	warn io.Writer
}

// queryDispatch runs the generic form for one kind and returns the value the
// command will encode. Handlers must not encode or print: the command owns
// output so that every kind emits exactly one JSON value on stdout.
type queryDispatch func(ctx context.Context, req genericQueryRequest) (any, error)

// queryRoutes holds the two disjoint routing tables. Disjointness and key
// canonicality are asserted in query_routes_internal_test.go rather than encoded in a
// type, so that "both" and "neither" cannot be constructed by accident.
type queryRoutes struct {
	dispatch  map[string]queryDispatch
	redirects map[string]string
}

// newQueryRoutes builds the tables once, when the command is constructed.
// Keeping it out of QueryCmd is deliberate: a map literal's size is attributed
// to the function that contains it, and QueryCmd is the function whose
// complexity budget #1137 is about.
func newQueryRoutes() queryRoutes {
	return queryRoutes{
		dispatch: map[string]queryDispatch{
			"bigquery":   dispatchBigQuery,
			"clickhouse": dispatchClickHouse,
			"influxdb":   dispatchInfluxDB,
			"loki":       dispatchLoki,
			"mssql":      dispatchMSSQL,
			"mysql":      dispatchMySQL,
			"pinot":      dispatchPinot,
			"postgres":   dispatchPostgres,
			"prometheus": dispatchPrometheus,
			"pyroscope":  dispatchPyroscope,
		},
		redirects: map[string]string{
			"azuremonitor": structuredQueryRedirect(
				"Azure Monitor",
				"subscription, resource group, resource, namespace, metric, aggregation",
				"gcx datasources azuremonitor query --subscription ... --resource-group ... --resource ... --namespace ... --metric ...",
			),
			"cloudmonitoring": structuredQueryRedirect(
				"Google Cloud Monitoring",
				"project, metric type, reducer, aligner, filters, group-bys",
				"gcx datasources cloudmonitoring query --project ... --metric ...",
			),
			"cloudwatch": structuredQueryRedirect(
				"CloudWatch",
				"namespace, metric, dimensions, region, statistic, period",
				"gcx datasources cloudwatch query --namespace ... --metric ... --region ...",
			),
			"elasticsearch": structuredQueryRedirect(
				"Elasticsearch",
				"Lucene query, mode (documents/logs), or metric aggregation",
				"gcx datasources elasticsearch query --mode documents|logs ...",
			),
			"opensearch": structuredQueryRedirect(
				"OpenSearch",
				"Lucene query, mode (documents/logs), or metric aggregation",
				"gcx datasources opensearch query --mode documents|logs ...",
			),
		},
	}
}

// supportedKinds returns every kind this command routes — expression-dispatchable
// and redirect-only alike — sorted, for the unsupported-type message.
//
// Deriving it is the point of #1137, but be precise about what was wrong: the
// hand-written literal never fell behind the switch cases — every kind that got
// a case got a list entry in the same commit. What it never covered was the
// redirect kinds. cloudwatch has been routed since v1.0.0 and appeared in that
// literal exactly never, because a guard above the switch fed nothing into a
// list nobody could see from the code. Deriving fixes the class: a kind cannot
// be routed and unlisted, whichever table routes it.
//
// Scope, precisely: these are the kinds `gcx datasources query` handles, not
// every kind gcx can query. Kinds with a typed `gcx datasources <kind> query`
// but no entry here (tempo, athena, infinity) are absent by construction.
// Redirect-only kinds are present because this command does handle them — by
// naming the typed command — even though it never runs their query.
func (r queryRoutes) supportedKinds() []string {
	kinds := make([]string, 0, len(r.dispatch)+len(r.redirects))
	for kind := range r.dispatch {
		kinds = append(kinds, kind)
	}
	for kind := range r.redirects {
		kinds = append(kinds, kind)
	}
	slices.Sort(kinds)

	return kinds
}

// structuredQueryRedirect builds the message for a kind whose query takes
// structured parameters that no single expression can carry. An honest
// redirect to the typed command beats both a lossy generic path and the bare
// "not supported" default.
func structuredQueryRedirect(product, params, useCmd string) string {
	return fmt.Sprintf(
		"%s queries are structured (%s); "+
			"the generic `gcx datasources query <uid> <expr>` form can't carry them — "+
			"use `%s` instead",
		product, params, useCmd)
}

func dispatchPrometheus(ctx context.Context, req genericQueryRequest) (any, error) {
	client, err := prometheus.NewClient(req.cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to create client: %w", err)
	}

	resp, err := client.Query(ctx, req.uid, prometheus.QueryRequest{
		Query: req.expr,
		Start: req.start,
		End:   req.end,
		Step:  req.step,
	})
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	return resp, nil
}

func dispatchLoki(ctx context.Context, req genericQueryRequest) (any, error) {
	client, err := loki.NewClient(req.cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to create client: %w", err)
	}

	lokiReq := loki.QueryRequest{
		Query: req.expr,
		Start: req.start,
		End:   req.end,
		Step:  req.step,
		Limit: req.limit,
	}
	issued := time.Now()
	resp, err := client.Query(ctx, req.uid, lokiReq)
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	dsquery.SurfaceLogLimit(req.warn, resp, req.limit)
	windowStart, windowEnd := lokiReq.CoveredRange(issued, time.Now())
	dsquery.SurfaceDroppedLogs(req.warn, resp, dsloki.GenericDroppedLogsCommand(
		os.Args[0], req.configFile, req.contextName, req.uid, req.expr,
		windowStart, windowEnd, req.limit, req.limitSet))
	return resp, nil
}

func dispatchPyroscope(ctx context.Context, req genericQueryRequest) (any, error) {
	if req.profileType == "" {
		return nil, errors.New("--profile-type is required for pyroscope queries")
	}

	client, err := pyroscope.NewClient(req.cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to create client: %w", err)
	}

	resp, err := client.Query(ctx, req.uid, pyroscope.QueryRequest{
		LabelSelector: req.expr,
		ProfileTypeID: req.profileType,
		Start:         req.start,
		End:           req.end,
		MaxNodes:      req.maxNodes,
	})
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	return resp, nil
}

func dispatchInfluxDB(ctx context.Context, req genericQueryRequest) (any, error) {
	client, err := influxdb.NewClient(req.cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to create client: %w", err)
	}

	// InfluxDB is the one kind whose query language is a property of the
	// datasource rather than of the expression, so it costs a second lookup.
	mode, err := dsquery.GetInfluxDBMode(ctx, req.cfg, req.uid)
	if err != nil {
		return nil, fmt.Errorf("failed to detect influxdb mode: %w", err)
	}

	resp, err := client.Query(ctx, req.uid, influxdb.QueryRequest{
		Query: req.expr,
		Start: req.start,
		End:   req.end,
		Step:  req.step,
		Mode:  influxdb.Mode(mode),
	})
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	return resp, nil
}

func dispatchClickHouse(ctx context.Context, req genericQueryRequest) (any, error) {
	client, err := clickhouse.NewClient(req.cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to create client: %w", err)
	}

	clickhouseReq := clickhouse.QueryRequest{
		RawSQL: clickhouse.EnforceLimit(req.expr, req.sqlLimit(), 1000),
		Start:  req.start,
		End:    req.end,
	}
	if req.step > 0 {
		clickhouseReq.IntervalMs = req.step.Milliseconds()
	}

	resp, err := client.Query(ctx, req.uid, clickhouseReq)
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	return resp, nil
}

func dispatchPinot(ctx context.Context, req genericQueryRequest) (any, error) {
	limit := pinotLimitFromGeneric(req.limit, req.limitSet)
	sql, capped := pinot.EnforceLimit(req.expr, limit, pinot.MaxLimit)
	if msg := pinot.LimitEnforcementNotice(req.expr, sql, capped, limit, pinot.MaxLimit, req.limitSet); msg != "" {
		cmdio.Warning(req.warn, "%s", msg)
	}

	client, err := pinot.NewClient(req.cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to create client: %w", err)
	}

	pinotReq := pinot.QueryRequest{
		RawSQL:    sql,
		TableName: req.table,
		Start:     req.start,
		End:       req.end,
	}
	if req.step > 0 {
		pinotReq.IntervalMs = req.step.Milliseconds()
	}

	resp, err := client.Query(ctx, req.uid, pinotReq)
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	return resp, nil
}

func dispatchBigQuery(ctx context.Context, req genericQueryRequest) (any, error) {
	client, err := bigquery.NewClient(req.cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to create client: %w", err)
	}

	sql, capped := bigquery.EnforceLimit(req.expr, req.sqlLimit(), 1000)
	if capped {
		cmdio.Warning(req.warn, "LIMIT in query exceeds the maximum of 1000 and was capped")
	}

	bqReq := bigquery.QueryRequest{
		RawSQL: sql,
		Start:  req.start,
		End:    req.end,
	}
	if req.step > 0 {
		bqReq.IntervalMs = req.step.Milliseconds()
	}

	resp, err := client.Query(ctx, req.uid, bqReq)
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	return resp, nil
}

func dispatchMSSQL(ctx context.Context, req genericQueryRequest) (any, error) {
	client, err := mssql.NewClient(req.cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to create client: %w", err)
	}

	const maxLimit = 1000
	sql, eff, capped := mssql.EnforceTopSentinel(req.expr, req.sqlLimit(), maxLimit)

	mssqlReq := mssql.QueryRequest{
		RawSQL: sql,
		Start:  req.start,
		End:    req.end,
	}
	if req.step > 0 {
		mssqlReq.IntervalMs = req.step.Milliseconds()
	}

	resp, err := client.Query(ctx, req.uid, mssqlReq)
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	dsquery.SurfaceRowLimits(req.warn, resp, capped, eff, maxLimit)

	return resp, nil
}

func dispatchMySQL(ctx context.Context, req genericQueryRequest) (any, error) {
	client, err := mysql.NewClient(req.cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to create client: %w", err)
	}

	sql, capped := mysql.EnforceLimit(req.expr, req.sqlLimit(), 1000)
	if capped {
		cmdio.Warning(req.warn, "LIMIT in query exceeds the maximum of 1000 and was capped")
	}

	mysqlReq := mysql.QueryRequest{
		RawSQL: sql,
		Start:  req.start,
		End:    req.end,
	}
	if req.step > 0 {
		mysqlReq.IntervalMs = req.step.Milliseconds()
	}

	resp, err := client.Query(ctx, req.uid, mysqlReq)
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	return resp, nil
}

func dispatchPostgres(ctx context.Context, req genericQueryRequest) (any, error) {
	client, err := postgres.NewClient(req.cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to create client: %w", err)
	}

	sql, capped := postgres.EnforceLimit(req.expr, req.sqlLimit(), 1000)
	if capped {
		cmdio.Warning(req.warn, "LIMIT in query exceeds the maximum of 1000 and was capped")
	}

	postgresReq := postgres.QueryRequest{
		RawSQL: sql,
		Start:  req.start,
		End:    req.end,
	}
	if req.step > 0 {
		postgresReq.IntervalMs = req.step.Milliseconds()
	}

	resp, err := client.Query(ctx, req.uid, postgresReq)
	if err != nil {
		return nil, fmt.Errorf("query failed: %w", err)
	}

	return resp, nil
}

// sqlLimit is the row cap for the SQL datasources. The generic flag defaults to
// Loki's limit, so an omitted --limit keeps the SQL default of 100.
func (r genericQueryRequest) sqlLimit() int {
	if !r.limitSet {
		return 100
	}
	return r.limit
}

// pinotLimitFromGeneric maps the auto-detecting query command's --limit to an
// effective row cap for Pinot. The generic flag defaults to Loki's limit; when
// --limit was omitted, use pinot.DefaultLimit so generic and typed pinot query
// behave the same. limitSet comes from cmd.Flags().Changed("limit") so an
// explicit --limit 50 is not confused with the untyped default.
func pinotLimitFromGeneric(limit int, limitSet bool) int {
	if !limitSet {
		return pinot.DefaultLimit
	}
	return limit
}
