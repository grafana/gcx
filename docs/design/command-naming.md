# Command naming, placement, and discovery

Use this guide to place an operation, choose its public vocabulary, and expose enough information for people and agents to invoke it. [DESIGN.md](../../DESIGN.md) defines the shared CLI contract. Output protocols belong to [output](output.md), approval and previews to [safety](safety.md), and diagnostics to [errors](errors.md).

These rules apply to new canonical commands, explicit renames, and material changes to a command's subject, cardinality, addressing, or effects. They do not authorize breaking a released invocation. Existing commands and aliases are compatibility obligations, not automatic precedents for new work.

## Place the operation

Name the command for what it does, rather than its implementation or API endpoint. Resource and provider commands use:

```text
gcx <area> <noun> <operation>
```

An area without a meaningful noun, such as `config` or `dev`, may use `<area> <operation>`. Bare top-level commands are a closed exception: bootstrapping commands that precede an area (`signup`, `login`, `setup`) and commands about the binary (`version`, `help`, `completion`). Nothing else qualifies by analogy. Existing top-level commands remain supported under the compatibility rule below.

Domain extensions sit beside the subject's CRUD operations. An extension must not duplicate a CRUD operation with another code path or output shape.

Choose placement per operation by asking whose identity it requires. Use a noun group when the operation acts directly on independently identifiable resources: it addresses a child by the child's own identity or enumerates the group without a parent identity.

```text
gcx <area> <children> list
gcx <area> <children> get <child-id>
```

Use an `<operation>-<subject>` compound for a discovery or catalog facet with no independently addressable item, or a parent-scoped operation whose required positional identity belongs to the parent:

```text
gcx <area> <subject> list-<catalog-facet>
gcx <area> <parents> list-<children> <parent-id>
```

A child that cannot be listed or addressed without a parent ID must not become a standalone adapter whose list ignores that parent and returns an unscoped dump. A direct get-by-ID can use the child's noun group even when listing the same child is parent-scoped. Neither the number of commands for a subject nor the number of subjects affected by an invocation decides placement.

### Distinguish identity from filters and relationship operands

Filter flags and read qualifiers do not establish independent identity. Narrowing discovery with a filter does not make the filtered subject independently addressable. Qualifying a parent read with a version flag does not make version history a separate resource group: history still requires the parent's identity.

Place relationship membership under the identity needed to enumerate it. A reverse lookup can therefore belong under a different parent. The related entities having their own identities does not change which parent scopes the lookup. An enumeration without a parent identity can retain a noun group; being a membership list does not by itself require a compound verb.

Apply the same test outside `list`:

```text
gcx <area> <parents> delete-<child> <parent-id>
gcx <area> <collections> add-<members> <collection-id> <member-id>...
```

The deletion requires the parent's identity; a separate child get-by-ID operation does not change its placement. With several IDs, place the operation under the primary object or relationship being read or changed. The collection ID scopes membership; member IDs are operands. This differs from a composite key whose parts together identify a child.

This guide does not settle the shape for an operation requiring both parent and child identities, or a `create` that necessarily requires a parent's identity. The parent-dependency rule still governs. For a new shape, amend the governing design rule or obtain an explicit maintainer-approved waiver in the approving PR or RFC. Do not infer an exception from an existing command.

## Choose a verb and identify the subject

Use a standard CRUD verb when its meaning is accurate. Otherwise choose an established query, view, or domain operation with a precise meaning. A new verb or placement not covered here requires explicit maintainer review; silence in this guide does not make an existing command non-compliant.

### CRUD and manifest verbs

| Verb | Meaning |
|---|---|
| `list` | Enumerate zero or more things |
| `get` | Retrieve exactly one thing by identity, or retrieve a singleton |
| `create` | Make a new thing; fail if it already exists |
| `update` | Change an existing thing; fail if it does not exist |
| `delete` | Remove an existing thing |

There are two create-or-update write workflows. Cardinality does not distinguish them:

