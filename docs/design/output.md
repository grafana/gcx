# Output

Choose a result protocol and its rendering here. [Errors](errors.md) owns outcomes and mutation summaries; [safety](safety.md) owns interaction; the [resource model](../architecture/resource-model.md) defines resource representations.

## Declare the output protocol

Choose the result before its renderer. People and agents receive the same domain result through different presentation and framing.

Declare the class of each public command that can execute, including runnable parents. The [classification test](../../cmd/gcx/root/outputclass_test.go) matches those commands against the [output-class fixture](../../cmd/gcx/root/testdata/output_classes.json) and skips hidden commands. The [conformance sweep](../../cmd/gcx/root/agentconformance_test.go) runs finite, artifact and stream commands without arguments. It checks JSON framing and selected exit codes and accepts empty stream output before startup. When changing a stream or artifact, also exercise a successful invocation against a local fixture. Check the final event and exit status for a stream, or compare the receipt with the files actually produced.

When agent mode supplies the default, without an explicit protocol-changing flag:

| Class | Stdout contract |
| --- | --- |
| `finite` | Exactly one JSON value: the result, a spill reference or a complete failure document. The process exit code agrees with the outcome. Never append a second error document after a completed result. |
| `artifact` | A preflight failure can produce a `gcx.error` document. Once reporting file production, emit one receipt with paths, format, counts and failures, including partial production. A command that writes files as a side effect but returns an ordinary result remains `finite`. |
| `stream` | A preflight failure can produce a `gcx.error` document. Once the stream opens, emit typed, versioned JSONL with a `type` discriminator on each line and a terminal success or error event. |
| `interactive` | A prompt, editor or wizard. Exempt from the JSON result contract, but must not block on an unanswered prompt in agent mode. Follow the [interaction contract](safety.md#run-without-a-terminal). |
| `server`, `shell`, `prose`, `raw` | A declared listener, shell script, help text or byte-passthrough protocol. These are explicit exemptions, not reasons to omit a classification. |

Explicit requests change framing: field discovery emits paths per line; jq yields zero or more values; supported `-o raw` requests passthrough. `--open` may emit an agent URL hint on stderr with empty stdout. Consult command help and metadata.

For finite mutations, use the [shared result family and partial-result rules](errors.md#represent-partial-results-and-mutation-summaries). Files and long-running streams have [completion rules](#finish-a-stream-or-artifact) below.

### Preserve the result across renderings

`io.Options` supplies `json`, `yaml` and `agents` unless the protocol restricts them. JSON/YAML serialize the supplied resource or domain response without adding an envelope. Preserve every field unless the caller requests a transformation.

```go
ioOpts := &io.Options{}
ioOpts.RegisterCustomCodec("text", myTableCodec)
ioOpts.DefaultFormat("text")
ioOpts.BindFlags(cmd.Flags())
```

**Fetch independently of format.** Do not gate acquisition in `RunE` on `opts.IO.OutputFormat`. Tables select columns; JSON/YAML serialize the full response.

## Select a format for this invocation

Resolve agent mode separately from the output destination. A pipe is not evidence of agent identity, and a person can explicitly select agent defaults.

### Resolve agent mode

Mode precedence is:

```text
--agent / --agent=false > valid GCX_AGENT_MODE > supported identity > disabled
```

Detect the environment at initialization and pre-parse `--agent` before command construction. Teach `--agent`, `--agent=true` and `--agent=false`. `GCX_AGENT_MODE` accepts `1`/`true`/`yes` and `0`/`false`/`no`, case-insensitively; other values, including `off`, fall through to identity detection. Its vocabulary differs from `GCX_AUTO_APPROVE`; mode never grants approval.

Set `GCX_AGENT_NAME` in the agent's environment to select an explicit supported identity. Otherwise use the shared detector for harness signals. Keep identity separate from authorization.

`agent.Name()` is independent of enabled mode. Telemetry uses fixed labels or `generic` for enabled mode without known identity; exclude session IDs, unknown values and versions. [Agent detection](../../internal/agent/agent.go) owns markers, labels and API; see the [environment reference](../sources/cli-reference.md#environment-variables).

### Apply the command's defaults and explicit flags

Agent mode replaces an unpinned display default with `agents`. Explicit flags override defaults; pinned file formats keep their defaults.

| Invocation or condition | Format and framing |
| --- | --- |
| Human terminal or pipe; no explicit format | The command's human default. Piping alone does not switch a table to JSON. |
| Agent mode; no explicit format | `agents`, unless the command pins a file format or declares another protocol. |
| `-o json`, including in agent mode | Full indented JSON; no spill. |
| `-o text`, `-o table`, `-o wide` or `-o yaml`, where registered | Use the requested rendering. In agent mode, suppress gcx's terminal decoration and clipping. |
| `--json fields` or `--json list` / `--json '?'` | JSON field projection or plain field discovery; explicit `-o json` is allowed, any other explicit `-o` conflicts. |
| `--jq '<expr>'` | JSON values without spilling, including in agent mode; explicit `-o agents` enables compact JSONL and aggregate spilling. |
| Agent output redirected to a regular file | Full payload inline in that file; a pipe, terminal or `/dev/null` keeps spill handling. |

Exact error framing belongs to [Route the error for this protocol](errors.md#route-the-error-for-this-protocol).

Preserve released format names; use siblings' narrow codec name. Inspect supported formats and human defaults with `--agent=false <command> --help`.

| Command kind | Human default and supported codecs |
| --- | --- |
| Data `list` | Narrow table required and default; JSON/YAML built in. |
| Data `get` | Narrow table expected and default; YAML may be the default when a single object reads better for editing. JSON/YAML built in. |
| Finite mutation | Narrow summary required and default; JSON/YAML encode the structured summary. |
| Status, timeline and other finite extensions | Narrow table required and default; optional domain formats; JSON/YAML built in. |
| Artifact files | Choose a file format suited to the artifact and name it in the receipt. New resource-manifest exports support JSON and YAML with a pinned JSON default. Other artifacts retain their native formats. |

A YAML-default `get` need not add a table. `wide` is optional and should exist only when it adds columns. For `Table[T]`, prefer `RegisterTableAs`: it adds `wide` only when a column is `WideOnly`, keeping narrow and wide columns together. Register codecs during `setup(flags)`, not `RunE`.

In resource tables, `NAME` is the public identifier accepted as input when the command uses one. Put display titles in another column.

## Render to a terminal, pipe or file

### Apply destination-aware presentation

Root pre-run detects stdout, then applies mode and flags:

```text
stdout is not a TTY -> IsPiped=true, NoTruncate=true
agent mode         -> IsPiped=true, NoTruncate=true
--no-truncate      -> NoTruncate=true
--no-color, non-empty NO_COLOR or IsPiped -> color disabled
```

Use explicit `--no-color` and `--no-truncate` when a CI runner reports a TTY. In agent mode suppress gcx-added ANSI color, table borders and clipping. Preserve characters supplied by the user or backend in structured results, including box-drawing characters in log text and resource names. An explicit `-o wide` still selects a table. Progress indicators must honor pipe state.

Codecs must read destination state when encoding; test through the real command entry point so detection and overrides run before rendering. See [terminal state](../../internal/terminal/terminal.go), [root pre-run](../../cmd/gcx/root/command.go) and [option binding](../../internal/output/format.go).

### Keep diagnostics out of the result

Stdout is the declared result; stderr carries progress and advisory diagnostics. Use shared status helpers on `cmd.ErrOrStderr()`:

```go
cmdio.Success(cmd.ErrOrStderr(), "Pushed %d resources", count)
cmdio.Warning(cmd.ErrOrStderr(), "Skipped %d resources", count)
cmdio.Error(cmd.ErrOrStderr(), "Failed %d resources", count)
cmdio.Info(cmd.ErrOrStderr(), "Using context %q", ctx)
```

Helpers respect `color.NoColor`; their symbols are separate from TUI box characters. Follow [error routing](errors.md#route-the-error-for-this-protocol) for failures. Check the declared class before moving prompts or server messages.

Use `EmitHint` for advisory hints. Human mode gets `hint: ...`; agent mode gets one JSONL record, for example:

```json
{"class":"hint","summary":"showing first 50; more results are available","command":"gcx datasources list --limit 100"}
```

Hints may occur on success and are independent of verbosity. Shared encoding emits projection/jq guidance once for agent JSON-like output, including field selection, but suppresses it for discovery, jq, non-JSON and pinned file output. See [encoding and hints](../../internal/output/format.go) and [status helpers](../../internal/output/messages.go).

### Bound agent stdout with a spill reference

The `agents` codec emits compact JSON without indentation or HTML escaping. Below or at the threshold, its content equals `-o json`, though the bytes differ. Above the threshold, write the full payload to `$TMPDIR/gcx-results-<random>.json` and emit one reference:

```json
{
  "type": "gcx.spill_reference",
  "schema_version": "1",
  "spilled_to": "/tmp/gcx-results-3781234567.json",
  "bytes": 143200,
  "content_format": "json",
  "total_items": 312,
  "preview_sample": [{"name":"first"},{"name":"second"},{"name":"third"}],
  "message": "Response too large for stdout (143200 bytes). Full data written to the referenced file."
}
```

| Field | Presence and meaning |
| --- | --- |
| `type`, `schema_version` | Always `gcx.spill_reference` and `1`. Dispatch on this discriminator, not result-shape heuristics. |
| `spilled_to`, `bytes`, `content_format` | Always the absolute full-payload path, byte size and `json` or `jsonl`. |
| `total_items` | Optional count for a list or wrapper the spill codec recognizes. Its absence gives no information about how many items the result contains. |
| `total_values` | jq stream count only, replacing `total_items`. |
| `preview_sample` | Up to three items from a recognized list, sorted keys for a map, or `null` for other shapes and jq streams. Read `spilled_to` for the complete result. |
| `message` | Always human guidance naming the full-payload path and opt-outs. |

`GCX_AGENT_SPILL_BYTES` sets the threshold in bytes; default `102400` (100 KiB). `0` disables spilling for callers unable to read gcx's temporary files. Missing, invalid or negative values use the default. `-o json` also forces a complete inline document.

A regular-file destination (`gcx --agent providers list > out.json`) receives the full payload, including jq JSONL. Pipes, terminals, `/dev/null` and harness pipe capture retain spilling. Never pre-truncate data for agent mode: preserve the full payload. See [the codec](../../internal/output/agents.go).

## Shape and bound structured results

Projection, result limits, table clipping and stdout spill solve different problems:

```text
operation -> complete response or disclosed page -> projection / jq -> codec
                                                    |                 |
                                              fewer fields       table / JSON / spill
```

A limit can reduce the result set; disclose that reduction. Projection chooses fields or values. Table clipping changes a cell's display. Spill preserves the entire encoded result in a file.

### Select fields and discover their paths

`--json field1,field2` projects fields; `-o json` alone preserves the full result. Combining them is allowed. Other explicit formats, including `agents`, conflict with `--json`: report a [usage error](errors.md#map-the-outcome-to-an-exit-code).

```bash
gcx resources get dashboards/my-dash --json metadata.name,spec.title
gcx resources get dashboards --json metadata.name
gcx resources get dashboards/my-dash --json '?'
```

Dot paths extract nested values into flat selected keys, such as `{"metadata.name":"my-dash"}`. Missing selected fields produce `null`; command-specific validators may reject unknown fields before extraction. `--json list` and `--json '?'` print sorted available paths, one per line, and exit 0. Both force the discovery path even for table-default commands. Discover from the existing sample or reflected element type; never add a list call solely for discovery.

Preserve the input collection shape:

| Input | Projected output |
| --- | --- |
| Single object | Flat object of selected keys. |
| Bare array | Bare array of projected items; no new `items` wrapper. |
| Resource list | `items` envelope with projected items and preserved pagination metadata. |
| Typed single-key provider envelope | The same wrapper key with projected items. |
| Typed multi-key provider envelope | Implement `output.ListEnvelope` with `ListItemsKey() string`; select per item and pass metadata siblings through unchanged. |

`ListEnvelope` is structural. Discover fields from the first item or reflect the empty slice's element type. A wrapper can support item projection and still produce a spill reference with no count and a null preview. Do not descend into detail-object arrays. Dynamic maps opt in only through `list_meta` below. See [projection](../../internal/output/field_select.go), [discovery](../../internal/output/format.go) and [tests](../../internal/output/listmeta_selection_test.go).

### Transform the result with jq

`--jq` transforms the full command result before encoding or spilling, never a spill reference.

```bash
gcx config list-contexts --jq '.contexts | length' -o agents
gcx resources get dashboards --jq '.items[] | .metadata.name'
```

| Combination | Behavior |
| --- | --- |
| Bare `--jq` or `-o json --jq` | Pretty-printed JSON values, no spill, even in agent mode. |
| `-o agents --jq` | Compact JSONL without HTML escaping, with aggregate spill handling. |
| Other explicit formats or `--json` together with `--jq` | Rejected. |
| Invalid jq syntax | Validation error before execution. |
| Empty/whitespace expression or unknown function | Evaluation error. |

Zero yielded values emit nothing; one or many values remain separate, including primitives. A yielded `null` emits `null\n`. Pretty JSON may span lines; only the agents rendering is JSONL. Explicitly requesting jq changes the finite default framing.

With `-o agents`, the threshold bounds the entire transformed stream including newlines, not each value or the input. At or below it, write the complete stream. Above it, put the same bytes in one `$TMPDIR/gcx-results-<random>.jsonl`, emit only the spill reference on stdout and a hint on stderr. The reference has `content_format: "jsonl"`, `total_values`, no `total_items` and `preview_sample: null`; its fixed metadata may exceed a very small threshold. `gcx agent prune` includes these JSONL files.

With `GCX_AGENT_SPILL_BYTES=0`, emit the full stream without a file, spill receipt or spill hint. A regular-file stdout destination also receives the full stream. In the spill-capable path, evaluation or encoding errors discard buffered output and partial spill files; I/O errors propagate without an inline fallback. Bare jq and `-o json` retain already-emitted values if a later value fails. See [jq evaluation](../../internal/output/jq.go), [encoding](../../internal/output/format.go) and [aggregate spilling](../../internal/output/agents.go).

### Disclose bounded lists with `list_meta`

List commands must never truncate silently. Use the [shared list helpers](../../internal/output/listmeta.go) when adopting this envelope contract; changing a released bare array to an envelope also requires a compatibility decision.

```json
{
  "items": [{"name":"first"},{"name":"second"}],
  "list_meta": {"truncated":true,"returned":2,"continue":"gcx datasources list --limit 4"}
}
```

`list_meta` is reserved. Within this contract, absence means the complete result set. Attach it only for partial pages, using the exact key and `omitempty`; never emit `null` on complete sets:

```go
ListMeta *cmdio.ListMeta `json:"list_meta,omitempty" yaml:"list_meta,omitempty"`
```

| Field | Contract |
| --- | --- |
| `truncated`, `returned` | Always `true` and the number of returned items. |
| `total` | Only when actually observed, never guessed or fetched solely to count. |
| `cap` | Only when a safety cap bounds the result; raising `--limit` cannot help. |
| `continue` | A runnable command derived from real argv with filters preserved; absent for cap-bounded pages. |

Uncapped lists bind `--limit` with `opts.IO.BindListLimit(flags, &opts.Limit, "<subject>", defaultLimit)`. Its wording is `Maximum number of <subject> to return. 0 means all results are returned`; `Options.Validate` rejects negatives. Still push the limit to the server where supported. Capped sources must use wording that discloses the cap rather than promising all results for zero, and disclose it through `ListMeta.Cap` at runtime. Prefer draining supported pagination.

| Source | Constructor |
| --- | --- |
| Complete set already fetched cheaply | `TruncateCompleteList(items, limit)`; observed total. |
| API reports more pages | `PagedListMeta(returned, limit, serverHasMore, safetyCap)`; unknown total. |
| Paginated without a more-pages signal | Fetch `limit+1`, then `TruncatePagedList(items, limit)`; unknown total. |

Treat trimmed in-hand items as evidence of truncation even if pagination just ended. `PagedListMeta` honors `serverHasMore` even for `limit <= 0`; record a binding cap at `limit <= 0` or `limit >= safetyCap`, including exact equality. Attach an observed total after a drained overshoot. On capped sources, attach a total only when honest: on cap-bounded pages, or otherwise when `--limit 0` can really retrieve it.

Finalize with `AttachListMeta(meta, os.Args)` and emit `EmitListTruncationHint(cmd.ErrOrStderr(), meta)` after encoding. Both use that same continuation. Known totals suggest `--limit 0`; unknown totals double the returned count; cap-bounded pages suggest refining filters with no larger limit. Strip prior `--limit` values while preserving filters. Nil metadata produces no hint. Bare arrays can carry only the stderr hint until a compatible envelope migration.

Field selection must reattach `list_meta`; discovery samples item fields and hides `list_meta.*`, including empty typed envelopes. Other multi-key typed envelopes opt in with `ListEnvelope`. Dynamic maps opt in by carrying the reserved key: JSON-normalize native values before handling the envelope. Maps without it keep whole-object selection and discovery, protecting raw API passthrough. Empty dynamic envelopes have no reflected item type, so discovery falls back to envelope keys except `list_meta`. See [projection](../../internal/output/field_select.go), [discovery](../../internal/output/format.go) and [conformance tests](../../internal/output/listmeta_selection_test.go).

### Export CSV without losing source values

CSV is opt-in: call `output.RegisterCSV(&opts.IO)` before binding flags. Results implement `output.CSVMarshaler`, or use typed projections with `output.CSV[T]`. Export columns and rows are independent of terminal tables.

Preserve source strings, units and timestamp precision. Keep missing values distinguishable from zero. The [CSV contract](../../internal/output/csv.go) defines the shared encoder. Each [query export](../../internal/query/) owns its columns, and the [frame exporter](../../internal/query/dataframe/csv.go) defines how frame values appear in cells.

## Finish a stream or artifact

### End a stream explicitly

After the stream opens, emit a terminal event whose outcome agrees with the exit code. A consumer that reaches EOF without this event cannot infer success. Before opening the stream, report validation failures through [ordinary error routing](errors.md#route-the-error-for-this-protocol). Explicit jq output has its own framing and carries no terminal record.

### Keep resource files separate from their receipt

For artifact output, construct `NewArtifactReceipt(action, format)` from [the shared result family](../../internal/output/mutation.go). It sets `type: "gcx.artifact_receipt"` and `schema_version: "1"`, and initializes the always-present `files` and `failures` arrays. The receipt names the on-disk format. Each `files` entry identifies an output file or a directory of grouped outputs, with kind and count where applicable. The summary covers every matched target exactly once. Optional `dir` identifies the destination. A zero skipped count is omitted.

```json
{
  "type": "gcx.artifact_receipt",
  "schema_version": "1",
  "action": "pulled",
  "format": "json",
  "dir": "resources",
  "files": [{"path":"resources/dashboards.v1beta1.dashboard.grafana.app","kind":"Dashboard","count":1}],
  "summary": {"succeeded":1,"failed":0},
  "failures": []
}
```

Use the common [failure, source-path, skip-reason and partial-result semantics](errors.md#represent-partial-results-and-mutation-summaries). Optional fields are additive within schema version `1`; consumers must tolerate them.

For commands whose `-o` selects the file format, pass the receipt to `EmitArtifactResult`. Agent mode gets JSON on stdout; human mode gets the command's receipt renderer. Never encode the receipt with the resource-file codec. Keep progress and advice on stderr, and report partial file production with the appropriate nonzero exit code without appending another failure document.

### Pin a format that can round-trip

`resources pull` uses `-o/--output` to select JSON or YAML for the written manifests. The default is JSON, and the extension follows the encoder. Its receipt groups successful writes by directory and reports each directory’s path, resource kind, and count. Selecting [title-based filenames](../sources/resources/manage-resources.md#name-pulled-files-by-title) changes the filenames on disk. The receipt keeps the same grouping.

Both `resources pull` and `resources edit` call `Options.PinDefaultFormat("json")`; agent detection must not replace their file encoder with `agents`. They reject explicit `-o agents`, `--json` and `--jq`: spill references, field projections and transformations cannot round-trip as complete resource manifests. A `.agents` file is never a valid substitute for a pulled resource.

Preserve released fixed-format artifact contracts; do not add a table or change their files to normalize the codec inventory. See [pull implementation](../../cmd/gcx/resources/pull.go), [edit validation](../../cmd/gcx/resources/edit.go), [format pins](../../internal/output/format.go) and [artifact emission](../../internal/output/artifact.go).
