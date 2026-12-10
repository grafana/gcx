---
name: kg-tune-insights
description: >-
  Tunes Knowledge Graph (kg) insights such as LatencyP95Anomaly or
  ErrorRatioBreach to a stack's own traffic. Analyzes how often each insight
  fires with gcx metrics queries over asserts:alerts, then simulates and
  suggests settings via gcx kg thresholds and suppressions. Use for "this kg
  insight fires too often" or "tune insight thresholds". For an empty graph or
  missing entities use diagnose-entity-graph.
allowed-tools: Bash, Read, Write, Edit
---

# Tune Knowledge Graph insights

Knowledge Graph insights ship with default thresholds that suit typical traffic. This skill fits
them to a stack's own traffic: it measures how an insight fires, then simulates and suggests
threshold and suppression settings for `gcx kg`.

A Knowledge Graph insight (also called an assertion) is recorded as the metric
`asserts:alerts{alertname="<insight>"}`. There is one series per firing assertion, and it exists only
while the alert fires. The skill measures three dimensions:

1. **Footprint**: how many series are flagged at once, at a typical moment and at peak, and whether
   the volume is steady or driven by spikes.
2. **Time flagged**: how many minutes each series spends flagged over the window, and how many
   different series that time is spread across.
3. **Frequency**: how many separate times each series is flagged, and how much of the volume comes
   from series that are flagged again and again.

An insight whose thresholds do not fit the stack's traffic usually shows several of these together:

- A low typical count with a peak many times higher.
- Many different series flagged over the window, each for only a few minutes.
- A small share of series producing a large share of flags.

An insight can also be **always on**: the same entities stay flagged for nearly the whole window.
Such an insight starts few flags, so it ranks low by times flagged, yet it shows on the same
services every time someone looks. It points to a condition that never clears on the stack, such as
an idle resource or a setting that stays out of range. Step 0's third ranking finds these.

## Core principles

