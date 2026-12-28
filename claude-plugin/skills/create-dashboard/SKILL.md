---
name: create-dashboard
description: >-
  Designs and creates Grafana dashboards with gcx, with `gcx dashboards
  snapshot` as a visual feedback loop. Use to build a new dashboard, add panels,
  variables, or annotations, or redesign a dashboard. Not for inventory, audit,
  or pull/push of existing dashboards (use manage-dashboards).
---

# Create Dashboard

Create dashboards as an iterative product workflow, not as a one-shot manifest
write. The loop is:

```text
understand goal → discover data → author dashboard → validate/push → snapshot → inspect → revise
```

A dashboard creation task is not complete after `push` succeeds. It is complete
only after the dashboard has been visually checked, or after you report exactly
why the snapshot step is blocked.

For pure operations on existing dashboards — list, search, pull, push, promote,
restore, delete, or one-off snapshot — use `manage-dashboards` instead.

## Hard Rules

- Do not create dashboards in an arbitrary/default folder. If the target
  context or folder is ambiguous and the operation will write to Grafana, ask
  one concise question.
- If the user gives a context, folder, datasource, or dashboard title, proceed
  with stated assumptions instead of running a long clarification round.
- Verify the active gcx context before writes.
- Verify datasources, metrics, labels, and log fields before adding panels. Do
  not invent PromQL, LogQL, datasource UIDs, label names, or folder UIDs.
- Prefer existing project conventions. If the repo already has
  grafana-foundation-sdk builders, generated manifests, or a dashboards
  registry, follow that pattern.
- Use `gcx dashboards snapshot` for visual feedback. After rendering a PNG,
  inspect the image with the available image/read tool; do not only report the
  file path.
- Iterate at least once after the first snapshot when there are obvious visual
  or data problems: login page, wrong variables, empty prime panels, title
  truncation, broken layout, unreadable legends, or poor top-screen triage.
- Prefer dedicated gcx commands over `gcx api`. Use raw API only when a needed
  operation has no dedicated command.

## Inputs to Establish

Collect only the missing inputs needed to start:

| Input | Needed for | Default if user is vague |
|-------|------------|--------------------------|
| Grafana context | Any read/write | Active gcx context after `gcx config current-context` |
| Folder | Dashboard creation | Ask; do not default to General silently |
| Audience | Dashboard shape | On-call/SRE triage audience |
| Entity scope | Queries/variables | Service/team/namespace from the user request |
| Datasource(s) | Panel queries | Infer from similar dashboards, then verify |
| Time range | Snapshot and query tests | `--since 6h` for operational dashboards |
| Storage path | Local files | Existing repo convention, else `./resources/dashboards/<name>.yaml` |

## Workflow

### 1. Verify context and permissions

```bash
gcx config current-context
gcx config check
gcx config list-contexts
```

Use `--context <name>` on subsequent commands when the user named a context and
you do not want to mutate global state.

Classify failures before continuing:

- config/connectivity failure → use `setup-gcx` first
- read 401/403 → missing dashboard/datasource read permissions
- write 403 → token lacks dashboard write permissions
- folder-specific write failure → wrong folder UID or folder permissions

### 2. Resolve folder and find local/live conventions

Find the target folder and similar dashboards before authoring.

```bash
# Folder/resource inventory. Use JSON for exact UIDs.
gcx resources get folders -o json

# Similar live dashboards are better than generic examples for variables,
# datasource UIDs, tags, units, and team conventions.
gcx resources search "<service-or-team>" --resource dashboards.dashboard.grafana.app --limit 5 -o json

# Use the hybrid search hit's resource.name as the dashboard UID.
# For a dashboard text search result, use metadata.name.
# gcx returns the server's preferred version: dashboard.grafana.app/v2 on
# current Grafana. Check apiVersion before extracting fields.
gcx dashboards get <similar-dashboard-uid> -o json > /tmp/similar-dashboard.json
jq -r .apiVersion /tmp/similar-dashboard.json
```

If global search is unavailable, find similar dashboards with `gcx dashboards search "<service-or-team>" --limit 5 -o json`.

Extract useful patterns from a `dashboard.grafana.app/v2` dashboard:

```bash
jq -r '.. | objects | select(.expr?) | .expr' /tmp/similar-dashboard.json | sort -u
jq '.spec.variables[]? | {kind, name: .spec.name, query: .spec.query}' /tmp/similar-dashboard.json
jq '.spec.elements | to_entries[] | {key, title: .value.spec.title, viz: .value.spec.vizConfig.group}' /tmp/similar-dashboard.json
jq '.spec.layout.kind' /tmp/similar-dashboard.json
```

An older Grafana without v2 returns `v0alpha1`, `v1beta1` or `v1`, which use
the classic shape: variables in `.spec.templating.list[]` and panels in
`.spec.panels[]` (with `id`, `title`, `type` and `gridPos`). The `.expr`
recipe works for every version.

