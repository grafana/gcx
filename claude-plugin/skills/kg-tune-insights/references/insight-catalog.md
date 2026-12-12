# Insight catalog: KPIs, bands, knobs and what-if queries

This catalog lists the shipped Knowledge Graph insights that this skill measures most often. It
gives each insight's KPI metric, eligible-population selector, anomaly band, sibling Breach and the
threshold records that tune it.

Every code block here assumes `vars.sh` from SKILL.md Inputs is sourced at the start of the call.

Shipped rules change between releases, so confirm a row on the stack first (SKILL.md, Step 1). When
the chart's band metrics disagree with this table, trust the chart. Keep this table's KPI selector:
the chart filters to one entity and may show a display metric.

Every row was checked on a test stack: the what-if at current values matched the live count. Three
parts were not: the `ResourceRateAnomaly` band, which that stack did not record, the
`InboundClientErrorAnomaly` band, whose chart was read but not rebuilt, and the `Saturation` rules,
whose thresholds were read but not rebuilt. Check those on the user's stack before you trust a
simulation.

## Anomaly insights

| Insight | KPI and eligible selector | Band | Sibling Breach |
|---|---|---|---|
| `LatencyAverageAnomaly` | `asserts:latency:average{asserts_env!="", asserts_entity_type!~"^$\|Service\|ServiceInstance"}` | upper only | `LatencyAverageBreach` |
| `LatencyP95Anomaly` | `asserts:latency:p95{asserts_env!="", asserts_entity_type=~"^$\|Service\|ServiceInstance"}` | upper only | `LatencyP95Breach` |
| `ErrorRatioAnomaly` | `asserts:error:ratio{asserts_env!=""}` | upper only | `ErrorRatioBreach` |
| `InboundClientErrorAnomaly` | `asserts:client:error:ratio{asserts_env!=""}` | upper only | none |
| `RequestRateAnomaly` | `asserts:request:rate5m:select{asserts_env!="", asserts_request_type!="logger"}` | lower and upper | none |
| `LoggerRateAnomaly` | `asserts:request:rate5m:select{asserts_request_type="logger"}` (log lines per second, per log level) | lower and upper | none |
| `ResourceRateAnomaly` | `asserts:resource:rate5m{asserts_env!="", asserts_resource_type!~"network:.*\|jvm:live_threads\|client_connections\|server_connections\|cpu:usage\|idle_in_transaction_connections\|idle_in_transaction_aborted_connections\|blocked_connections\|thread_pool_pending_requests\|idle_transaction_age_seconds"}` | upper only at the default `M` of 1 (lower and upper below 1) | none |

In the PromQL above, `\|` is the Markdown table escape for `|`. Type a plain `|` in queries.

`ResourceRateAnomaly` is several rules under one name. The band rule covers the selector above.
The excluded types `jvm:live_threads`, `client_connections`, `server_connections` and `cpu:usage`
fire from fixed-ratio rules instead: the value is 1.5× or 2× what it was an hour earlier and above a
floor, for 15 minutes. Those ratios and floors are hard-coded, so flags of those types are
measure-only. Split the flags by `asserts_resource_type` before you simulate a band change. On the
test stack every flag came from the fixed-ratio types.

### Band shape

Every band in this table is built the same way. The upper band is the larger of two candidates:

```
upper = max( prediction + stddev × K ,  prediction × (1 + M) )
lower = max( 0, min( prediction − stddev × K ,  prediction × (1 − M) ) )   # two-sided bands only
```

- `K` is the `…:threshold_by_stddev` knob. It sets how many standard deviations count as unusual.
- `M` is the `…:threshold_margin` knob. It is a floor: a relative margin the band never drops below.
- The `…:stddev:threshold_by_covar` knob gates the stddev term. A series gets a stddev only when its
  coefficient of variation exceeds this knob, so very stable series use the margin term alone.

A series fires only when the KPI clears **both** candidates. Raising `K` cuts firings on volatile
series. Raising `M` cuts firings on stable, low-variance series, where a small absolute wobble is a
large relative one.

### Band metrics and knobs

