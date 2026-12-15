# Grafana Foundation SDK Go Builder Reference

Reference for building dashboards and alerts using `grafana-foundation-sdk/go`.
The generated project's `go.mod` pins the SDK version the stubs target.

## Contents

- [Import Paths](#import-paths)
- [DashboardBuilder (dashboardv2)](#dashboardbuilder-dashboardv2)
- [Visualization Types](#visualization-types)
- [Datasource Query Types](#datasource-query-types)
- [Alert Rule Builder (alerting)](#alert-rule-builder-alerting)
- [Common Patterns](#common-patterns)

## Import Paths

```go
import (
    dashboard "github.com/grafana/grafana-foundation-sdk/go/dashboardv2"
    "github.com/grafana/grafana-foundation-sdk/go/resource"
    "github.com/grafana/grafana-foundation-sdk/go/alerting"
    // Visualization types
    "github.com/grafana/grafana-foundation-sdk/go/timeseries"
    "github.com/grafana/grafana-foundation-sdk/go/stat"
    "github.com/grafana/grafana-foundation-sdk/go/gauge"
    "github.com/grafana/grafana-foundation-sdk/go/barchart"
    "github.com/grafana/grafana-foundation-sdk/go/table"
    "github.com/grafana/grafana-foundation-sdk/go/heatmap"
    "github.com/grafana/grafana-foundation-sdk/go/piechart"
    "github.com/grafana/grafana-foundation-sdk/go/logs"
    "github.com/grafana/grafana-foundation-sdk/go/text"
    // Datasource query types
    "github.com/grafana/grafana-foundation-sdk/go/prometheus"
    "github.com/grafana/grafana-foundation-sdk/go/loki"
    "github.com/grafana/grafana-foundation-sdk/go/elasticsearch"
    "github.com/grafana/grafana-foundation-sdk/go/cloudwatch"
    "github.com/grafana/grafana-foundation-sdk/go/tempo"
    "github.com/grafana/grafana-foundation-sdk/go/testdata"
    // Utilities
    "github.com/grafana/grafana-foundation-sdk/go/common"
    "github.com/grafana/grafana-foundation-sdk/go/units"
)
```

## DashboardBuilder (dashboardv2)

`dashboardv2` builds `dashboard.grafana.app/v2` dashboards, the stable
version current Grafana prefers. Tabs and rows layouts need v2. Use the
older `dashboard` package (`v0alpha1`/`v1beta1`/`v1` manifests) only when the
target Grafana does not serve v2; `dashboardv2beta1` is deprecated.

```go
dashboard.NewDashboardBuilder(title string) *DashboardBuilder
```

### Key Methods

| Method | Description |
|--------|-------------|
| `.Title(s)` | Dashboard title |
| `.Description(s)` | Dashboard description |
| `.Tags([]string{...})` | Tags for filtering |
| `.Editable(bool)` | Allow editing in UI |
| `.CursorSync(dashboard.DashboardCursorSync)` | Crosshair sync mode |
| `.LiveNow(bool)` | Stream live data |
| `.Revision(uint16)` | Dashboard revision |

### Adding Panels

```go
.Panel("panel-key", panelBuilder)       // Named panel
.LibraryPanel("key", libraryBuilder)    // Library panel reference
```

### Panel Builder

```go
dashboard.NewPanelBuilder().
    Title("Panel Title").
    Description("Panel description").
    Visualization(timeseries.NewVisualizationV2Builder()).  // or stat, gauge, etc.
    Data(queryGroupBuilder)
```

### Query Group (data for a panel)

```go
dashboard.NewQueryGroupBuilder().
    Target(
        dashboard.NewTargetBuilder().RefId("A").Query(
            prometheus.NewQueryV2Builder().
                Expr(`rate(http_requests_total[$__rate_interval])`).
                LegendFormat("{{method}}"),
        ),
    ).
    Target(  // Multiple targets
        dashboard.NewTargetBuilder().RefId("B").Query(
            prometheus.NewQueryV2Builder().
                Expr(`rate(http_errors_total[$__rate_interval])`),
        ),
    )
```

### Layout Options

```go
// AutoGrid — simplest, auto-arranges panels
.AutoGridLayout(
    dashboard.AutoGrid().
        WithItem("panel-1").
        WithItem("panel-2"),
)

// Grid — explicit x/y/width/height positioning (24 columns wide)
.GridLayout(
    dashboard.NewGridBuilder().
        Item(dashboard.NewGridItemBuilder().X(0).Y(0).Width(12).Height(8).Name("panel-1")).
        Item(dashboard.NewGridItemBuilder().X(12).Y(0).Width(12).Height(8).Name("panel-2")),
)

// Rows — group panels into collapsible rows; each row holds its own layout
.RowsLayout(
    dashboard.NewRowsBuilder().
        Row(dashboard.NewRowBuilder().
            Title("Traffic").
            AutoGridLayout(dashboard.AutoGrid().WithItem("panel-1")),
        ).
        Row(dashboard.NewRowBuilder().
            Title("Details").
            Collapse(true).
            AutoGridLayout(dashboard.AutoGrid().WithItem("panel-2")),
        ),
)

// Tabs — one tab per view; a tab can hold rows, a grid or another layout
.TabsLayout(
    dashboard.NewTabsBuilder().
        Tab(dashboard.NewTabBuilder().
            Title("Overview").
            RowsLayout(dashboard.NewRowsBuilder().
                Row(dashboard.NewRowBuilder().
                    Title("Traffic").
                    AutoGridLayout(dashboard.AutoGrid().WithItem("panel-1")),
                ),
            ),
        ).
        Tab(dashboard.NewTabBuilder().
            Title("Details").
            AutoGridLayout(dashboard.AutoGrid().WithItem("panel-2")),
        ),
)
```

### Variables

```go
.DatasourceVariable(
    dashboard.NewDatasourceVariableBuilder("datasource").
        Label("Data Source").
        PluginId("prometheus"),
)
.IntervalVariable(
    dashboard.NewIntervalVariableBuilder("interval").
        Query("1m,5m,15m,1h"),
)
.CustomVariable(
    dashboard.NewCustomVariableBuilder("env").
        Query("dev,staging,prod"),
)
```

### Wrapping for gcx

```go
return dashboard.Manifest("resource-name", builder)
```

## Visualization Types

Each visualization package exposes `NewVisualizationV2Builder()`; pass the
result to `.Visualization(...)` on a `dashboardv2` panel builder. (Their
`NewVisualizationBuilder()` builds the deprecated v2beta1 kind and does not fit
a `dashboardv2` panel.)

| Package | Use for |
|---------|---------|
| `timeseries` | Line/area/bar chart over time |
| `stat` | Single big number |
| `gauge` | Gauge with thresholds |
| `barchart` | Category bar chart |
| `table` | Data table |
| `heatmap` | Heatmap |
| `piechart` | Pie chart |
| `logs` | Log viewer |
| `text` | Markdown/HTML text panel |

## Datasource Query Types

Each datasource package exposes `NewQueryV2Builder()` for `dashboardv2`
targets. Point a query at a datasource by UID with
`.Datasource(dashboard.NewDashboardv2DataQueryKindDatasourceBuilder().Name("<uid>"))`.

### Prometheus
```go
prometheus.NewQueryV2Builder().
    Expr(`rate(http_requests_total{job="myapp"}[$__rate_interval])`).
    LegendFormat("{{method}} {{status}}").
    Instant(false)  // range query (default)
```

### Loki
```go
loki.NewQueryV2Builder().
    Expr(`{app="myapp"} |= "error"`).
    LegendFormat("{{level}}")
```

### Testdata (for examples/testing)
```go
testdata.NewQueryV2Builder().
    ScenarioId("random_walk").
    SeriesCount(3)
```

## Alert Rule Builder (alerting)

```go
alerting.NewRuleBuilder(title string) *RuleBuilder
```

### Key Methods

| Method | Description |
|--------|-------------|
| `.Condition(s)` | Condition ref (e.g., "A") |
| `.For(s)` | Pending duration (e.g., "5m") |
| `.FolderUID(s)` | Alert folder UID |
| `.RuleGroup(s)` | Rule group name |
| `.Labels(map[string]string)` | Alert labels |
| `.Annotations(map[string]string)` | Summary, description, runbook URL |
| `.ExecErrState(alerting.RuleExecErrState)` | Behavior on execution error |
| `.NoDataState(alerting.RuleNoDataState)` | Behavior when no data |
| `.IsPaused(bool)` | Pause the rule |

### Wrapping for gcx (no convenience Manifest function)

```go
ruleObj, err := rule.Build()
if err != nil {
    // handle error
}

return resource.NewManifestBuilder().
    ApiVersion("notifications.alerting.grafana.app/v0alpha1").
    Kind("AlertRule").
    Metadata(resource.NewMetadataBuilder().Name("rule-name")).
    Spec(ruleObj)
```

## Common Patterns

### Multi-panel dashboard with Prometheus

```go
func MyServiceDashboard() *resource.ManifestBuilder {
    requestRate := dashboard.NewPanelBuilder().
        Title("Request Rate").
        Visualization(timeseries.NewVisualizationV2Builder()).
        Data(dashboard.NewQueryGroupBuilder().
            Target(dashboard.NewTargetBuilder().Query(
                prometheus.NewQueryV2Builder().
                    Expr(`sum(rate(http_requests_total{service="my-svc"}[$__rate_interval])) by (method)`).
                    LegendFormat("{{method}}"),
            )),
        )

    errorRate := dashboard.NewPanelBuilder().
        Title("Error Rate").
        Visualization(stat.NewVisualizationV2Builder()).
        Data(dashboard.NewQueryGroupBuilder().
            Target(dashboard.NewTargetBuilder().Query(
                prometheus.NewQueryV2Builder().
                    Expr(`sum(rate(http_requests_total{service="my-svc",status=~"5.."}[$__rate_interval])) / sum(rate(http_requests_total{service="my-svc"}[$__rate_interval]))`).
                    LegendFormat("error ratio"),
            )),
        )

    builder := dashboard.NewDashboardBuilder("My Service Overview").
        Tags([]string{"team:platform"}).
        Panel("request-rate", requestRate).
        Panel("error-rate", errorRate).
        AutoGridLayout(
            dashboard.AutoGrid().
                WithItem("request-rate").
                WithItem("error-rate"),
        )

    return dashboard.Manifest("my-service-overview", builder)
}
```
