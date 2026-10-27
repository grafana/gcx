## Unreleased

### Breaking changes

- `gcx dbo11y instances list` and `get` read the Database Observability API
  instead of building their own PromQL. Both shipped in v1.2.0 and are not
  marked experimental, so the output and flag changes below break a released
  surface. The API path is what lets these commands see instances the old
  job-and-metric convention missed entirely, and cover MySQL and SQL Server
  rather than Postgres with fragments of MySQL; the exporter metrics the old
  queries read are not on it.
- `gcx dbo11y instances get -o json` drops `health.has_up`,
  `health.scrape_error`, `health.has_scrape_error`,
  `health.scrape_duration_seconds` and `health.has_scrape_duration`, and the
  table drops `Scrape error` and `Scrape duration`. They read
  `postgres_exporter` scrape metrics that the API path does not carry.
  `health.up` remains but now means "present in the Database Observability
  inventory", so it is true whenever the command succeeds; the table row is
  renamed from `Up` to `Reporting` and prints `yes`/`no` rather than
  `true`/`false`. The collector stops publishing an instance it cannot reach
  after about three minutes, so absence is the down signal.
- `gcx dbo11y instances get -o json` replaces top-level `connections[]` (rows
  of `{state, count}`), `longest_tx_seconds` and `has_longest_tx` with
  `sessions{total, max_connections, by_state{}, longest_transaction_seconds}`.
  `by_state` is a map keyed by state where `connections` was a list, and
  `max_connections` is new — counts were previously reported with nothing to
  compare them against.
- `gcx dbo11y instances get -o json` changes `wait_events[]`. Rows keep `type`
  and `event` and gain `wait_seconds` and `occurrences`; `count` is replaced
  by `waiting_sessions`. Two shifts matter for a script: `type` now holds the
  collector's categories (`IO Wait`, `Lock Wait`, `Network Wait`, …) where it
  held raw `pg_stat_activity` types (`IO`, `Lock`, `LWLock`, `Client`), and
  `waiting_sessions` is Postgres-only and appears only on rows that recorded
  measurable wait in the window, where `count` was always present. The
  categories are many-to-one over the raw types, so the old values cannot be
  reconstructed.
- `gcx dbo11y instances get -o json` changes what `top_queries[].rows_per_call`
  measures: rows **examined** per call, from the API's `rows_examined`, where
  it was rows **returned** per call from `pg_stat_statements`. The key and type
  are unchanged, so a script tracking it will see a step change rather than an
  error — on a sequential scan the two differ by orders of magnitude.
- `gcx dbo11y instances get --top 0` returns the API maximum of 100 statements
  rather than every one. The queries route caps `limit` at 100 and offers no
  pagination.
- `gcx dbo11y instances get --filter` accepts only `database`, `datname`,
  `schema`, `query_id` and `digest`; any other label, including `queryid` and
  `engine`, exits 2. The queries route ignores filters, so gcx applies them to
  the rows it gets back, which limits them to the fields those rows carry — and
  they apply after the API's top-100 ranking, so a quiet database outside it
  reports nothing.
- `gcx dbo11y instances` rejects two `=` filters on one label with exit 2 on
  both commands. The API keeps the first and drops the rest silently, so a
  result would otherwise read as though both had applied.
- `gcx dbo11y instances` reports `labels` without the keys it lifts into
  fields of their own. `service_name`, `service_namespace` and
  `deployment_environment` appear as `name`, `namespace` and `environment` and
  no longer appear in the map as well, which is how v1.2.0 reported them. They
  stay matchable by `--filter`.
- `gcx dbo11y instances list` orders rows by name then `server_id`, where it
  ordered by namespace then name. `--limit` clips after that ordering, so
  which rows survive the default limit of 50 changes.

### New commands and improvements

- `gcx dbo11y instances get` reports the instance's session state under
  `sessions`, where it is waiting under `wait_events` across every query, and
  `health.up` as presence in the inventory. `instances list` reports the
  collector's labels under `labels`, with `namespace` and `environment` lifted
  out of that map, and each instance's `server_id` — shown under `-o wide`,
  and accepted by `instances get` as well as the name.
- `--filter` keeps `!=`, `=~` and `!~` on both commands, as before. They are
  now applied differently: the API matches exact values only, so `=` is
  forwarded to it and the others are evaluated against its response, which
  means a request using one fetches the fleet and narrows it locally. An
  operator on a label the API matches but does not report — `dsn`, `job` and
  the `asserts_*`/`exported_*` families — is a usage error rather than a
  silently empty result; an exact match on those still works.
- `gcx dbo11y instances get` adds a RED rollup under `instance.metrics`, the
  statement's own SQL text, rows examined and a per-query error rate.
- `sessions` and `wait_events` are omitted rather than failing the command when
  a stack's plugin predates those routes, since stacks upgrade on their own
  schedule. The rest of the result still stands.

## v1.11.0 (2026-12-14)

### Breaking changes

