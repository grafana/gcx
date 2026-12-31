# Metrics, logs, and dashboard query patterns

Use only the patterns that answer the next question. Commands below assume a
confirmed context, datasource UIDs, and fixed UTC `FROM`/`TO` values. `api`,
metric names, and labels are examples: substitute the schema you actually found.

## Bounded discovery

Reuse supplied rule/panel queries and configured datasource references. When
the metric and selector are known, run the evidence query directly. Otherwise
choose only the discovery read that resolves the missing name, type, or label;
the commands below are alternatives, not a mandatory sequence.

When you know part of a name, a label value or a help text, use the
`gcx metrics search` commands. The server filters, ranks and pages the
results. The search commands are experimental: see "Search expressions" below
for how to write the expression and what to do when the server has no search
endpoint.

```bash
gcx metrics search metric-names -d "$PROM_UID" 'http AND request AND NOT _bucket' --algorithm=substring_left --match '{job="api"}' --limit 20 -o agents
gcx metrics search metadata -d "$PROM_UID" 'request AND latency' --limit 20 -o agents
gcx metrics search label-values status -d "$PROM_UID" '5' --algorithm=substring_left --metric http_requests_total -o agents
```

Use the list commands when you need every result, or one exact name, and
no search criteria:

```bash
gcx metrics metadata -d "$PROM_UID" --metric http_requests_total -o agents
gcx metrics labels -d "$PROM_UID" --metric http_requests_total --match '{job="api"}' -o agents
gcx metrics labels -d "$PROM_UID" --metric http_requests_total --match '{job="api"}' --label status -o agents
# Inspect actual label combinations in the investigation interval when needed.
gcx metrics series -d "$PROM_UID" 'http_requests_total{job="api"}' \
  --from "$FROM" --to "$TO" -o agents
```