- `upsert` is a direct create-or-update operation. The caller supplies one or more explicit subjects without choosing create versus update. Multiple subjects may be processed independently and non-atomically. Do not disguise a true upsert as separate `create` and `update` commands.
- `push` applies supplied local manifests by creating or updating remote resources and reports the processed input's outcome. It leaves omitted resources in place. `pull` writes remote data to local files. Resource-manifest exports use the [shared puller](../../ARCHITECTURE.md#how-resource-operations-run). Domain exports can produce an [artifact bundle](output.md#keep-resource-files-separate-from-their-receipt).

Push-like operations must be idempotent. [Resource operations](../../ARCHITECTURE.md#how-resource-operations-run) and [safety](safety.md) own the execution requirements; the verb alone adds no promise of a diff or separate validation phase. An implementation violating those requirements is a code defect.

`gcx resources get` is the documented CRUD exception: kubectl-style selectors such as `dashboards` and `dashboards/foo,bar` can return one resource or many.

### Query, view, and domain verbs

`query` executes a user-supplied expression or backend query. `search` finds matching subjects with the domain's search semantics. `labels`, `series`, `metrics`, and `metadata` are established shorthand operations in signal and datasource command families; use them only where their domain meaning is clear. [Cross-signal command consistency](../rfcs/2026-04-03-cross-signal-command-consistency.md) records the shared vocabulary and intentional aliases. Do not promise query commands are side-effect-free: supporting work such as datasource discovery may persist configuration.

Default to `get` for a straight read. Use a view verb such as `status`, `timeline`, `inspect`, `diff`, `stats`, `report`, or `describe` only for a derived, composite, or diagnostic result rather than the subject's stored fields. For example, `inspect` can return diagnostic analysis rather than only the stored record. A product health check can be an approved exception; it does not establish a new general-purpose view verb.

Use a domain verb only when CRUD, query, and view operations would mislead. Closing an incident or acknowledging an alert group expresses intent more precisely than a generic update. Every new canonical domain verb needs explicit PR review and a precise written definition. Existing domain verbs do not provide automatic precedent.

The [operation conformance test](../../cmd/gcx/root/commandoperations_test.go) checks canonical operations and a [fixture of exceptional command paths](../../cmd/gcx/root/testdata/non_canonical_command_operations.json). This is test-time enforcement, not a runtime dispatch registry. Keep exact exceptional paths in that fixture; adding a fixture entry does not replace maintainer review or grant a design waiver.

## Name arguments and flags

Positional arguments name the operation's subject: selectors, UIDs, expressions, and paths when the path is the subject. Flags modify selection or execution: format, filters, concurrency, dry-run, and input locations used to supply a selected subject's content. Decide the role of a value rather than treating every filesystem path as positional.

For example, resource push accepts selectors positionally and takes local input through `-p/--path`:

```shell
gcx resources push dashboards -p ./dashboards/
```

Use kebab-case for flags, such as `--max-concurrent`, `--dry-run`, and `--on-error`. Prefer positive boolean sense and established action names: use `--skip-validation` rather than `--no-validate`. `--no-color` follows the `NO_COLOR` convention. Released flags keep working even when their spelling differs from these rules.

Reserve short flags for the most common shared options, such as `-o`, `-p`, `-v`, `-e`, `-d`, and `-t`. Do not assign short flags to provider-specific options. Inherit `--context` from root and obtain `--config` through the parent's `providers.ConfigLoader` rather than inventing provider-local selection behavior. Configuration keys, provider environment overrides, and precedence belong to [config and clients](../architecture/config-and-clients.md) and the [configuration reference](../sources/configuration.md).

Resource kinds use singular PascalCase, such as `Dashboard`; selectors use plural names such as `dashboards/my-dash`. Manifest identities, numeric API IDs encoded in resource names, and local pull filenames belong to the [resource model](../architecture/resource-model.md). HTTP path construction belongs to [config and clients](../architecture/config-and-clients.md#api-paths).

## Expose the operation in help and command metadata

A caller should discover the operation's inputs, effects, scope, stability, and result without reading its implementation. Help and command metadata describe the same operation. Neither replaces the output protocol declaration or executable behavior checks.

### Write command help

| Cobra field | Convention | Example |
|---|---|---|
| `Use` | Operation followed by its actual positional syntax | `get [RESOURCE_SELECTOR]...` |
| `Short` | One sentence in the imperative, ending with a period, without a leading article | `List registered providers.` |
| `Long` | Two to four sentences expanding on the operation and its usage context | Explain the subject, scope, effects, and important constraints |

Use the product's published spelling in help and examples. Experimental commands also carry the [stability signals](#mark-experimental-commands-before-release).

Show three to five examples per command, progressing from simple to complex. Prefix each example with a comment explaining its intent. Use commands and flags supported by the installed binary. Explain a limit's actual meaning rather than implying a smaller backend request when it only trims fetched results.

```shell
# List providers registered in this binary
gcx providers list

# Return provider data as JSON
gcx providers list -o json

# Select provider names for a script
gcx providers list --json name
```

For writes, state whether and how the command supports `--dry-run`; never imply support inherited from another command. [Safety](safety.md) owns what a preview verifies, required input, confirmation, and unattended use. [Output](output.md) owns result formats, field discovery, and bounded output; [errors](errors.md) owns recovery diagnostics.

### Publish agent discovery metadata

Use the installed binary as the command inventory:

```shell
gcx help-tree resources --depth 2
gcx commands --flat -o json
gcx resources push --help
```

`help-tree` gives a compact hierarchy with arguments, flags, and hints. `commands` exposes the hierarchy or a flat catalog, descriptions, examples, argument syntax, flag types and defaults, annotations, and known resource types. Its `--validate` mode compares resource types against live discovery and requires a configured Grafana context; ordinary command discovery is local.

Provide `agent.token_cost` for runnable commands, with a `small`, `medium`, or `large` estimate and a useful qualifier where behavior depends on flags. Medium and large responses need an actionable `agent.llm_hint` that shows how to scope the result. A hint requires a cost annotation. Add relevant authorization scope, role or action, associated skills, Cloud-only availability, and experimental stability through the [supported annotation keys](../../internal/agent/annotations.go). Keep flag and argument descriptions sufficient to supply required input; explain effects and the output in help instead of inventing unsupported metadata keys.

The [consistency tests](../../cmd/gcx/root/consistency_test.go) check metadata coverage, allowed keys, and explicit exceptions. An output class declaration and its conformance checks belong to [output](output.md); catalog presence alone does not prove a command follows that protocol.

### Add cross-cutting help topics

Cross-cutting topics use the help topic registry; ordinary command help delegates to Cobra. Registry topics appear under `Additional help topics:` and in `gcx help` completion. Styled help combines registry and native Cobra topics before the closing usage hint; plain help appends registry topics after Cobra's default output. Topics are not standalone commands and do not appear in `gcx commands`.

Use `gcx help` to discover the topics available in the installed binary. Register new topics in the [help topic registry](../../cmd/gcx/root/help_topics.go).

## Evolve a released command

From v1.0.0, command paths, aliases, flags, and positional syntax keep working through every v1.x release, including invocations predating these rules. A nonconforming released invocation is a supported compatibility exception. Add a conforming replacement alongside it and leave the old invocation working. Aliases preserve compatibility but do not define the canonical vocabulary. Deprecation can direct callers to the preferred form; it does not authorize removing or changing the old invocation within the major version.

### Mark experimental commands before release

Commands that are not stable, or interact with Grafana Cloud features that are not Generally Available, may be marked experimental under the [Grafana release life cycle](https://grafana.com/docs/release-life-cycle/). A command marked experimental before release is exempt from the normal compatibility promise. Do not use a new experimental label to remove a released stable command's protection.

Every experimental command, including every descendant in an experimental subtree, must carry all three signals:

1. A short description beginning with `[experimental]` followed by the normal imperative description.
2. A long description beginning with the exact preamble below.
3. The `agent.stability` annotation set to `agent.StabilityExperimental`.

> This command is experimental. It may be removed, or its subcommands, flags and responses may change without following the normal semantic versioning conventions.

Mark children individually because callers can reach child help directly, and flat discovery shows each command without its ancestors. Review every descendant when marking a subtree. The [experimental conformance tests](../../cmd/gcx/root/experimental_test.go) check agreement among marked descriptions and metadata. The user-facing guarantee is in the [overview](../sources/overview.md#experimental-commands).