1. Use gcx commands only. Do not call Grafana or Knowledge Graph APIs directly.
2. Analysis is read-only. Steps 0–3 and the what-if in Step 4 change nothing.
3. Every write needs the user's explicit confirmation of the exact command first: `kg thresholds
   upsert` and `delete`, `kg suppressions upsert` and `delete`, and `kg notifications upsert` and
   `delete`.
   Writes change alerting for the whole stack. Deletes refuse in agent mode without `--force`. Add
   it only after the user confirms that delete.
4. Apply one change at a time, then re-measure (Step 5). Stacking changes hides which one worked.
5. Back every recommendation with numbers from this run: current value, simulated value, expected cut.
6. Use the user's own service, job and environment names in findings. They make a finding concrete.
   Mask them only when the user says the report will be shared outside their team.
7. Frame findings as fit to the stack's traffic: alert volume, firing rate and thresholds that match
   the traffic. Describe fit, not faults: never describe an insight as faulty or as clutter. The
   defaults are generic, and tuning them to local traffic is expected.
8. Talk to the user in plain language. The analysis terms in this file (footprint, band,
   `K`, crossings) are for you. Translate them with the glossary in
   [references/report.md](references/report.md) before they reach the user, in progress updates as
   well as in the final report.
9. Offer only what the user can do: gcx commands on their own stack, or a request to Grafana
   Support. Do not cite Grafana's source repositories, rule files or internal code, and do not
   propose edits to the shipped rules. When a finding needs a shipped-rule change, say it cannot be
   changed from gcx and suggest contacting Grafana Support with the report.

## Inputs

| Input | Default | Use |
|---|---|---|
| insight | ask; offer the Step 0 ranking if the user has none in mind | the `alertname` value on `asserts:alerts` |
| context | current gcx context | the stack to measure (`--context`) |
| datasource | the context's default Prometheus datasource | `-d <uid>` when the context has none |
| window | `7d` | lookback for every step; one whole unit, such as `90m`, `24h`, `7d` or `1w` |

Each Bash call starts a fresh shell, so keep every variable and helper in one file and source it at
the start of every call. Write files there too, not in the user's working directory:

```bash
V="${TMPDIR:-/tmp}/kg-tune-insights"; mkdir -p "$V"
cat > "$V/vars.sh" <<'EOF'
V="${TMPDIR:-/tmp}/kg-tune-insights"
INSIGHT="LatencyP95Anomaly"
W="7d"                                                  # one whole unit: 90m, 24h, 7d or 1w
WN=${W%[mhdw]}; case "$W" in *m) U=1;; *h) U=60;; *d) U=1440;; *w) U=10080;; *) U=;; esac
case "$WN" in ''|*[!0-9]*|0*) U=;; esac                 # rejects 0d too
[ -n "$U" ] || { echo "W=$W: use one whole unit, such as 90m, 24h, 7d or 1w" >&2; return 1; }
WM=$(( WN * U ))                                        # minutes in the window
AON=$(( WM * 9 / 10 ))                                  # always on: flagged at least 90% of the window
A="asserts:alerts{alertname=\"$INSIGHT\", asserts_source_entity_type=\"\"}"
q(){ gcx metrics query "$1" -o table; }                 # add --context <ctx> -d <uid> when needed
qt(){ gcx metrics query "$1" --time "${T:?pin T in Step 2}" -o table; }    # T is pinned in Step 2
qv(){ gcx metrics query "$1" --time "$(( ${C:?set C, the change time} + 86400 ))" -o table; }   # C: Step 4d
# flag starts per series: starts <selector> <window> [offset]
starts(){ local s="$1"; echo "count_over_time((last_over_time(${s}[2m]) unless last_over_time(${s}[2m] offset 1m))[${2}:1m]${3:+ offset $3})"; }
ON=$(starts "$A" "$W")                                  # flags per series over the window
DAYS="count_over_time(max_over_time(${A}[1d])[$W:1d])"  # calendar days (UTC) with a flag
AO="(count_over_time(last_over_time(${A}[2m])[$W:1m]) >= $AON)"   # always-on series; 2m bridges sample gaps, as in starts
EOF
```

Start every later Bash call with `. "${TMPDIR:-/tmp}/kg-tune-insights/vars.sh"`: every code block
below assumes it. Append each variable you set later to the file (`cat >> "$V/vars.sh"`), never
only to the current shell.

To switch insight, rewrite the file from this block with the new `INSIGHT`, then redo Step 1, re-pin
`T` (Step 2's first line) and redo the what-if setup. Otherwise the old insight's metrics stay in
force.

When the defaults do not apply, add `--context` to every gcx command, and `-d` to every
`gcx metrics query`: the `q`, `qt` and `qv` helpers and the direct calls. `gcx kg` commands do not
take `-d`.

`asserts:alerts` also holds roll-up copies. An alert on a Service is copied to its Namespace and
Env, and those copies carry `asserts_source_entity_type`. They follow the original automatically,
and they would inflate every count: by 12–33% over a week on a test stack. `A` keeps the originals
only. Use `${A}` in every query, with the braces: in zsh, `$A[2m]` is read as an array index.

## Prerequisites

```bash
gcx config current-context
gcx kg status
```

`kg status` must report the Knowledge Graph as enabled and complete. If it fails with a config or
auth error, use the `setup-gcx` skill. If it reports the Knowledge Graph is not onboarded, stop.
This skill needs `asserts:alerts` data.

## Step 0: Pick the insight

If the user names an insight, use it. Otherwise rank the insights.

Rank the insights by times flagged over the window, and show the top 15:

```bash
# times flagged: separate flags per insight (can take minutes on a large stack; see below if it fails)
q "sum by (alertname) ($(starts 'asserts:alerts{asserts_source_entity_type=""}' "$W"))"
# flagged entities per insight: distinct services, pods, resources and so on
q "count by (alertname) (count by (alertname, asserts_entity_type, asserts_entity_name) (max_over_time(asserts:alerts{asserts_source_entity_type=\"\"}[$W])))"
# always-on entities per insight: entities with a series flagged at least 90% of the window
q "count by (alertname) (count by (alertname, asserts_entity_type, asserts_entity_name) (count_over_time(last_over_time(asserts:alerts{asserts_source_entity_type=\"\"}[2m])[$W:1m]) >= $AON))"
```

If any ranking query times out or hits a query limit, change the `W=` line in `vars.sh` to
`W="1d"` in place. Do not append a new line: `WM`, `AON`, `ON`, `DAYS` and `AO` are all built from
the `W` line. Rerun the ranking, and say it covers one day. Then set `W` back to `7d` for Steps 1–6. If
those queries also hit limits, keep `1d`, say every figure covers one day, and skip the
"5 or more days" count.

Times flagged is what a user experiences. It compares fairly across insights, because it does not
grow with how many labels an alert carries. Flagged entities shows how far an insight reaches. Do not
rank by distinct series. A series is one full label set, so an alert with many labels, or with
labels that change, such as pod names, shows far more series than entities.

Sort the first query's result and present the top 15 in one table:

| Column | Value |
|---|---|
| Times flagged | from the first query |
| Share of all flags | times flagged ÷ the sum over every insight in the first query, as a percentage |
| Flagged entities | from the second query, for the same insight |
| Always-on entities | from the third query, for the same insight; 0 when it has no row |
| Tunable | yes when the insight has a row in the [catalog](references/insight-catalog.md): the skill can simulate threshold settings for it |

On test stacks the top 15 covered 95–98% of all flags. Below the table:

- Say how much of all flags the 15 rows cover.
- Name any tunable insight that ranks below 15, with its rank, in one line. For example: "Also
  tunable, lower down: LatencyAverageAnomaly (#23)".
- List every insight with 5 or more always-on entities, from the third query, even when it ranks
  below 15 by times flagged. On one stack two such insights ranked below 20th by times flagged.
  For example: "Always on, lower down: AwsRDSNoCallsDuringLast7d (37 resources flagged nearly
  all week)".
- Say that any insight in the list, tunable or not, can be suppressed for a scope the user chooses.

Recommend the top tunable insight, and let the user choose. When an always-on insight is listed,
offer it as a second choice. An insight that is not tunable gets
Steps 2–3, a scoped suppression if one fits, and a report.

## Step 1: Resolve the insight's metrics

You need the insight's KPI metric, its eligible-population selector, its band metrics and its
sibling Breach. Look the insight up in [references/insight-catalog.md](references/insight-catalog.md).
Then confirm the row on this stack, because shipped rules change between releases.

First, pick one series that is firing now:

```bash
q "topk(1, ${A})"
```

From its labels, take `asserts_entity_type`, `asserts_entity_name`, `asserts_env`, `namespace`,
`job` and `asserts_request_type`. Leave out the flag for any label the series does not carry. Many
non-Kubernetes series have no `namespace`, for example. Then fetch the chart that backs the insight:

```bash
gcx kg insights chart --type <asserts_entity_type> --name <asserts_entity_name> \
  --env <asserts_env> --namespace <namespace> --insight "$INSIGHT" \
  --label job=<job> --label asserts_request_type=<asserts_request_type> --since 1h \
  --jq '{kpi: [(.metrics // [])[].query] | unique, upper: [(.thresholds // [])[].upperBoundQuery] | unique, lower: [(.thresholds // [])[].lowerBoundQuery] | unique}'