| Insight | Prediction | Stddev | Upper / lower band | `K` record | `M` record | Covar record |
|---|---|---|---|---|---|---|
| `LatencyAverageAnomaly` | `asserts:latency:average:prediction` | `asserts:latency:average:stddev` | `asserts:latency:average:anomaly_upper_threshold` | `asserts:latency:average:threshold_by_stddev` | `asserts:latency:average:threshold_margin` | `asserts:latency:stddev:threshold_by_covar` |
| `LatencyP95Anomaly` | `asserts:latency:p95:prediction` | `asserts:latency:p95:stddev` | `asserts:latency:p95:anomaly_upper_threshold` | `asserts:latency:p95:threshold_by_stddev` | `asserts:latency:p95:threshold_margin` | `asserts:latency:stddev:threshold_by_covar` |
| `ErrorRatioAnomaly` | `asserts:error:ratio:prediction` | `asserts:error:ratio:stddev` | `asserts:error:ratio:anomaly_upper_threshold` | `asserts:error:ratio:threshold_by_stddev` | `asserts:error:ratio:threshold_margin` | none |
| `InboundClientErrorAnomaly` | `asserts:client:error:ratio:prediction` | `asserts:client:error:ratio:stddev` | `asserts:client:error:ratio:anomaly_upper_threshold` | `asserts:client:error:ratio:threshold_by_stddev` | `asserts:client:error:ratio:threshold_margin` | none |
| `RequestRateAnomaly` | `asserts:request:rate5m:prediction_st` | `asserts:request:rate5m:stddev_st` | `asserts:request:rate5m:anomaly_upper_threshold` / `…:anomaly_lower_threshold` | `asserts:request:rate:threshold_by_stddev` | `asserts:request:rate:threshold_margin` | `asserts:request:stddev:threshold_by_covar` |
| `LoggerRateAnomaly` | same as `RequestRateAnomaly` | same | same, filtered to `{asserts_request_type="logger"}` | same | same | same |
| `ResourceRateAnomaly` | `asserts:resource:rate5m:prediction_st` | `asserts:resource:rate5m:stddev_st` | `asserts:resource:rate5m:anomaly_upper_threshold` / `…:anomaly_lower_threshold` | `asserts:resource:rate:threshold_by_stddev` | `asserts:resource:rate:threshold_margin` | `asserts:resource:stddev:threshold_by_covar` |

The `K`, `M` and covar knobs are **tenant-wide**. The band rules join them with `on()`, so each must
stay a single series with no labels. A change moves the band for every entity on the stack.

The covar knob cannot be simulated. It gates the hourly stddev, which the band averages over 26
hours, so a change takes about a day to show. Treat it as measure-only: report it, but do not
propose a change.

`RequestRateAnomaly` and `LoggerRateAnomaly` share one band rule and all three knobs. Only the
`asserts_request_type` filter separates them. When you simulate a change for one, simulate the other
too, and report both.

Bands can take a third candidate, `…:prediction_upper` / `…:prediction_lower`:

- The request-rate and resource-rate bands record them by default: the day-ago and week-ago average
  ± that hour's stddev × `K`. Because they scale with `K`, the what-if rebuilds them with the
  candidate `K` (see below). Without them, a what-if sees a much narrower band than the live one.
- Latency bands use them only when someone on the stack wrote a custom rule. Read the recorded
  series with `last_over_time(…[10m])`.
- Error-ratio and client-error bands have no third candidate. Leave `PU` and `PL` empty.

The error-ratio and client-error bands are also capped at 1: wrap the simulated upper band in
`clamp_max(…, 1)`.

The lower band is the smallest candidate, floored at 0. With `M` of 1 or more, the margin candidate
is 0 or below, so the lower side is off for every series. `ResourceRateAnomaly` ships with `M` of 1,
so its lower side never fires at the default.

## Breach insights

A Breach fires when the KPI exceeds a hard threshold. The threshold comes from the most specific
match in this order:

1. A custom threshold, most specific level first: `ns_job_type_context`, then `job_type_context`,
   then `job_type`, then `job`.
2. The `automatic` threshold (a learned baseline), when one is recorded for the series.
3. The global default (the record with no `asserts_threshold_level`).

