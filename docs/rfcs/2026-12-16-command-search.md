# Command search

**Status**: open

**Issue**: [grafana/gcx#2037](https://github.com/grafana/gcx/issues/2037)

**Prototype**: [grafana/gcx#1399](https://github.com/grafana/gcx/pull/1399)

## Summary

Add `gcx commands search "<task>"`, an offline, credential-free search command that maps a natural-language task description to ranked command suggestions. It indexes every public runnable command compiled into the installed binary from metadata co-located with each command, abstains when nothing matches with sufficient confidence, and never executes or authorizes what it suggests. Bundled-skill workflow routing is deferred until skill structure and ownership settle, while the item schema keeps a `kind` discriminator (`"command"`) so workflow results can be added later without a breaking change. The command ships marked `[experimental]` using the unified `gcx.list` v1 output envelope from day one and graduates to stable only after passing the reproducible held-out benchmark defined in this RFC.

## Motivation

People and coding agents often know the task they want to perform ("create an uptime check", "rollback a dashboard", "debug LLM conversation generations") without knowing the gcx command path. On `main` (`3b2392667`), native gcx exposes **853 public runnable commands** across **42 top-level areas** (`1,080` total nodes including group parents).

Today's offline discovery tools put the matching burden on the caller:

- **`gcx commands --flat -o json`** emits the full catalog (`1,080` command entries and `72` resource types, `1.75 MB` of JSON on `3b2392667`). Reading it blows an agent's context budget and forces the caller to filter it externally.
- **`gcx help-tree`** gives a compact hierarchy, but requires the caller to know or guess the top-level area first, then drill down across multiple turns.

For coding-agent harnesses that expose static tools for the ~10–15 highest-frequency operations, discovery matters most for the ~840-command long tail.

The prototype in [PR #1399](https://github.com/grafana/gcx/pull/1399) (evaluated at head `63d2c44b`, when `main` had `799` runnable commands across `41` areas) proved that deterministic offline lexical search can solve this without credentials, network calls, or model dependencies. It also exposed the structural limit of a centrally curated vocabulary paired with a hard primary-coverage cutoff. An exploratory head-to-head comparison against that command tree (`28` in-scope natural-language queries across curated and uncurated areas, plus `1` out-of-scope query; not a checked-in benchmark) showed a sharp precision-versus-recall split:

| Approach | Top-1 (28 in-scope) | Top-5 (28 in-scope) | False-empty (in-scope) | Abstained on out-of-scope (1) |
| --- | --- | --- | --- | --- |
| PR #1399 (`63d2c44b`, curated lexical + `0.6` primary-coverage cutoff) | 23/28 (82.1%) | 23/28 (82.1%) | 5/28 (17.9%) | 1/1 (yes) |
| Plain BM25 over full command metadata | 19/28 (67.9%) | 24/28 (85.7%) | 0/28 (0.0%) | 0/1 (no) |

Why each failed where the other succeeded:

- **PR #1399's five empty results** came from four uncurated areas (`agento11y`, `metrics adaptive`, `kg`, `frontend`) plus one natural-language phrasing (`"tail kubernetes pod logs for errors"`) whose extra domain terms pushed primary-field coverage below `0.6`. Its central `CommandSearchTerms()` map in `internal/agent/search_intents.go` covered `37` of `799` runnable commands (`4.6%`), and its `command_search_holdout.json` fixture covered `17` of `41` top-level areas.
- **Plain BM25** found every uncurated area with zero empty misses, but lost Top-1 ties to sibling write commands or deeper subcommands (for example ranking `checks create` above `checks list` on `"list checks"`), had no typo recovery, ignored `"without ..."` negation, and returned unrelated commands on out-of-scope input (`"book a flight to paris"`).

This RFC defines the hybrid design, decentralized metadata ownership, output contract, and reproducible benchmark required to bridge both halves before `gcx commands search` becomes a recommended discovery path.

## Scope

### Goals

- Provide offline, deterministic, credential-free search over every public runnable command compiled into the installed binary.
- Co-locate optional search vocabulary next to commands (`agent.search_terms`) so area owners maintain targeted synonyms without a central bottleneck, and export command `aliases` and `search_terms` through `gcx commands -o json`.
- Define clear abstention and read-versus-write filtering contracts.
- Establish a checked-in, split (tuning + held-out) benchmark with concrete graduation targets before removing `[experimental]` or promoting the command in root help, docs, and bundled skills.
- Comply with [DESIGN.md](../../DESIGN.md), [output.md](../design/output.md), [command-naming.md](../design/command-naming.md), [2026-10-30-list-output-envelope.md](2026-10-30-list-output-envelope.md), and the native + `wasip1` runtime boundary in [ARCHITECTURE.md](../../ARCHITECTURE.md).

### Non-goals

- Indexing bundled skills or returning workflow suggestions (`kind: "workflow"`). Skill structure, placement, and metadata are still evolving independently; command search stays scoped to commands in v1 (narrowing issue `#2037`'s initial bundled-skill scope, to be tracked in a dedicated follow-up issue once skill metadata settles, while keeping `kind: "command"` so workflow items can be added later without breaking schema version `1`). Command results still surface their existing `agent.skill` metadata when mapped.
- Indexing dynamically installed third-party extensions (`gcx ext <name>`, [2026-12-10-third-party-extensions.md](2026-12-10-third-party-extensions.md)). Extensions are dispatched at runtime rather than registered as Cobra subcommands; v1 indexes binary-embedded commands including `gcx ext` management subcommands (`install`, `list`, `uninstall`, `update`), keeping plugin process startup outside the search latency budget.
- Model-based, embedding-based, or network-backed search.
- Executing, authenticating, or checking backend availability/permissions for suggested commands. Search is strictly read-only local discovery.
- User-facing scoring/tuning flags (such as custom field weights or BM25 parameters).
- Per-command schema inspection (`describe`) and dry-run previews. Those are companion discovery capabilities tracked separately under [Future possibilities](#future-possibilities).

## User experience

`gcx commands search` takes one quoted task description (`cobra.ExactArgs(1)`), returns up to `--limit` ranked matches (default `5`, `--limit 0` for all qualifying matches), and exits `0` even when no suggestion qualifies. Invalid queries (empty, whitespace-only, or punctuation-only) and invalid flag combinations fail fast with exit code `2` (`UsageError`). A syntactically valid query whose tokens all disappear after navigation-filler, stopword, or negation stripping abstains cleanly with exit `0` (`items: []`).

### Finding a command (human terminal)

```console
$ gcx commands search "create an uptime check"
COMMAND                                 DESCRIPTION                                        WHY
gcx synthetic-monitoring checks create  Create a Synthetic Monitoring check from a file.   matched: create, uptime, check
gcx synthetic-monitoring checks list    List Synthetic Monitoring checks.                  matched: check
```

Default `-o text` renders a narrow table (`COMMAND`, `DESCRIPTION`, `WHY`). `WHY` formats `matched: <terms>` as the comma-separated, deduplicated, query-ordered `matched_terms`. `-o wide` adds `AVAILABILITY`, `STABILITY`, and `SKILL` via `output.TableAdapter` with `WideOnly` columns per [output.md](../design/output.md#preserve-the-result-across-renderings).

### Structured output for agents and scripts

In agent mode (`--agent` or auto-detected), default output uses the `agents` codec (compact JSON with spill protection). Explicit `-o json` emits indented JSON without spilling.

Structured output aligns with the unified list envelope in [2026-10-30-list-output-envelope.md](2026-10-30-list-output-envelope.md) (`type: "gcx.list"`, `schema_version: "1"`, always-present `metadata`, `items`):

```console
$ gcx commands search "create an uptime check" -o json
{
  "type": "gcx.list",
  "schema_version": "1",
  "metadata": {
    "truncated": false,
    "limits": {"requested": 5, "hardcap": null},
    "counts": {"returned": 2, "total": 2},
    "filters": {"applied": {}, "available": []},
    "next": null
  },
  "items": [
    {
      "kind": "command",
      "full_path": "gcx synthetic-monitoring checks create",
      "description": "Create a Synthetic Monitoring check from a file.",
      "skill": "synth-manage-checks,synth-investigate-check,synth-check-status",
      "availability": "grafana-cloud-only",
      "matched_terms": ["create", "uptime", "check"]
    },
    {
      "kind": "command",
      "full_path": "gcx synthetic-monitoring checks list",
      "description": "List Synthetic Monitoring checks.",
      "skill": "synth-manage-checks,synth-investigate-check,synth-check-status",
      "availability": "grafana-cloud-only",
      "matched_terms": ["check"]
    }
  ]
}
```

`gcx commands search` ships the forward-compatible `gcx.list` v1 envelope from day one (refactoring to shared `internal/output` helpers as those land) rather than introducing a temporary `list_meta` format.

Items are ordered best-first and include `matched_terms` (the deduplicated, query-ordered normalized positive tokens that matched — using the post-typo-correction canonical term) so callers can see why a command appeared. Raw numeric BM25 scores are intentionally omitted from the v1 schema so corpus-dependent weights and thresholds can evolve without breaking callers. `stability` is omitted for stable commands and populated (`"experimental"`) only when the suggested command itself is marked experimental.

When more qualifying matches exist than `--limit`, `metadata.truncated` is `true`, `metadata.counts` reports `returned` and `total`, and `metadata.next` provides the continuation command derived from `os.Args`, paired with one stderr truncation hint (schematic `items` omitted for brevity):

```json
{
  "type": "gcx.list",
  "schema_version": "1",
  "metadata": {
    "truncated": true,
    "limits": {"requested": 5, "hardcap": null},
    "counts": {"returned": 5, "total": 9},
    "filters": {"applied": {}, "available": []},
    "next": "gcx commands search 'list dashboards' -o json --limit 0"
  },
  "items": []
}
```

### Abstaining on out-of-scope or weak queries

When no command clears the abstention gate, the command exits `0` with an empty `items` array in structured modes. In human mode (`-o text` / `-o table` / `-o wide`), `Table.Empty` writes the short empty state without printing empty column headers, and the advisory hint (`Try different terms or browse <root> help-tree --depth 1.`) routes to stderr per [output.md](../design/output.md):

```console
$ gcx commands search "book a flight to paris"
No confident matches.
hint: try different terms or browse gcx help-tree --depth 1.

$ gcx commands search "book a flight to paris" -o json
{
  "type": "gcx.list",
  "schema_version": "1",
  "metadata": {
    "truncated": false,
    "limits": {"requested": 5, "hardcap": null},
    "counts": {"returned": 0, "total": 0},
    "filters": {"applied": {}, "available": []},
    "next": null
  },
  "items": []
}
```

The hint derives the binary name from `root.Name()` rather than hardcoding `gcx`, preserving renamed-binary and Windows (`gcx.exe`) behavior.

### Experimental status and promotion

Until the held-out benchmark meets the graduation criteria in [Evaluation](#evaluation), `gcx commands search` is marked with `agent.MarkExperimental(cmd)`, setting `[experimental]` in `Short`, `agent.ExperimentalPreamble` in `Long`, and `agent.stability: experimental`. While experimental, it remains discoverable through `gcx commands --help` and `gcx help-tree commands`; root help (`rootCmd.Long`), `README.md`, user discovery guides, and bundled skills (`claude-plugin/skills/`) stay unchanged until graduation.

## Technical design

### Architecture and package boundaries

Following [ARCHITECTURE.md](../../ARCHITECTURE.md), ranking logic stays in `internal/agent` (zero imports from `cmd/`, pure Go), while `cmd/gcx/commands/search.go` walks the registered Cobra tree, invokes the ranker, applies list truncation, and encodes the envelope. The ranking algorithm is identical on native and `wasip1` builds, indexing whichever public runnable commands are registered in that build (native builds include `dev` and `ext`, whereas `wasip1` omits them via `dev_wasip1.go` and `ext_wasip1.go`).

```mermaid
flowchart LR
  subgraph cmd["cmd/gcx/commands (CLI wiring)"]
    Q["Query arg + flags"] --> V["Validate (exit 2 on bad input)"]
    Tree["Registered Cobra tree"] --> W["Collect command docs\n(exclude hidden, deprecated,\nself, root completion)"]
  end

  subgraph agent["internal/agent (offline ranker)"]
    W --> IDX["Field-weighted BM25 index\n+ compound split + word forms"]
    V --> QP["Query pipeline:\n1. filler strip + negation\n2. compound split + lowercase\n3. stopwords + word forms\n4. typo fix vs index vocab\n5. read-intent detect"]
    IDX -. "indexed vocab" .-> QP
    QP --> SC["Score + path-depth penalty\n+ negation/write filter\n+ subject anchor + abstention floor"]
    IDX --> SC
    SC --> TIE["Deterministic tie-break\n(exact path, score, path order)"]
  end

  TIE --> OUT["Truncate list +\nmetadata / TableAdapter +\ngcx.list v1 codec"]
```

### Index sources and metadata ownership

Search indexing and ranking read only command data compiled into the binary — no network calls, no config file reads, no credentials, and no bundled-skill documents in v1 (separate from root CLI telemetry and update-check hooks, which continue to honor their existing flags and environment variables):

1. **Primary command fields (highest weight):** command path tokens (with root binary name stripped), inherited + leaf `Aliases`, `Short`, and co-located `agent.search_terms`.
2. **Support command fields (lower weight):** `Long`, `Example`, positional argument pattern (`Use`), and non-presentation flag names and descriptions (skipping shared formatting flags `output`, `json`, `jq`, `help`, `save`).
3. **Co-located command vocabulary (`agent.search_terms`) and catalog export:**
   - Add `agent.AnnotationSearchTerms = "agent.search_terms"` to `internal/agent/annotations.go` (matching the existing `agent.*` namespace), allow it in `TestConsistency_OnlyKnownAnnotationKeys` in `cmd/gcx/root/consistency_test.go`, and document the key in `docs/design/command-naming.md`.
   - Area owners attach concise, positive space-separated synonyms directly on `&cobra.Command{Annotations: ...}` next to the command builder (already supported by `agent.ApplyAnnotations`, which preserves command-local annotations). This replaces the central `CommandSearchTerms()` map in PR #1399's `internal/agent/search_intents.go`.
   - Synonyms are optional and targeted at high-traffic, slow-moving commands whose terse paths or `Short` descriptions miss everyday task phrasing (for example `"uptime"` -> `synthetic-monitoring checks create`, `"screenshot"` -> `dashboards snapshot`, `"rollback"` -> `dashboards versions restore`). Commands without `agent.search_terms` remain fully searchable through BM25 over their path, aliases, `Short`, `Long`, examples, args, and flags. Formatting stays advisory (lowercase space-separated positive terms, kept short by code review).
   - Export both `aliases` (`json:"aliases,omitempty"`) and `search_terms` (`json:"search_terms,omitempty"`) on `CommandInfo` in `cmd/gcx/commands/command.go` so `gcx commands -o json` and `gcx commands --flat -o json` expose the complete primary vocabulary to external hosts.
   - **Why not reuse `agent.llm_hint` as primary evidence?** Inspection of `internal/agent/command_annotations.go` shows `agent.llm_hint` frequently carries negative routing advice ("Prefer `gcx metrics query`...", "do not re-import", "distinct from `gcx appo11y services`"). Indexing it as primary vocabulary would create false matches on the commands it warns against.

Hidden commands, deprecated commands, `gcx commands search` itself, and top-level `gcx completion` (plus its shell children) are excluded from the index, matching PR #1399. Command items surface their `skill` metadata via `agent.SkillsForCommand(cmd)` (inheriting area-level `agent.skill` annotations onto leaf commands, because `agent.ApplyAnnotations` annotates top-level areas rather than every leaf), without indexing skill files as separate search documents.

### Ranking and query pipeline

The proposed ranker combines **field-weighted Okapi BM25** over all command metadata with **PR #1399's lexical query hygiene**, executed in an explicit order so earlier steps never erase signal needed by later steps:

1. **Query preprocessing (ordered):**
   - Check exact canonical command-path match (`pathExact`, case-insensitive against registered paths with or without leading root binary name). Exact matches rank #1 and bypass the abstention floor.
   - Strip leading navigation filler (`"find the command to "`, `"how do i "`).
   - Extract negated actions (`not <verb>`, `don't <verb>`, `without <verb>`) **before** stopword removal, recording excluded action verbs so commands whose path contains a negated verb (or its folded canonical verb) are filtered out.
   - Split `camelCase`, `kebab-case`, and `snake_case` compounds **before** lowercasing, then lowercase, apply phrase folding (`"data source"` -> `"datasource"`, `"on call"` -> `"oncall"`, `"roll back"` -> `"rollback"`), remove stopwords, and apply word-form folding (`show` -> `list`, `remove` -> `delete`, `dashboards` -> `dashboard`).
   - Normalize trailing-`s` plurals to an indexed singular before running conservative 1-edit (including adjacent transposition) typo correction against the indexed vocabulary for tokens of length ≥ 4 that have no prefix match and exactly one candidate.
   - Detect read-shaped queries (leading read verb with no non-negated mutation verb anywhere in the query) and suppress known mutation commands (`create`, `update`, `delete`, `push`, `apply`, `upsert`, `restore`, `silence`, etc.). As in PR #1399, this is a discovery heuristic — never a security or permission boundary.
   - If zero positive tokens remain after preprocessing, abstain with exit `0` (`items: []`).
2. **Document tokenization:** apply the same compound-split-before-lowercase, phrase folding, stopword removal, and word-form folding across primary and support fields.
3. **Field-weighted BM25 scoring:**
   - Compute Okapi BM25 across primary fields (path, aliases, `Short`, `agent.search_terms`) and support fields (`Long`, `Example`, flags, args), weighting primary fields significantly higher than support fields so focused commands beat verbose descriptions.
   - Apply a small path-depth penalty (`-α * len(path_tokens)`) so concise canonical commands (`gcx datasources list`) beat deeper descendants sharing generic words (`gcx datasources cloudwatch list-regions`).
4. **Subject anchor and single calibrated abstention floor (replacing PR #1399's binary `0.6` primary cutoff):**
   - Every candidate must match at least one **subject anchor** — either a non-action token or a non-leaf path segment (`checks`, `schedules`, etc.) — across primary **or** support fields. Pure action-word overlap (`list`, `get`, `create`) never qualifies a command.
   - Normalize each candidate's BM25 score into `[0, 1]` by dividing by the theoretical maximum primary-field BM25 score for the query's positive tokens, and filter each candidate against one calibrated minimum ratio (`abstention_floor`) without introducing a second `"low"` confidence tier into the v1 response schema. Candidates that pass are returned in ranked order; if none passes, the command abstains (`items: []`).

### Output contract, errors, metadata, and telemetry privacy

- **Output class and conformance:** declare `"gcx commands search": "finite"` in `cmd/gcx/root/testdata/output_classes.json` and add non-empty and empty search cases to `TestAgentConformance_FiniteCommandsEmitOneJSONValue` in `cmd/gcx/root/agentconformance_test.go`.
- **Command registration & agent metadata:**
  - Declare `agent.token_cost: "small"` on `gcx commands search` (default `--limit 5`; note `medium` when called with `--limit 0`) per `cmd/gcx/root/consistency_test.go`.
  - Remove `"commands"` from `grandfatheredBareTopLevelCommands` in `cmd/gcx/root/commandoperations_test.go` once `gcx commands` gains the `search` subcommand.
- **Envelope and struct tags:** ship `gcx.list` v1 (`type: "gcx.list"`, `schema_version: "1"`, always-present `metadata`, non-nil `items`, carrying both `json:"..."` and `yaml:"..."` tags per [output.md](../design/output.md)) from day one, implementing `output.ListEnvelope` (`ListItemsKey() string { return "items" }`) and adopting shared `internal/output` list-envelope helpers as they land. Each item carries `kind` (`"command"`), `full_path`, `description`, `matched_terms` (`[]string`), and optional `skill`, `availability`, and `stability` (`omitempty`).
- **Table rendering:** register `"text"`, `"table"`, and `"wide"` codecs via `output.TableAdapter[Result, Item]` (`internal/output/table_adapter.go`) wrapping a narrow default table (`COMMAND`, `DESCRIPTION`, `WHY`) with `WideOnly` columns (`AVAILABILITY`, `STABILITY`, `SKILL`) and `Table.Empty` configured for abstention so JSON/YAML keep the full envelope while terminal formats render rows cleanly.
- **Limit and continuation:** bind `--limit` via `opts.IO.BindListLimit(flags, &opts.Limit, "command suggestions", 5)`, slice the complete ranked result set, populate `metadata` (`truncated`, `limits`, `counts`, `filters`, and `next` derived from `os.Args`), and emit the stderr truncation hint.
- **Validation and exit codes:** `Args: cobra.ExactArgs(1)` and `opts.Validate()` wrap failures in `fail.NewCommandUsageError` (exit `2`). Empty search results exit `0`.
- **Telemetry privacy:** never record the query argument in telemetry. `TelemetryInfo` records only command identity, flag **names** (not values), and output format, to be pinned by a proposed `TestCommandSearchTelemetry` unit test. Parse failures on unquoted multi-arg queries already drop leftover tokens as `parse_error_kind: invalid_args` in `cmd/gcx/root/parsefailure.go`.

### Performance

Measured directly on `main` (`3b2392667`, Apple Silicon, median of 5 cold-start runs, offline, `GCX_UPDATE_CHECK=false`):

| Command | Median cold-start latency | Notes |
| --- | --- | --- |
| `gcx help-tree --depth 1` | `194 ms` | Baseline process start + full `1,080`-node Cobra tree + `ApplyAnnotations` |
| `gcx commands --flat -o json` | `212 ms` | Baseline + JSON serialization of `1.75 MB` catalog |
| PR #1399 (`63d2c44b`) `gcx commands search` | `~224 ms` | Measured on pre-rebase tree (`799` commands): baseline + `6–10 ms` lexical ranking |

The ~200 ms cost is gcx's baseline Cobra tree construction, not search indexing or ranking. For v1, `gcx commands search` builds its index in memory per invocation with **no persistent disk cache** and a target ranking overhead of `≤ 25 ms` above `gcx help-tree`. This keeps the ranker pure Go across native and `wasip1` builds and avoids cache-invalidation complexity. Persistent agent hosts that need sub-10 ms repeated lookups can build an in-memory index from `gcx commands --flat -o json` (which exports both `aliases` and `search_terms`). Reducing baseline CLI startup via lazy provider registration is left as an independent, repo-wide optimization if needed later.

### Evaluation

PR #1399's regression fixtures (`command_search.json`, `command_search_expanded.json`, `command_search_holdout.json`) verified curated vocabulary regressions across `17` of `41` top-level areas and explicitly noted that they did not measure generalization to unseen natural-language phrasing.

To make accuracy claims reproducible and prevent tuning overfitting, this RFC introduces a checked-in, two-split benchmark under `cmd/gcx/root/testdata/` (shipping the frozen holdout fixture and structural guard early with this RFC PR so the evaluation target is locked before implementation begins):

1. **`command_search_tuning.json` (tuning & regression split, added in the implementation PR):**
   - Open for iterative development of tokenization, word forms, BM25 field weights, and thresholds.
   - Covers canonical paths, paraphrases, typos, negation, read-versus-write disambiguation, and known regression edge cases (plural product names like `"list slos"`, renamed binary paths).
   - Must have **zero normalized-query overlap** with `command_search_holdout.json` (enforced by the benchmark test).
2. **`command_search_holdout.json` (held-out evaluation split, frozen with this RFC):**
   - **Governance rule:** never used to pick BM25 weights, add per-query synonyms, or tune stopword/word-form tables. PRs that modify ranking logic may not edit existing held-out queries to make the gate pass. New entries are added only when new top-level areas ship, phrased as realistic user/agent tasks without copying `Short` help text verbatim. If the first implementation fails graduation targets on the holdout, it remains `[experimental]` while generalizable ranking improvements are developed against `command_search_tuning.json`.
   - **Required strata:**
     - `area_coverage`: at least one realistic query for **every** public non-plumbing top-level area in the native build (currently `38` areas, excluding `help`, `completion`, `version`, `commands`), including areas with zero hand-curated synonyms.
     - `unseen_nl`: natural-language task descriptions avoiding exact command path tokens (e.g., `"mute a noisy paging notification temporarily"`, `"where are alert notifications sent"`).
     - `typo`: single-character substitutions, deletions, insertions, and adjacent transpositions (`"list alert rulos"`, `"list dataosources"`, `"dashbaords search"`, `"list fleet colectors"`).
     - `negation_read_write`: read-shaped queries that must suppress mutations and explicit `"without ..."` / `"not ..."` exclusions, carrying explicit `forbidden` command paths that must not appear anywhere in the returned results.
     - `out_of_scope`: unrelated or impossible requests that must abstain (`[]`) (e.g., `"reserve a hotel room in tokyo"`, `"order pizza for the engineering team"`, `"compile a rust cargo workspace"`).

#### Benchmark fixture schema

The frozen held-out fixture (`61` queries: `56` in-scope covering all `38` public non-plumbing native top-level areas plus `unseen_nl`, `typo`, and `negation_read_write` strata, and `5` `out_of_scope` abstention queries) ships with this RFC at [`cmd/gcx/root/testdata/command_search_holdout.json`](../../cmd/gcx/root/testdata/command_search_holdout.json). Each entry follows:

```json
[
  {
    "id": "H-02",
    "stratum": "area_coverage",
    "area": "agento11y",
    "query": "debug llm agent conversation generations",
    "accepted": [
      "gcx agento11y generations get",
      "gcx agento11y conversations get",
      "gcx agento11y conversations list",
      "gcx agento11y conversations search"
    ],
    "expect_empty": false
  },
  {
    "id": "H-54",
    "stratum": "negation_read_write",
    "area": "synthetic-monitoring",
    "query": "list checks",
    "accepted": [
      "gcx synthetic-monitoring checks list"
    ],
    "forbidden": [
      "gcx synthetic-monitoring checks create",
      "gcx synthetic-monitoring checks update",
      "gcx synthetic-monitoring checks delete"
    ],
    "expect_empty": false
  },
  {
    "id": "H-57",
    "stratum": "out_of_scope",
    "area": "",
    "query": "reserve a hotel room in tokyo",
    "accepted": [],
    "expect_empty": true
  }
]
```

#### Test runner and metrics

[`cmd/gcx/root/command_search_benchmark_test.go`](../../cmd/gcx/root/command_search_benchmark_test.go) ships with this RFC to guard the **structural integrity** of `command_search_holdout.json` (`TestCommandSearchHoldoutFixtureValid`): CI fails if a new public non-plumbing top-level area ships without a matching `area_coverage` query, if an `area` label does not match any `accepted` command's top-level path, if any `accepted` or `forbidden` path points at an excluded/hidden/deprecated/non-runnable command, or if `accepted` and `forbidden` overlap. On `wasip1` builds, native-only areas (`dev`, `ext`) are skipped.

The implementation PR adds `command_search_tuning.json` and the **scoring runner** `TestCommandSearchBenchmark` (runnable via `GCX_AGENT_MODE=false go test ./cmd/gcx/root -run TestCommandSearchBenchmark -v`), which verifies tuning/holdout query disjointness, runs both splits offline against the full compiled native Cobra tree, and reports five headline metrics overall and per stratum:

- **Top-1 accuracy:** fraction of in-scope queries where `items[0].full_path` is in `accepted`.
- **Top-5 accuracy:** fraction of in-scope queries where any of `items[:5]` has `full_path` in `accepted`.
- **False-empty rate:** fraction of in-scope queries returning `len(items) == 0`.
- **Abstention rate:** fraction of `out_of_scope` queries returning `len(items) == 0`.
- **Forbidden-result rate:** fraction of `forbidden`-annotated queries where any forbidden command appears anywhere in all qualifying results (`--limit 0`).

#### Graduation targets (held-out split, native build)

| Metric | Target to graduate from `[experimental]` |
| --- | --- |
| Held-out Top-1 accuracy | `≥ 80%` |
| Held-out Top-5 accuracy | `≥ 90%` |
| Held-out false-empty rate | `≤ 5%` |
| Held-out out-of-scope abstention | `100%` (zero false matches) |
| Held-out forbidden-result leakage | `0%` (zero negated/write commands in qualifying results) |
| Top-level area coverage | `100%` of public non-plumbing native areas represented |

### Ownership and drift prevention

- **Area ownership:** teams own optional search synonyms next to their command definitions (`agent.search_terms`), rather than editing a central Go map in `internal/agent`.
- **Drift checks in CI:**
  - `TestCommandSearchHoldoutFixtureValid` verifies every `accepted` and `forbidden` path resolves against the live Cobra tree and every public non-plumbing top-level area has an `area_coverage` entry.
  - `TestCommandSearchBenchmark` verifies search relevance across all covered areas without requiring mandatory `agent.search_terms` boilerplate — BM25 over command metadata covers new areas out of the box, and the scoring runner flags when a new area's natural help text fails to match realistic task phrasing.

## Drawbacks

- **Another output surface to maintain:** even on the shared `gcx.list` envelope, item fields (`kind`, `full_path`, `description`, `matched_terms`, `skill`, `availability`, `stability`) are locked for v1.x once promoted out of experimental.
- **Lexical ceiling:** BM25 plus synonym lists cannot understand deep intent or multi-hop reasoning the way an LLM can; novel phrasing outside both command help and area synonyms can still miss Top-1.
- **Vocabulary maintenance:** co-locating synonyms removes the central bottleneck, but area owners still have to write good positive terms — CI can enforce fixture validity and benchmark pass rates, not vocabulary taste.
- **Startup cost per invocation:** ~200–225 ms per call is fine for humans and occasional agent lookups, but adds noticeable overhead if an external host calls the subprocess repeatedly inside a tight loop.

## Rationale and alternatives

- **Curated lexical vocabulary with a hard `0.6` primary-coverage cutoff (PR #1399 as written).** Delivers strong Top-1 precision (`23/28`) and clean abstention on curated areas, but fails silently (`[]`) on uncurated namespaces (`0/4` in the exploratory run) and creates a central curation bottleneck in `internal/agent/search_intents.go`. Rejected as the long-term engine; its query hygiene (typo correction, negation, read-query write suppression, exact-path priority) is retained in the hybrid design.
- **Plain BM25 over all command metadata.** Delivers strong recall across uncurated areas (`4/4`, zero empty misses) with almost no curation, but loses Top-1 ties to siblings (`19/28` Top-1), lacks typo/negation/read-write handling, and never abstains (`0/1`). Rejected alone; adopted as the base scoring layer of the hybrid design.
- **Indexing bundled skills (`kind: "workflow"`) in v1.** Would satisfy issue `#2037`'s original bundled-skill scope immediately, but ties search metadata and ranking rules to skill placement and front-matter conventions that are still changing independently. Deferred to a follow-up issue while keeping `kind: "command"` additive.
- **Exposing numeric BM25 scores or a `"low"` confidence fallback tier.** Gives callers raw score signals and weak fallback matches, at the cost of locking corpus-dependent score scales into v1 and returning noisy near-misses on out-of-scope prompts. Rejected in favor of `matched_terms` plus one calibrated abstention floor.
- **Model-based or embedding-based search.** Better semantic generalization, but requires either network access + credentials/billing or bundling a multi-megabyte model binary into gcx (violating offline, credential-free discovery and binary-size goals). Rejected.
- **No search command; rely on `gcx commands` filtering or `gcx help-tree`.** Zero ranking maintenance, but leaves matching to the caller — costing agents context tokens and extra discovery turns across ~850 commands. Rejected.

## Prior art

- **[PR #1399](https://github.com/grafana/gcx/pull/1399) (`grafana/gcx`):** the in-repo prototype that established `gcx commands search`, experimental marking, telemetry privacy tests, read-query write suppression, conservative 1-edit typo correction, and workflow routing via `gcx agent skills get <skill>`.
- **Cloudflare CLI (`cf`, `cloudflare/cf`):** pairs offline local intent search (`cf cli search "<task>"`, returning 5 ranked JSON matches without login) with `cf schema <command>` for on-demand parameter inspection and `--dry-run` request previews. Teaches the separation between discovery, schema inspection, and safe preview.
- **Anthropic Tool Search Tool (`defer_loading: true` with BM25/regex search):** keeps a small static set of hot-path tools loaded in context while discovering long-tail tools on demand with a default limit of `5`. Teaches that command search delivers most of its value on the long tail rather than the top 10–15 commands.
- **Google Workspace CLI (`gws`, `googleworkspace/cli`):** pairs runtime discovery with `gws schema <service.resource.method>` for parameter and response inspection, reinforcing that schema inspection belongs in a dedicated companion command rather than bloating search output.

## Unresolved questions

All product and contract decisions are settled for this proposal. Two implementation-time calibrations remain, to be resolved by running the benchmark during implementation:

1. **Exact BM25 field weights and path-depth penalty:** Tune relative weights across primary (`path`, `aliases`, `Short`, `agent.search_terms`) and support (`Long`, `Example`, args, flags) fields against `command_search_tuning.json`, then verify on `command_search_holdout.json`.
2. **Single abstention floor value:** Calibrate the minimum normalized `[0, 1]` BM25 ratio on `command_search_tuning.json` so `command_search_holdout.json` achieves `100%` out-of-scope abstention while keeping false-empty `≤ 5%`. If simultaneous targets are not met on the first pass, the command stays `[experimental]` while generalizable ranking improvements are developed on the tuning split.

## Future possibilities

- **Bundled-skill workflow routing (`kind: "workflow"`):** once bundled skill structure, placement, and front-matter metadata settle (tracked in a dedicated follow-up issue), add workflow results alongside `kind: "command"` using explicit positive skill routing terms (avoiding the negative/redirect clauses present in current skill descriptions) and a defined command-versus-workflow tie-break rule.
- **Dynamic extension indexing (`gcx ext <name>`):** index installed third-party extensions from cached extension manifests (`internal/extensions/manifest.go`) without spawning plugin subprocesses during search.
- **`gcx commands describe <path>`:** return structured inputs, positional syntax, flag constraints, output envelope/class, required permissions, and examples for a single command without dumping the full `1.75 MB` catalog.
- **Dry-run request previews:** broader `--dry-run` coverage on write commands so callers can safely preview suggested mutations after discovery.
- **External-host index parity:** because `gcx commands --flat -o json` exports both `aliases` and `search_terms`, persistent agent hosts and MCP servers can build an in-memory index (< 5 ms per query) using gcx's exact vocabulary; a future compact pre-tokenized export could trim catalog parsing further.

## Terminology

- **Abstain:** return an empty `items` list (exit `0`) because no command met the subject-anchor and abstention-floor threshold (or the query reduced to zero positive tokens).
- **False-empty:** an in-scope query that returned zero suggestions even though a matching command exists in gcx.
- **Forbidden-result leakage:** a negated or read-only query whose qualifying results include a command listed in `forbidden`.
- **Primary fields:** high-signal command identity and intent text (command path, aliases, `Short`, and co-located `agent.search_terms`).
- **Support fields:** lower-weight contextual text (`Long`, `Example`, positional args, and non-presentation flag names and descriptions).
- **Subject anchor:** a matched query token that identifies a domain subject (either a non-action word or a non-leaf command-path segment such as `checks`), preventing generic verbs (`list`, `get`) from producing spurious hits.