```

Read the result:

- `kpi` names the KPI metric (for example `asserts:latency:p95`). The chart multiplies latency by 1000 to show milliseconds.
- `upper` and `lower` name the band metrics. A `lower` of `[null]` or `[]` means the insight is **upper-only**, so the what-if in Step 4c has no low side.
- The chart filters to one entity. Take the eligible-population selector from the catalog, not from the chart.
- The chart can show a display metric instead of the one the rule compares. `RequestRateAnomaly`
  charts `asserts:request:rate5m` per minute, while the rule compares `asserts:request:rate5m:select`.
  Trust the catalog for the KPI selector.
- For a Breach insight the chart may return no threshold query (`upper` of `[null]` or `[]`). Take the
  threshold chain from the catalog's Breach section and from `gcx kg thresholds list`.
- For a Breach insight, split the firing series by `asserts_threshold_level` and, for error
  insights, by `asserts_error_type`. The split shows which threshold drives the flags. Anomaly
  insights carry no threshold level, so skip it for them:
  `q "count by (asserts_threshold_level, asserts_error_type) (${A})"`.

If the insight did not fire at all over the window (`q "count(count_over_time(${A}[$W]))"` is
empty), stop and tell the user there is nothing to tune. If it fired but no series is firing now,
use the catalog row as is and say so in the report. If the insight is not in the catalog, ask the
user for its KPI and band metrics, or limit the run to Steps 2–3. Those steps need only
`asserts:alerts`.

Add the insight's metrics to the file. The catalog's what-if adds the band inputs on top, from its
band-inputs table. The example is for `LatencyP95Anomaly`:

```bash
cat >> "$V/vars.sh" <<'EOF'
KPI='asserts:latency:p95{asserts_env!="", asserts_entity_type=~"^$|Service|ServiceInstance"}'
UPPER='asserts:latency:p95:anomaly_upper_threshold'
LOWER=''                      # empty for upper-only insights
BREACH='LatencyP95Breach'     # empty when the insight has no Breach sibling
EOF
```

## Step 2: Footprint

Pin one `--time` now, as a literal two minutes ago, and use it for every fixed-instant query from
here on, so the numbers add up:

```bash
echo "T=$(( $(date +%s) - 120 ))" >> "$V/vars.sh"; . "$V/vars.sh"   # re-pin whenever you rerun Steps 2–3
qt "avg_over_time((count(${A}) or vector(0))[$W:5m])"   # flagged at a typical moment
qt "max_over_time(count(${A})[$W:5m])"                  # flagged at peak
qt "avg_over_time((count($KPI) or vector(0))[$W:5m])"   # monitored at a typical moment (needs KPI)
```

`or vector(0)` counts the moments when nothing is flagged as zero. Without it, the average skips
them and describes only the busy moments.

Read two figures:

- **Peak ÷ typical** tells steady volume from spikes. A peak many times the typical count, such as
  10× or more, means spikes drive the volume. The verdict rules in
  [references/report.md](references/report.md) use this ratio.
- **Typical share** is flagged ÷ monitored, both as averages over the window. It gives the user a
  sense of scale, such as "about 12% of your operations at a typical moment". Skip it when the
  insight has no KPI selector. Do not compute a peak share: `asserts:alerts` is not a strict subset
  of the KPI series, so a ratio at one instant can mislead.

When the peak is far above the typical moment, find when it happened and what it covered:

```bash
# hourly peaks over the window, highest first (each value covers the hour that ENDS at its timestamp)
gcx metrics query "max_over_time(count(${A})[1h:5m])" --since "$W" --step 1h -o json \
  --jq '[(.data.result[0].values // [])[] | {t: (.[0] | todate), v: (.[1] | tonumber)}] | sort_by(-.v) | .[0:3]'