| Insight | KPI | Threshold record | Unit | `for:` |
|---|---|---|---|---|
| `LatencyAverageBreach` | `asserts:latency:average` | `asserts:latency:average:threshold` | seconds | 5m |
| `LatencyP95Breach` | `asserts:latency:p95` | `asserts:latency:p95:threshold` | seconds | 5m |
| `ErrorRatioBreach` | `asserts:error:ratio` | `asserts:error:ratio:threshold` | ratio from 0 to 1 | none |
| `ErrorLogRateBreach` | `asserts:request:rate5m{asserts_request_type="logger", asserts_request_context="error"}` | `asserts:error_log:threshold` | error log lines per second | 5m |
| `Saturation` | `asserts:resource` | `asserts:resource:threshold` (needs `asserts_resource_type` and `asserts_severity`) | ratio from 0 to 1 for usage types | none (critical), 2m (warning) |

The insight chart shows latency in milliseconds (`1000 * …`). Threshold records store seconds.

`ErrorLogRateBreach` (`for: 5m`) uses a shorter chain:

1. A custom threshold at the `job` level. It is the only custom level this rule reads.
2. The `automatic` threshold: 1.1 × the scope's median error-log rate over the previous 4 hours,
   kept only where it is above the global default.
3. The global default, 0. A scope without an automatic threshold is flagged on any error log line.

### The automatic error-ratio threshold

`ErrorRatioBreach` has no `for:`, so it flags an operation in the first evaluation that crosses its
threshold. On most stacks the threshold in force is the `automatic` one. Read it with
`gcx kg thresholds list --category request`. The shipped expression is:

```
clamp_max(
  max by (<operation key>) (quantile_over_time(0.75, asserts:error:ratio[1d] offset 1h))
    > on() group_left() (asserts:error:ratio:threshold{asserts_threshold_level=""} > 0),
  scalar(asserts:error:ratio:threshold_automatic_max)
)
```

It has three parts:

1. **Percentile.** The operation's own 75th-percentile error ratio over the previous day. An
   operation with steady errors sits above its own 75th percentile about a quarter of the time.
2. **Floor.** The percentile is kept only where it is **above** the global default
   (`asserts:error:ratio:threshold` with no level, 0.01 by default). Every other operation uses the
   global default. On a test stack only a third of operations had an automatic threshold.
3. **Cap.** `asserts:error:ratio:threshold_automatic_max` (0.2 by default). An operation whose error
   ratio stays above the cap is flagged whenever its data arrives, whatever the percentile. On a
   test stack this covered 87% of flagged operations, so raising the percentile barely helped and
   raising the cap was the main lever. The percentile is part of the shipped rule and cannot be
   changed from gcx. Only the cap can.

The cap is read with `scalar()`. A second series with the same name turns it into NaN, and then no
operation gets an automatic threshold. Run the single-series check from SKILL.md Step 4d after any
change.

Before reporting chronically high error ratios, check how long they stay high:

```bash
q "count(avg_over_time((asserts:error:ratio{asserts_env!=\"\"} > bool <cap>)[$W:15m]) >= 0.9)"   # above the cap from Step 4a ≥90% of the window
```

These are operations with more than 20% errors most of the week. Raising the cap stops flagging
them continuously. Say plainly that they still have a high error ratio: either a real problem, or
errors the user considers expected, such as trace spans marked as errors for cancelled requests.

### Breach what-if

Rebuild the shipped rule, then swap in candidate values. The example is `ErrorRatioBreach`. Add
the helpers to `vars.sh` once:

```bash
cat >> "$V/vars.sh" <<'EOF'
BY='asserts_env, asserts_site, asserts_customer, namespace, workload, service, job, asserts_request_type, asserts_request_context, k8s_cluster_name, k8s_namespace_name'
BKEY='asserts_env, job, asserts_request_type, asserts_request_context, asserts_error_type'   # one flag per key
rule(){ echo "asserts:error:ratio{asserts_env!=\"\"} > ignoring(asserts_threshold_level) group_left(asserts_threshold_level) (last_over_time(asserts:error:ratio:custom_threshold[10m]) or ignoring(asserts_threshold_level) group without() (asserts:error:ratio) * on ($BY) group_left(asserts_threshold_level) $1 or ignoring(asserts_threshold_level) group without() (asserts:error:ratio) * on () group_left asserts:error:ratio:threshold{asserts_threshold_level=\"\"})"; }
auto(){ echo "label_replace(clamp_max(max by ($BY) (quantile_over_time($1, asserts:error:ratio[1d] offset 1h)) > on() group_left() (asserts:error:ratio:threshold{asserts_threshold_level=\"\"} > 0), $2), \"asserts_threshold_level\", \"automatic\", \"\", \"\")"; }
REC='last_over_time(asserts:error:ratio:threshold{asserts_threshold_level="automatic"}[10m])'
EOF
```

