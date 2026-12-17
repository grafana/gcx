# Report template and plain-language glossary

The person reading the report runs their own stack. They know their services and their traffic.
They do not know the Knowledge Graph's internal metric names or this skill's analysis terms. Write
for them:

- Lead with the answer: what to change, what it gains and what it costs.
- Use the glossary below for every term. Keep metric names, record names and PromQL out of the
  report body. They belong in the command blocks and in the details section only.
- Give durations in minutes or hours, times in UTC with the date, and shares as percentages.
  Round to two significant figures, for example "about 160", "18%", "38% fewer".
- Follow SKILL.md principles 6 and 7: the user's own names, and a neutral tone.

## Glossary

Use the term on the right in anything the user reads.

A series is one full label set, and what it stands for depends on the insight family. Use that
family's unit wherever the glossary says *items*:

| Insight family | One series is roughly | Say *items* as |
|---|---|---|
| Request insights: rate, errors, latency (`RequestRateAnomaly`, `ErrorRatio…`, `Latency…`) | one service's request type and context, such as outbound `HTTP POST` | operations |
| Resource insights (`Saturation`, `ResourceRateAnomaly`) | one resource on one entity, such as a disk or a CPU | resources |
| Log insights (`LoggerRateAnomaly`, `ErrorLogRateBreach`) | one service's log level, such as warn or error | log streams |
| Frontend insights (`Frontend…`) | one page and error type, on one frontend app | pages |
| Anything else (Kubernetes, host, probe and custom alerts) | whatever the alert's labels identify | alerts |

Always give the entity count next to the series count, because entities are what users recognize:
"73,000 flagged operations across 1,500 services".

| Internal term | Say instead |
|---|---|
| firing series, assertion series | flagged *items* |
| entities | services (or pods, nodes and so on, by `asserts_entity_type`) |
| eligible population | monitored *items* |
| flag starts | times flagged |
| flags per series | times each *item* was flagged |
| repeat flaggers (10 or more flags) | *items* flagged again and again |
| daily repeaters | *items* flagged on most days |
| always-on series (flagged at least 90% of the window) | *items* flagged nearly all the time |
| footprint | how many *items* are flagged at once |
| avg concurrent firing | flagged at a typical moment |
| max concurrent firing | peak, spike |
| distinct series over the window | different *items* flagged over the window |
| minutes flagged per series | time flagged (in minutes) |
| band, anomaly threshold | expected range |
| upper / lower band side | unusually high / unusually low |
| `K`, `threshold_by_stddev` | width of the expected range, in standard deviations |
| `M`, `threshold_margin` | minimum width of the expected range, as a percentage of the predicted value |
| lead rate | early warning: how often this insight flagged a service before its hard-threshold alert (Breach) started |
| times flagged (flag starts) cut | "about N% fewer flags" |
| held-crossing cut (what-if output) | "about N% fewer flagged at a typical moment", never crossing counts |
| tenant-wide knob | a setting that applies to every service on the stack |
| scoped lever | a change that applies only to the named service or job |
| suppression | stop flagging this insight for the named scope |
| shipped rule change | a change Grafana makes to the built-in insight rules |

## Verdict

Open the summary with one of these lines. Pick the first that fits:

1. **Always on**: always-on entities are at least half of flagged entities, both counted in
   SKILL.md Step 3b. Name the condition that stays true and the services it covers. Then ask whether anyone
   acts on it, before suggesting a suppression.
2. **Mostly driven by spikes**: the peak is at least 10× the typical moment (Step 2), and the top
   hour's drill-down shows the spike spread across many environments or jobs at once.
3. **Tuning recommended**: at least one change simulates a cut of 20% or more: in flags, in
   flagged at a typical moment, or in flagged entities for a suppression of always-on entities.
4. **Fits your traffic well**: no change simulates a cut of 20% or more. Say so plainly, and do not
   invent changes.

A run can carry both a pattern (1 or 2) and 3. Then lead with the pattern and still list the
changes.

## Template

Fill every `<…>`. The template says operations; use the insight family's unit from the glossary.
Drop anything that does not apply, such as "Early warning" for an insight with no sibling Breach, or
the monitored count for an insight with no KPI selector. Do not leave an empty heading.