# what the top hour covered: pass that hour's END timestamp
gcx metrics query "topk(5, count by (asserts_env) (max_over_time(${A}[1h])))" --time <end-of-hour> -o table
gcx metrics query "topk(5, count by (job, asserts_request_type) (max_over_time(${A}[1h])))" --time <end-of-hour> -o table
```

A peak spread across many environments in the same hour is one stack-wide event. Band knobs and
scoped suppressions cannot target such an event. Peaks that recur on several days are worth
reporting with their timestamps. A peak confined to one job or environment can be handled with a
scoped lever in Step 4.

## Step 3: Time flagged

A snapshot cannot tell a stable firing set from a rotating one. "23 flagged now" fits two cases:

- The same 23 series are flagged all week. That is a stable set: real problems, or a condition that
  never clears (always on).
- About 23 are flagged at any instant, but each for a few minutes before a different batch lights
  up. That is short-lived firing.

Time flagged per series separates the two. Count the distinct series over the window too: a large
number of different series, each flagged briefly, is the rotating case.

Use the same unit throughout. A firing series is identified by its full label set. One entity can
emit several firing series, split by `asserts_request_type`, `job` or request context. Measure at
series granularity first. Then optionally repeat at entity granularity.

```bash
qt "count(count_over_time(${A}[$W]))"                                 # distinct series over the window
qt "avg(count_over_time(last_over_time(${A}[1m])[$W:1m]))"            # minutes flagged per series, mean
qt "quantile(0.5, count_over_time(last_over_time(${A}[1m])[$W:1m]))"  # minutes flagged per series, median
qt "sum(count_over_time(last_over_time(${A}[1m])[$W:1m]))"            # minutes flagged, total
# per entity (optional)
qt "count(count by (asserts_entity_name) (max_over_time(${A}[$W])))"
```

The time-flagged queries count the minutes in which each series had at least one sample. They give
total minutes per series over the whole window, summed across all of its firings. Do not count raw
samples instead: sample spacing on `asserts:alerts` is irregular, so samples cannot be converted to
minutes. A minute with no sample is not counted, so treat time flagged as a lower bound. A mean far
above the median means most series are flagged briefly, with a long tail. A median of a few `for:`
intervals (about 5–20 minutes over a week) confirms short-lived firing.

Pair the distinct count with Step 2's typical moment in one plain sentence, for example "65,000
different operations were flagged over the week, but only about 12% at any one moment".

### Step 3b: How often each series is flagged

Time flagged says nothing about repetition. It cannot tell one 15-minute flag from fifteen
1-minute flags. Count the separate flags (flag starts) per series. A flag starts when a
series is present and was not present a minute earlier. The 2-minute window bridges irregular
sample spacing, so a short gap does not count as a new flag. Widening it to 5 minutes changed the
total by under 1% on a test stack.

These use the `T` pinned in Step 2:

```bash
qt "sum($ON)"                    # times flagged, total
qt "quantile(0.5, $ON)"          # flags per series, median
qt "quantile(0.9, $ON)"          # flags per series, 90th percentile
qt "topk(5, $ON)"                # most frequent series
qt "count($ON == 1)"             # series flagged only once
qt "count($ON >= 10)"            # repeat flaggers
qt "sum($ON >= 10)"              # flags from repeat flaggers
qt "count($DAYS >= 5)"           # series with a flag on at least 5 calendar days (about 70% of a 7d window)
qt "count($AO) or vector(0)"      # always-on series: flagged at least 90% of the window
qt "count(count by (asserts_entity_type, asserts_entity_name) ($AO)) or vector(0)"   # always-on entities
qt "count(count by (asserts_entity_type, asserts_entity_name) (max_over_time(${A}[$W])))"   # flagged entities
```

Read the results:

- **Average length of one flag** is the minutes flagged by series that started a flag in the
  window ÷ times flagged. Series flagged for the whole window have no flag start, so leave them
  out: `qt "sum(count_over_time(last_over_time(${A}[1m])[$W:1m]) and $ON)"`. When the length sits
  near the rule's `for:`, most flags end as soon as they start.
- **Repeat flaggers** are series with 10 or more flags. Compare their share of series with their
  share of flags. A small share of series producing a large share of flags is the best target for
  a scoped change.
- **Daily repeaters** are series flagged on most days. They are usually a stable pattern in the
  traffic, such as a daily batch job, not a one-off event.
- **Always-on series** stay flagged for at least 90% of the window. When always-on entities are at
  least half of flagged entities (the last two queries), ask the user whether anyone acts on them. If the condition is real and wanted,
  such as a database kept idle on purpose, a scoped suppression fits. If someone should fix it, the
  report says so and suggests no change. Group them by scope with `$AO`, for example
  `qt "topk(10, count by (job, asserts_request_type) ($AO))"`, or by the scope labels below.

Find where the volume concentrates. Step 4 uses these lists for scoped fixes:

```bash
qt "topk(10, sum by (job, asserts_request_type) ($ON))"            # flags by job
qt "topk(10, count by (job, asserts_request_type) ($ON >= 10))"    # repeat flaggers by job
qt "topk(5, sum by (asserts_threshold_level, asserts_error_type) ($ON))"   # Breach insights: which threshold
```

For non-request insights, group by the labels that identify their scope instead, such as
`asserts_resource_type` or `namespace`.

A row with no `job` groups series that carry no `job` label, often outbound calls derived from
traces. Do not suppress on the missing label. Drill into the row by `asserts_source` and
`asserts_entity_name` instead:

```bash
AJ="asserts:alerts{alertname=\"$INSIGHT\", asserts_source_entity_type=\"\", job=\"\", asserts_request_type=\"<type>\"}"
ONJ=$(starts "$AJ" "$W")
qt "topk(6, sum by (asserts_entity_name, asserts_source) ($ONJ))"
```

When one source accounts for the row, such as `app_o11y_servicegraph`, a suppression on
`asserts_source` and `asserts_request_type` scopes it.

## Step 4: Suggest tuning with gcx kg

Map each finding to the smallest lever that addresses it. Simulate the lever before proposing it.

### 4a. Read the current knobs

Threshold records live in two categories, `request` and `resource`. Read the ones for this insight,
using the record names from the catalog. The example is for `LatencyP95Anomaly`:

```bash
gcx kg thresholds list --category request \
  --jq '.items[] | select(.record | test("^asserts:latency:(p95:threshold|p95:threshold_by_stddev|p95:threshold_margin|stddev:threshold_by_covar)$")) | {scope, record, expr, labels}'
