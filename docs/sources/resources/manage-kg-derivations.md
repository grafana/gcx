---
title: Manage Knowledge Graph relationship derivations
labels:
  products:
    - cloud
description: Link your own Knowledge Graph entities to telemetry entities such as metrics.Service with gcx kg derivations.
keywords:
  - gcx
  - Grafana CLI
  - Knowledge Graph
weight: 310
---

# Manage Knowledge Graph relationship derivations

A relationship derivation (`KgRelationDerivation`) tells the Knowledge Graph to link two entity types by matching their properties.
For example, it can link a `Component` that you write through the Knowledge Graph Write API to the `metrics.Service` the Knowledge Graph builds from your telemetry.
The Knowledge Graph applies derivations on every model build, so entities created later are linked too.

`gcx kg derivations` is experimental while the API is `v1alpha1`: its subcommands, flags and output may change.

Use `gcx kg derivations` to list, view, publish, and delete your stack's derivations:

```bash
gcx kg derivations list
gcx kg derivations get checkout-component-service -o yaml
gcx kg derivations push -f derivation.yaml
gcx kg derivations delete checkout-component-service
```

The same resources are `kgrelationderivations.kgatlas.ext.grafana.app` in [`gcx resources`](../manage-resources/).
`gcx kg derivations push` adds checks against the schemas your stack has loaded, described in [What push checks](#what-push-checks).

## Link your own entity type to metrics.Service

This example assumes that your stack publishes its own schema for a `checkout` domain, as a `KgSchema`, that declares a `Component` entity type with a `serviceName` property.
Your own schemas are imported with the `tenant/` prefix: `tenant/checkout`.
The shared telemetry schema is `metrics`.

```yaml
apiVersion: kgatlas.ext.grafana.app/v1alpha1
kind: KgRelationDerivation
metadata:
  name: checkout-component-service
spec:
  imports:
    - domain: tenant/checkout
      version: v1
    - domain: metrics
      version: v1
  relationshipType: checkout.RUNS_AS
  from: checkout.Component
  to: metrics.Service
  match:
    - fromProperty: serviceName
      toProperty: name
    - fromProperty: env
      toProperty: env
```

- Every reference has the form `<import>.<Name>`. The prefix is the import's local name: its `alias` if it has one, or else its domain without `tenant/`. Here `checkout` refers to your `tenant/checkout` schema.
- `relationshipType` names the relationship the links get. Declare it in one of the imported schemas; this example assumes that `tenant/checkout` declares `RUNS_AS`.
- Each `match` pair compares a property of the `from` entity with a property of the `to` entity, and every pair must match. Include the scope properties, such as `env`. Matching on `name` alone links a `Component` to the `Service` of that name in every environment.

To check the derivation without publishing it, run:

```bash
gcx kg derivations push -f derivation.yaml --dry-run
```

To publish it, run:

```bash
gcx kg derivations push -f derivation.yaml
```

The manifest doesn't need a namespace: `gcx` uses the namespace of the current context.
The Knowledge Graph applies a new or changed derivation within a few minutes.

## What push checks

The Knowledge Graph accepts a derivation that can't link anything and reports no error, and the resource has no status.
Before publishing, `push` reads the schemas that your stack has loaded, the shared `SystemKgSchema` resources and your own `KgSchema` resources, and checks the derivation against them.
An error stops the push, and the command names the field and the reference that fails.
A warning is printed to standard error, and the push goes ahead.

| Check | Result |
| --- | --- |
| The manifest is a `KgRelationDerivation` with a name, and its references, imports, and match pairs follow the Knowledge Graph grammar | Error |
| Every reference prefix is the local name of an import, for example `infra.Service` with no `infra` import | Error |
| Every import is loaded at its version, ready, and not being deleted, for example `metrics` at `v2` when only `v1` is loaded | Error |
| An import of your own schema has the `tenant/` prefix | Error |
| `from` and `to` aren't both in the `metrics` domain | Error |
| The derivation has at most 8 match pairs, and no `fromProperty` is used twice | Error |
| The schema of `from` or `to` declares that entity type | Error, or a warning for the `metrics` domain, whose types can also come from your model rules |
| The schema of each matched entity type declares the property, as `name`, a scope key, or a property | Warning |
| The schema of `relationshipType` declares that relationship type | Warning |
| The derivation is among the first 20 of the stack by name, which are the ones the Knowledge Graph applies | Warning |

If a type is declared by another loaded schema, the error names it, so you can fix a wrong prefix.
To publish without these checks, pass `--skip-validation`. The manifest must still be a `KgRelationDerivation`.
If `gcx` can't read the schemas, the push stops and suggests `--skip-validation`.

`push` can't check the following:

- Whether entities with the matched values exist, or how many links a derivation creates. The Knowledge Graph doesn't report the result of a derivation.
- Whether the Knowledge Graph in your stack's region applies stack derivations, and whether it applies imports with `tenant/` or an `alias`. These are server settings that `gcx` can't read. The schema API rejects a `tenant/` import or an alias when its own setting is off, but the Knowledge Graph can still skip a derivation that the API accepted.
- Whether the Knowledge Graph has already loaded a schema version that the stack has just published. Allow a few minutes after you publish a schema.
- Whether a rule from Grafana or another of your derivations already links the same entity types with the same relationship type. The Knowledge Graph then keeps only the first one.

`--dry-run` runs the checks and changes nothing.
It sends nothing to the server, and the result action is `checked`.
If you know that the kgatlas API honors server-side dry run, you can add `kgrelationderivations.kgatlas.ext.grafana.app` to the context's `resources.assume-server-dry-run` list so that the server checks the derivation too.
`gcx` doesn't verify this: if the API ignores dry run, a dry run writes the derivation.

## Delete a derivation

```bash
gcx kg derivations delete checkout-component-service
```

The command asks for confirmation. To skip the prompt, for example in a script or in agent mode, pass `--force`.
After you delete a derivation, the Knowledge Graph stops refreshing its links, and they expire, usually within about 10 minutes.

## Permissions

These commands use the stack's `kgatlas.ext.grafana.app` API, not the Knowledge Graph plugin API.
The server decides which roles can read and change derivations and schemas.
`push` also needs to read `systemkgschemas` and `kgschemas` for its checks.
