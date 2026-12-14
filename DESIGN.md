# Designing gcx commands

## One CLI for people and agents

A person at a terminal and an agent running unattended use the same inputs to request the same operation. Both should be able to predict its effects. Design the operation first. Then decide how callers discover it, authorize it, and recognize the outcome.

For example, an unknown flag is a usage error in both modes. A person gets a readable correction. An agent using the default protocol gets a structured diagnostic.

```text
gcx --agent=false --no-such-option  → stderr: usage diagnostic  → exit 2
gcx --agent       --no-such-option  → stdout: one gcx.error     → exit 2
```

- **Keep mode, pipe state, and explicit flags independent.** Agent mode selects defaults, a pipe changes terminal capabilities, and explicit flags express the caller's choice. Treating a pipe as agent mode or ignoring explicit flags breaks scripts and prevents people or agents from choosing their format.

For implementation boundaries, see [the gcx framework](ARCHITECTURE.md).

## Place and name an operation

Start with the closest existing command. Place a new domain operation beside the resource it acts on, using `gcx <area> <noun> <verb>` (or `gcx <area> <verb>` when an area has no meaningful noun).

- **Keep bare top-level verbs closed.** Only bootstrapping commands (`signup`, `login`, `setup`) and binary commands (`version`, `help`, `completion`) sit at root; adding domain verbs at root crowds discovery and breaks command grouping.
- **Place parent-scoped operations under the parent.** If an operation requires a parent's identity, mount it under that parent; mounting it as a standalone noun group misleads callers into expecting unscoped access.
- **Choose verbs by behavior and keep subjects positional.** Use `get` for one object, `list` to enumerate, and `push` to reconcile manifests. Positional arguments identify subjects; flags modify the operation (for example, `gcx resources push --path ./dashboards`). Avoid adding a second command for an existing operation in the same surface.
- **Preserve released invocations through the major version.** Released command paths, aliases, flags, and positional syntax keep working across v1.x; breaking them breaks existing scripts and skills. Mark unstable surfaces experimental before release so callers know their compatibility terms.

The [command guide](docs/design/command-naming.md) owns placement, naming, and how to evolve an invocation.

## Make the operation discoverable

- **Keep human help and agent metadata attached to the command.** Help must let a caller choose the command, supply required input, and predict its effects (with runnable examples when syntax alone is not enough). Agent metadata must expose effects, availability, experimental status, and output cost; missing or stale metadata causes agents to pick the wrong command or blow context budgets.

Use `gcx help-tree` and `gcx commands --flat` for the installed surface.

## Decide when interaction is safe

- **Validate before acting and require explicit intent for destructive operations.** Agent detection alone never authorizes a write; silent approval in agent mode risks unintended data loss.
- **Give unattended callers an explicit path for every interaction.** Use safe defaults for optional prompts and flags or arguments for required input; waiting on stdin hangs unattended runs.
- **Distinguish omitted input, refusal, and cancellation.** Collapsing them into one error prevents callers from choosing between supplying a flag, aborting, or retrying.
- **Make push-like operations repeatable and disclose preview limits.** Document what a preview checks and what it skips, and report what succeeded before a partial failure so callers know what already changed before retrying.

Use the [safety guide](docs/design/safety.md) to choose confirmation, selector guards, preview behavior, and retry advice.

## Choose the result and its protocol

Filters select resources and projections select fields. Writes report their effects: a dedicated update can return a single-mutation result, while a generic push reports outcomes across the batch.

- **Keep data acquisition independent of output format.** Switching `-o` must preserve the operation and its data; if another format would run a different backend call, make it a separate command.
- **Match dedicated and generic reads for adapter-backed kinds.** Dedicated and generic reads of the same resource must agree on identity and serialize the same fields in JSON and YAML, or callers cannot combine the two workflows.
- **Expose Explore links on datasource query commands.** Every query-class datasource leaf supports `--share-link` and `--open` so callers can jump from a terminal result to Grafana Explore.
- **Declare the agent output protocol for every public runnable command.** Including runnable parents:
  - `finite` emits exactly one JSON value with agent defaults (never empty stdout, never a second document).
  - `stream` emits typed, versioned JSONL once opened and ends with a terminal event.
  - `artifact` emits a receipt listing produced files and counts.
  - `interactive`, `server`, `shell`, `prose`, and `raw` keep their declared protocols.
  - New gcx-owned envelopes carry `type` and `schema_version`; previously shipped shapes stay intact.
- **Use the shared output system.** Honor explicit formats and field selection, keep structured output free of terminal decoration, disclose incomplete lists instead of truncating silently, and pin file formats independently of rendering mode.

The [output guide](docs/design/output.md) owns framing, selection, and rendering.

## Report the outcome

- **Keep stdout for the declared result and stderr for diagnostics.** Writing progress lines, warnings, or fallback notices to stdout corrupts redirected JSON and piped output.
- **Match the exit code to the operation's outcome.** Callers must be able to distinguish an empty result from failure, and partial success from a completed batch. Count successes and skips, identify individual failures, and stop after emitting a complete outcome document without appending another.
- **Make every error actionable.** Name the rejected input or failed operation, the reason, and a concrete recovery step. Use verbosity flags for diagnostic detail and reserve sensitive HTTP payload dumps for explicit opt-in debugging.

See [errors and outcomes](docs/design/errors.md).

## Rules for review

Every bulleted rule above applies to new work. A waiver requires maintainer approval in the PR. Preserve released compatibility when correcting an implementation. Use the existing [design and architecture debt tracker](https://github.com/grafana/gcx/issues/1694) or an applicable test allowlist to track exceptions.

| When reviewing a command, ask… | Binding rules to check |
| --- | --- |
| Can a caller find it, name the subject, and keep using a released invocation? | Closed root verbs; parent-scoped placement; behavioral verbs + positional subjects; v1.x compatibility or pre-release experimental tag; attached help + agent metadata ([Placement](#place-and-name-an-operation) · [Discovery](#make-the-operation-discoverable)) |
| What input authorizes the effect at a terminal and with stdin closed? | Pre-work validation; explicit destructive authorization (never via agent mode); unattended input path; distinct omitted/refused/cancelled outcomes; repeatable pushes with disclosed previews ([Safety](#decide-when-interaction-is-safe)) |
| Can each caller consume the result in its chosen format and recognize truncation or completion? | Format-agnostic fetching; dedicated/generic parity; Explore links on queries; declared agent output class + single JSON/terminal event/receipt; shared output system + truncation disclosure ([Output protocol](#choose-the-result-and-its-protocol)) |
| Do stdout, stderr, and the exit code agree, including after partial success? | Clean stdout; matching exit codes; partial-failure counts without duplicate error documents; actionable diagnostics ([Outcome](#report-the-outcome)) |

Design guides: [command naming](docs/design/command-naming.md) · [safety](docs/design/safety.md) · [output](docs/design/output.md) · [errors](docs/design/errors.md).