```

`scope: global` is the shipped default. `scope: custom` is a value someone on this stack set. Check
existing suppressions that cover the insight, including ones with no `alertname`, so you do not
duplicate one:

```bash
gcx kg suppressions list --jq '.[]? | select((.matchLabels.alertname // ".*") as $a | "'"$INSIGHT"'" | test("^(" + $a + ")$"))'
```

### 4b. Pick the lever

| Finding | Lever | Reach | gcx command |
|---|---|---|---|
| Flags concentrated in a few jobs or sources (Step 3b `topk`) | Suppress the insight for those scopes | scoped | `gcx kg suppressions upsert` |
| Always-on entities (Step 3b) that the user knows about and does not act on | Suppress the insight for those scopes, or for the whole stack when every flagged entity is always on | scoped; **tenant-wide** for the whole stack | `gcx kg suppressions upsert` |
| Anomaly flags spread across the stack | Widen the band: raise `K` (volatile series) or `M` (stable series). Do not propose the covar knob: it cannot be simulated | **tenant-wide** | `gcx kg thresholds upsert` |
| Breach fires on a scope whose normal level sits above the default | Custom Breach threshold for that scope | scoped | `gcx kg thresholds upsert` with an `asserts_threshold_level` label |
| Error-ratio Breach flags come mostly from operations above the automatic threshold's cap | Raise the cap | **tenant-wide** | `gcx kg thresholds upsert` |
| Firing volume matters only for notifications | Longer notification `for:` | notification only | `gcx kg notifications upsert` |
| User never acts on the low side of a two-sided band | Raise `M` to 1 or more, which turns the low side off. It also widens the high side to at least 2× the prediction | **tenant-wide** | `gcx kg thresholds upsert` |
| Rule `for:` too short, eligible scope too broad, never acts on the high side | Shipped-rule change | not tunable from gcx | Contact Grafana Support with the report |

Prefer scoped levers. Use a tenant-wide knob only when the firing is spread across the stack and the
what-if shows a clear cut.

### 4c. Simulate before you propose

**Band knobs.** Follow the what-if section of the
[catalog](references/insight-catalog.md#what-if-queries):

1. Simulate at the current `K` and `M` first (`sim <K> <M>` with the values from Step 4a), at one
   fixed `--time`. If the momentary crossings do not match the live band within a few percent,
   stop: the stack's band differs from the catalog.
2. Simulate two or three candidates, for example `K` = 3 and 4, and `M` raised by half. For a
   latency band, skip `K` when no band has a stddev term: then only `M` moves the band. For
   a two-sided band, simulate each side on its own and show them as two columns, unusually high and
   unusually low. A margin `M` of 1 or more turns the low side off for every series and widens
   the high side to at least 2× the prediction, so treat it as turning off the low side.
3. Report each candidate's cut in held crossings relative to the current band, per side. Held
   crossings respect the rule's `for:`. Momentary crossings understate the cut. A held-crossing cut
   is a cut in operations flagged at a typical moment, not in times flagged.
   Unusually low traffic can mean an outage upstream, so never propose turning off the low side on
   your own. Show the per-side numbers and let the user decide.
4. Confirm the chosen candidate with the one-day held average.

A wider band also delays real anomalies. Say so next to the expected cut.

**Breach thresholds.** Use the Step 1 split by `asserts_threshold_level` to see which threshold
drives the flags, then follow the [catalog](references/insight-catalog.md#breach-what-if):

- Mostly `automatic` (error ratio): rebuild the rule and swap in a candidate cap. The percentile is
  part of the shipped rule, so it cannot be changed from gcx.
- One scope above the default: compare the KPI's p99 in that scope with the threshold in force,
  then count held crossings at the current and the candidate threshold.

Units are in the catalog: seconds for latency, a ratio from 0 to 1 for errors.

**Suppressions.** The expected cut is that scope's share of times flagged, using `ON` from Step 3b.
For always-on entities, times flagged understates the effect. Report the share of flagged entities
the suppression removes instead, with the last query. An entity that also has flagged series
outside the scope stays flagged, so it does not count:

```bash
AS="asserts:alerts{alertname=\"$INSIGHT\", asserts_source_entity_type=\"\", job=\"<job>\", asserts_request_type=\"<type>\"}"   # the scope to suppress
ONS=$(starts "$AS" "$W")
qt "sum($ONS) / sum($ON)"
# always-on entities: share of flagged entities whose every flagged series is in the scope
qt "(count(count by (asserts_entity_type, asserts_entity_name) (max_over_time(${AS}[$W])) unless count by (asserts_entity_type, asserts_entity_name) (max_over_time(${A}[$W]) unless max_over_time(${AS}[$W]))) or vector(0)) / count(count by (asserts_entity_type, asserts_entity_name) (max_over_time(${A}[$W])))"
```

### 4d. Apply (only after the user confirms)

Show the exact command and the expected cut, then wait for explicit confirmation. Run preparation
and writes in separate calls, so nothing is applied before the user answers.

**Scoped suppression.** Write the file and validate it with `--dry-run`:

```bash
cat > "$V/suppress-insight-scope.yaml" <<'EOF'
disabledAlertConfigs:
  - name: <insight>-<job>-tuning
    matchLabels:
      alertname: <insight>
      job: <job>
      asserts_request_type: <type>
