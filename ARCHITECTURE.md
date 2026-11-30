# gcx architecture

## The gcx framework

gcx assembles one CLI from core commands and provider extensions. The framework supplies context resolution, authenticated transport, resource operations, and output conventions. A provider supplies the operations and types its domain understands.

```text
core command factories      ──┐
                              ├──► gcx CLI
provider command factories  ──┘
```

Command ownership and backend choice are independent. A provider can use a Grafana-native API, contribute a resource backed by a product API, or expose an operation with no manifest at all. Use `gcx help-tree` for the command surface of the installed build.

**Dependency direction.** The executable in `cmd/gcx/` assembles the root command and binds its global flags. Provider and datasource packages under `internal/` own the command factories, flags, and rendering for the operations they contribute. Keep reusable domain logic independent of the executable. Internal packages never import `cmd/`. Providers depend on core packages and never import another provider. Move genuinely shared behavior into a core package so either provider can evolve independently. The main module's Go implementation is internal; the separately versioned [sandbox](experimental/sandbox/README.md) owns the embedding API.

## Commands and extension points

Choose the contract by what a caller needs to do:

| Caller needs to… | Contribution |
| --- | --- |
| Perform a domain operation | Contribute a command through a provider. For a provider-only resource, use its product client directly. An adapter implies a contract with generic resource operations. |
| Manage an object as a manifest | Use native discovery if Grafana serves the kind. Otherwise declare a provider-backed resource if its identity and operations can support that workflow. |
| Query a datasource kind | Contribute query commands through the datasource extension point. The query result is data, independent of the manifest used to configure the datasource. |

A provider describes its name and configuration, supplies commands via `Commands()`, and supplies any resource declarations via `TypedRegistrations()`. Either contribution can be empty. **Registration is atomic.** Use one `providers.Register()` call to install the provider and its adapter and deep-link registrations. Only that front door calls `adapter.Register()`. See the [extension contracts](docs/architecture/extensions.md) for registration, capability selection, and command mounting.

## The resource contract

A manifest identifies its type with `apiVersion` and `kind`, carries object identity in `metadata`, and holds backend-specific data in its body. The pipeline carries an unstructured Kubernetes object and source information. A descriptor gives the pipeline the API group and version, kind, and singular and plural resource names. Grafana discovery supplies native descriptors at runtime; provider registrations supply descriptors for additional kinds.

**Keep the pipeline unstructured.** A new server-discovered kind can be processed without compiling its Go type into gcx. At the typed boundary, `TypedObject[T]` connects the common envelope to a provider-owned domain type. gcx can carry that manifest between stacks; references inside the payload still need to make sense at the destination. [Resource model](docs/architecture/resource-model.md) · [Managing portable resources](docs/sources/resources/manage-resources.md)

## How a resource reaches its backend

Consider one fictional kind, **Widget**, in two independent deployments:

```text
Grafana serves Widget through its Kubernetes-compatible API
  dedicated command  → native.Bind → discovered descriptor + dynamic client → Grafana
  generic operation  → router      → dynamic client                         → Grafana

A product API owns Widget and the provider declares it as a resource
  dedicated command  → typed CRUD operations                                → product API
  generic operation  → router → registered adapter → same typed operations  → product API
```

**For a server-discovered kind, use the native binding** in the provider command. Bind at command construction and load access at execution. Discovery already makes the kind available to generic operations. Registering an adapter for the same group, version, and kind would give it two owners.

**Declare new adapter-backed kinds with `adapter.Resource[T]`.** Add a natural key when the backend supports matching the same logical object across stacks. Adapter-backed domain types implement `ResourceIdentity` with both name accessors so identity survives conversion in both directions. Every registration supplies a schema. Writable registrations also supply an example.

**Provider CRUD for an adapter-backed resource goes through its adapter** via the shared `TypedCRUD[T]` operations. Product commands and manifest operations then agree on identity and serialized resource data. The [provider recipe](docs/reference/provider-guide.md) shows both Widget paths in Go.

## How resource operations run

A selector identifies candidate resources. Discovery resolves it into concrete descriptors and filters. Generic operations dispatch by group, version, and kind. The router selects a registered adapter when one exists and otherwise uses the dynamic client.

