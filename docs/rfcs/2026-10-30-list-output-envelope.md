# List output envelope

**Status**: open

## Summary

Every list command's structured output (`-o json`, `-o yaml`, `-o agents`) becomes one fixed envelope:

```json
{"type": "gcx.list", "schema_version": "1", "metadata": {...}, "items": [...]}
```

`metadata` is always present and always has the same keys, so an agent reads the truncation, limit, count and filter state of any list from one place, without knowing which command produced it and without reading stderr. `items` is always an array of objects. Table, wide and text output do not change.

The envelope replaces the `list_meta` sibling key described in the output guide's [bounded lists](../design/output.md#disclose-bounded-lists-with-list_meta) section. New list commands adopt it once the shared helpers land. Shipped commands move in two kinds of breaking change: the PostgreSQL, MySQL, MSSQL and ClickHouse discovery commands when they gain `--filter` and `--limit`, and a later migration of every command that emits `list_meta`, delivered as a stack of PRs by area, the last of which removes `list_meta`. Each of these changes waives the [design rule](../../DESIGN.md#choose-the-result-and-its-protocol) that previously shipped shapes stay intact, and needs maintainer approval in its own PR.

## Motivation

gcx list output has no common shape. The SQL datasources' `list-tables` commands alone produce three:

```jsonc
// postgres, mysql, mssql: raw query result, positional rows
{"columns": [{"name": "schema", "type": "string"}, ...], "rows": [["public", "events", "BASE TABLE"]]}

// clickhouse, bigquery: bare array (no room for metadata)
[{"database": "default", "name": "events", "engine": "MergeTree"}]

// athena: strings, with list_meta only when truncated
{"items": ["events", "orders"], "list_meta": {...}}
```

The current truncation contract adds a `list_meta` key beside the items when, and only when, the page was truncated. That fixed silent truncation for the commands that adopted it, but leaves three problems:

1. **The payload key varies.** `datasources list` uses `datasources`, `docs search` uses `results`, and others use `items`. An agent has to know each command's key before it can find the items.
2. **Absence is the signal.** "No `list_meta` means complete" works only if the reader knows the command participates in the contract. A command that never adopted it looks identical to a complete result.
3. **It says nothing about a complete list.** A complete list carries no limit, count or filter information, so an agent cannot tell whether `--limit` was applied, what was filtered, or how many items exist without a second call.

Stderr does not close the gap. Agents routinely run `gcx ... -o json 2>/dev/null | jq ...`, and an agent should never need to parse both streams to understand the outcome.

Extensions make this more pressing. An extension runs gcx commands through the host and parses their output, and the [extensions design](2026-12-10-third-party-extensions.md) notes that this output has no schema or versioning promise yet. A typed, versioned list envelope is the first such promise for the most common output kind.

The immediate driver is grafana/gcx#1670, which adds `--filter` and `--limit` to the SQL discovery commands. Athena and BigQuery have shipped that part already, on `list_meta` and a stderr-only warning respectively. PostgreSQL, MySQL, MSSQL and ClickHouse have not. Their discovery output shipped in v1 releases, so moving it to any new shape is a breaking change; doing it once, together with the new flags, is cheaper for callers than changing twice.

## Scope

In scope:

- The structured-output envelope for gcx commands that return a list of items.
- The `metadata` schema, its population rules, and the paired stderr hint.
- `--json` field selection, `--jq`, field discovery and agent spill references on the envelope.
- The transition from `list_meta`, including which commands move when.

Out of scope:

- Single-object output and query results (time series, log lines, query data frames). A meta/payload split for those is a separate proposal.
- Default `--limit` values. Each command keeps its current default; making defaults consistent is a separate step of grafana/gcx#1031.
- Pagination. A command that fetches a page still reports it through `metadata`; this RFC does not add cursors.
- Raw passthrough output (`gcx api`), which keeps the server's shape.
- Output written by extension commands. Extensions write raw bytes through the host, not through gcx codecs, so gcx cannot apply the envelope to them. A helper in the extension SDK could come later.

## User experience

An agent lists PostgreSQL tables in a large schema, narrowed to names containing `events`:

```console
$ gcx datasources postgres list-tables --schema public --filter events -o json
```

```json
{
  "type": "gcx.list",
  "schema_version": "1",
  "metadata": {
    "truncated": true,
    "limits": {"requested": 500, "hardcap": null},
    "counts": {"returned": 500, "total": null},
    "filters": {
      "applied": {"--schema": "public", "--filter": "events"},
      "available": ["--filter", "--schema"]
    },
    "next": "gcx datasources postgres list-tables --schema public --filter events -o json --limit 1000"
  },
  "items": [
    {"schema": "public", "name": "events", "type": "BASE TABLE"},
    {"schema": "public", "name": "events_2026_01", "type": "BASE TABLE"}
  ]
}
```

The agent sees that the list was cut at the 500 it asked for, that the total is unknown, which filters were applied, which flags could narrow it further, and the exact command that fetches more. It can tighten `--filter`, or run `next`.

When the result is complete, the shape is the same:

```json
{
  "type": "gcx.list",
  "schema_version": "1",
  "metadata": {
    "truncated": false,
    "limits": {"requested": 500, "hardcap": null},
    "counts": {"returned": 42, "total": 42},
    "filters": {"applied": {"--schema": "public"}, "available": ["--filter", "--schema"]},
    "next": null
  },
  "items": [ ... ]
}
```

The same jq paths work on every list command:

```bash
gcx <any list command> -o json | jq '.items[].name'
gcx <any list command> -o json | jq '.metadata.truncated'
```

A human at a terminal sees the usual table on stdout and, when truncated, one hint on stderr built from the same metadata:

```text
hint: showing first 500; more results are available. Narrow with --filter or --schema, or see more with: gcx datasources postgres list-tables --schema public --filter events --limit 1000
```

## Technical design

### Envelope

| Key | Type | Meaning |
|---|---|---|
| `type` | string | Always `gcx.list`. |
| `schema_version` | string | `"1"` for the shape in this RFC. |
| `metadata` | object | List state; see below. Always present. |
| `items` | array of objects | The listed items. Always present; `[]` when empty. |

A list of scalars (Athena and BigQuery discovery, `metrics list-names`) wraps each value as `{"name": <value>}`, so `.items[].name` works there too.

