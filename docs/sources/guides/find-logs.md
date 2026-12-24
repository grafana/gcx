---
title: Find logs for a trace, log patterns, and dropped logs
menuTitle: Find logs
labels:
  products:
    - cloud
    - enterprise
    - oss
description: Use gcx to find the logs of a trace, filter log patterns by level, and recover logs dropped by Adaptive Logs.
keywords:
  - gcx
  - logs
  - Loki
  - traces
  - Adaptive Logs
weight: 20
---

# Find logs for a trace, log patterns, and dropped logs

Use `gcx logs` to go beyond a plain LogQL query:

- [Find the logs of a trace](#find-the-logs-of-a-trace), without knowing how the logs are labeled.
- [Filter log patterns by level](#filter-log-patterns-by-level), for example to see only errors and warnings.
- [Recover logs dropped by Adaptive Logs](#recover-logs-dropped-by-adaptive-logs) (experimental).

These commands use your Loki data source. Pass its UID with `-d`, or set `datasources.loki` in your context. To find the UID, run `gcx datasources list --type loki`.

`gcx datasources loki query` and `gcx datasources loki query-patterns` accept the same flags as `gcx logs query` and `gcx logs query-patterns`.

## Find the logs of a trace

If you have a trace ID, for example from Tempo or an alert, use `--trace-id` to find its logs:

```shell
gcx logs query -d <DATASOURCE_UID> --trace-id <TRACE_ID>
```

`gcx` tries candidate queries one by one until one returns lines, like trace-to-logs in Grafana Explore. It looks for the trace ID in structured fields such as `traceID`, `trace_id`, and `otel_trace_id`, then as plain text in the line. A hint on `stderr` shows which query matched.

To narrow the search:

- Add a stream selector, for example `'{service_name="app"}'`. It must be a bare selector, without filters or pipeline stages.
- Or add `--trace-service <SERVICE>` to search one service, using its `service_name` or `job` label. You can't use it together with a stream selector.
- Add `--span-id <SPAN_ID>` to match a span. If no lines match the span, `gcx` falls back to the trace alone.

For example:

```shell
gcx logs query -d <DATASOURCE_UID> --trace-id <TRACE_ID> --trace-service app --span-id <SPAN_ID> --since 6h
```

Trace and span IDs must be hexadecimal. The time range defaults to the last hour.

Each candidate is a separate Loki query, and queries run one after another:

| Search | Maximum number of queries |
| --- | --- |
| With a stream selector | 7 |
| With `--trace-service`, or without a selector | 14 |
| With `--span-id` | Double the above, up to 28 |

A narrower selector or time range makes each query cheaper. On Grafana Cloud, prefer `--trace-service` or a selector: without them, `gcx` uses broad selectors that the cost guardrail is more likely to refuse.

If no query returns lines and at least one query failed, for example because of a timeout, the search is incomplete. The command fails with exit code `4` instead of returning an empty result.

## Filter log patterns by level

`gcx logs query-patterns` shows the patterns Loki detects in your logs. Use `--level` to keep only the patterns of some levels:

```shell
gcx logs query-patterns -d <DATASOURCE_UID> '{job="varlogs"}' --level error,warn
```

You can repeat `--level` or separate levels with commas. Levels aren't case-sensitive. To see the level of each pattern, add `-o wide`.

`gcx` filters the patterns Loki returns, so:

- Patterns without a level are left out when you use `--level`.
- Loki's levels are `trace`, `debug`, `info`, `warn`, `error`, `critical`, `fatal`, and `unknown`. `warning` counts as `warn`.
- A misspelled level matches nothing. If no pattern matches, the message lists the levels Loki returned.

## Recover logs dropped by Adaptive Logs

{{< admonition type="caution" >}}
`--dropped-logs` is experimental. It might change or be removed in a future release.
{{< /admonition >}}

[Adaptive Logs](https://grafana.com/docs/grafana-cloud/observe-and-act/adaptive-telemetry/adaptive-logs/) can drop some of the lines that match your query. When `gcx logs query` returns sampled lines, it prints a hint on `stderr` with a command to get the dropped lines for the same time range:

```text
hint: 2 returned line(s) were sampled by Adaptive Logs (up to 99% of similar lines dropped); the dropped lines may be recoverable from the time machine: gcx logs query -d <DATASOURCE_UID> '{service_name="api"}' --limit 5 --from 2026-01-02T15:00:00Z --to 2026-01-02T15:15:00Z --dropped-logs
```

No hint doesn't mean nothing was dropped. If Adaptive Logs drops every line of a kind, no line is left to report it.

To get the dropped lines, run the command from the hint, or add `--dropped-logs` to your query:

```shell
gcx logs query -d <DATASOURCE_UID> '{service_name="api"}' --from <START> --to <END> --dropped-logs
```

`--dropped-logs` reads the Adaptive Logs time machine, not Loki:

- It returns only the dropped lines. To get the full picture, merge them with the results of the same query without `--dropped-logs`, matching on stream labels and timestamp. Each dropped line has `__time_machine__` structured metadata.
- It returns up to 10,000 lines. With `--limit 0`, it returns 100.
- It accepts log queries only, not metric queries or `--step`.
- You can't combine it with `--trace-id`, `--span-id`, or `--trace-service`, or with the Explore and Drilldown link flags. After a `--trace-id` search, the hint gives the `--dropped-logs` command for the query that matched.
- Lines older than the time machine's retention aren't available. `gcx` tells you on `stderr` when it cuts the time range short.
- The Grafana Cloud cost guardrail doesn't apply.

To use `--dropped-logs`, you need a Grafana Cloud Logs data source on a stack with the time machine enabled.