EOF
gcx kg suppressions upsert -f "$V/suppress-insight-scope.yaml" --dry-run
```

After the user confirms, apply it:

```bash
gcx kg suppressions upsert -f "$V/suppress-insight-scope.yaml"
```

A suppression drops matching alerts before they become insights. They disappear from
`asserts:alerts` and from the graph. Matching is on labels, and values may be regular expressions.

**Custom Breach threshold for one scope.** The value must be above the threshold now in force for
that scope, or the scope gets more flags, not fewer. Copy every label value from the firing series:

```bash
gcx kg thresholds upsert --record asserts:latency:p95:threshold --expr 3 \
  --label asserts_threshold_level=job_type --label job=<job> --label asserts_request_type=<type>
```

The backend matches on record and labels. A new numeric `--expr` on the same labels updates the
threshold in place. A change of labels creates a second threshold. Offer to delete the old one
with `gcx kg thresholds delete --force`, passing the record, expr and labels shown by
`thresholds list`. Run it only after the user confirms.

**Tenant-wide knob** (band `K` or `M`, or the automatic error-ratio cap). Upsert it with no
labels. The rules read these knobs with `on()` or `scalar()`, so a labelled copy breaks them.

```bash
gcx kg thresholds upsert --record asserts:latency:p95:threshold_by_stddev --expr 3
```

At least 15 minutes after the change, check that the knob is a single series with a steady value:

```bash
q "count(asserts:latency:p95:threshold_by_stddev)"
q "max_over_time(asserts:latency:p95:threshold_by_stddev[15m]) - min_over_time(asserts:latency:p95:threshold_by_stddev[15m])"
```

The count must be 1. After the switch has settled, the spread must be 0. A spread that keeps coming
back means the custom and global values are both being written. If you see that, report the
problem and offer to delete the custom value with
`gcx kg thresholds delete --record <record> --expr <value> --force`. Run it only after the user
confirms.

**Notification `for:`.** Every config that is not silenced sends its own notifications, with its own
`for:`. List the configs and find every one whose `matchLabels` match the insight's alerts, such as
its `alertname` or a scope label:

```bash
gcx kg notifications list -o yaml
```

- **None match:** the insight sends no notifications, so there is nothing to delay. Say so, and do
  not create a config: a new one would start sending notifications.
- **Some match:** raise `for:` on every matching config. Raising it on one leaves the others
  notifying at their old pace. When a config's `matchLabels` also cover other insights, say so: the
  change delays those too.

For each matching config, save the original and make a copy:

```bash
gcx kg notifications get <name> -o yaml > "$V/notification-original-<name>.yaml"
cp "$V/notification-original-<name>.yaml" "$V/notification-<name>.yaml"
```

Add or raise `for:` in each copy with the Edit tool, and show the user the changes. Write each
original `for:` value (or "none") into the report's undo section: the saved files do not outlast
the session. After the user confirms, upsert the copies:

```bash
gcx kg notifications upsert -f "$V/notification-<name>.yaml"
```

This delays notifications only. The insight still fires in the graph, so its flag counts do not
change.

Do not run `gcx kg thresholds update -f`. It replaces the whole threshold config and removes anything
missing from the file.

After every write, record its time as a Unix timestamp, in `vars.sh` and in the report. Step 5 needs
it, and may run in a later session:

```bash
echo "C=$(date +%s)   # time of the change" >> "$V/vars.sh"
```

## Step 5: Verify the change

Rules and suppressions take effect within minutes. Rolling windows take as long as the window to
converge. At least 24 hours after the change, compare the day before it with the day after it. `qv`
pins every query to 24 hours after the change time `C` from Step 4d, so the "day before" window ends
exactly at the change, however late the check runs. In a new session, set `C` from the report first:

```bash
qv "avg_over_time((count(${A}) or vector(0))[1d:5m] offset 1d)"   # day before
qv "avg_over_time((count(${A}) or vector(0))[1d:5m])"             # day after
qv "count(count_over_time(${A}[1d] offset 1d))"    # distinct series, day before
qv "count(count_over_time(${A}[1d]))"              # distinct series, day after
qv "sum($(starts "$A" 1d 1d))"                     # times flagged, day before
qv "sum($(starts "$A" 1d))"                        # times flagged, day after
```

Compare each change with the figure its expected effect was stated in. A band or threshold change
uses flagged at a typical moment (the first two lines). A suppression uses times flagged (the last
two lines).

Then re-run the full Steps 2–3 once a whole window has passed, re-pinning `T` first. If the cut is far below the
simulation, offer to roll back with the undo command from
[references/report.md](references/report.md#undo-commands), and run it only after the user
confirms.

## Step 6: Report

Write the report for the person who runs the stack, with the template, glossary and verdict rules
in [references/report.md](references/report.md). Save it to a file only if the user asks.

Run the chart command and paste its output into the report. It plots the hourly peak, so spikes
stay visible; a plain hourly sample misses them:

```bash
gcx metrics query "max_over_time(count(${A})[1h:5m])" --since "$W" --step 1h -o graph
```

State each change's effect in the figure it was simulated in:

- A suppression: "about N% fewer flags", where N is the scope's share of times flagged (Step 4c).
  For always-on entities: "about N% fewer flagged <entities>", named by
  `asserts_entity_type` (services, RDS instances and so on), from the share of flagged entities.
- A band or threshold change: "about N% fewer flagged at a typical moment", where N is the
  what-if's cut.
- A notification `for:` change: no change in flags. Say which configs now wait longer before they
  notify.

### Step 6b: Early-warning note (optional)

Skip this step when `BREACH` is empty. For an anomaly insight with a sibling Breach, the **lead
rate** shows whether the insight tends to warn before the hard-threshold alert. It is the share of
Breach onsets where the insight flagged the same service, in the same environment, at some point
in the 30 minutes before the Breach started:

```bash
E='asserts_env, asserts_entity_name'
B="count by ($E) (asserts:alerts{alertname=\"$BREACH\", asserts_source_entity_type=\"\"})"
BOFF="count by ($E) (asserts:alerts{alertname=\"$BREACH\", asserts_source_entity_type=\"\"} offset 5m)"
AWIN="count by ($E) (max_over_time(${A}[30m] offset 5m))"   # anomaly at any point in the 30 minutes before
ONSETS="(($B) unless on ($E) ($BOFF))"                       # Breach started in the last 5 minutes
q "sum_over_time(count($ONSETS)[$W:5m])"                     # Breach onsets
q "sum_over_time(count($ONSETS and on ($E) ($AWIN))[$W:5m])" # ...flagged in the 30 minutes before
```

The lead rate is the second number ÷ the first. Use `sum_over_time`, not `avg_over_time`: an average
skips the moments where a count is empty, which inflated the rate 4–40× on test stacks. A 5-minute
step samples each onset once, because an onset stays an onset for 5 minutes.

When the lead rate is meaningful, such as a third or more, add one line to the report. Put it next
to any suggested change that would cut this insight's flags, because a wider range can cost some of
that warning. When it is small, leave the line out. Anomaly insights also catch problems that never
reach the hard threshold, so a low lead rate is not a finding against the insight. The lead rate never drives a suggested change on its own.

The 30-minute look-back is about 6× the usual 5-minute `for:`. A different horizon shifts the
figure.

## Caveats

- One stack per run. Confirm a finding holds on more than one stack before you change a shared
  default.
- Global knobs are shared by every insight that uses them. For example, the request-rate knobs
  feed both `RequestRateAnomaly` and `LoggerRateAnomaly`. Simulate every insight a knob feeds
  before you propose changing it.
- Customer-defined insights (custom Prometheus rules) are outside the catalog. Inspect them with
  `gcx kg prom-rules list` and measure them with Steps 2–3 only.

## Related skills

- `diagnose-entity-graph`: the graph is empty or entities and edges are missing.
- `investigate-alert`: one specific firing alert, rather than an insight's overall firing pattern.
