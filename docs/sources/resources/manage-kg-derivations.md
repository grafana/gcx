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

{{< admonition type="note" >}}
`gcx kg derivations` is experimental while the API is `v1alpha1`. Its subcommands, flags, and output may change.
{{< /admonition >}}

Use `gcx kg derivations` to list, view, publish, and delete your stack's derivations:

```bash
gcx kg derivations list
gcx kg derivations get checkout-component-service -o yaml
gcx kg derivations push -f derivation.yaml
gcx kg derivations delete checkout-component-service
```

You can also manage derivations with [`gcx resources`](../manage-resources/), as `kgrelationderivations.kgatlas.ext.grafana.app`.
`gcx kg derivations push` also checks them against the schemas your stack has loaded, as described in [Check a derivation before you publish it](#check-a-derivation-before-you-publish-it).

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

### Match entities that don't have a property

By default, a match pair links two entities only when both have the property and the values are equal.
The exception is a pair with `env`, `site`, or `namespace` on both sides: it also links two entities that both lack the property.

To control this for each pair, set `matchIfBothMissing`:

| `matchIfBothMissing` | Both values present | Both values missing | One value missing |
| --- | --- | --- | --- |
| `true` | Link if equal | Link | No link |
| `false` | Link if equal | No link | No link |
| Not set | Link if equal | Link only for `env`, `site`, or `namespace` pairs | No link |

For example, to link a `Component` without a cluster to a `Service` without a cluster in the same environment, add a `cluster` pair:

```yaml
match:
  - fromProperty: serviceName
    toProperty: name
  - fromProperty: env
    toProperty: env
  - fromProperty: cluster
    toProperty: cluster
    matchIfBothMissing: true
```

A `Component` in a cluster still never links to a `Service` without a cluster.
To stop an `env` pair from linking entities that both lack `env`, set `matchIfBothMissing: false` on it.

#### Add a strict pair

A strict pair never links when a value is missing on either side: it sets `matchIfBothMissing: false`, or it doesn't set the field and isn't an `env`, `site`, or `namespace` pair.

If you set `matchIfBothMissing: true` on a pair that isn't a scope-key pair, the derivation needs at least one strict pair. Otherwise, every entity that lacks all the match properties links to every other such entity, and `push` fails.
Make the pair that identifies the entity strict, such as `name`.

A scope-key pair has a scope key on both sides, and it doesn't need a strict pair. The scope keys are `env`, `site`, `namespace`, `deployment_environment_name`, `service_namespace`, `cluster`, `k8s_namespace`, and `account`.
Only a pair with `env`, `site`, or `namespace` on both sides links two missing values by default. Any other pair, including one with other scope keys, needs `matchIfBothMissing: true` to do so.

`gcx kg derivations list` shows the field in the `MATCH` column, for example `cluster=cluster(bothMissing:true)`. A pair without the field shows as `from=to`.

{{< admonition type="caution" >}}
Support for `matchIfBothMissing` is rolling out to Grafana Cloud stacks gradually.
A stack without support rejects any derivation that sets the field, whatever its value.
`gcx` can't detect this, so `push --dry-run` doesn't catch it by default. A server-side dry run can, but read its caution under `--dry-run` first.
An older stack can also drop the field silently. The pair then falls back to the default behavior.
{{< /admonition >}}

To check the derivation without publishing it, run:

```bash
gcx kg derivations push -f derivation.yaml --dry-run
```

`--dry-run` runs the checks and changes nothing.
It sends nothing to the server, and the result action is `checked`.

{{< admonition type="caution" >}}
If you add `kgrelationderivations.kgatlas.ext.grafana.app` to the context's `resources.assume-server-dry-run` list, the server also checks the derivation.
`gcx` doesn't verify that the kgatlas API supports server-side dry run. If it doesn't, `--dry-run` writes the derivation.
{{< /admonition >}}

To publish it, run:

```bash
gcx kg derivations push -f derivation.yaml
```

The manifest doesn't need a namespace: `gcx` uses the namespace of the current context.
The Knowledge Graph applies a new or changed derivation within a few minutes.

## Check a derivation before you publish it

The Knowledge Graph accepts a derivation even if it can't link anything, and it doesn't report an error. The resource has no status either.
To catch problems before you publish, `push` checks the derivation against the schemas your stack has loaded: the shared `SystemKgSchema` resources and your own `KgSchema` resources.
An error stops the push, and the command names the field and the reference that fails.
A warning is printed to standard error, and the push goes ahead.

| Fails when | Result |
| --- | --- |
| The manifest isn't a `KgRelationDerivation` with a name, or its references, imports, or match pairs don't follow the Knowledge Graph grammar | Error |
| A reference prefix isn't the local name of an import, such as `infra.Service` with no `infra` import | Error |
| An import isn't loaded at its version, isn't ready, or is being deleted, such as `metrics` at `v2` when only `v1` is loaded | Error |
| An import of your own schema doesn't have the `tenant/` prefix | Error |
| `from` and `to` are both in the `metrics` domain | Error |
| The derivation has more than 8 match pairs, or uses a `fromProperty` twice | Error |
| A pair that isn't a scope-key pair sets `matchIfBothMissing: true`, and no pair is strict | Error |
| The schema of `from` or `to` doesn't declare that entity type | Error, or a warning for the `metrics` domain, whose types can also come from your model rules |
| The schema of a matched entity type doesn't declare the property as `name`, a scope key, or a property | Warning. If the pair can link two missing values, the warning says that entities without the property link only to entities that also lack the other property |
| The schema of `relationshipType` doesn't declare that relationship type | Warning |
| The derivation isn't among the stack's first 20 by name, which are the ones the Knowledge Graph applies | Warning |

If a type is declared by another loaded schema, the error names it, so you can fix a wrong prefix.
To publish without these checks, pass `--skip-validation`. The manifest must still be a `KgRelationDerivation`.
If `gcx` can't read the schemas, the push stops and suggests `--skip-validation`.

`push` can't check the following:

- Whether entities with the matched values exist, or how many links a derivation creates. The Knowledge Graph doesn't report the result of a derivation.
- Whether the Knowledge Graph in your stack's region applies stack derivations, and whether it applies imports with `tenant/` or an `alias`. These are server settings that `gcx` can't read.
- Whether the Knowledge Graph in your stack's region applies `matchIfBothMissing` on match pairs. If it stores the field but doesn't apply it yet, the pair is strict, so two entities that both lack the property don't link. If an older server drops the field, the pair falls back to the default behavior: an `env`, `site`, or `namespace` pair links two entities that both lack the property, even if you set `false`.
- Whether the Knowledge Graph applies a derivation that the schema API accepted. The API can accept a derivation that the Knowledge Graph then skips.
- Whether the Knowledge Graph has already loaded a schema version that the stack has just published. Allow a few minutes after you publish a schema.
- Whether a rule from Grafana or another of your derivations already links the same entity types with the same relationship type. The Knowledge Graph then keeps only the first one.

## Delete a derivation

To delete a derivation, run:

```bash
gcx kg derivations delete checkout-component-service
```

The command asks for confirmation. To skip the prompt, for example in a script or in agent mode, pass `--force`.
After you delete a derivation, the Knowledge Graph stops refreshing its links, and they expire, usually within about 10 minutes.

## Permissions

These commands use the stack's `kgatlas.ext.grafana.app` API, not the Knowledge Graph plugin API.
The server decides which roles can read and change derivations and schemas.
`push` also needs to read `systemkgschemas` and `kgschemas` for its checks.
For more information, refer to [Roles and permissions](../../permissions/).