- `gcx k6 load-tests create` with OAuth now sends its request to the k6 Cloud
  API (`https://api.k6.io` by default, or the stack's `providers.k6.api-domain`
  setting), with your k6 token. It used to go through the Grafana stack's k6
  plugin proxy. If your network only allows the Grafana stack, also allow the k6
  API domain. `gcx k6 schedules create` and `update` now reject invalid load
  test IDs, start times and recurrence or cron input before sending a request.
  (#1288)
- `gcx error-tracking` (experimental) uses Error Tracking's four statuses:
  `open`, `regressed`, `resolved` and `ignored`.
  `errors list --status unresolved` is gone; `errors list` now defaults to open
  and regressed, and `--status` repeats. `errors update` reopens an error with
  `--status open` instead of `unresolved`. `--from` now needs `--to`. (#1976)
- Invalid flag values now exit 2, the usage error code, instead of 1 in
  `gcx irm` alert group and incident filters (#1760), `gcx agento11y`, including
  `--limit` and `conversations list-annotations` (#2023), `gcx cloud login` and
  `gcx instrumentation check` (#1990), `gcx resources` with a bad `--limit` or a
  missing `--filename`, `gcx resources pull` with an empty `--path`,
  `gcx docs get`, and `gcx api` with a bad `--method` (#1986). Cancelling the
  grafana.com consent page in `gcx cloud login` now exits 5 instead of 1
  (#1986). Update scripts that check for exit 1.
- "No … found." notices from `gcx slo` and `gcx synthetic-monitoring` commands,
  including `checks timeline`, now go to stderr instead of stdout. (#1776,
  #1834)
- `gcx alert` and `gcx synthetic-monitoring` JSON output shows empty rule,
  instance, probe and check lists as `[]` instead of `null`. (#1989)
- `gcx resources list-types` now applies `--jq` and `--json`. It used to ignore
  them. (#2027)
- These inputs are now rejected: out-of-range timestamps and relative offsets
  (#1877), non-positive `gcx synthetic-monitoring` windows (#1990), a negative
  `--limit` in `gcx dashboards search` and `list-versions`, a non-positive
  `--concurrency` in `gcx dashboards snapshot`, NaN dashboard render times and
  fractional `gcx kg --since` day counts (#1986).

### New commands and improvements

- Add `gcx ext` extensions (experimental), installable third-party commands via go-plugin
- Add `gcx alert alertmanager-imports` (experimental) and import config from a datasource
- Add k6 Cloud API commands, incl. run diagnostics and metrics; run traces and artifacts are experimental
- Add Faro session recording list and export
- Add `--dropped-logs` (experimental) and Adaptive Logs sampling info to logs queries
- Add `--trace`/`--span` flags to find logs for a trace, and `--level` for patterns
- Add `--draft` to `dashboards create` and `--include-drafts` to list
- `dashboards create` and `update` use the manifest's `apiVersion` when the server serves it, and otherwise fall back to the preferred version with a warning; `dev import`, `dev generate` and `dev scaffold` use `dashboard.grafana.app/v2` (#2057)
- Pages (experimental): add `catalog list-versions` and copy speaker notes across stacks
- Fix Pages `speaker-notes get` and `update` with `--context` to use that stack's draft
- Fix `pages push` for large drafts and no-change push URLs
- Add explore links for postgres, mysql, influxdb and infinity queries
- Read SQL queries from files and stdin; describe SQL table constraints
- Add `--filter` and `--limit` to Athena discovery commands
- Honour `--limit` for SQL datasources; keep row limits on multiline ClickHouse
- Error tracking: upload bundles with source maps, wait on release names, show assignment changes
- Read cluster-scoped resource types
- Grant creator permissions when creating dashboards and folders
- Keep list metadata with `--jq`; warn about invalid `--json` field paths
- Spill agent output before the host truncates it
- Show the agent field-selection hint only for large output
- Add IRM escalation step and route position updates
- Fix oncall `resolution-notes list` with `--alert-group` and `--limit`
- Fix SLO status for grouped SLOs
- Fix `watchers` webhook version on updates; manage severity and limit
- Fix `login` to preserve stacks used by other contexts
- Fix login hanging when a pasted redirect URL fails token exchange
- Honour configured org across Grafana clients
- Fix Prometheus range query resolution and `+Inf`/`-Inf` decoding
- Fix `--insecure-log-http-payload` in the shared HTTP client
- Fix `panel-units` lint rule to accept Grafana custom units
- Retry transient "data source not found" in app o11y services list
- Fix state history read from annotations in alerts
- Add the `kg-tune-insights` skill for always-on insights; KG timeline fields in `inspect`
- Capture guessed commands and flags as `parse_error` telemetry events
- Remove experimental `synth suggestions list` command
- `resources pull datasources` keeps `basicAuthUser`, `withCredentials` and secure placeholders (#1814)
- `resources pull` and other local writes stay within the selected directory, refusing symlinks that lead outside it (#2069)
- Strip terminal escape sequences from log messages, and keep literal escape text escaped in log values (#2070)
- `install.sh` stops when no SHA-256 tool is available, instead of installing without verifying the checksum, and names the packages that provide one (#2068, #2079)
- Small correctness fixes across slo, synth, faro, alert, loki, irm, adaptive
- Update docs, skills and Kubernetes/Docker dependencies

### extsdk

- [extsdk] Add the Go extension SDK (experimental) for building gcx extensions with go-plugin
- [extsdk] Send stack requests from the gcx process via `ExperimentalDo` (experimental)


## v1.10.0 (2026-12-07)

### Breaking changes

- `gcx kg stats` no longer prints the top-level `insights.byName` map. It
  repeated the per-name counts that are already under each category. Read them
  from `insights.byCategory.<category>.byName` instead, for example
  `gcx kg stats --jq '.insights.byCategory[].byName'`. (#1941)
- `gcx kg suppressions upsert` now rejects unknown or mis-cased field names,
  such as `matchlabels` instead of `matchLabels`, and input with more than one
  YAML document. It used to drop those fields and upload the suppression
  without them. It also rejects a suppression with an empty `name` before it
  sends any request, including with `--dry-run`. Correct the field names
  (they are case-sensitive), split multi-document files, and give every
  suppression a `name`. (#1835)

### New commands and improvements

- **New:** `gcx org` commands to manage users, service accounts, and roles
- **New:** Error Tracking area (experimental) with an `error-tracking` skill
- **New:** `gcx assistant github-account` (experimental) links a GitHub account
- **New:** Pages (experimental): read/write speaker notes and copy a page across stacks
- **New:** `kg-tune-insights` skill for tuning Knowledge Graph insights
- **New:** Traces exceptions table for the Drilldown Exceptions tab
- **New:** SQL datasource query results render with `-o graph`
- **New:** `kg suppressions upsert` accepts `kg suppressions list -o yaml` output
- **Knowledge Graph fixes:**
  - `kg entities list` follows pages and suggests the right type
  - `kg stats` excludes catalog records from entity totals and breaks down insights by category
  - Empty drill-down config answers read as no configs
  - `suppressions upsert --dry-run` compares `managedBy`
  - `kg graph query` help states the 5-hop maximum
- **Pages fixes:**
  - Pulling a published page fetches its whole project
  - A draft that fails to start now archives its conversation
- **Other fixes:**
  - `login` refuses a Grafana token passed as the server URL
  - Database Observability reads native Alloy database identities
  - k6 keeps v6 run identities and results
  - Faro `create`/`update` accept the one-element list from `apps get`
  - Linter expands v2 dashboard variables in PromQL rules
- **Docs:** rebuilt architecture and CLI design guides, new guides for org users and service accounts, adaptive telemetry, and AI agent usage; user reference docs moved under `docs/sources`
- **Skills:** Packslip discovery metadata published for skills


## v1.9.1 (2026-11-26)

- `gcx api` can now stream server-sent event (SSE) responses.
- Sandbox: ship a pre-initialized gcx WebAssembly module for faster startup.
- Sandbox: each instance now gets its own random source.
- Smaller binary and faster startup: gcx no longer links the generated Grafana API client.


## v1.9.0 (2026-11-26)

### Breaking changes

- `gcx metrics adaptive rules delete` (and rule deletes through `gcx resources` for these kinds) now need the `adaptive-metrics-rules:write` scope. They used to need
  `adaptive-metrics-rules:delete`, which is no longer used. Grant `:write` to tokens that delete rules. `:write`
  also allows creating and updating rules. Custom Grafana roles that use the
  plugin proxy need `grafana-adaptive-metrics-app.rules:write`. (#1908)

### New commands and improvements

- **Adaptive Metrics:** rules and recommendations now use the v2 API
- **Adaptive Metrics:** new `gcx metrics adaptive metrics get` and `list` commands
- **Pages (experimental):** new `gcx pages` commands to build and publish Grafana Pages
- **Assistant:** new change-review `checks` and `stats` commands
- **Assistant:** investigation `pause`, `resume` and `mode` are deprecated
- **Assistant:** fix watcher updates when automatic recalibration is disabled
- **Agent Observability:** add human review queues, human evaluators, manual fixtures
- **IRM:** add team working hours for OnCall
- **IRM:** associate an OnCall page with an existing incident via `--incident-id`
- **SCIM:** manage sync settings, endpoint and users
- **Traces:** open the Traces Drilldown Exceptions tab from a query
- **Knowledge Graph:** accept `tenant/<name>` domains in entity and relationship writes
- **Config:** prefer `whoami` over `/bootdata` for stack namespace discovery
- **Config:** fail fast on unreachable `whoami` and cache non-cloud servers
- **Skills:** new `map-source-code` skill links services to their repositories
- **Skills:** new `grafana-pages` skill; updated `agento11y-instrument` guidance
- **Performance:** faster startup: leaner command tree build, no duplicate validation tree
- **Performance:** replace client-go's disk-cached discovery client with a smaller one
- **Licensing:** drop the AGPL-3.0 `grafana/grafana` apimachinery dependency
- **Docs:** new "Use gcx with agents" guide and permissions consistency sweep
- **Docs:** reorganised resource guides; "Assistant Watchers" renamed to "Watchers"


## v1.8.0 (2026-11-17)

### Breaking changes

- `gcx setup status` now reports a failed instrumentation check as unknown
  (`enabled: null`) instead of disabled. It exits 3 on authentication failures
  and 1 on other probe failures. It used to exit 4. The JSON document gains an
  optional `error` object. Update scripts that branch on exit 4 or on
  `enabled: false`. (#1699)
- `gcx logs metrics` with no time flags now runs an instant query. It returns
  one value per series. It used to run a range query over the last minute and
  return two points per series. Callers that sum the points now get the
  correct count, so their totals change. The `--share-link` URL now opens an
  instant query in Explore. (#1786)
- `gcx logs query` and `gcx datasources loki query` now reject a negative
  `--limit`. A negative value used to run with the Loki default line limit and
  exit 0. Remove the negative value from scripts. `--limit 0` still sends no
  limit. (#1404)
- `gcx api` now rejects an absolute URL as the path and exits 2. It used to
  join the URL to the configured Grafana host, which sent the request to a
  wrong address. Pass a path that is relative to the stack. (#1735)
- On Grafana Cloud targets, `gcx logs query`, `gcx logs metrics`, and the
  `gcx datasources loki` commands now estimate the cost of a Loki query before
  they run it. A query that is too expensive fails with a `Query blocked`
  error and exit 1. Narrow the selector or the time range, or pass `--force`.
  gcx enforces only a budget that your stack policy serves. Without a served
  policy, gcx logs what it would block and runs the query. Self-managed
  targets are not checked. (#1759)
- `gcx frontend apps create` and `update` now reject an unknown or misspelled
  field in a manifest, such as `allowedOrigins` instead of `corsOrigins`. They
  used to drop the field and report success. (#1758)
- `gcx irm` incident create now rejects a non-empty `spec.description`, and
  incident delete previews now fail with exit 4. The IRM API supports neither
  action. Both used to report success. (#1737, #1736)
- An explicit human-format `-o`, such as `-o yaml`, now overrides agent mode
  for errors. gcx prints the error on stderr. It no longer writes a
  `gcx.error` JSON document to stdout. (#1655)

### New commands and improvements

- Add `gcx annotations` commands to manage Grafana annotations.
- Add `gcx logs archive` commands (experimental).
- Add `gcx ml` commands for forecasts, holidays, and outlier detectors.
- Add `gcx profiles diff` to compare two profiles.
- Add `gcx resources search` for hybrid search (experimental).
- Add `--filename-by=title` to `gcx resources pull`.
- Add `--drilldown-link` to the Loki, Prometheus, Tempo, and Pyroscope queries.
- Add `gcx help exit-codes` help topic.
- Add Assistant usage views.
- Add native Windows installation and runtime support.
- Add `thresholds` upsert, delete, and update commands to the Knowledge Graph (KG).
- Add `--skip-promql-eval` to KG `prom-rules upsert`.
- Show write API availability in `gcx kg status`.
- Add Agent Observability model cards and `model-rates resolve`.
- Add rule actions to evaluators and `experiments list-filter-values`.
- Let `gcx synth checks test` target existing checks.
- Add OnCall personal notification rules, and align OnCall schemas.
- Fix Loki: send `queryType` instant for metric queries without a time range.
- Fix Loki: send `supportingQueryType` on `/api/ds/query` requests.
- Fix Loki: include total count in `query-patterns` JSON and YAML output.
- Fix Pyroscope: keep profile selection in pprof exports.
- Fix profiles: stop double-counting recursive CPU time.
- Fix profiles: report unsupported adaptive management.
- Fix Assistant: read investigation chats by engine.
- Fix Assistant: explain missing permissions on 403 errors.
- Fix Assistant: keep legacy conversation tool fields.
- Fix Agent Observability: always request a bounded page size.
- Fix Agent Observability: keep `execution_mode` and `filterable_tag_keys` on rules.
- Fix Agent Observability: explain a missing plugin.
- Fix Faro: resolve app arguments safely.
- Fix IRM: restore personal notification rules with user authentication.
- Fix SLO: update pushes without a UUID by resource name.
- Fix resources: skip unsupported provider list operations.
- Fix resources: keep dashboard schemas that convert successfully.
- Fix resources: show returned push identities on request.
- Fix dashboards: report actual snapshot image dimensions.
- Fix k6: keep configured run threshold options.
- Fix synthetic monitoring: keep `basicMetricsOnly` false on checks.
- Fix lint: resolve datasource variables before PromQL validation.
- Fix BigQuery: filterable metadata lists and clearer permission errors.
- Classify datasource proxy authentication failures.
- Record the last `gcx signup` step as `signup_stage` in anonymous usage statistics.
  gcx shows the one-time telemetry notice again to disclose the new field.
  A failed OAuth token exchange in `gcx login` or `gcx signup` now reports its HTTP status.
- Show API server warnings at the default verbosity.
- Keep angle-bracket placeholders in terminal `--help` output.
- Let `GCX_AUTO_APPROVE` unlock `thresholds update -f -`.
- Unify table output with shared adapters across many commands.
- Shorten plugin skill descriptions.
- Add the `Invocation.HomeFS` read-only home to the sandbox.
- Update to Go 1.27, and update Go dependencies and `golangci-lint`.
- Update Kubernetes dependencies, and the Docker base image digest.
- Add the Authentication and Permissions pages, and rewrite the README and guides.
- Add the installation docs for `asdf` and Windows.
- Propose organization access and SCIM commands in an RFC.

## v1.7.1 (2026-10-21)

- Build release binaries with Go 1.26.10 and update `golang.org/x/net` to
  v0.60.0, picking up standard library security fixes and five HTTP/2
  fixes (GO-2026-6603, -6610, -6611, -6612, -6617) (#1625)
- Fix the container image build, which stopped the v1.7.0 release before
  it published binaries or images (#1623)


## v1.7.0 (2026-10-20)

### Breaking changes

- Some failures now exit with different codes. HTTP 401/403 from product
  commands, Assistant helpers and `gcx api`, and missing Cloud or Synthetic
  Monitoring credentials exit 3 instead of 1. Unknown flags and missing or
  extra positional arguments exit 2 instead of 1. Error summaries use a fixed
  vocabulary (`Authentication failed`, `Authorization failed`,
  `Resource not found`, `Resource conflict`, `Invalid command usage`).
  Update scripts that branch on exit 1 or match the old error text. (#1483)
- Contact points, notification policies, templates and mute timings that gcx
  writes now stay editable in the Grafana UI by default. Pass
  `--allow-ui-updates=false` to keep them provisioned. Updating a contact
  point that is already provisioned requires `--allow-ui-updates=false`;
  without it Grafana rejects the update. Alert rules are unchanged. (#1553)
- `gcx synthetic-monitoring checks status` and `checks get --show-status` now
  read from the Synthetic Monitoring datasource and require Synthetic
  Monitoring app v1.64.0 or later. `SUCCESS` (JSON `success`) is now
  reachability over 3 hours instead of a 5-minute `probe_success` average, so
  some checks may change between `OK` and `FAILING`. `--datasource-uid` is
  hidden and ignored; it is still accepted, with a warning. (#1489)
- `gcx logs query` and `gcx datasources loki query` (including generic
  `datasources query` against Loki) now reject metric queries such as
  `rate(...)` in every output format, instead of printing metric values as
  log lines. Run metric queries with `gcx logs metrics`. (#1580)
- `gcx kg notifications upsert` now rejects unknown or misspelled fields, and
  input containing more than one YAML document. Both previously succeeded,
  dropping the unknown key or the extra documents. It now also accepts the
  output of `notifications get` and `list` directly. Correct field names in
  saved notification files before you upgrade. (#1571)

### New commands and improvements

- Add Assistant Watchers: inspect, export, create, update and lifecycle commands
- Watchers: run history, version restore, calibration and notification routing
- Add alerting time interval and template group workflows
- Add `kg` graph queries and threshold commands; deprecate legacy entity queries
- Improve `kg` graph query and meta schema help, with `--jq` examples
- Add `synthetic-monitoring suggestions list`
- Add CSV output (`-o csv`) for Prometheus, Loki, SQL, tabular, Cloud,
  search-metrics, Tempo and Pyroscope queries
- Add `datasources loki query-patterns` and `logs query-patterns`
- Render `-o graph` for Loki log queries as a log-volume histogram
- Describe the profiling workflow in `profiles` help
- Select the active context with the `GCX_CONTEXT` environment variable
- Detect Hermes Agent and OpenClaw to turn on agent mode
- Publish a container image to ghcr.io and Docker Hub, signed with keyless cosign
- Make SLO, Synthetic, Alerting, k6, Fleet, stack and telemetry tables consistent
- Fix decoding of SLOs that use grafanaQueries
- Fix `irm oncall schedules list-final-shifts` ignoring `--start`
- Fix OAuth login callback by using an OS-assigned port
- Fix config validation errors and legacy mTLS with env-only auth or tokens
- Fix Linux keychain prompting for unlock in headless sessions
- Fix instrumentation sending a Pyroscope URL ending in `/ingest`
- Sandbox recovers from a broken compilation cache and reports why
- Docs: CLI reference now ships with releases; added Grafana MCP comparison

## v1.6.0 (2026-10-13)

### Breaking changes

- Faro app writes now reject `spec.settings.geolocationLevel: region`.
  Change it to `subdivision` in saved manifests before you upgrade.
  This affects `gcx frontend apps` writes and resource pushes. Before this
  release, gcx ignored Faro app settings on writes, so `region` never took
  effect. Faro settings now reach the API. (#1444)
- `gcx datasources loki labels` and `gcx logs labels` now reject stray
  positional arguments. They also reject an explicit empty `--query` or
  `--label`. Omit these flags for an unscoped label list. Give each flag
  a nonempty value when you use it. (#1325)

### New commands and improvements

- Add `gcx signup` to create a Grafana Cloud account and save its first
  connection. Complete account setup in the browser. If the connection
  fails after signup, finish it with `gcx login`. (#1383)
- Let `gcx login --cloud --oauth` open the stack chooser when no server
  is set. Browser cancellation now exits with code 5. On macOS, the
  terminal watcher uses its own device, so SSH paste works. (#1383)
- Add `gcx docs` commands to search and read Grafana product docs.
  (#1234)
- Add `gcx alert routing-trees` commands to manage native alert routing
  trees. (#1472)
- Add experimental `gcx profiles query-anomalies` and
  `gcx datasources pyroscope query-anomalies` commands. Their flags and
  output may change. (#1435)
- Add `--query` to scope Loki label and value lists. (#1325)
- Add `--dry-run` to Synthetic Monitoring check create and update.
  (#1429)
- Add an experimental Go sandbox module that runs gcx as WebAssembly.
  Reduce its build size and startup time. (#1440)
- Keep resource manager identity stable across gcx upgrades. Resolve
  resource selectors with dotted API groups. (#1537, #1441)
- Correct Faro app settings writes. Preserve labels and mobile
  classification on create. Report truncated lists and accept app names
  in get. (#1444, #1390, #1445)
- Read service map metadata correctly. Fix the SLO server interval
  example. Scope k6 load tests to the selected project. (#1457, #1452,
  #1450)
- Name missing permissions in Faro proxy errors. Show native alert rule
  selectors in help. Recover after concurrent config writes. (#1518,
  #1458, #1485)
- Detect Codex, Gemini, and other agent hosts. Let
  `GCX_AGENT_SPILL_BYTES=0` disable output spilling. (#1461, #1439)
- Update docs, security reporting guidance, and on-call command
  discovery. (#1520, #1206, #1305)

## v1.5.0 (2026-10-05)

## Breaking changes: Cloud stack creation

- `gcx cloud stacks create` now requires `--org <org-slug>`, including
  dry runs. The Cloud API validates access to the selected organisation.
- Successful creation defaults to YAML and returns only `name`, `orgSlug`,
  `slug`, `status`, and `url` in every output format. Use 
  `gcx cloud stacks get <slug> -o json` for full details. Dry runs still
  return a request preview.
- Creation trims whitespace around `--org` and `--name`; stack slugs retain
  strict lowercase-alphanumeric validation. Blank values are rejected.

Update scripts before upgrading:

```sh
# Add the explicit destination organisation to existing create commands.
gcx cloud stacks create --org example-org --name demo --slug demo --region us --dry-run

# After creation, retrieve fields omitted from the concise result.
gcx cloud stacks get demo -o json
```

## Cloud organisation discovery and creation

- Add `gcx cloud orgs list` to show organisation slugs and membership roles
  for the signed-in user.
  - Fresh Cloud OAuth logins request `profile`. Rerun `gcx cloud login` if
  your saved login lacks that scope. 
- Allow two minutes for stack creation. If it times out, check
  `gcx cloud stacks get <slug>` with the same config/context before retrying:
  the stack may already exist or still be provisioning.
- Reject blank organisation values in `cloud stacks list`; that command
  already required `--org` before this release.

## Other improvements

- Preserve Synthetic Monitoring `spec.folderUid` in check manifests,
  responses, and resource workflows. Omit it to retain the assignment;
  supply an empty string to clear it.
- Explain how `--since` or `--from`/`--to` can speed up trace-ID lookup.
  Use the correct time range; one that excludes the trace returns not found.
- Show an Interactive Learning link after text-mode login when the
  Pathfinder plugin is installed and enabled. JSON/YAML output is unchanged.
- Add a contributor RFC for unified alerting resource workflows; it does
  not introduce a new runtime alerting API.

## v1.4.0 (2026-10-02)

**Metrics and traces**
- Add `gcx metrics search metric-names/label-names/label-values` and
  `gcx datasources prometheus search-metric-names/search-label-names/search-label-values`,
  backed by the experimental Prometheus/Mimir search API (#1374)
- Add experimental TraceByID options to `gcx traces get` and
  `gcx datasources tempo get`: `--filter` keeps the spans that match a TraceQL
  spanset expression, shaped by `--keep-hierarchy`, `--match-depth` and
  `--ancestor-depth`; `--prune` (with `--prune-group-by`, `--prune-min-spans`,
  `--prune-max-parent-depth`) collapses repeated sibling spans. Both are off
  unless set, and aim at shrinking large traces before `--llm` analysis (#1250)

**Authentication and configuration**
- Add Basic authentication to `gcx login` (#1389)
- List the available contexts when the requested context is not found (#1210)

**Agent Observability**
- Add `gcx agento11y model-rates` to set your own negotiated model prices (#1377)

**Synthetic Monitoring and IRM**
- Add `gcx synthetic-monitoring queries list/get` for named queries (#1373)
- Manage IRM OnCall integration alert templates and maintenance mode (#1188)

**Application Observability**
- Add `gcx appo11y operations list/get` (#1334)
- Show service metadata, Explore links and Knowledge Graph data for services
  (#1330, #1333)
- Resolve scoped Knowledge Graph services by their exact name (#1384)

**Security and debugging**
- `--insecure-log-http-payload` dumps now run at the innermost transport layer
  and show every header that reaches the wire, including the OAuth bearer
  token. They also show the OAuth token refresh exchange, which carries the
  refresh token and the rotated token pair. Treat captured debug logs as
  secrets (#1190)
- Label the dumps `http request dump` and `http response dump`, include
  `Content-Length` and `Accept-Encoding` in request dumps, report why a dump
  failed, and document that dumps log at Debug level (`-vvv`) (#1190)

**Docs and internals**
- Add guides for managing resources and diagnosing missing telemetry
  (#1413, #1368)
- Clarify the MkDocs setup and fix broken links (#1378, #1417)
- Move Knowledge Graph transport into a shared internal client (#1331, #1332)

## v1.3.1 (2026-09-22)

**Synthetic Monitoring**
- Add ad hoc check execution with result polling (#1311)
- Add named backend datasource queries (#1307)
- Add optional script decoding for browser and scripted checks (#1309)

**Datasources and queries**
- Add StarTree Pinot datasource queries (#1255)
- Add Frontend Observability session retrieval (#1257)
- Preserve datasource plugin types in list and resource responses (#1356)

**Dashboards, Assistant, and Agent Observability**
- Add a render timeout option to dashboard snapshots (#1355)
- Add optional artifact downloads to experiment pulls (#1321)
- Read legacy, AI SDK, and shared Assistant transcripts (#1369)

**Application Observability**
- Require App Observability activation for service commands (#1329)

**SLO, Fleet, and skills**
- Move SLO definitions and reports to declarative adapters (#1342)
- Use `gcx resources push` and `pull` for new SLO workflows. Generic push
  matches natural keys. Deprecated SLO wrappers match UUIDs only (#1342)
- Show Fleet collector health attributes and timestamps (#1352)
- Reconcile installed skills with a release lifecycle catalog (#1339)

**Security and telemetry**
- Stop OAuth before network use when the credential store is not writable (#1313)
- Add the human or agent execution mode to the user agent (#1336)

**Other**
- Migrate Knowledge Graph, Alerting, and Agent Observability tables to shared
  codecs (#1345, #1346, #1347)
- Update Go and Kubernetes dependencies (#915, #798)
- Improve release, review, and ownership workflows (#1341, #1306, #1350,
  #1317, #1314)

## v1.3.0 (2026-09-13)

**Breaking changes**
- Credential storage now fails closed when the OS keychain is unavailable, instead of writing to the config file in plaintext with a warning. You will now see a `Keychain unavailable` error in this scenario. A locked, as opposed to absent, keychain already failed closed and is unchanged. Set `GCX_KEYCHAIN=off` to opt in to a plaintext write. (#1271)
- Fleet Management permissions have changed: A grafana.com Cloud Access Policy token is no longer needed for interacting with `gcx fleet`. gcx will need `write` permissions when using the OAuth flow for all `gcx fleet` commands. Users will need `grafana-collector-app:read` for named routes, and wildcard routes need the Admin role or `grafana-collector-app:admin`, including some read-only commands such as `tenant get-limits`. (#1261)
- `gcx synthetic-monitoring probes deploy` emits different manifests, and the probe token is now provided through a Kubernetes Secret, defined by the `SM_AGENT_API_TOKEN` environment variable. To use this, regenerate the manifests and update anything that read the token out of the Deployment arguments before applying. Using `--token` still works but it is deprecated and hidden from help (#1262)
- `gcx synthetic-monitoring probes reset-token` now returns the new token value instead of just confirming the reset. The value is in `gcx.synth.probe_token_reset`. Anything parsing the previous result shape needs updating (#1262)
- `gcx irm oncall schedules list-final-shifts` takes a `--timezone` flag and sends the timezone of the schedule, rather than the host. Without the `--timezone` flag it now uses the schedule's timezone, falling back to UTC with a warning if the schedule does not have a timezone set. (#1187)

**Datasources and queries**
- Add BigQuery, MSSQL, and OpenSearch datasource support (#1106, #1059, #1252)
- Add `gcx profiles series` for series discovery (#1086)
- Add `-o dot` call-graph output to `gcx profiles query` (#1122)
- Add the experimental `gcx traces baseline` command (#1168)
- Require an Explore link on every query command (#1134)

**Alerting and IRM**
- Add `gcx alert state-history` and notification history (#1296, #1258)
- Add `gcx irm incidents update`, and honour incident severity (#1191)
- Let a discovery command list its own catalog (#1193)
- `alert-groups list --limit 0` now returns every alert group (#1213)

**Configuration and credentials**
- Add the trusted `credentials.keychain` policy (#1266)
- Add `GCX_KEYCHAIN` to disable the OS credential store (#1242)
- Make configuration load and write parameters explicit (#1272)

**Agent Observability and Instrumentation**
- Add `gcx agento11y experiments pull` for experiment bundles (#1267)
- Add `gcx agento11y rules list-scores` for online scores (#1226)
- Add `--fix-plan` to `gcx instrumentation check` (#1115)

**Telemetry**
- Break down `api` command usage by route, method, and type (#1094)
- Report HTTP status, Kubernetes reason, and authentication method (#1118)
- Report a canceled invocation with the outcome `canceled` (#1109)

**Fixes**
- `create -f` and `update -f` accept the K8s envelope that gcx itself prints, instead of discarding every field of the file (#1187)
- `--jq` now works together with `-o agents` (#1287)
- Normalize unstructured jq numbers (#1235)
- Faro sends `extraLogLabels` under the `label` field (#1238)
- Browser checks keep their notification channels (#1299)

**Other**
- Render provider tables with one generic codec (#1274, #1285, #1286, #1289)
- Add declarative provider registration machinery (#931)
- Set the manager identity from the gcx version (#1166)
- Enforce the command naming conventions in CI (#1243)
- Upgrade the Bubble Tea stack to v2 (#1253)
- Refine the Grafana investigation skill (#1279, #1292)
- Define how to mark an experimental command (#1220)
- Update CONTRIBUTING, and add skill references (#1304, #1280)

## v1.2.0 (2026-08-25)

**Breaking changes**
- A locked OS keychain is now its own fatal failure class (`Keychain locked`). gcx stops credential-consuming commands instead of falling back to a plaintext write, and the error explains how to unlock the keychain for the session (#1142)
- Remove the broken `gcx assistant dashboard` subcommand (#1230)

**New features**
- Add the Database Observability provider: `gcx dbo11y instances list` and `gcx dbo11y instances get <name>` (#1199)

**Fixes**
- Remove the duplicated `--agent-id` default from assistant help text (#1232)

**Other**
- Add keychain setup and troubleshooting reference docs (#1142)
- Teach the `add-datasource` skill the shared raw-SQL contract (#1227)
- Bump `create-github-app-token` to 0.3.1 and tune the CI review process (#1236, #1217)


## v1.1.1 (2026-08-24)

**Datasources**
- Add support for the MySQL and Postgres datasources (#970, #969)
- Add support for the Elasticsearch datasource (#971)
- Add support for Azure Monitor and Google Cloud Monitoring (#965, #974)
- Restructure the generic query router to keep it simple (#1141)
- Add the experimental `gcx traces diff` command (#1165)

**Providers**
- Add notification commands to the knowledge graph provider (#1077)
- Add `gcx irm incidents get-pir` for post-incident reviews (#1163)
- Report `otlpIngestEndpointURL` from frontend applications (#1223)

**Login and configuration**
- Add `--oauth-manual` for hosts without a reachable callback (#1136)
- Let environment credentials override a keychain failure (#1066)
- Scope `gcx config check` to one explicit context (#1155)

**Fixes**
- Include `otlp_url` and `otlp_username` in the cluster configuration (#1198)
- Correct the order of dashboards in the output (#1201)

**Performance**
- Build the discovery registry one time (#925)
- Limit the parallel fan-out in resource commands (#925)

**Other**
- Detect the pi coding agent harness for agent mode (#1208)
- Report the batch resource volume as size buckets (#1108)
- Add a Grafana version support policy to the documentation (#1197)
- Regenerate the command line interface reference (#1224)

- irm: `gcx irm oncall alert-groups list --limit 0` returns every matching alert group instead of stopping at 1000, and `--limit N` above 1000 is honored (#1157).
- instrumentation: app and service writes (`clusters apps configure`/`remove`, `services include`/`exclude`/`clear`) no longer fail with `otlp_url is required`.
## v1.1.0 (2026-08-14)

**Breaking changes**
- `gcx agento11y collections add-conversations` and `gcx agento11y collections remove-conversation` emit `type: gcx.agento11y.collection_membership` instead of `gcx.aio11y.collection_membership`. `schema_version` stays `1`. No fields changed. Scripts that read `type` must accept the new value.

**New features**
- Add `gcx profiles data-range` for Pyroscope ingestion health.
- Add the same `data-range` command under `gcx datasources pyroscope`.
- Add `gcx instrumentation explain` and `list-explanations` for the finding explanations that ship with `otel-checker` (now v0.3.1).
- Add an `EXPLAIN_ID` column to `gcx instrumentation check` table output, and an `explain_id` field to its JSON output. Pass the value to `gcx instrumentation explain`.
- Add `gcx assistant investigations list-evidence`.
- Show the chat ID next to the investigation ID in `investigations get`.
- Keep full v2 investigation summaries and totals in list output.
- Filter IRM alert groups by escalation chain and by date window.
- Add agent support to `gcx metrics list-names`.
- Add agent support to metrics label matching.

**Improvements**
- Check contexts concurrently in `gcx config check`.
- Record `target_kind` in usage telemetry events.

**Fixes**
- Make `gcx dev serve` exit on Ctrl-C.
- Set `AllowsEdits` so gcx-managed dashboards stay editable in the UI.
- Keep `configType` in Fleet so OTel pipelines round-trip.
- Support UTF-8 label names in profiles.
- Match experiment report types and trial counts to the API.
- Send guard redaction config as `redact` with `{id, regex}`.
- Drop `rule_id` from the rules update PATCH body.
- Handle an unavailable keychain safely during verification.

**Internal**
- Rename the `aio11y` Go package to `agento11y`.
- Add the `integrate-with-gcx` and `review-pr` contributor skills.
- Add a command naming conventions guide.
- Restructure the Grafana Cloud documentation.
- Pin `GCX_AGENT_MODE=false` for the test tasks.
- Add data sources code owners for `internal/datasources`.

## v1.0.0 (2026-07-28)

### Features

- alert: add ruler subtree for datasource-managed rule writes
- kg: add `entities correlate` to resolve entities from alert labels
- kg: add entity quality reports (`kg quality`), folded into `kg diagnose`

### Fixes

- alert: make GMA alert rules modifiable via the resources tier
- cloud: drop status/createdAt/updatedAt from stack regions output
- aio11y: point plugin id at renamed grafana-agento11y-app

### Docs

- GA: remove public preview warnings, add GA notes across docs and README
- skills: harden agento11y-instrument and agento11y-prod-setup guidance
- stop prescribing Editor/Admin for service-account tokens; installation fixes

## v0.6.0 (2026-07-24)

### Breaking changes

- Naming convergence: verb-first subcommand renames across all providers
  (e.g. `versions`→`list-versions`, `create`→`upsert`, `summary`→`stats`)
- Config split into separate stacks, cloud entries, and contexts (auto-migrates)
- Agent output contract: one JSON document per finite command
- Profiles: `profile-types` renamed to `list-profile-types` at both mounts
- Alert: dropped `create`/`update`/`apply` aliases from templates `upsert`

### Features

- Telemetry: first-run notice and default-on anonymous usage stats
- Output: list truncation contract with honest caps and agent-legible metadata
- aio11y: experiments v2 shapes and commands, plus conversation annotations
- kg: `--dry-run` for model-rules and prom-rules upsert
- Profiles: time-range flags for `labels` and `list-profile-types`

### Fixes

- Cloud: stop misreporting invalid stack slugs as "slug already taken"
- appo11y: honor `--config` across the direct command tree
- aio11y: honor `--config` in direct agento11y CRUD commands
- irm: decode expanded webhook integration filters

### Docs

- Added anonymous usage statistics page; fixed usage-stats command examples

## v0.5.0 (2026-07-21)

- Register the Assistant as a first-class provider, moving `mcp-servers` into the resources pipeline
- **Breaking:** rename the `aio11y` command tree and skills to `agento11y`
- **Breaking:** rename the `agento11y-eval-starter` skill to `agento11y-test-starter`
- Add `agento11y-instrument` skill (setup → instrument → verify loop)
- Add `agento11y-prod-setup` skill for production evals and guards
- Bundle the `agento11y-test-starter` starter skill
- **Breaking:** remove the `explore-datasources` skill
- Retune skill descriptions and fix API drift in aio11y, SLO, and Synthetics guidance
- Export anonymous usage events as flat JSON over HTTP when telemetry is enabled
- Add profiles span and trace selectors; include trace IDs in exemplars
- Fix profiles `--top` totals to exclude the pre-window boundary point
- Add KG `prom-rules schema` command and `--dry-run` to suppressions create
- Route KG write API through the Asserts plugin proxy
- Fix KG entity/relationship deletes to use the collection-path API
- Support Dashboard V2 in the resource linter
- Descend into single-key list envelopes for `--json` discovery and selection
- Include an output-shape hint in `--jq` runtime errors
- Request full cloud scopes in the `login cloud` followup flow
- Derive SDK imports for generated `dev import` code from actual usage
- Disclose per-product Grafana Cloud costs in docs and help text
- Clarify gcx works with OSS and Enterprise, not just Cloud
- Mark the traces `--llm` flag experimental and document its Accept header


## v0.4.4 (2026-07-10)

- Add full CRUD lifecycle for datasources (create, update, delete, health, schemas)
- Add `--name` filter to `datasources list`
- Parallelize per-plugin-group datasource list fetch for speed
- Add CRUD verbs and discovery for IRM OnCall resources
- Fix IRM build break from a semantic merge conflict
- Add OAuth login flow for `gcx cloud login` (grafana.com), marked experimental
- Expand OAuth scopes; drop k6 from write scopes; fix login help text/doc links
- Add anonymous usage stats core library (telemetry, not yet wired in)
- Add fail-safe client-side dry-run for APIs that ignore `dryRun`
- Add metrics cardinality analysis commands
- Add filter, group-by, and label discovery to appo11y services commands
- Add `assistant mcp-servers` command group
- Add knowledge graph entity & relationship write commands (gated, experimental)
- Add `x-client-id` header to Synthetic Monitoring requests
- Fix logs: distinguish structured metadata from indexed stream labels
- Skip `/bootdata` namespace validation when stack-id is set (faster config load)
- Dedupe HTTP client construction/error parsing across providers
- Dedupe Prometheus/Loki/CloudWatch onto shared query transport
- Dedupe aio11y marshal/status-check/decode pattern
- Dedupe datasources config-loading boilerplate
- Add drift check ensuring bundled skills match real gcx commands
- Switch lint to Go module mode, dropping the `vendor/` requirement
- Update Go dependencies
- Fix docs links in README, CLI help text, and OAuth login docs
- Use main branch for deploy previews; update SM CODEOWNERS


## v0.4.3 (2026-07-01)

- Query: fall back to `/api/ds/query` on any non-200 from the k8s query API
- Pyroscope: default the metrics query step from the datasource config
- Knowledge Graph: apply the selected time range to entity scopes lookup
- Agent mode: mark cloud-only commands via new `agent.availability` annotation
- Windows: open OAuth browser via `explorer.exe` so the login URL survives
- CI: auto-publish the Homebrew formula and drop dead docs jobs


## v0.4.2 (2026-06-29)

- Add Athena datasource provider (query, list catalogs/databases/tables, describe-table)
- Introduce shared SQL query package, refactoring ClickHouse onto it
- Synthetic Monitoring now syncs via a Grafana datasource proxy client
- Set X-Grafana-Caller-Id header on all datasource queries
- Refine output formatting (format and jq handling)
- Remove obsolete publish-technical-documentation workflows


## v0.4.1 (2026-06-23)

- **Breaking:** `--log-http-payload` has been renamed to `--insecure-log-http-payload`. The old flag name now exits with an error naming the replacement. Payload-dump behavior is unchanged — credentials, cookies, OAuth refresh tokens, and request bodies still appear in the dump when the flag is set. A startup warning is now printed to stderr when the flag is active.
- **Breaking:** `gcx dev serve --address` now defaults to `127.0.0.1` (loopback) instead of `0.0.0.0`. Users who need LAN or remote access should pass `--address 0.0.0.0` explicitly. The WebSocket livereload endpoint now rejects cross-origin requests from hosts other than `localhost`, `127.0.0.1`, `[::1]`, or the configured listen address.
- **Soft-breaking:** Custom Rego rules loaded via `gcx dev lint --rules` can no longer call `http.send`, any `net.*` builtin, or `opa.runtime`. No flag is provided to re-enable them. Bundled rules are unaffected.
- Added `--jq` for inline JSON transformation and improved agent-mode hints.
- Added OAuth login support for agent and non-interactive workflows.
- Improved config performance with lazy keychain checks and StackID caching.
- Moved stack management under the `gcx cloud stacks` command group.
- Added App O11y service list, get, map, and operation breakdown commands.
- Added Instrumentation Hub `gcx instrumentation check` diagnostics.
- Expanded Assistant investigations with Lodestone v2 capability detection.
- Expanded Knowledge Graph diagnose, meta metrics, and model-rules support.
- Improved IRM incident filtering, paging, and OnCall escalation output.
- Added metrics instant-query timestamps and richer Tempo tag-value output.
- Hardened local debug surfaces and JSON error output for agent workflows.

## v0.4.0 (2026-06-02)

- Added `gcx assistant conversation list` and `gcx assistant conversation get` to inspect Assistant conversations and transcripts.
- Added support for continuing accessible non-CLI Assistant conversations by context ID, with a warning when the source is not CLI.
- Added automatic migration of token-shaped config secrets into the OS keychain, with plaintext fallback when the keychain is unavailable.
- **Breaking**: renamed `gcx kg rules` to `gcx kg prom-rules` to align with `model-rules` and `relabel-rules`.
- Added read-only `gcx kg relabel-rules get` for prologue, epilogue, and generated rule groups.
- Fixed `kg diagnose` verdicts so failing checks no longer report a healthy service, and reclassify scoped no-data checks as label-scope warnings when unscoped data exists.
- Shared Grafana datasource query transport and dataframe wire types across ClickHouse, InfluxDB, and Infinity clients.
- Hardened Claude GitHub Actions secret handling by scoping Vault outputs and restricting `@claude` triggers to trusted repository associations.
- Improved agent guidance for dashboard workflows and Tempo trace analysis, including recommending `gcx traces get --llm -o json` for full-trace analysis.
- Removed several small direct dependencies in favor of internal implementations.

## v0.3.0 (2026-05-26)

- Added ClickHouse, CloudWatch, and Infinity datasource providers.
- Added richer IRM OnCall alert groups and SRE triage tooling.
- Added a create-dashboard skill and dashboard list --limit flag.
- Improved KG diagnosis for trace propagation and split environments.
- Fixed KG rule list/get/delete calls to match the backend API.
- Added dual k6 client support for OAuth and service-account tokens.
- Fixed k6 provider support for OAuth login.
- Made aio11y experiment cancellation require confirmation.
- Warn when API responses return HTML instead of JSON.
- Exit cleanly on Ctrl+C without noisy errors.
- Normalized dashboard snapshot time ranges.
- Removed target-valid-logql rule to restore go install compatibility.
- Updated login help and Homebrew publishing.

## v0.2.16 (2026-05-20)

- Add `aio11y experiments` command group for managing evaluation experiments
- Add `aio11y guards` subcommand for managing hook rules
- Fix `kg insights` chart and sources request/response schemas
- Fix `k6` token piping warning to reference the correct command
- Centralize signal command wiring across metrics, logs, traces, and profiles
- Consolidate error types into `internal/gcxerrors`, removing `fail` shims
- Surface `diagnose-entity-graph` and document how skills get invoked
- Mint Homebrew tap App token via broker in release workflow
- Replace Dependabot with Renovate for dependency updates
- Update Go module dependencies


## v0.2.15 (2026-05-18)

- **New**: `gcx instrumentation` command tree — clusters, services, setup, status
- **New**: InfluxDB datasource provider
- **New**: `gcx irm incidents contexts list` command
- **New**: Knowledge Graph `diagnose` command
- Profiles query: add `--profile-id` and `--stacktrace-selector` flags
- Profiles query: add pprof output format
- Profiles query: hint at `profile-types` command in `--profile-type` help
- **Breaking**: rename `kg health` to `kg summary` with restructured output
- **Breaking**: remove duplicate `kg scopes` command (use `kg entities scopes`)
- **Breaking**: remove UI-centric `kg insights` query/summary/graph commands
- **Breaking**: move `cypher` under `kg entities cypher`
- **Breaking**: unify insight filtering under `kg entities list --insight`
- Surface propagated assertions in `kg entities list`
- Add insight filter flags to `kg entities inspect`
- Improve `kg entities` help text and surface scope props in schema
- Fix `kg insights search` endpoint to `/v1/assertions/search`
- Fix `config use-context` to write to the right file when a local `.gcx.yaml` is loaded
- Fix `login` to derive context name from `--server` when no name is given
- Fix datasource kind normalization to recognize Prometheus flavor plugins
- Eliminate redundant datasource GET after auto-discovery
- Include valid values in enum-shaped error messages
- Remove superseded `gcx setup instrumentation` subtree
- Refactor pyroscope query to use Options pattern
- Docs: document `--time` flag for instant queries on `explore-datasources`
- Docs: add manifest examples to `gcx irm incidents create`
- Docs: move mounting docs to public documentation; fix broken anchor
- Add CODEOWNERS with product team co-ownership
- Add docs sync to the website repo on merge to main


## v0.2.14 (2026-05-08)

- **New**: Instrumentation Hub provider package with full CRUD, RMW, and
  Helm formatter support
- **New**: Alert provisioning CRUD — contact-points, mute-timings,
  notification-policies, and templates
- **New**: AI Observability saved-conversations and collections commands
- **New**: `gcx version` structured subcommand with machine-readable output
- **New**: `gcx assistant dashboard` subcommand; fix `--agent-id` flag
- **New**: Login accepts `--org-id` to configure organization ID
- Knowledge Graph entities list now supports pagination
- Knowledge Graph inspect drops hardcoded filters for raw, agent-friendly output
- Agents codec with temp-file spill for token-efficient agent output
- Log failed agent invocations to disk for capability-gap analysis
- Fix exit codes: usage errors emit 2, partial failures emit 4
- `stacks delete`: rename `--yes` to `--force`; respect agent mode
- Migrate all provider delete commands to consistent `ConfirmDestructive`
- Fix non-interactive confirmation bypass for metrics adaptive and alert
- Config check now classifies `.grafana.com` hosts and stack-id as Cloud
- Login now suggests running `config check` after successful login
- Fix IRM incident URL template to use correct OnCall plugin slug
- Dev import: register v1 converters for Folder and Dashboard resources
- `--json list` field discovery now returns all nested paths recursively (previously limited to top-level + one level of `spec.*`). Users relying on `gcx resources get --json list` or `gcx resources schemas --json list` will see a larger field set.


## v0.2.13 (2026-05-06)

**Note**: This release includes two important bugfixes 

- Fix `--dry-run` not being honored in resource delete operations. [PR #643](https://github.com/grafana/gcx/pull/643).
- Fix `--context` flag not applied across all CRUD adapter operations. [PR #625](https://github.com/grafana/gcx/pull/625).

Update to this version to avoid unintended operations on your Grafana Cloud stack.

---

Other changes in this release:

- Add `gcx stacks` commands: list, get, create, update, delete, regions
- Rename `synth` provider to `synthetic-monitoring`
- Render trace trees as a formatted table in `gcx traces get`
- Add RCA Workbench deep link to `gcx kg entities inspect`
- Consolidate Knowledge Graph insights filtering into `kg entities list`
- Prevent env var secrets from being written to the config file
- Handle read-only files gracefully during skill updates
- Update agent skills to remove common usage errors
- Bump Go module and GitHub Actions dependencies



## v0.2.12 (2026-05-04)

- **Dashboards**: new CRUD, search, and version history provider
- **Dashboards**: dev server syncs variable params to URL and restores on refresh
- **Knowledge Graph**: add `suppressions list` and `suppressions delete` commands
- **Knowledge Graph**: fix suppressions overwrite bug
- **Knowledge Graph**: replace `kg inspect` with `entities inspect` (LLM summary)
- **Knowledge Graph**: align all kg commands to `[noun] [verb]` format
- **Knowledge Graph**: improve `entities list` usability
- **Login**: support custom OAuth callback port via `--callback-port`
- **Login**: bind OAuth callback port before opening browser to avoid race
- **Login**: step-aware errors during connectivity validation
- **Profiles**: add exemplars support (`exemplars profile` and `exemplars span`)
- **Datasources**: add Grafana Explore share links for query results
- **Notifications**: alert users when a new gcx version is available
- **Skills**: notify users when installed skills have updates
- **Assistant**: gracefully block commands on self-hosted Grafana instances
- **Linter**: detect missing title/description on panels in collapsed rows
- **Tooling**: replace devbox with mise for dev environment setup


## v0.2.11 (2026-04-29)

- Add mTLS client certificate authentication for config and login (Teleport)
- Add `kg describe` command for schema, scopes, and telemetry configs
- Add `skills update` command to update existing installed skills
- Fix metrics default view to be usable out of the box
- Fix synthetic monitoring to surface required scopes on register/install failure
- Fix grafana-com instance selector regression
- Fix `config set/unset` to resolve bare paths against the current context
- Fix front matter in the debug-with-grafana skill
- Update README with sigil/aio11y rename and restored Compatibility section
- Update Go dependencies, GitHub Actions, and MySQL Docker tag to v9.7
- Remove PyPI publishing job from release CI

## v0.2.10 (2026-04-23)

- Replace Homebrew binary cask with source formula for Gatekeeper-free macOS installs
- Add automated workflow to publish Homebrew formula on release
- Update installation docs and README with new Homebrew instructions


## v0.2.9 (2026-04-23)

- Consolidated `gcx auth` and `gcx config` into a unified `gcx login` command
- Renamed `gcx sigil` command and provider to `gcx aio11y` (AI Observability)
- Fixed `gcx irm` to pass `--max-age` filter through to the OnCall backend
- Added PyPI publishing to the release workflow
- Bumped Claude plugin version automatically on release
- Added Grafana Cloud API tiers architectural overview to the docs
- Added compatibility matrix to the README


## v0.2.8 (2026-04-20)

- Rename `gcx sigil` command and provider to `gcx aio11y` (AI Observability)
- Fix OAuth refresh lockout when running multiple gcx invocations concurrently
- Improve typed API error handling for datasource queries
- Rename OnCall/Incidents references to IRM across docs and CLI
- Default SLO definitions list limit to all results
- Add Homebrew installation support with docs
- Allow login through grafana.com/launch
- Unified CLI UX consistency pass across commands
- Reorganise and clean up README
- Add DatasourceProvider interface and plugin system for datasources
- Add billing subtree and generic series leaf to metrics
- Add --from/--to time range flags to all kg commands
- Validate kg --scope flag values against known scopes
- Remove redundant kg search entities command
- Filter incidents by tags and from/to time range
- Add fleet auth error scopes suggestion
- Add sigil skill to claude-plugin
- Guide agents to use Grafana Assistant for reasoning tasks
- Recognise OPENCODE as an agent mode
- Bump Kubernetes dependencies to v0.35.4 and Docker deps
- Update anthropics/claude-code-action workflow digest


## v0.2.7 (2026-04-15)



- Default `gcx slo definitions list --limit` to 0 (print all SLOs); raise agent `token_cost` to medium with hint to use `--limit` when narrowing output
- Consolidate OnCall + Incidents under unified `irm` provider
- Add adaptive metrics segments and exemptions commands
- Adopt server-side pagination for list commands
- Auto-discover Synthetic Monitoring URL from plugin settings
- Improve skills list output, add installed status, single-skill install
- Fix adaptive telemetry auth when using OAuth for Grafana
- Suggest `stacks:read` scope on cloud stack lookup 403
- Update OAuth coverage warning to remove incidents/oncall
- Align assistant SSE HTTP client timeout with `--timeout` flag
- Fix `gcx dev serve` not exiting on Ctrl+C
- Fix watcher error channel handling
- Trim Knowledge Graph CLI surface and typed resources
- Add marketing bento-box slide with verified CLI commands
- Upgrade ASCII logo to ANSI Shadow font
- Use "k6" instead of "K6" in UI text
- Restructure README for better narrative flow
- Dependency updates (Go modules, GitHub Actions)


## v0.2.6 (2026-04-13)



- Add `--limit` flag with default pagination (50) to all list commands
- Add retry transport for rate limiting and transient HTTP errors
- Unified HTTP client construction with debug logging
- Set consistent User-Agent header on all HTTP clients
- Add `alert instances list` with server-side state filtering
- Route OnCall requests through OAuth proxy
- Add `skills install` command for .agents-compatible harnesses
- Add `--expr` flag alias for datasource query commands
- Add curl-pipe installer script with shell-specific PATH instructions
- Fix config context selection before env overrides in provider loaders
- Fix SLO definitions commands not inheriting parent config loader
- Restore shell tab-completion
- Add Fish shell completion docs
- Update Go and Docker dependencies


## v0.2.5 (2026-04-10)



- Rename `faro` CLI command to `frontend`
- Auto-derive context name from server URL during login
- Add OAuth experimental warning to login flow
- Add `assistant:chat` scope to OAuth flow
- Add HTTP traffic debug logging
- Add Sigil generations, scores, and judge commands
- Add latency and reachability to synth checks status
- Add access property to datasource list and get
- Centralized agent annotations with consistency tests
- Fix null stream labels and missing content in log queries
- Improve human-readable logs query output
- Require `--instant` flag for TraceQL instant metrics
- Fall back to `/api/ds/query` for Loki and Prometheus
- Resolve datasources across all API groups
- Make config edit resilient to broken configs
- Fix invalid CLI commands in docs and skills


## v0.2.4 (2026-04-08)



- Add sigil evaluator/rule CRUD and templates commands
- Add sigil agents and eval read-only commands
- Add synthetic monitoring private probe management
- Restructure adaptive metrics command layout
- Promote `--json ?` as primary discovery for programmatic use
- Reject stray arguments on group commands
- Improve error messages for wrong/unknown commands
- Fix graph output for non-series query results
- Fix empty timestamp display in traces instant tables
- Fix synth check status to use alertSensitivity thresholds
- Include alerting enrichments in SLO definitions get/list
- Add titles to all issues
- Restructure docs into VISION, ARCHITECTURE, DESIGN split
- Fix command syntax and install instructions in README

## v0.2.3 (2026-04-07)



- Fix OAuth token persistence on refresh
- Add styled tables and ASCII logo with Neon Dark theme
- Add assistant investigation CRUD commands
- Improve agent discoverability with progressive disclosure
- Fix error propagation in natural key matching
- Add natural key matching for cross-stack resource push
- Add adaptive log drop-rules CLI and client
- Add datasource autodiscovery
- Update Kubernetes and CI dependencies
- Improve auth login and README documentation


## v0.2.2 (2026-04-03)

- Add Grafana Assistant prompt command (A2A protocol)
- Add Faro (Frontend Observability) provider
- Add Sigil AI observability provider with conversations
- Add Tempo trace query commands (search, get, metrics, tags)
- Lift signal commands to top-level (metrics, logs, traces, profiles)
- Add gcx-observability skill for Claude plugin
- Improve auth login error when server is missing
- Trim trailing slash from server URL in config
- Centralize --json field selection in provider commands
- Remove kg service-dashboard command
- Align datasource query docs with Loki terminology
- Recommend manual token config over auth login in docs


## v0.2.1 (2026-04-02)

- Add automated release process with AI-generated changelogs
- Remove Knowledge Graph (kg) env commands


## v0.2.0 (2026-04-02)

- Add OAuth browser-based login for Grafana (`gcx auth login`)
- Add declarative instrumentation setup (`gcx setup`)
- Add Pyroscope SelectSeries support with time-series and top modes
- Add adaptive logs exemptions & segments CLI
- Add adaptive traces policy CRUD commands
- Rename KG assertions commands to insights
- Fix synthetic monitoring check management UX
- Fix version info for `go install` builds
- Fix stack status DTO handling
- Fix Loki query usage errors
- Remove KG frontend-rules command

## v0.1.0 (2026-03-30)

- Initial release of gcx (formerly grafanactl)
- K8s resource tier: get, push, pull, delete, edit, validate, serve via Grafana K8s API
- Cloud provider tier with pluggable providers: SLO, Synthetic Monitoring, OnCall, Fleet, Knowledge Graph, Incidents, Alerting, App O11y, Adaptive Telemetry
- Datasource queries: Prometheus, Loki, Pyroscope
- Dashboard snapshots via Image Renderer
- Resource linting engine with Rego rules and PromQL/LogQL validators
- Agent mode with command catalog and resource type metadata
- Config system with named contexts, env var overrides, TLS support
- Live dev server with reverse proxy and websocket reload
- Output codecs: JSON, YAML, text, wide, CSV, graph
- CI/CD with conventional commits, golangci-lint, reference doc drift checks