No other top-level keys are allowed. Information a command used to put beside its items moves into `metadata`: diagnostics (for example Prometheus search `warnings`) into `metadata.warnings`, and data that describes the request rather than the list (the seed trace of `tempo baseline`, the `pageId` of `pages list-versions`, a resolved time window) into `metadata.context`. Both are described under [`metadata`](#metadata).

Commands whose result is a report rather than a list stay outside `gcx.list`: `tempo exceptions`, error-tracking `releases status` and error-tracking `heatmaps report`. Their bound is not the items (traces sampled, values per section), so `counts` and `truncated` would mislead. Each keeps its own in-payload `truncated` field and its stderr hint.

The PostgreSQL, MySQL and MSSQL discovery commands return `{columns, rows}` with positional rows today. In the envelope each item is a row object keyed by column name, and `metadata.context.columns` carries the column names and types.

`type` and `schema_version` are the discriminators the [design rules](../../DESIGN.md#choose-the-result-and-its-protocol) require of every new gcx-owned envelope, and follow the `gcx.<name>` / `"1"` convention of `gcx.mutation`, `gcx.artifact_receipt` and `gcx.spill_reference`. One `type` covers all lists: consumers dispatch on the shape, and what an item is follows from the command they ran.

Adding a key to `metadata` stays within version `1`, and consumers must ignore keys they do not know. Removing, renaming or retyping a key, or changing what a key means, bumps `schema_version`.

### `metadata`

Every key is always present. `null` means unknown or not applicable. There are no sentinel values (`-1`, `""`): a sentinel survives arithmetic and comparison as if it were real, and `null` does not.

| Key | Type | Meaning |
|---|---|---|
| `truncated` | bool | `true` when items matching the request were left out. |
| `limits.requested` | int or null | The effective `--limit`. `null` when unbounded (`--limit 0`). |
| `limits.hardcap` | int or null | A gcx safety cap that bounded the fetch, set only when that cap, not `--limit`, was the bound. |
| `counts.returned` | int | Number of units in this page. Usually the length of `items`; a command whose bound counts something else (traces sampled, values) states its unit in its help and reports that. |
| `counts.total` | int or null | Size of the complete set after the command's filters, only when actually observed. Never estimated. |
| `filters.applied` | object | The effective filters, keyed by flag name with dashes (`--schema`): those the user set, plus defaults that narrow the list (for example a default `--status`). Values follow the flag's type: a string, number or bool, an array for a repeated flag, an object for a map flag. `{}` when none. |
| `filters.available` | array of strings | Flags that narrow this list, with dashes, spelled as in `applied`. `[]` when the command has none. |
| `next` | string or null | A runnable command that retrieves more. `null` when not truncated, or by default when `hardcap` was the bound (see the population rules for the one exception). |
| `warnings` | array of strings | Diagnostics about the result, such as a backend that reported a partial answer. Always present; `[]` when none. |
| `context` | object | Request data the command echoes back. `{}` when none. |

`metadata` is a superset of today's `list_meta`:

| `list_meta` | `metadata` |
|---|---|
| `truncated` (present only when true) | `truncated` |
| `returned` | `counts.returned` |
| `total` (omitted when unknown) | `counts.total` (`null` when unknown) |
| `cap` | `limits.hardcap` |
| `continue` | `next` |
| — | `limits.requested`, `filters` |

The population rules carry over from `list_meta`, plus one rule for complete pages, which `list_meta` never described because it was omitted there:

- **`total` is observed, never guessed.** When `truncated` is `false`, `counts.total` equals `counts.returned` for every source: the command saw the whole set. On a truncated page, a fully fetched source reports the total, and a paginated or over-fetched source reports `null`.
- **`next` is derived from the real invocation.** It is built from the process argv with any prior `--limit` removed, so the user's filters survive. With a known total it suggests `--limit 0`; with an unknown total it suggests double the number returned; on a hardcap page it is `null`, because no `--limit` can beat the cap. The one exception is a command whose own continuation is runnable despite the cap (for example k6 project limits, where `--limit <total>` works up to the API's maximum). It may supply `next` explicitly, and the hint then names it.
- **`hardcap` wins over `requested`.** When the cap was the bound, the page is truncated, `next` is `null` unless the command supplied its own as described above, and the hint tells the reader to narrow with filters.
- **`filters` comes from the command's declared filter flags.** A command names its filter flags once; `available` lists all of them. `applied` is the effective filters: the declared flags the user changed, plus defaults that narrow the list and positional arguments the command passes in. Non-filter flags (output, datasource, context, sort order, scope) never appear.

### Shared helpers

The envelope is produced by typed helpers in `internal/output` that sit beside the `list_meta` helpers and replace them in the migration. The Go API below is the shape the helpers have; the contract is the output, not the Go API:

```go
items, r := cmdio.OverFetchedList(rows, opts.Limit)
page := cmdio.NewListPage(items, r, cmd.Flags(), cmdio.ListOptions{
    FilterFlags: []string{"filter", "schema"},
})

if err := cmdio.EncodeList(&opts.IO, cmd.OutOrStdout(), page, resp); err != nil { ... }
opts.IO.EmitListPageHint(cmd.ErrOrStderr(), page.Metadata, listOpts)
```

A constructor decides the page's state from the source's shape:

| Source shape | Constructor | `total` when truncated |
|---|---|---|
| Fully fetched | `CompleteList(items, limit)` | observed |
| Paginated, server reports more pages | `PagedList(returned, limit, serverHasMore, safetyCap)` | `null`, or observed via `WithTotal` |
| Paginated or SQL, no more-pages signal | request `limit+1`, then `OverFetchedList(items, limit)` | `null` |
| Cut short by the server, no limit can fetch more | `TruncatedList(returned, cap)` | `null` |

On a complete page every constructor reports `total` equal to `returned`.

`EncodeList` writes the envelope for `json`, `yaml` and `agents`. For the command's other codecs (table, wide, text, csv) it passes the value the command renders today, usually its existing result type, so human and CSV output are unchanged.

The stderr hint is derived from `metadata` only, so the hint and the payload cannot disagree. It goes through the shared hint helper, as the `list_meta` hint does today, so agent mode gets the structured hint event with `next` as its command. When `filters.available` is non-empty the hint names those flags before suggesting `next`.

### Field selection, discovery and spill

The page type implements the existing `output.ListEnvelope` interface with `ListItemsKey()` returning `items`. That is how field selection, discovery and agent spill references already find the items of a typed envelope, so the envelope needs no new recognition rule. gcx does not recognize the envelope by key names on arbitrary maps: `{metadata, items}` is also the Kubernetes List shape, and raw passthrough output such as `gcx api` must keep whole-object behavior. Recognition of dynamic maps that carry a valid `list_meta` stays until the migration removes `list_meta`.

- `--json a,b` selects fields inside each item and keeps `type`, `schema_version` and `metadata` unchanged.
- `--jq` runs on the whole envelope.
- `--json list` / `--json ?` discovery samples the first item and never lists `metadata.*`, `type` or `schema_version`. An empty list falls back to the item type's fields.
- An agent spill reference counts and previews `items`. Its `total_items` is the number of items written to the spill file, which usually equals `metadata.counts.returned` (they differ when the command counts another unit); the size of the complete set stays in `metadata.counts.total` inside the file.
- The agent field-selection hint is unchanged.

### Transition from `list_meta`

```mermaid
flowchart LR
    A["This RFC<br/>(design approval)"] --> B["Helpers + output guide<br/>(both shapes supported)"]
    B --> C["New list commands<br/>emit the envelope"]
    B --> E["First adopters (breaking)<br/>SQL discovery commands<br/>waiver per PR"]
    B --> D["Migration (breaking)<br/>shipped list_meta commands + skills<br/>list_meta removed, waiver"]
```

1. **Design.** This RFC records the design. The output guide and contributor skills keep describing `list_meta` until the helpers exist.
2. **Helpers.** The envelope helpers land beside the `list_meta` helpers, and the output guide's bounded-lists section is rewritten in the same change: new list commands, and list commands whose output shape changes for other reasons, must use the envelope, and `list_meta` is deprecated. Existing commands keep emitting `list_meta`; the helpers change itself breaks nothing.
3. **First adopters.** The PostgreSQL, MySQL, MSSQL and ClickHouse discovery commands from grafana/gcx#1670 move from `{columns, rows}` or a bare array to the envelope when they gain `--filter` and `--limit`. Those commands shipped in v1 releases, so each of these changes is breaking: it needs the same waiver as the migration and is marked breaking (`!`).
4. **Migration.** A stack of PRs by area moves every remaining `list_meta` producer, BigQuery discovery and the bundled skills that document `list_meta`. Each PR is breaking and carries its own waiver. The last PR deletes `list_meta` support. With weekly releases each command still breaks once, whichever release carries its PR. Run `git grep ListMeta` for the current producers; Athena discovery, `datasources list`, `docs search`, `metrics list-names`, Prometheus search, `tempo baseline` and the OnCall alert-group list are among them. Producers added in the meantime, such as those in grafana/gcx#1411 and grafana/gcx#1995, join this set.

This RFC becomes `accepted` when the last migration PR lands.

### Compatibility

The envelope changes the JSON and YAML shape of every command it reaches. The output guide says JSON and YAML [serialize the domain response directly](../design/output.md#preserve-the-result-across-renderings), without adding an envelope; the helpers change adds an exception for list envelopes.

For list commands that have not shipped, this is allowed: the design rules require new gcx-owned envelopes to carry `type` and `schema_version`.

Every shipped command is different. The [design rules](../../DESIGN.md#choose-the-result-and-its-protocol) say previously shipped shapes stay intact, and gcx is at v1. Moving a shipped command to the envelope breaks that rule, whether it is a first adopter (step 3) or a `list_meta` producer (step 4). Each such change needs a [waiver](../../DESIGN.md#rules-for-review) approved by a maintainer in its PR. Approving this RFC records the intent to make these changes; it does not grant the waivers. Each of those commits is marked breaking (`!`), and the changelog names every command whose shape changed. Released command paths, flags and positional syntax do not change.

## Drawbacks

- Every adopting command has a one-time breaking change in structured output. Scripts using `.[]` or a command-specific key must change to `.items[]`.
- The first adopters and the migration break a design rule at v1, and each needs a waiver. Scripts written against the current shapes break once.
- A complete list now carries a `metadata` block that adds a few hundred bytes per call.
- Two list shapes coexist until the migration lands, and the `list_meta` set grows in the meantime. The output guide says which applies, but readers may meet both in that window.
- The `metadata` name matches Kubernetes List metadata but not its contents. A Kubernetes-aware reader may expect `resourceVersion` or a `continue` token there.

## Rationale and alternatives

- **Keep `list_meta`.** No migration cost, but the payload key stays per-command, complete lists stay silent, and absence remains the signal. Those are the problems this RFC exists to fix.
- **`{"items": [...], "list_meta": {...}}` everywhere (grafana/gcx#1411).** Fixes the payload key but keeps metadata optional and absence-based. Always-present `metadata` costs little more and removes the need to know whether a command participates.
- **First adopters keep their shapes until the migration.** Avoids an early break, but the SQL discovery commands then change twice (flags now, shape later), and agents get no `metadata` for them in between.
- **New commands only, no migration.** Avoids the waiver, but leaves two shapes for good, and problems 1 and 2 persist for every shipped command. Deferring the migration to the next major version has the same cost for longer.
- **Omit unknown keys instead of `null`.** Smaller output, but the reader cannot distinguish "unknown" from "this version does not report it", and the shape again varies with the data.
- **Sentinels (`total: -1`, `next: ""`).** Fixed shape without nullable types, but `total - returned` and `total > 100` give wrong answers silently.
- **`continue` instead of `next`.** Matches `list_meta`, but in Kubernetes `metadata.continue` is an opaque token to send back. Ours is a command to run; a different name prevents that misuse.
- **Flat `metadata` (`returned`, `total`, `cap` side by side).** Shorter, but mixes what the caller asked for with what came back. Grouping `limits` and `counts` keeps each question in one place.
- **Per-command `type` values (`gcx.postgres.tables`).** More specific, but the shape is identical across commands and consumers already know which command they ran.
- **Recognize envelopes by key names.** Would let dynamic maps opt in, but `{metadata, items}` collides with Kubernetes List responses passed through unchanged.

## Prior art

- **Kubernetes List objects** (`apiVersion`, `kind`, `metadata`, `items`): the top-level split between list metadata and items, already familiar from `gcx resources get`. This design departs from it in `next` being a command, not a token.
- **gcx typed results** (`gcx.mutation`, `gcx.artifact_receipt`, `gcx.spill_reference`): the `type` / `schema_version` discriminator convention.
- **`list_meta`** ([output guide](../design/output.md#disclose-bounded-lists-with-list_meta)): the truncation rules (observed totals, argv-derived continuation, honest caps), which this RFC keeps and relocates into `metadata`.
- **`output.ListEnvelope`**: the existing typed marker that field selection and spill use to find a list's items, which the envelope reuses.

## Unresolved questions

1. **Unit of counting.** Commands whose items nest (alert rule groups containing rules) must state what `counts` and `--limit` count. The migration PRs settle this per command and name the unit in the command's help.

## Future possibilities

- The same metadata/payload split for single-object and query outputs.
- Consistent default `--limit` values across list commands (grafana/gcx#1031).
- A JSON Schema for `gcx.list` v1 published with the command catalog.
- An extension SDK helper that writes the envelope, so extension list commands can match core ones.

## Terminology

- **List envelope:** the `{type, schema_version, metadata, items}` object a list command writes in structured formats.
- **Hardcap:** a gcx-side safety cap on how many items a command fetches, independent of `--limit`; raising `--limit` cannot exceed it.
- **Observed total:** a total the command counted from a complete fetch or a drained pagination, as opposed to an estimate.
- **Filter flag:** a flag that narrows which items match, as declared by the command (for example `--filter`, `--schema`).