````markdown
## <Insight> on <stack>: last <window>

**<Verdict line>.** <One or two sentences: at a typical moment this insight flags about <N> of your
<M> monitored operations (<P>%). <Where most of the volume comes from.> <What the suggested changes
would do, as a range.>>

<Run Step 6's graph command and paste its output here, in a code block, followed by one sentence on
what it shows. Never leave this line as a placeholder.>

### What we found

- **<Pattern in four words>:** <plain sentence with the number>. Example: "Usually quiet, with
  spikes: about 160 operations are flagged at a typical moment. Peaks reached 8,700 on Nov 19 at
  09:00 UTC and 5,400 on Nov 19 at 15:00 UTC."
- **How often:** <N> flags in total. The typical operation was flagged <median> times (one in ten,
  <p90> or more times). Each flag lasted about <N> minutes.
- **Flagged again and again:** <P>% of operations were flagged 10 or more times, producing <P>% of
  all flags. The most frequent, <name>, was flagged <N> times, about <N> a day.
- **Flagged nearly all the time** (when any): <N> of <N> <entities, by type> stayed flagged for
  at least 90% of the window, such as <name>.
- **Where it concentrates:** <top job or service> accounts for <P>% of all flags.
- **Early warning** (optional, SKILL.md Step 6b): this insight was already flagging the service up
  to 30 minutes before <P>% of <Breach in plain words> alerts started.

### Suggested changes

Nothing changes until you confirm. Apply one change at a time.

| # | Change | Expected effect | Applies to | Trade-off |
|---|---|---|---|---|
| 1 | <plain description> | about <P>% fewer flags (suppression) / about <P>% fewer flagged at a typical moment (setting change) | <job> only / every service | <what they stop seeing> |

<If something cannot be tuned from gcx:> **<Pattern>** can't be adjusted from gcx. If it keeps
recurring, contact Grafana Support and include the timestamps above.

### How to apply and undo

<Once a change is applied, add: "Applied at <UTC time> (<Unix timestamp>). Check the effect after
<UTC time + 24 hours>.">

**1. <Change>**

```bash
<apply command, with --dry-run first where it exists>
```

Undo:

```bash
<undo command>
```

### Details

<The diagnostic table, for readers who want the numbers behind the summary. Use glossary terms in
the first column.>

| Measure | Value |
|---|---|
| Operations flagged (typical moment / peak) | <N> / <N> |
| Share of monitored operations flagged at a typical moment | <P>% |
| Peak vs typical moment | <N>× |
| Distinct operations flagged over the window | <N> across <N> services |
| Times flagged, total | <N> |
| Times flagged per operation (median / 90th percentile / most) | <N> / <N> / <N> |
| Operations flagged 10 or more times (share of operations / share of flags) | <P>% / <P>% |
| Operations flagged on 5 or more days | <N> |
| Operations flagged at least 90% of the window | <N> across <N> services |
| Time flagged per operation (median / mean) | <N> / <N> minutes |
| Length of one flag (average) | <N> minutes |
````

## Undo commands

| Change | Undo |
|---|---|
| Suppression | `gcx kg suppressions delete <name> --force` |
| Custom Breach threshold that did not exist before | `gcx kg thresholds delete --record <record> --expr <new value> --label … --force` with the same labels |
| Custom Breach threshold that replaced an earlier custom value | `gcx kg thresholds upsert --record <record> --expr <old value> --label …` |
| Tenant-wide setting (range width or error-ratio cap) that was at the default (`scope: global` in Step 4a) | `gcx kg thresholds delete --record <record> --expr <new value> --force` |
| Tenant-wide setting that already had a custom value | `gcx kg thresholds upsert --record <record> --expr <old value>` |
| Notification `for:` | For each changed config, set `for:` back to the original value the report states, or remove the key if the original was "none", then `gcx kg notifications upsert -f <file>` |

Delete commands ask for confirmation on a terminal, and refuse in agent mode without `--force`. The
undo commands carry `--force` because the user confirms them in the conversation first. Never run
one without that confirmation.