If local repository scans are appropriate under project rules, look for existing
dashboard builders/manifests and follow their style instead of creating a new
parallel convention.

### 3. Discover data before panels

Discover datasources and metrics directly when datasource choice or metric
inventory is unclear. Minimum discovery for Prometheus/Loki dashboards:

```bash
gcx datasources list -o json
```

| Type | List names | Values for a specific name |
|------|-----------|---------------------------|
| Prometheus | `gcx datasources prometheus labels -d <uid> --label __name__` | `gcx datasources prometheus labels -d <uid> --label <label>` |
| Loki | `gcx datasources loki labels -d <uid>` | `gcx datasources loki labels -d <uid> --label <label>` |
| Tempo | `gcx datasources tempo labels -d <uid>` | `gcx datasources tempo labels -d <uid> -l <attr> --llm -o json [--scope span\|resource] [-q '<traceql>']` |
| Pyroscope | `gcx datasources pyroscope list-profile-types -d <uid>` then `labels -d <uid>` | `gcx datasources pyroscope labels -d <uid> --label <label>` |

Prometheus also has `gcx datasources prometheus metadata -d <uid>` for metric type and help text.
For Prometheus scoped label lookups, narrow with one `--match` selector or `--metric` (repeated `--match` selectors combine as a union): `gcx datasources prometheus labels -d <uid> --label <label> --match '{job="api"}'`.
Other datasource types may have their own discovery subcommands — check `gcx datasources <type> --help` before using `gcx api`.

Check units, histogram buckets, status labels, route/operation labels, cluster
or namespace labels, and cardinality. Prefer `topk()` or aggregations for high
cardinality dimensions.

### 4. Design the dashboard story

Dashboards should answer a diagnostic question. Prefer a top-to-bottom story:

```text
Context and health → user impact → traffic/errors/latency → dependency path → resources → logs/traces links
```

Design rules, distilled from Grafana dashboard best practices:

- Define the dashboard's job before adding panels. If a panel does not support
  that job, remove it or move it to a collapsed deep-dive row.
- Prefer fewer, decision-oriented panels over metric inventory. The first
  screen should answer "is there a problem and where should I look next?"
- Use variables for the entity scope users will actually change (cluster,
  namespace, service, route, tenant, datasource), but keep them limited; too
  many variables make snapshots and debugging ambiguous.
- Give every panel a clear title, unit, legend, and short description. Keep
  units, decimals, color semantics, and legend names consistent across panels.
- Use thresholds only where they encode an operational decision.
- Avoid unbounded/high-cardinality queries in default panels. Use aggregation,
  `topk()`, scoped variables, and sensible time ranges.
- Tune refresh and time ranges for the use case. Do not make expensive panels
  auto-refresh faster than the data or the user decision requires.
- Make empty states intentional: either empty means healthy and the panel
  description says so, or the panel should be fixed/removed.
- Add drilldown links when a panel naturally leads to logs, traces, or another
  dashboard.

### 5. Author the dashboard

Choose one authoring mode.

#### Mode A: Existing resources-as-code project

Follow the repo's established pattern. If a typed stub is needed, use the
`generate-resource-stubs` skill or:

```bash
gcx dev generate dashboards/<dashboard_file>.go
```

Then edit the generated builder and any registry/all-files required by the
project. Run the project's normal generation/build command before pushing.

#### Mode B: Standalone resource manifest

Start from the live schema instead of guessing fields:

```bash
gcx resources list-types dashboards -o json > /tmp/dashboard-schema.json
```

The output is keyed by the server's *preferred* dashboard API version. On
current Grafana that is `v2`: write new manifests as
`dashboard.grafana.app/v2` with the template below. Tabs and rows layouts
(`TabsLayout`, `RowsLayout`) exist only in v2. If the preferred version is
not `v2`, the server has no v2: author against the schema it returned, set
`apiVersion` to that version, and use the classic `panels`/`templating` shape.
Never mix fields from different versions in one manifest.

`gcx resources push` and `gcx dashboards create` send a manifest to the
version named in its `apiVersion`, so a v2 manifest pushed to a server without
v2 is rejected.

`gcx resources list-examples` is useful for resource types that ship examples, but
current dashboard authoring should not depend on an example being available.

Create a manifest such as `./resources/dashboards/<dashboard-name>.yaml`.
Use a stable slug-like `metadata.name` for the dashboard resource name/UID and a
human-readable `spec.title` for the displayed title.

