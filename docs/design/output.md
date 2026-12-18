# Output

Choose a result protocol and its rendering here. [Errors](errors.md) owns outcomes and mutation summaries; [safety](safety.md) owns interaction; the [resource model](../architecture/resource-model.md) defines resource representations.

## Declare the output protocol

Choose the result before its renderer. Declare the output class of every public runnable command (including runnable parents) in [`output_classes.json`](../../cmd/gcx/root/testdata/output_classes.json). Verify with `go test ./cmd/gcx/root/...` ([classification](../../cmd/gcx/root/outputclass_test.go) and [agent conformance](../../cmd/gcx/root/agentconformance_test.go)); for `stream` or `artifact` changes, also test a successful run against a local fixture.

When agent mode supplies the default (no explicit protocol-changing flag):

| Class | Stdout contract |
| --- | --- |
| `finite` | Exactly one JSON value: result, spill reference, or complete `gcx.error`. Never append a second document. |
| `artifact` | Preflight failure emits `gcx.error`. Once file production starts, emit one `gcx.artifact_receipt` with paths, format, counts, and failures. (Commands that write files as a side effect stay `finite`.) |
| `stream` | Preflight failure emits `gcx.error`. Once opened, emit typed, versioned JSONL (`type` per line) ending with a terminal success or error event. |
| `interactive` | Exempt from JSON output, but must never block on stdin in agent mode ([safety](safety.md#run-without-a-terminal)). |
| `server`, `shell`, `prose`, `raw` | Declared listener, shell script, help text, or byte-passthrough protocol. |

Explicit requests change framing: `--json list`/`?` emits one path per line, `--jq` yields zero or more JSON values, `-o raw` passes bytes through, and `--open` may emit an agent URL hint on stderr with empty stdout.

### Preserve the result across renderings

`output.Options` supplies `json`, `yaml`, and `agents` unless restricted. JSON and YAML serialize the domain response directly without adding an envelope. The one exception is the [`gcx.list` envelope](#disclose-bounded-lists-with-list_meta), which a list command writes for `json`, `yaml` and `agents` while table, wide, text and CSV keep rendering the command's own value.

```go
outOpts := &output.Options{}
outOpts.RegisterCustomCodec("text", myTableCodec)
outOpts.DefaultFormat("text")
outOpts.BindFlags(cmd.Flags())
```

- **Fetch independently of format.** Never branch data acquisition on `opts.IO.OutputFormat`. Tables select columns; JSON and YAML serialize the full response.
- **Register codecs in `setup(flags)`, not `RunE`.** For `Table[T]`, prefer `RegisterTableAs` so `wide` is added only when a column is `WideOnly`.

## Select a format for this invocation

Resolve agent mode separately from stdout pipe state. Precedence:

```text
--agent / --agent=false > valid GCX_AGENT_MODE > supported identity > disabled
```

`GCX_AGENT_MODE` accepts `1`/`true`/`yes` and `0`/`false`/`no` (case-insensitive); other values fall through to harness detection (`GCX_AGENT_NAME` or [shared detector](../../internal/agent/agent.go)). Agent mode never grants approval.

### Apply the command's defaults and explicit flags

| Condition | Format and framing |
| --- | --- |
| Human terminal or pipe; no explicit format | Command's human default (piping alone never switches to JSON) |
| Agent mode; no explicit format | `agents`, unless the command pins a file format or declares another protocol |
| `-o json` (including in agent mode) | Full indented JSON; no spill |
| `-o text`/`table`/`wide`/`yaml` | Requested rendering; in agent mode, suppress gcx terminal decoration and clipping |
| `--json fields` / `--json '?'` | Field projection or path discovery; conflicts with any explicit `-o` other than `json` |
| `--jq '<expr>'` | JSON values without spill; explicit `-o agents` enables compact JSONL with aggregate spill |
| Agent stdout redirected to a regular file | Full payload inline; pipes, terminals, and `/dev/null` keep spilling |

| Command kind | Human default and supported codecs |
| --- | --- |
| Data `list` | Narrow table default; JSON/YAML built in |
| Data `get` | Narrow table default (or YAML when single-object editing reads better); JSON/YAML built in |
| Finite mutation | Narrow summary default; JSON/YAML encode the structured summary |
| Status, timeline, finite views | Narrow table default; optional domain formats; JSON/YAML built in |
| Artifact files | Pinned file format named in receipt (new manifest exports: JSON default + YAML) |

Preserve released format names and sibling narrow codec names. In resource tables, `NAME` holds the public identifier accepted as input; put display titles in another column.

## Render to a terminal, pipe or file

Root pre-run sets destination state ([`terminal.go`](../../internal/terminal/terminal.go), [`command.go`](../../cmd/gcx/root/command.go)):

```text
non-TTY stdout or agent mode → IsPiped=true, NoTruncate=true
--no-truncate                → NoTruncate=true
--no-color, NO_COLOR, or IsPiped → color disabled
```

Codecs read destination state at encode time (test through the real command entry point). In agent mode, suppress gcx-added ANSI color, table borders, and clipping, while preserving backend/user characters in structured results.

### Keep diagnostics out of the result

Stdout carries the declared result; stderr carries progress and advisory diagnostics via shared helpers on `cmd.ErrOrStderr()`:

```go
output.Success(cmd.ErrOrStderr(), "Pushed %d resources", count)
output.Warning(cmd.ErrOrStderr(), "Skipped %d resources", count)
output.Error(cmd.ErrOrStderr(), "Failed %d resources", count)
output.Info(cmd.ErrOrStderr(), "Using context %q", ctx)
```

The helpers prefix with `✔ ⚠ ✘ ℹ`, or `[ok] [!] [x] [i]` when the locale charset is not UTF-8 (the first non-empty of `LC_ALL`, `LC_CTYPE` and `LANG` decides; none set means UTF-8). The root command's `PersistentPreRun` decides once per invocation through `output.SetASCIISymbols`; packages default to Unicode, so package-level tests do not depend on the locale. Tests that execute the root command run this detection, so they set a UTF-8 locale themselves (`t.Setenv("LC_ALL", "C.UTF-8")`, or `os.Setenv` in a `TestMain`). Code that prints a status symbol outside these helpers uses `output.SuccessSymbol()` and its siblings instead of a hardcoded glyph.

Use `EmitHint` for advisory hints (human `hint: ...`, agent JSONL `{"class":"hint","summary":...,"command":...}`). Hints may appear on success and are independent of verbosity. See [`format.go`](../../internal/output/format.go) and [`messages.go`](../../internal/output/messages.go).

Agent field-selection hints apply only to JSON-like output without `--json`,
`--jq`, or a pinned default format. For inline payloads, emit the hint only at
8 KiB or larger, after the payload on stderr. For eligible `agents` spills,
put it in the receipt's optional `hint` field. A lower spill threshold can
produce a receipt below 8 KiB.

In agent mode, do not repeat the file hint on stderr after a spill. Explicit
`-o agents` in human mode keeps its stderr file hint. These rules reduce
advisory noise. They do not make merged streams safe for JSON parsing. Keep
stdout and stderr separate.

### Bound agent stdout with a spill reference

The `agents` codec emits compact JSON (no indentation or HTML escaping). Above `GCX_AGENT_SPILL_BYTES` (default `24576` = 24 KiB; `0` disables spilling), it writes the full payload to `$TMPDIR/gcx-results-<random>.json` and emits one `gcx.spill_reference` (`schema_version: "1"`) with `spilled_to`, `bytes`, `content_format` (`json` or `jsonl`), optional `total_items` (or `total_values` for jq streams), `preview_sample` (up to 3 items, sorted keys, or `null`), `message`, and an optional field-selection `hint`. Never pre-truncate data for agent mode. See [`agents.go`](../../internal/output/agents.go).

Keep `preview_sample` within 2 KiB. Inspect at most the first three list
items and project their identifying fields. Skip entries that exceed the byte
budget. Set `preview_truncated` when that budget omits entries or object keys.
Use `null` when no entry fits. A preview is never a complete domain result.

List counts and item previews follow the shared field-selection shapes.
A `gcx.list` page counts its `items`. Dynamic maps need valid `list_meta`
(deprecated) to opt in. Other maps use object-key previews. Eligible document receipts include the field-selection hint described
above. JSONL receipts suggest a narrower jq result. These additive fields
retain schema version `1`.

## Shape and bound structured results

```text
operation → complete response or disclosed page → projection / jq → codec (table / JSON / spill)
```

### Select fields and discover their paths

`--json <path>,<path>` projects dot paths into flat keys (`{"metadata.name":"my-dash"}`; missing fields are `null`). `--json list` and `--json '?'` print sorted paths and exit 0 (never add an extra API call solely for discovery).

Projection preserves collection shape: single objects stay flat, bare arrays stay bare arrays, resource lists keep `items` + pagination, and multi-key typed provider envelopes opt in by implementing `output.ListEnvelope` (`ListItemsKey() string`). See [`field_select.go`](../../internal/output/field_select.go) and [`listmeta_selection_test.go`](../../internal/output/listmeta_selection_test.go).

Invalid paths on typed results emit a warning to stderr and keep `null` in the
selected result. They do not change the command exit code. This also applies
after a successful mutation. A declared but absent field keeps `null` without a
warning. Empty typed lists use their declared item type for the same decision.
Dynamic objects and types that implement `json.Marshaler` do not warn because
reflection cannot define their wire fields. A path present in any emitted item
remains valid. Paths that enter an array warn and direct the caller to `--jq`.

### Transform the result with jq

`--jq` transforms the full command result before encoding or spilling (never a spill reference). Bare `--jq` and `-o json --jq` emit pretty JSON values without spilling; `-o agents --jq` emits compact JSONL with aggregate spill handling across the whole stream (cleaned up by `gcx agent prune`). Combining `--jq` with `--json` or other explicit `-o` formats is a usage error. See [`jq.go`](../../internal/output/jq.go) and [`agents.go`](../../internal/output/agents.go).

### Disclose bounded lists with `list_meta`

> The heading keeps its old name so existing links to `#disclose-bounded-lists-with-list_meta` still work. New and reshaped list commands use the `gcx.list` envelope. `list_meta` is deprecated.

List commands must never truncate silently. A list command writes this envelope for `json`, `yaml` and `agents` ([RFC](../rfcs/2026-10-30-list-output-envelope.md)):

```json
{"type": "gcx.list", "schema_version": "1", "metadata": {...}, "items": [...]}
```

`metadata` is always present with the same keys, so a caller reads truncation, limit, count and filter state from one place. `null` means unknown or not applicable; there are no sentinel values.

| Key | Meaning |
| --- | --- |
| `truncated` | Items matching the request were left out. |
| `limits.requested` | The effective limit (after the command's defaults), or `null` when unbounded. |
| `limits.hardcap` | A gcx safety cap, set only when that cap, not `--limit`, was the bound. |
| `counts.returned` | The number of units in this page. The command states the unit in its help; it need not be `len(items)`. |
| `counts.total` | The size of the complete set **after the command's filters**, set only when the command observed it. Never estimated, never an unfiltered count. |
| `filters.applied` | The effective filters keyed by flag name with dashes, including defaults that narrow the list. `{}` when none. |
| `filters.available` | The flags that narrow this list. `[]` when none. |
| `next` | A runnable command that retrieves more, or `null`. |
| `warnings` | Diagnostics about the result, always present (`[]`). |
| `context` | Request data the command echoes back, such as a positional argument or resolved window. `{}` when none. |

Adding a key to `metadata` stays within version `1`; readers ignore keys they don't know. Items are always objects: wrap a list of scalars with `output.NamedItem`.

Use the helpers in [`listpage.go`](../../internal/output/listpage.go):

```go
items, result := output.CompleteList(all, opts.Limit) // or OverFetchedList, PagedList, TruncatedList
page := output.NewListPage(items, result, cmd.Flags(), output.ListOptions{FilterFlags: []string{"filter", "schema"}})
if err := output.EncodeList(&opts.IO, cmd.OutOrStdout(), page, display); err != nil { return err }
opts.IO.EmitListPageHint(cmd.ErrOrStderr(), page.Metadata, output.ListOptions{})
```

- **Flag binding:** for uncapped sources, use `opts.IO.BindListLimit(flags, &opts.Limit, "<subject>", defaultLimit)` (`0` means all). Resolve the effective limit before calling a constructor; a capped source discloses its cap in flag help.
- **Constructors:**
  - Complete set in hand → `CompleteList(items, limit)` (observed total)
  - API reports more pages → `PagedList(returned, limit, serverHasMore, safetyCap)`
  - Paginated without a more-pages signal → fetch `limit+1`, then `OverFetchedList(items, limit)`
  - Cut with no limit flag and no continuation → `TruncatedList(returned, cap)`
  - A total learned after the fetch → `result.WithTotal(n)`
- **Filters:** `FilterFlags` names the flags that narrow the list; a name that isn't a flag of the command panics, so a typo fails in the first test. `applied` lists the ones the caller set. Pass default-active filters and positional arguments through `ListOptions.Applied`. Sort, order and scope flags (`--sort`, `--datasource`, `--region`) are not filters; they stay in `next`, which is derived from the real argv with any `--limit` replaced.
- **Display:** `EncodeList` writes the envelope for `json`, `yaml` and `agents`. Every other format gets the `display` value, which is whatever the command passed to `Encode` before (a wrapper type its table or CSV codec needs); `nil` means the items. The YAML envelope is written as `type`, `schema_version`, `metadata`, `items`. A command that registers its own `json` or `yaml` codec must keep that order (`output.IsListPage` detects a page).
- **Hint:** `EmitListPageHint` derives the stderr hint from `metadata` only, so the hint and the payload can't disagree. Agent mode emits the JSONL hint with `next` as its `command`. A command that cannot use the generic wording sets `ListOptions.Hint`.
- **Projection, discovery and spill:** `--json a,b` selects fields inside each item and keeps `type`, `schema_version` and `metadata`; `--jq` sees the whole envelope; discovery never lists `metadata.*`; an agent spill counts the items.
- **Shipped shapes:** a released bare array keeps its shape (DESIGN.md). Emit the hint only, with `NewListMetadata` and `EmitListPageHint`. Moving a released command to the envelope is a breaking change and needs a maintainer-approved waiver in its PR.
- **Reports:** a result that is a report rather than a list (several bounded sections, or a bound that isn't the items) stays outside `gcx.list` and carries its own `truncated` field.

#### Deprecated: `list_meta`

Commands that already emit `list_meta` (a sibling key attached by `TruncateCompleteList`, `TruncatePagedList`, `PagedListMeta`, `AttachListMeta` and `EmitListTruncationHint`) keep working until the migration moves them and deletes it. Don't add new uses: a ratchet test (`cmd/gcx/root/listmeta_ratchet_test.go`) fails when a file's references rise.

### Export CSV without losing source values

CSV is opt-in via `output.RegisterCSV(&opts.IO)` before binding flags. Implement `output.CSVMarshaler` or use `output.CSV[T]`. Preserve source strings, units, timestamp precision, and missing-vs-zero distinction. See [`csv.go`](../../internal/output/csv.go) and [`dataframe/csv.go`](../../internal/query/dataframe/csv.go).

## Finish a stream or artifact

### End a stream explicitly

Once a stream opens, emit a terminal event whose outcome matches the exit code (EOF without a terminal event is never success). Report preflight failures via [ordinary error routing](errors.md#route-the-error-for-this-protocol).

### Keep resource files separate from their receipt

Construct artifact receipts with `NewArtifactReceipt(action, format)` ([`mutation.go`](../../internal/output/mutation.go)), setting `type: "gcx.artifact_receipt"`, `schema_version: "1"`, `files`, `summary`, and `failures` (`[]` when empty). Pass the receipt to `EmitArtifactResult` ([`artifact.go`](../../internal/output/artifact.go)): agent mode writes JSON to stdout, human mode runs the receipt renderer. Never encode the receipt with the resource-file codec.

### Pin a format that can round-trip

File-writing manifest commands (`resources pull`, `resources edit`) call `output.Options.PinDefaultFormat("json")` so agent mode does not replace the file encoder with `agents`. They reject `-o agents`, `--json`, and `--jq` because spill references and projections cannot round-trip as manifests. `resources pull` groups writes by directory in its receipt (preserving that grouping with [title-based filenames](../sources/resources/manage-resources.md#name-pulled-files-by-title)). Preserve released fixed-format artifact contracts.
