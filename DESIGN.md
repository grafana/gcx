# Designing gcx commands

## One CLI for people and agents

A person at a terminal and an agent running unattended use the same inputs to request the same operation. Both should be able to predict its effects. Design the operation first. Then decide how callers discover it, authorize it, and recognize the outcome.

For example, an unknown flag is a usage error in both modes. A person gets a readable correction. An agent using the default protocol gets a structured diagnostic.

```text
gcx --agent=false --no-such-option  → stderr: usage diagnostic  → exit 2
gcx --agent       --no-such-option  → stdout: one gcx.error     → exit 2
```

Agent mode selects defaults. A pipe changes terminal capabilities. Explicit flags express the caller's choice. A person can pipe output, and an agent can ask for YAML. For implementation boundaries, see [the gcx framework](ARCHITECTURE.md).

## Place and name an operation

Start with the closest existing command. Place a new domain operation beside the resource it acts on, using the shape `gcx <area> <noun> <verb>`. An area without a meaningful noun can take a verb directly. Bare top-level verbs are a closed set for bootstrapping and the binary itself. A parent-scoped child operation belongs under its parent and requires the parent identity.

Choose verbs by behavior. Use `get` to retrieve one identified object, `list` to enumerate objects, and `push` to reconcile manifests at the destination. Positional arguments identify subjects. Flags modify the operation. For example, `gcx resources push --path ./dashboards` takes its manifests from a directory. Its positional arguments select resources. Add dedicated operations when they expose a domain workflow. Avoid adding a second command for an existing operation within the same surface.

Released paths, aliases, flags and positional syntax keep working throughout a major version. Mark an experimental surface before release so callers know its compatibility terms. The [command guide](docs/design/command-naming.md) owns placement, naming, and how to evolve an invocation.

## Make the operation discoverable

A person reading help should be able to choose the command, identify its required input, and predict what running it will do. Give a runnable example when syntax alone cannot show that. An agent inspecting the command catalog needs the same information, including effects, availability, experimental status, and likely output cost. Keep both descriptions attached to the command. Use `gcx help-tree` and `gcx commands --flat` for the installed surface.

## Decide when interaction is safe

Validate the request before doing work. Require explicit intent for destructive operations. Agent detection alone never authorizes a write. Use safe defaults for optional interaction and give an unattended caller an explicit way to supply required input. Distinguish an omitted input, a refusal to proceed, and a cancelled operation so the caller can recover appropriately.

Design push-like operations for repetition. Document what a preview checks and which work it skips. When a workflow can partially mutate state, report what succeeded before the failure. Use the [safety guide](docs/design/safety.md) to choose confirmation, selector guards, preview behavior, and retry advice.

## Choose the result and its protocol

Filters select resources and projections select fields. Switching the display format preserves the operation and its data. If a format switch would perform a different backend operation, give that operation its own command. For an adapter-backed kind, dedicated and generic reads of the same resource agree on identity and serialize its fields the same way in JSON and YAML. Writes report their effects. A dedicated update can return a single-mutation result, while a generic push reports outcomes across the batch. A datasource query exposes its corresponding Explore link through `--share-link` and `--open`.

Declare the agent output protocol of each public runnable command, including a parent that can execute on its own. With agent defaults, a finite command emits one JSON value. A command rejected before it opens a stream or starts producing files can return an ordinary error document. Once a stream opens, it emits typed, versioned JSONL and finishes with a terminal event. File-producing commands report the artifacts they produced in a receipt. Interactive, server, shell, prose, and raw commands keep their declared protocols. Give new gcx-owned protocol envelopes a `type` and a `schema_version`. Preserve previously shipped shapes.

Use the shared output system. Honor explicit formats and field selection. Keep structured results free of terminal decoration, distinguish an incomplete list from a complete one, and pin file defaults independently of the caller's rendering mode. The [output guide](docs/design/output.md) owns framing, selection, and rendering.

## Report the outcome

Stdout carries the requested result. Use stderr for progress and advisory diagnostics, and for the human error when the active protocol calls for one. Match process status to the operation's outcome. A caller must be able to distinguish an empty result from failure, and a partial success from a completed batch. Count successes and skips and identify individual failures. After emitting a complete outcome document, finish without appending another.

Give an error the rejected input or failed operation, the reason, and a concrete recovery step. For example, an unknown flag can direct a caller to the affected command's help. Use verbosity flags for diagnostic detail. Reserve sensitive HTTP dumps for explicit debugging. See [errors and outcomes](docs/design/errors.md).

## Rules for review

These rules apply to new work. A waiver requires maintainer approval in the PR. Preserve released compatibility when correcting an implementation. Use the existing [design and architecture debt tracker](https://github.com/grafana/gcx/issues/1694) or an applicable test allowlist to track exceptions.

| When reviewing a command, ask… | Owner |
| --- | --- |
| Can a caller find it, name the subject, and keep using a released invocation? | [Placement](#place-and-name-an-operation) and [discovery](#make-the-operation-discoverable) |
| What input authorizes the effect at a terminal and with stdin closed? | [Safety](#decide-when-interaction-is-safe) |
| Can each caller consume the result in its chosen format and recognize truncation or completion? | [Output protocol](#choose-the-result-and-its-protocol) |
| Do stdout, stderr, and the exit code agree, including after partial success? | [Outcome](#report-the-outcome) |

The [design guides](docs/design/README.md) explain how to implement and check these contracts.