**All resource-manifest push and pull workflows use the shared pusher and puller.** Express manifest transformations as ordered `Processor` steps so backup, migration, and interactive workflows use the same namespace and metadata rules. Pull removes server-managed fields. Push applies the destination namespace.

**Push is create-or-update, with the local file authoritative.** Skip resources managed by another tool unless the caller opts in with `--include-managed`. A folder must exist before resources that depend on it are pushed. Bound fan-out over user-sized inputs with `errgroup.SetLimit` and the shared default concurrency. [Folder dependencies](docs/architecture/resource-model.md#folder-dependencies) · [Concurrency limits](docs/architecture/resource-model.md#concurrency-limits)

## Datasource extensions and queries

A datasource kind supplies a query command and can supply additional commands through `DatasourceProvider`. The framework mounts them and supplies the config loader. When a signal entry point exposes the same query, both paths can use the same command factory. Managing a configured datasource **instance** through manifests is a separate contribution through the regular provider and adapter contract.

**Queries use datasource HTTP APIs directly.** Clients of Grafana's unified query API reuse `internal/query/grafanaquery` for transport and `internal/query/dataframe` for wire types. Build PromQL with `promql-builder` so label values are encoded safely. The [extension guide](docs/architecture/extensions.md) traces query execution; [DESIGN.md](DESIGN.md) owns output and Explore-link behavior.

## Configuration and execution context

```text
named context ──┬── stack         → Grafana connection, credentials, provider settings
                ├── cloud profile → Cloud API connection and credentials (optional)
                └── datasource defaults
```

**Keep configuration kubeconfig-shaped.** A command selects a named context. The loader resolves its references from the effective configuration into a runtime view. Credential-bearing stack and cloud entries merge atomically so a higher-priority file cannot replace a destination while inheriting its credential. Process-local overrides apply to the selected runtime view.

**Providers resolve configuration and credentials through `providers.ConfigLoader`.** Reading environment variables or a credential store inside a provider bypasses the context's destination binding. The [config guide](docs/architecture/config-system.md) traces files to a resolved context. The [configuration reference](docs/sources/configuration.md) owns fields and precedence.

## Transport and runtime boundaries

**Use the Kubernetes REST configuration chain or `httputils` for every HTTP client.** Use the selected Grafana REST configuration for ordinary authenticated Grafana API calls, including plugin and datasource proxy requests. Use `rest.HTTPClientFor` when the caller needs an HTTP client from that configuration. Discovery and direct health checks use purpose-built clients with probe-specific auth and TLS. For an external service, use `httputils.NewDefaultClient(ctx)` with that service’s auth or the trust-checked `CloudRESTConfig.HTTPClient`. Send credentials only to their intended destination. [Discovery probes](docs/architecture/client-api-layer.md#namespace-resolution-and-discovery) · [Direct Grafana checks](docs/architecture/client-api-layer.md#other-grafana-protocols)

**Change native and WebAssembly variants together.** The WebAssembly guest relies on the host for HTTP and runs without a terminal. Verify changes to this boundary with the sandbox build. [WebAssembly transport](docs/architecture/client-api-layer.md#webassembly-host-boundary) · [Sandbox build and runtime](experimental/sandbox/README.md)

## Rules

These rules apply to new work, including when an older implementation still needs migration. Track existing violations in the relevant allowlist or [architecture debt issue](https://github.com/grafana/gcx/issues/1694). A waiver requires maintainer approval in the PR.

| Reviewing a change to… | Read the rule where the choice is made |
| --- | --- |
| Package dependencies or provider registration | [Framework boundaries](#the-gcx-framework) · [Extension points](#commands-and-extension-points) |
| Types, identity, schema, or CRUD | [Resource contract](#the-resource-contract) · [Native binding and typed adapters](#how-a-resource-reaches-its-backend) |
| Transformations, push, pull, or concurrency | [Resource operations](#how-resource-operations-run) |
| Query construction or execution | [Datasource queries](#datasource-extensions-and-queries) |
| Context selection, clients, or builds | [Execution context](#configuration-and-execution-context) · [Transport and runtime](#transport-and-runtime-boundaries) |

[Deep dives](docs/architecture/README.md) explain the mechanics. [Design](DESIGN.md) owns the CLI and agent contract. [RFCs](docs/rfcs/README.md) record design history and proposal status.