Then compare, with the current percentile and cap from Step 4a (0.75 and 0.2 by default):

```bash
qt "count(count by ($BKEY) ($(rule "$REC")))"               # rule with the recorded thresholds
qt "count(count by ($BKEY) ($(rule "$(auto 0.75 0.2)")))"   # rebuilt at current values: must match the line above
qt "count(count by ($BKEY) ($(rule "$(auto 0.75 0.5)")))"   # candidate: cap 0.5
```

For a Breach with a `for:`, count only keys where the rule held for the whole `for:`. For `5m`, wrap
the rule as `count_over_time((<rule>)[6m:1m]) >= 6`. Momentary crossings overstate badly: on a test
stack `LatencyP95Breach` had 747 momentary keys but 36 held keys, against 37 live alerts.
`LatencyAverageBreach` and `ErrorLogRateBreach` matched exactly the same way.

Compare **distinct keys**, not raw series. `asserts:alerts` splits one rule match into several
series, by labels such as `container`, so raw counts differ by 10% or more even when the rule is
exact. Two checks:

- The rebuilt rule at current values must match the rule with recorded thresholds, within a few
  percent. On a test stack they matched exactly.
- The rule should match live alerts within roughly 15%. `asserts:alerts` lags and lingers by a few
  minutes, so this gap moves around:

  ```bash
  qt "count(count by ($BKEY) (${A}))"
  ```

Each `quantile_over_time` over a day of error ratios takes about 10 seconds at one instant. A
6-hour average at 30-minute steps takes a few minutes per candidate.

### Custom threshold levels and their labels

| `asserts_threshold_level` | Required labels (besides the level) |
|---|---|
| `job` | `job` |
| `job_type` | `job`, `asserts_request_type` |
| `job_type_context` | `job`, `asserts_request_type`, `asserts_request_context` |
| `ns_job_type_context` | `asserts_env`, `asserts_site`, `namespace`, `job`, `asserts_request_type`, `asserts_request_context` |

`asserts:error_log:threshold` accepts only the `job` level, with a `job` label.

`Saturation` uses `asserts:resource:threshold` with `asserts_severity` set to `warning` or
`critical`, plus one of these levels:

- `source`, which needs `asserts_source`.
- `source_container`, which needs `asserts_source` and `container`.
- `source_container_job`, which needs `asserts_source`, `container` and `job`.
- `source_topic_job`, which needs `asserts_source`, `topic` and `job`.

Copy label values from the firing series (`asserts:alerts`) or from `gcx kg thresholds list`. Do not
type them by hand.

## What-if queries

These queries rebuild a band with candidate knob values and count how many series would cross it.
They are read-only. Momentary crossings check that the band is rebuilt correctly. The expected cut
comes from held crossings, which respect the rule's `for:` (see below).

Add the band inputs and the simulation helpers to `vars.sh`. `KPI`, `UPPER` and `LOWER` come from
SKILL.md Step 1. The band inputs for each insight:

| Insight | `PRED` | `SD` | `SEL` | `LB` | `CLAMP` | `HKEY` |
|---|---|---|---|---|---|---|
| `LatencyAverageAnomaly` | `asserts:latency:average:prediction` | `last_over_time(asserts:latency:average:stddev[10m])` | unused | `recorded` | empty | request key |
| `LatencyP95Anomaly` | `asserts:latency:p95:prediction` | `last_over_time(asserts:latency:p95:stddev[10m])` | unused | `recorded` | empty | request key |
| `ErrorRatioAnomaly` | `asserts:error:ratio:prediction` | `last_over_time(asserts:error:ratio:stddev[10m])` | unused | `none` | `1` | request key + `asserts_error_type` |
| `InboundClientErrorAnomaly` | `asserts:client:error:ratio:prediction` | `asserts:client:error:ratio:stddev` | unused | `none` | `1` | request key + `asserts_error_type` |
| `RequestRateAnomaly`, `LoggerRateAnomaly` | `asserts:request:rate5m:prediction_st` | `last_over_time(asserts:request:rate5m:stddev_st[10m])` | `asserts:request:rate5m:select` | `rebuild` | empty | request key |
| `ResourceRateAnomaly` | `asserts:resource:rate5m:prediction_st` | `asserts:resource:rate5m:stddev_st` | the KPI selector | `rebuild` | empty | the labels that identify one resource |

The request key is `asserts_env, job, asserts_request_type, asserts_request_context`. The example is `RequestRateAnomaly`, which has both sides and default lookback
predictions: there, `KPI` is
`asserts:request:rate5m:select{asserts_env!="", asserts_request_type!="logger"}` and `UPPER` and
`LOWER` are the two band metrics with `{asserts_request_type!="logger"}`. For `LoggerRateAnomaly`,
use `asserts_request_type="logger"` in all three instead. On a test stack this rebuilt every logger
band exactly:

```bash
cat >> "$V/vars.sh" <<'EOF'
PRED='asserts:request:rate5m:prediction_st'
SD='last_over_time(asserts:request:rate5m:stddev_st[10m])'
SEL='asserts:request:rate5m:select'   # lookback input; for resources, the KPI selector with its type filter
LB=rebuild
PU_REC=''      # latency only, see below
CLAMP=''
HKEY='asserts_env, job, asserts_request_type, asserts_request_context'
lb(){ echo "$2 without(look_back) (label_replace(avg_over_time(${SEL}[1h] offset 167h30m) $1 stddev_over_time(${SEL}[1h] offset 167h30m) * $K, \"look_back\", \"1w\", \"\", \"\") or label_replace(avg_over_time(${SEL}[1h] offset 23h30m) $1 stddev_over_time(${SEL}[1h] offset 23h30m) * $K, \"look_back\", \"1d\", \"\", \"\"))"; }
mx(){ echo "((($1) >= ($2)) or ($2) or ($1))"; }   # max that keeps a series when one side is missing
mn(){ echo "((($1) <= ($2)) or ($2) or ($1))"; }
# sim K M: rebuild the band for those knob values into SIM_UPPER and SIM_LOWER
sim(){
  K=$1; M=$2
  case "$LB" in rebuild) PU=$(lb + max); PL=$(lb - min) ;; recorded) PU=$PU_REC; PL='' ;; *) PU=''; PL='' ;; esac
  SIM_UPPER=$(mx "$PRED + $SD * $K" "$PRED * (1 + $M)")
  if [ -n "$PU" ]; then SIM_UPPER=$(mx "$SIM_UPPER" "$PU"); fi
  if [ -n "$CLAMP" ]; then SIM_UPPER="clamp_max($SIM_UPPER, $CLAMP)"; fi
  SIM_LOWER=$(mn "$PRED - $SD * $K" "$PRED * (1 - $M)")
  if [ -n "$PL" ]; then SIM_LOWER=$(mn "$SIM_LOWER" "$PL"); fi
  SIM_LOWER="clamp_min($SIM_LOWER, 0)"
}
# held crossings: keys outside the band for 6 straight minutes (the rule's for: 5m)
HELD(){ echo "count(count by ($HKEY) (count_over_time(($1)[6m:1m]) >= 6))"; }
EOF
```

`sim` builds every band string from the `K` and `M` it is given, so call it again for each
candidate. The pattern in `mx` and `mn` is needed because PromQL has no max or min across series
that keeps a series when only one side exists.

The lookback candidates scale with `K`, so `LB=rebuild` rebuilds them for each candidate. On a test
stack this matched the live request-rate band within 3% at the current `K`. Reading the recorded
lookback series instead keeps them at the current `K`, which understated the cut of `K` = 3 by
about half. If
`q "count by (asserts_prediction_type) (last_over_time(asserts:request:rate5m:prediction_upper[10m]))"`
shows a type other than `lookback_1w_1d`, the stack has a custom lookback rule. Ask the user about
it before you trust the simulation.