The list commands return all results in one response. On a large tenant the
request can fail with a size limit error, from gcx or from the server.
`gcx metrics list-names` prints at most `--limit` names and then adds
`list_meta`. The search commands return pages. To get every result, run the
continue command of each page until a page has no `list_meta`. A page with
`retry` was cut short: see [Pages](#pages).

`gcx metrics list-names --contains` gets every metric name from the server
before it filters on the client, and `--limit` trims only the output. Use it
only on servers without the search endpoint, and scope it with `--match`:

```bash
gcx metrics list-names -d "$PROM_UID" --match '{job="api"}' --contains request --limit 20 -o agents
```

Repeated `--match` selectors combine as a **union**, not intersection; put
conditions in one selector for AND.

When a matcher filters the names or values that you search, write it as EXPR
instead. The server then ranks the results and returns them in pages. Keep
`--match` only for the other labels, such as `job` or `namespace`:

| Matcher | Search expression |
|---|---|
| `--match '{__name__=~".*http.*request.*"}'` | `gcx metrics search metric-names 'http AND request' --algorithm=substring_left` |
| `--match '{__name__=~".*(http\|grpc).*"}'` | `gcx metrics search metric-names 'http OR grpc' --algorithm=substring_left` |
| `--match '{__name__=~".*http.*", __name__!~".*_bucket"}'` | `gcx metrics search metric-names 'http AND NOT _bucket' --algorithm=substring_left` |
| `gcx metrics labels --label pod --match '{pod=~"ingester.*"}'` | `gcx metrics search label-values pod ingester --algorithm=substring_left` |
| `--match '{job="api", pod=~".*ingester.*"}'` with `--label pod` | `gcx metrics search label-values pod ingester --match '{job="api"}' --algorithm=substring_left` |

An EXPR term matches anywhere in the value, and a regex can anchor at the
start or the end. So check the output when the position matters. The search
ignores case by default, and a regex does not: add `--case-sensitive` to
match the regex exactly. Metadata/label discovery is not proof of
data in the incident window. Series discovery can be large; specify a metric,
relevant scope, and time bounds. Do not remove tenant/environment constraints
to work around an empty result without explaining the changed scope.

- `gcx metrics series` without `--since`, `--from` or `--to` has no time
  bound. The server can fail when the response is too large.
- `gcx metrics labels` and `gcx metrics list-names` have no time flags. The
  server can then read the whole retention, which is the Mimir default.
- Do not scope with a selector that matches every metric name, such as
  `{__name__!=""}` or `{__name__=~".+"}`. The server then reads every series.
- The metric-name, label-name and label-value searches cover the last hour by
  default. To search a longer window, add `--since`, or `--from` and `--to`.
  See "Time window". `gcx metrics search metadata` has no time flags.

## Search expressions

The search commands take one EXPR: terms combined with `AND`, `OR`, `NOT`
and parentheses. Quote the whole EXPR in the shell. An EXPR takes at most 32
terms.

### Plan the commands

Each command costs one agent turn, and each turn sends the whole conversation
again. Response size costs less. So plan the commands before the first one:

1. Run one Bash call with every lookup you can plan. Put several lookups in
   one EXPR as `OR` groups, for example
   `(ingester AND samples) OR (compactor AND block)`, and match each result
   to its lookup by name. Put the description lookups in one
   `gcx metrics search metadata` command. Add `--include-metadata` to the
   metric-name search when the question names a type or a unit, or when the
   names alone cannot tell the candidates apart.
2. Run one more Bash call that fixes every weak lookup at once. Split a
   search whose page is truncated. Loosen a search that found 0 or 1
   results: drop an `AND` term or add a synonym with `OR`. Get the type and
   help of lookups with 2 or 3 candidates: search their names with
   `--include-metadata`.
3. Answer. When no lookup is certain, report the best candidate.

Send `--algorithm=substring_left` with each search, except
`gcx metrics search metadata`, which has no `--algorithm` flag. It keeps
every value that contains each term and ranks a match near the start of the
value first. The gcx default, `jarowinkler`, also keeps fuzzy matches, which
suits people more than agents. Do not run several algorithms to compare them.
Older servers reject `substring_left`: then send the command again without
`--algorithm`.

Stop at the first page unless the question needs every result or an exact
count.

### Choose the command

| Question | Command |
|---|---|
| Does the exact name `X` exist? | `gcx metrics metadata --metric X` or `gcx metrics labels --metric X` |
| Part of the name is known | `gcx metrics search metric-names 'w1 AND w2' --algorithm=substring_left` |
| The name can contain a typo | `AND` the parts that are spelled correctly. If that finds 0 results, search the full term with `--algorithm=jarowinkler --threshold=30 --include-score`. The default threshold, 70, can find nothing for a typo in a long name |
| The metric is described in words that are not in its name | `gcx metrics search metadata 'w1 AND w2'` |
| A plain-language question | `AND` the component and `OR` the synonyms: `query_frontend AND (inflight OR in_progress OR queue)` |
| A rate or a ratio | Also find the total, for example `cache AND (hit OR requests)`, and report both |
| An exact count or a complete list | Use only the terms that the question gives, without `NOT _bucket` or `NOT :`. Run each continue command until a page has no `list_meta`, then add up the results |
| How many metric names exist? | On Mimir, `gcx metrics cardinality label-values --label __name__ --selector '{job="api"}' --limit 1 -o json`. Read `label_values_count`, which `--limit` does not change. Self-hosted Mimir needs `-querier.cardinality-analysis-enabled` |
| Does anything like `X` exist? | Add `--limit 5` |
| A metric in one namespace, job or pod | `gcx metrics labels --metric M --match '{namespace="N"}'`. An empty result means not found there, even when `M` exists elsewhere |
| The label names on a metric | `gcx metrics labels --metric M` |
| The values of a label that contain a text | `gcx metrics search label-values L 'text' --algorithm=substring_left` |
| Every value of a label on one metric | `gcx metrics search label-values L --metric M` searches the last hour. `gcx metrics labels --metric M --label L` has no time flags. The server can then read the whole retention, so its list can include values that no longer exist |
| The type and help of 2 or 3 candidates | `gcx metrics search metric-names 'name1 OR name2' --include-metadata` |

When the question names a type, such as counter or histogram, or asks for
the type, add `--include-metadata` in the first Bash call. Report the type
exactly as returned: `unknown` is a valid type.

### Write the expression

- Use short stems that appear in metric names, in the singular: `block` also
  matches `blocks_cleaned`.
- When the middle of a name is unknown, `AND` the parts you know:
  `keda AND scaled AND errors` finds `keda_scaled_object_errors_total`.
- `tenant`, `user`, `namespace` and `pod` are label names, so metric names do
  not contain them. Scope with `--match` instead.
- Every `OR` branch needs a positive term. The server rejects `NOT active`
  alone.
- Add `AND NOT :` to remove recording rules.
- For a count, rate or gauge question, add `AND NOT _bucket`. Never add
  `NOT _count` or `NOT _sum`: they also remove metrics such as
  `memberlist_client_cluster_members_count`. For latency, duration or
  percentile questions, keep the histogram series. Do not add `NOT _bucket`
  when the wanted names contain `_bucket` for another reason, such as
  `cortex_bucket_store_*`.
- To keep to one product, `AND` its prefix and `NOT` the prefixes of other
  products: `cortex AND NOT loki AND NOT tempo`.

### Label values

- The search matches the values, never the label name. On a label whose
  values are `ACTIVE` and `JOINING`, the EXPR `state` finds nothing.
- gcx searches without case by default, which suits label values: they are
  often upper case or mixed case.
- Run one search per label. Put several lookups on the same label in one
  EXPR as `OR` groups.
- Use `--match` only to scope other labels. Put the text for the searched
  label in EXPR, not in a `--match` matcher on that label.
- For a label with many values, such as `pod` or `container_id`, always send
  EXPR. Do not use `gcx metrics labels --label LABEL`, which returns every
  value.
- To check one exact value, search for it with the same scope as the
  question. 0 results means not found. Do not look for it in a printed list,
  which can be cut short.

### Search by description

`gcx metrics search metadata` matches each term in the name and the help text
together, as a plain substring. Quote a phrase inside EXPR to match its words
in order: `'"maximum time limit" OR "configured maximum gap"'`. The results
are not ordered by relevance. Mimir searches only the metadata that its
ingesters hold, and Prometheus has no metadata search. When a search finds
nothing after one loosening, run `gcx metrics metadata -o json` once and
search the help text in the output.

### Time window

- Without `--since`, `--from` or `--to`, the metric-name, label-name and
  label-value searches cover the last hour. That window costs least and shows
  what exists now. `gcx metrics search metadata` has no time flags.
- Use a bounded `--since`, such as `--since 24h` or `--since 7d`, only when
  the question names a past period, or to confirm that something does not
  exist. Error counters often have no series in the last hour.
- Do not search the whole retention. The server then reads long-term storage,
  and the results include entities that no longer exist.

### Regex matchers

- Search names with EXPR. Do not write a regex on `__name__` in `--match`
  for this.
- When a scope still needs a regex, such as `pod=~"ingester-.*"`, write
  contains-only alternations: `.*(?:raft).*|.*(?:metastore).*`. Do not use
  `(?i)`: write the term in its stored case.
- `AND` does not keep the order of terms. When the order matters, search with
  `AND` and check the order in the output.

### Pages

When a page ends with a continue command, run that command as given. It
gives the cursor of the next page with `--cursor`. A cursor resumes after the
last result: it is not a snapshot.
When a page has `retry` and no continue command, the page was cut short. Run
the `retry` command, and use its results in place of the results of the page.
After a server upgrade, a cursor can fail. Then run the search again from the
start.

### When the server has no search endpoint

The search command fails. Then use the list commands above. When the error
says that the server ignored EXPR, pass each term with `--search-deprecated`
instead. Repeated terms combine as `OR`, and the server does not apply `AND`
or `NOT`.

## Reuse dashboard and alert evidence

Inspect a supplied dashboard immediately if it provides the relevant query.
To find a relevant dashboard, search by service or symptom. Use the hit’s `resource.name` as the dashboard UID.

```bash
gcx resources search "<service-or-symptom>" --resource dashboards.dashboard.grafana.app --limit 10 -o agents
gcx dashboards get <dashboard-uid> -o agents
```

If global search is unavailable, use `gcx dashboards search "<service-or-symptom>" --limit 10 -o agents` and take the dashboard UID from `metadata.name`.

Check the returned `apiVersion` and `spec` before extracting fields:

| Dashboard schema | Inspect |
| --- | --- |
| Legacy | `spec.panels` (including nested row panels), each panel's `targets`/`datasource`; variables in `spec.templating.list` |
| Newer v2 | `spec.elements` map: Panel elements' `spec` contains panel ID/title and data query definitions; variables in `spec.variables` with kind-specific `spec` |

Do not treat absent `spec.panels` as an empty dashboard. Read the element's
actual query kind and datasource references, including nested query specs,
instead of assuming legacy `targets[].expr`. `gcx dashboards get --help` exposes
`--api-version` if you need a specific server-supported version. Do not guess
which versions the server serves.

Resolve template variables, datasource variables, ad hoc filters, and macros
such as `$__rate_interval` before reusing a query outside Grafana. Check query
units and what boundary it measures: a panel title can misdescribe its query.
Record the exact panel ID and variables in evidence links.

Render only when visual state helps answer the question and the renderer is
available. Pin incident times and relevant variables:

```bash
gcx dashboards snapshot <dashboard-uid> --panel <panel-id> \
  --from "$FROM" --to "$TO" --var cluster=<cluster> --var job=api \
  --output-dir ./debug-snapshots
```

This creates local PNGs. Do not render or export inventories as a prerequisite
to investigation. Current alert state is not history; see
[alert-to-trace](alert-to-trace.md) for rule lookup and JSON shape.

## Prometheus: define population and aggregation

Use the actual status/operation labels (`status`, `code`, `handler`, `route`,
etc.). Apply the same environment/tenant scope on numerator and denominator.
Rate counters before aggregating so counter resets are handled per series.
Empty, zero, and non-finite results are different states.

### HTTP error ratio

Aggregate away status and instance on both sides, retaining the intended common
dimensions. Here one result describes all requests for the selected job:

```bash
gcx metrics query -d "$PROM_UID" \
  'sum by (job) (rate(http_requests_total{job="api",status=~"5.."}[5m])) / sum by (job) (rate(http_requests_total{job="api"}[5m]))' \
  --from "$FROM" --to "$TO" --step 1m -o agents
```

Unaggregated division matches each error series to itself, often yielding 1.
For per-route ratios, retain the route label on both sides. Missing numerator
series are not automatically zero errors: establish coverage/export behavior
before supplying zeros. A zero denominator cannot yield a meaningful ratio.
Inspect total request rate too, so a ratio increase is not mistaken for a
volume increase.

### Classic histogram P95

Combine buckets across instances **before** calculating the quantile. Preserve
`le` plus the intended grouping (here `job`):

```bash
gcx metrics query -d "$PROM_UID" \
  'histogram_quantile(0.95, sum by (job, le) (rate(http_request_duration_seconds_bucket{job="api"}[5m])))' \
  --from "$FROM" --to "$TO" --step 1m -o agents
```

For per-endpoint latency retain the endpoint label alongside `job, le`. Do not
average instance P95s or combine unlike populations/bucket layouts without
checking compatibility. A percentile is not an additive latency share.

### Native histogram P95

A native histogram is the base metric, not a `_bucket` family. Do not invent an
`le` grouping for it:

```bash
gcx metrics query -d "$PROM_UID" \
  'histogram_quantile(0.95, sum by (job) (rate(http_request_duration_seconds{job="api"}[5m])))' \
  --from "$FROM" --to "$TO" --step 1m -o agents
```

Select the example matching actual metadata and samples. Check response
warnings for incompatible histograms or mixed sample types. If only sum/count
series exist, a ratio of aggregated rates gives the mean, **not** a P95.

### Scrape status

```bash
gcx metrics query -d "$PROM_UID" 'up{job="api"}' --time "$TO" -o agents
```

- `1`: that scrape succeeded, not proof every application operation is healthy.
- `0`: that scrape failed; inspect target, network, auth, or scrape errors.
- Empty vector: no matching series at that evaluation time. Configuration,
  staleness, retention, or missing telemetry may explain it.

### Absent scrape series

```bash
gcx metrics query -d "$PROM_UID" 'absent(up{job="api"})' \
  --from "$FROM" --to "$TO" --step 1m -o agents
```

`absent(...)` returns a series with value **1** when no input series matches.
It returns no sample when any matching series exists, even one with `up=0`.
Neither absence nor the last observed sample proves when a process crashed.

## Time semantics and coverage

### Window request total

For a total over a window ending at one selected timestamp, use an **instant**
query. This is valid with `increase()` and other over-time functions:

```bash
gcx metrics query -d "$PROM_UID" \
  'sum by (job) (increase(http_requests_total{job="api"}[30m]))' --time "$TO" -o agents
```

`increase()` accounts for observed counter resets and extrapolates to the
window boundaries; it is not an exact event ledger. Check scrape coverage.
Do not sum overlapping sliding-window totals from a range query.

### Window gauge average

For the mean of recorded gauge samples over a window ending at `TO`:

```bash
gcx metrics query -d "$PROM_UID" \
  'avg_over_time(queue_depth{job="api"}[30m])' --time "$TO" -o agents
```

This is per-series and sample-weighted, not a traffic-weighted average or the
current queue depth. Keep instances separate or aggregate only when the metric's
semantics justify it. A queue-depth gauge does not measure enqueue counts.

Use `--from`/`--to` for **trends** and `--time` for an instant evaluation; they
are mutually exclusive. Pin comparison timestamps rather than repeatedly
resolving `now`. RFC3339 and Unix timestamps are supported; relative expressions
such as `now-1h` are useful for initial live triage. Do not chain relative
subtractions. Step values need units (for example `1m` or `300s`).

Choose the rate lookback for the actual scrape interval (enough samples to
estimate a rate), and step for useful resolution and cost. A smaller step
cannot restore data that was not recorded.

Before using a result quantitatively:

- Inspect actual first/last timestamps, spacing, gaps, and units for each series.
- Verify incident and comparison windows have suitable, comparable coverage.
- If requested 1h steps return 6h-spaced points, do not claim hourly resolution
  or blame a particular layer without evidence. Narrow once to verify, inspect
  the source query/recording interval, then report the observed resolution.
- Distinguish current rate, mean rate, window total, and percentile. Do not
  compare a current rate with a weekly average as if they were the same measure.

### Grafana Cloud aggregated metrics

Some series are available only through supported aggregations. A rejected raw
selector or aggregation is not proof of missing telemetry. Reuse the working
recording-rule/dashboard query, inspect its output labels, and preserve its
supported aggregation. Add filters only on retained dimensions. If a tenant or
other label has been aggregated away, you cannot recover that scope by filtering
the result; choose another source or state that the requested attribution is
unavailable. Do not silently broaden the population to make a query succeed.

## Loki: sample details separately from counts

### Learn fields from bounded logs

With a known stream selector, a bounded query provides evidence and reveals
per-entry fields in the same read; do not add a label-discovery pass first:

```bash
gcx logs query -d "$LOKI_UID" '{service_name="api"}' \
  --from "$FROM" --to "$TO" --limit 10 -o agents
```

Only if needed to construct the selector, discover indexed names or values:

```bash
gcx logs labels -d "$LOKI_UID" -o agents
gcx logs labels -d "$LOKI_UID" -l service_name -o agents
```

| Kind | JSON location | LogQL use |
| --- | --- | --- |
| Indexed labels | `data.result[].stream` | Inside `{service_name="api"}` |
| Structured metadata | Entry `structuredMetadata` | After a pipe, e.g. `\| detected_level="error"` |
| Parsed fields | Entry `parsed` after parsing | After `\| json`/`\| logfmt`, e.g. `\| status="500"` |

Loki's auto-added `detected_level` is structured metadata, not an indexed label.
`logs labels` enumerates indexed labels, not every key seen in a line. A stream
selector needs a matcher that cannot match the empty string; avoid `{}` and
broad catch-alls. `logs series -M` can discover indexed combinations but has no
time flags in this build; use scoped line queries to verify incident coverage.

### Targeted error details

```bash
gcx logs query -d "$LOKI_UID" \
  '{service_name="api"} | json | trace_id="<trace-id>" | __error__=""' \
  --from "$FROM" --to "$TO" --limit 20 -o agents
```

When you only have a trace id and do not know how logs carry it, let gcx try
the common conventions (`traceID`, `trace_id`, `traceId`, `TraceID`, `TraceId`,
`otel_trace_id`, then a plain line filter) until one returns lines. The
expression becomes an optional bare stream selector; `--trace-service` or
`--span-id` narrow the search, and the matched query is reported on stderr.
Without a selector or `--trace-service` it derives one from the datasource's
labels, and the window defaults to the last hour, so pass `--from`/`--to` for
older traces:

```bash
gcx logs query -d "$LOKI_UID" --trace-id "<trace-id>" --trace-service api \
  --from "$FROM" --to "$TO" --limit 20 -o agents
```

Choose actual fields and parsers. If `trace_id` is structured metadata, filter
it after a pipe without parsing the body. gcx defaults to **50 log lines**;
explicit limits bound samples, not frequency. Omitting the CLI cap does not
establish complete backend coverage. The earliest returned line is only the
earliest **observed in that sample**, not necessarily the first occurrence.

### Lines dropped by Adaptive Logs

Adaptive Logs may drop part of the matching lines at ingest. Each line that
survived partial sampling carries `__adaptive_logs_sampled__` structured
metadata, whose value is the drop rate as a percentage. When `logs query` sees
the marker or Loki's sampling notice, stderr carries a hint with a follow-up
command that queries the Adaptive Logs time machine for the same window:

```bash
gcx logs query -d "$LOKI_UID" '{service_name="api"}' \
  --from "$FROM" --to "$TO" --limit 100 --dropped-logs -o agents
```

`--dropped-logs` is experimental. It returns **only** the dropped lines, so
merge them with the normal results yourself by stream labels and timestamp.
Each recovered line carries `__time_machine__` structured metadata and has no
`detected_level`. It accepts log selectors only (no metric queries or
`--step`), returns at most 10000 lines, and a stderr hint notes when the window
predates the time machine's retention. No hint does not prove nothing was
dropped: rules that drop every line of a kind leave no marker behind.

`--dropped-logs` cannot be combined with `--trace-id`, `--span-id` or
`--trace-service`. After a `--trace-id` search, the hint's command passes the
query that matched as `--expr`. If the search found no lines, search the
dropped lines with a line filter such as
`'{service_name="api"} |= "<trace-id>"'` instead.

### Log-derived trends

Use `logs metrics`, not the log-line `logs query` output path, for aggregate
LogQL. Aggregate to the dimensions you need to reduce returned cardinality:

```bash
gcx logs metrics -d "$LOKI_UID" \
  'sum(rate({service_name="api"} | json | level="error" | __error__="" [5m]))' \
  --from "$FROM" --to "$TO" --step 1m -o agents

# Rolling count of observed matching entries, not independent 5m buckets.
gcx logs metrics -d "$LOKI_UID" \
  'sum(count_over_time({service_name="api"} | json | status >= 500 | __error__="" [5m]))' \
  --from "$FROM" --to "$TO" --step 1m -o agents
```

Place `__error__=""` after stages that can create errors, including numeric
conversions. Metric queries reject pipeline errors; filtering them excludes
those entries, so disclose parse failures when they affect the conclusion.
Aggregation reduces output, but does not guarantee a cheap scan or avoidance of
all intermediate series limits. Narrow indexed scope/time before broadening.

`logs metrics` without time flags evaluates at now; it has no Prometheus-style
`--time`. For historical counts use explicit ranges and the correct rolling
window semantics; do not invent an instant-time flag or sum overlapping windows.
To investigate first occurrence, use aggregate trends to narrow an onset window,
then inspect bounded logs there; qualify the onset by available retention and
coverage.

### Define what you count

An HTTP request can log at gateways, callers, backends, and on each retry. Do
not sum those hops as unique requests. Choose one authoritative request boundary
for totals/shares and verify that it logs one event per unit being counted.
Gateway metrics may be the correct boundary for user-visible outcomes. Backend
attempts may be correct for dependency load; name them as attempts.

A trace ID need not equal one application request (batches and async work exist).
Do not recommend high-cardinality trace-ID grouping as a universal deduplication
fix. For endpoint ownership, distinguish error **counts/shares** from per-endpoint
error **ratios**; for retries, distinguish attempts from original requests.

## Profiles: compare code costs against a baseline

Use `gcx profiles query` for one profile and `gcx profiles diff` against a
comparable baseline. Discover the profile type and selectors first; keep the
same datasource/type and prefer equal-length windows.

```bash
gcx profiles diff -d "$PYROSCOPE_UID" \
  '{service_name="frontend",version="v1"}' '{service_name="frontend",version="v2"}' \
  --profile-type process_cpu:cpu:nanoseconds:cpu:nanoseconds \
  --before-from "$BEFORE_FROM" --before-to "$BEFORE_TO" \
  --after-from "$AFTER_FROM" --after-to "$AFTER_TO" --drilldown-link -o agents
```

Read self and inclusive totals as raw cost, not traffic-normalized regression
proof. Empty profiles do not establish improvement; if `complete=false`, inspect
`omitted` and refine the query before treating missing symbols as code changes.
See `gcx profiles diff --help` for output and time semantics.

Retain `links.before`, `links.after`, and the comparison link. `--drilldown-link`
targets the diff view when representable, otherwise falling back to exact split
Explore; `--share-link` always targets that split view.

## Output and evidence links

Start with normal agent output; examples pin it with `-o agents`. Inspect the
inline result directly. An automatic spill points to saved data, not an empty
result; inspect that data without repeating the remote read. A harness may also
truncate output before GCX spills: recover its saved result when available, or
narrow the query. Do not treat a truncated preview as complete evidence.

Use `--json` or `--jq` upfront only when the needed fields and transformation are
known. Otherwise let the bounded evidence read reveal them, rather than adding
a throwaway schema query. Both are native GCX features; no external jq dependency
or installation preflight is needed. Use one flag, not both, and omit `-o agents`
with either. They transform command output, not saved spill files; use available
local file tools for those. Projection reduces model input, not backend work.

### Optional native transformations

These are examples, not a required processing stage. Keep stdout and stderr
separate; never pipe `2>&1` into a JSON parser. Small or projected results
suppress the field-selection hint, but truncation notices and other diagnostics
can still appear on stderr. The filters below modify only
successful results of the expected kind, preserving the surrounding response,
including notices and warnings. Retain stderr diagnostics too.

Rank the five routes with the largest estimated 5xx counts. PromQL bounds the
result; `--jq` orders the returned vector numerically without a separate script:

```bash
gcx metrics query -d "$PROM_UID" \
  'topk(5, sum by (route) (increase(http_requests_total{job="api",status=~"5.."}[30m])))' \
  --time "$TO" --jq '
    if .status == "success" and .data.resultType == "vector"
      and all(.data.result[]; .value[1] | try (tonumber | isfinite) catch false)
    then .data.result |= (sort_by(.value[1] | tonumber) | reverse)
    else . end'
```

Metric labels and evaluation timestamps remain attached to values; non-finite
or unparseable values leave the response unchanged. This is a top-five ranking,
not the total error count, an error ratio, or proof that other routes are
unaffected. Use a matching denominator if the question needs shares; do not
interpret empty or non-finite results as zero errors.

For verbose parsed logs, return timestamps, parsed fields, and structured
metadata without duplicating the raw line body. Use this projection only after
confirming the needed evidence is in those fields:

```bash
gcx logs query -d "$LOKI_UID" \
  '{service_name="api"} | json | level="error" | __error__=""' \
  --from "$FROM" --to "$TO" --limit 5 --jq '
    if .status == "success" and .data.resultType == "streams" then
      .data.result |= map(.values |= map({timestamp, parsed, structuredMetadata}))
    else . end'
```

Stream labels and response notices are retained. Five returned lines may hit the
sample cap; this sample cannot establish frequency or absence elsewhere. Keep
query scope, time bounds, and the limit with the evidence. If raw line details
are needed, return the bounded response with `-o agents` and no projection instead.

### Evidence links

Add `--share-link` to an already-needed metrics/logs range query or a bounded
trace search/get with fixed `--from`/`--to` timestamps to capture a reproducible
Explore link.

**Exception: historical Prometheus instant queries.** With `--time "$TO"`,
the query uses the selected timestamp, but the generated Explore link currently
ignores `--time` and opens `now-1m` → `now`. Until link generation preserves
`--time`, do not use that link as reproducible incident evidence; retain the
exact expression, datasource UID, and evaluation timestamp instead.

Keep supplied dashboard links with exact panel IDs and variable values. Prefer
these to speculative hand-built URLs. `-o graph` is useful for human metric trends,
not a replacement for inspecting actual timestamps and values.