```yaml
apiVersion: dashboard.grafana.app/v2
kind: Dashboard
metadata:
  name: <stable-dashboard-slug>
  annotations:
    grafana.app/folder: <folder-uid>
spec:
  title: "<Human readable dashboard title>"
  tags: [gcx]
  annotations: []
  cursorSync: "Off"
  links: []
  preload: false
  timeSettings:
    timezone: browser
    from: now-6h
    to: now
    autoRefresh: ""
    autoRefreshIntervals: [5s, 10s, 30s, 1m, 5m, 15m, 30m, 1h, 2h, 1d]
    hideTimepicker: false
    fiscalYearStartMonth: 0
  variables: []
  elements:
    request-rate:
      kind: Panel
      spec:
        id: 1
        title: Request rate
        description: Requests per second by method.
        links: []
        data:
          kind: QueryGroup
          spec:
            queries:
              - kind: PanelQuery
                spec:
                  refId: A
                  hidden: false
                  query:
                    kind: DataQuery
                    group: prometheus
                    version: v0
                    datasource:
                      name: <prometheus-datasource-uid>
                    spec:
                      expr: sum by (method) (rate(http_requests_total{service="<service>"}[$__rate_interval]))
            transformations: []
            queryOptions: {}
        vizConfig:
          kind: VizConfig
          group: timeseries
          version: ""
          spec:
            options: {}
            fieldConfig:
              defaults:
                unit: reqps
              overrides: []
  layout:
    kind: GridLayout
    spec:
      items:
        - kind: GridLayoutItem
          spec:
            x: 0
            y: 0
            width: 12
            height: 8
            element:
              kind: ElementReference
              name: request-rate
```

Panels live in the `elements` map; the `layout` places them by key through
`ElementReference`. To group panels, replace the `GridLayout` with a
`RowsLayout` (collapsible rows) or a `TabsLayout` (tabs). Each row or tab
holds its own layout, and the two can nest:

```yaml
  layout:
    kind: TabsLayout
    spec:
      tabs:
        - kind: TabsLayoutTab
          spec:
            title: Overview
            layout:
              kind: RowsLayout
              spec:
                rows:
                  - kind: RowsLayoutRow
                    spec:
                      title: Traffic
                      layout:
                        kind: GridLayout
                        spec:
                          items: [] # GridLayoutItem entries as above
```

Folder placement is the `grafana.app/folder` **metadata annotation** shown
above — the same key `gcx resources get dashboards` reads to display the
FOLDER column. There is no `folderUID` field inside `spec`; putting one there
is ignored and silently lands the dashboard in General, violating the folder
rule at the top of this skill.

Fill in panels, variables, links, and layout using patterns discovered above.

### 6. Validate, dry-run, push, and verify

```bash
gcx resources validate -p <dashboard-path-or-dir> -o json
gcx resources push -p <dashboard-path-or-dir> --dry-run
gcx resources push -p <dashboard-path-or-dir>

# Verify the stored object. <name> is metadata.name.
gcx resources get dashboards/<name> -o json
```

If pushing into a directory that also contains folders, gcx orders folders before
dashboards automatically. If an existing dashboard is protected by a different
manager annotation, stop and explain; only use `--include-managed` when the user
explicitly wants gcx to take ownership.

### 7. Snapshot, inspect, and iterate

Render a full-dashboard snapshot with the same variables and time range a user
would use. Replace or omit the `--var` examples below so they match variables
actually defined in the dashboard.

```bash
mkdir -p ./snapshots
GCX_AGENT_MODE=true gcx dashboards snapshot <dashboard-name> \
  --output-dir ./snapshots \
  --since 6h \
  --var cluster=<cluster> \
  --var namespace=<namespace> \
  --width 1920 \
  --theme dark
```

Then read/open the PNG returned in `file_path`. Inspect for:

- login/error page instead of the dashboard
- wrong dashboard, wrong folder, wrong time range, or wrong variables
- empty top-row panels caused by bad queries or labels
- title truncation or legends consuming the panel
- overlapping panels, gaps, or poor row order
- unreadable high-cardinality series
- missing units/thresholds/descriptions
- too much chrome; consider a larger `--width` (the renderer already hides nav
  chrome — there is no separate kiosk flag)

Render individual panels when a panel is suspect:

```bash
GCX_AGENT_MODE=true gcx dashboards snapshot <dashboard-name> --panel <panel-id> \
  --output-dir ./snapshots --since 6h --width 1200 --height 700
```

If the snapshot reveals issues, edit the source, validate, push, and snapshot
again. Keep the loop short but real; one good visual correction is better than a
successful push with an unusable dashboard.

### 8. Final response

Report only the useful operational facts:

- assumptions made
- Grafana context and folder
- dashboard title and resource name/UID
- local source path
- validation/push result
- snapshot path(s) and what you observed
- iterations performed
- remaining issues or blockers

If snapshot failed, include the exact failure class: missing image renderer,
auth/RBAC, bad variables, rendering timeout, or command error. Do not claim the
dashboard was visually reviewed when it was not.