For latency bands, set `PU_REC` to
`max without(asserts_prediction_type) (last_over_time(<metric>:prediction_upper[10m]))` when that
query returns data, or leave it empty. Then check how many bands have a stddev term before you
simulate `K`: `qt "count($UPPER and $SD)"`. The covar knob drops the stddev for steady latency
series, and then only `M` moves the band. On a test stack no `LatencyAverageAnomaly` band had a
stddev, so raising `K` changed nothing, while 44% of `LatencyP95Anomaly` bands had one. Error bands
have no covar gate, so every error band keeps its stddev term.

Live and simulated counts can differ by 20% or more a few minutes apart, so compare them **at one
fixed instant**, with `qt` and the `T` pinned in SKILL.md Step 2. Run each comparison in one call:

```bash
sim 2 0.5                        # the current K and M from Step 4a
qt "count($KPI > $UPPER)"        # live band, upper (the reference)
qt "count($KPI > $SIM_UPPER)"    # rebuilt band at current values: must match
qt "count($KPI < $LOWER)"        # two-sided bands only
qt "count($KPI < $SIM_LOWER)"
sim 3 0.5                        # a candidate
qt "count($KPI > $SIM_UPPER)"
qt "count($KPI < $SIM_LOWER)"
```

On a test stack the simulation at current values matched the live count exactly on both sides. A
gap of more than a few percent means the band has a candidate this catalog does not model, or the
rule differs from the catalog. Do not use the what-if numbers in that case.

**Expected cut: count held crossings.** Every band rule here has `for: 5m`. (The fixed-ratio
`ResourceRateAnomaly` rules use 15 minutes, but they are not tunable.) Most crossings
last a minute or two and never become a flag, so momentary counts understate how much a wider band
cuts. Count the keys that stayed outside the band for 6 straight minutes instead. A held count is
how many are flagged at one moment, so its cut is a cut in flagged at a typical moment:

```bash
sim 2 0.5; qt "$(HELD "$KPI > $UPPER")"; qt "$(HELD "$KPI > $SIM_UPPER")"   # live, rebuilt: should be close
qt "$(HELD "$KPI < $LOWER")"; qt "$(HELD "$KPI < $SIM_LOWER")"                # two-sided bands: live, rebuilt
sim 3 0.5; qt "$(HELD "$KPI > $SIM_UPPER")"; qt "$(HELD "$KPI < $SIM_LOWER")"   # candidate; low side if two-sided
```

On a test stack, the held count for `LatencyP95Anomaly` averaged 55.5 over a day, against 54.4 live
flags. Momentary crossings averaged 862. Raising `K` from 2 to 3 cut held crossings by 54%, but
momentary crossings by only 37%.

A day-long average shows whether an instant result was typical. Run it once, for the current band
and the chosen candidate only. Each query takes about a minute on a large stack:

```bash
q "avg_over_time(($(HELD "$KPI > $UPPER") or vector(0))[1d:1h])"
sim 3 0.5; q "avg_over_time(($(HELD "$KPI > $SIM_UPPER") or vector(0))[1d:1h])"
```

For a Breach threshold, look at the KPI's own distribution in the scope you plan to override, then
count held crossings at the threshold now in force and at the candidate. The Breach rules here hold
for 5 minutes, so count series above the threshold for 6 straight minutes, as for bands. The example
uses the `job_type` level:

```bash
S='asserts:latency:p95{asserts_env!="", job="<job>", asserts_request_type="<type>"}'
qt "quantile_over_time(0.99, ${S}[$W])"
qt "count(count_over_time((${S} > <current>)[6m:1m]) >= 6)"     # at the threshold in force
qt "count(count_over_time((${S} > <candidate>)[6m:1m]) >= 6)"   # at the candidate
```

The cut between the last two lines is a cut in flagged at a typical moment. Check it with the
one-day average, as for bands.

For `ErrorLogRateBreach`, use the `job` level and the error-log KPI:

```bash
q "quantile_over_time(0.99, asserts:request:rate5m{asserts_request_type=\"logger\", asserts_request_context=\"error\", job=\"<job>\"}[$W])"
```
