# gcx architecture

## The gcx framework

gcx assembles one CLI from core commands and provider extensions. The framework supplies context resolution, authenticated transport, resource operations, and output conventions. A provider supplies the operations and types its domain understands.

```text
core command factories      ──┐
                              ├──► gcx CLI
provider command factories  ──┘
```

Command ownership and backend choice are independent. A provider can use a Grafana-native API, contribute a resource backed by a product API, or expose an operation with no manifest at all. Use `gcx help-tree` for the command surface of the installed build.

The executable in `cmd/gcx/` assembles the root command and binds its global flags. Provider and datasource packages under `internal/` own the command factories, flags, and rendering for the operations they contribute. The main module's Go implementation is internal; the separately versioned [sandbox](experimental/sandbox/README.md) owns the embedding API.

- **Keep domain logic independent of `cmd/`.** Internal packages never import `cmd/`; importing the executable couples reusable logic to CLI wiring and prevents embedding.
- **Keep providers independent of each other.** Providers depend on core packages and never import another provider; move shared behavior into a core package so providers can evolve without coupling.

## Commands and extension points

Choose the contract by what a caller needs to do:

| Caller needs to… | Contribution |
| --- | --- |
| Perform a domain operation | Contribute a command through a provider. For a provider-only resource, use its product client directly. An adapter implies a contract with generic resource operations. |
| Manage an object as a manifest | Use native discovery if Grafana serves the kind. Otherwise declare a provider-backed resource if its identity and operations can support that workflow. |
| Query a datasource kind | Contribute query commands through the datasource extension point. The query result is data, independent of the manifest used to configure the datasource. |

A provider describes its name and configuration, supplies commands via `Commands()`, and supplies any resource declarations via `TypedRegistrations()`. Either contribution can be empty.

- **Register each provider atomically through `providers.Register()`.** One call installs the provider, its adapter registrations, and its deep-link patterns. Only that front door calls `adapter.Register()`; calling it directly splits registration state and can leave discovery or deep links out of sync.

See the [extension contracts](docs/architecture/extensions.md) for registration, capability selection, and command mounting.

## The resource contract

A manifest identifies its type with `apiVersion` and `kind`, carries object identity in `metadata`, and holds backend-specific data in its body. The pipeline carries an unstructured Kubernetes object and source information. A descriptor gives the pipeline the API group and version, kind, and singular and plural resource names. Grafana discovery supplies native descriptors at runtime; provider registrations supply descriptors for additional kinds.

- **Keep the resource pipeline unstructured.** Compiling Go types into the pipeline would block gcx from handling newly server-discovered kinds without a binary release. At the typed boundary, `TypedObject[T]` connects the common envelope to a provider-owned domain type.

gcx can carry that manifest between stacks; references inside the payload still need to make sense at the destination. [Resource model](docs/architecture/resource-model.md) · [Managing portable resources](docs/sources/resources/manage-resources.md)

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

- **Use `native.Bind` for server-discovered kinds.** Bind at command construction and load access at execution. Never register an adapter for a discovered group, version, and kind; doing so gives one kind two competing owners.
- **Declare new adapter-backed kinds with `adapter.Resource[T]`.** Implement `ResourceIdentity` with both name accessors so identity survives conversion in both directions. Supply a schema for every registration, an example for every writable registration, and a natural key only when the backend supports cross-stack matching.
- **Route dedicated provider CRUD through the adapter's `TypedCRUD[T]`.** Bypassing `TypedCRUD[T]` lets product commands and generic manifest operations drift on identity and serialized fields.

The [provider recipe](docs/architecture/extensions.md#bind-a-native-resource) shows both Widget paths in Go.

## How resource operations run

A selector identifies candidate resources. Discovery resolves it into concrete descriptors and filters. Generic operations dispatch by group, version, and kind. The router selects a registered adapter when one exists and otherwise uses the dynamic client.

- **Use the shared pusher, puller, and `Processor` pipeline for all manifest workflows.** Bypassing them breaks consistent namespace overrides, server-field stripping, and manager metadata across backup, migration, and interactive flows.
- **Keep push create-or-update with the local file authoritative.** Skip resources managed by another tool unless the caller passes `--include-managed`; overwriting external managers without opt-in corrupts Terraform or GitSync state.
- **Push folders before resources that depend on them.** An unordered batch races child folders and dashboards against missing parents.
- **Bound fan-out over user-sized inputs with `errgroup.SetLimit` and the shared default concurrency.** Unbounded concurrency exhausts file descriptors and triggers backend rate limits.

[Folder dependencies](docs/architecture/resource-model.md#folder-dependencies) · [Concurrency limits](docs/architecture/resource-model.md#concurrency-limits)

## Datasource extensions and queries

A datasource kind supplies a query command and can supply additional commands through `DatasourceProvider`. The framework mounts them and supplies the config loader. When a signal entry point exposes the same query, both paths use the same command factory. Managing a configured datasource **instance** through manifests is a separate contribution through the regular provider and adapter contract.

- **Use datasource HTTP APIs directly for queries.** Do not route queries through the Kubernetes resource dynamic client.
- **Reuse `internal/query/grafanaquery` and `internal/query/dataframe` for Grafana's unified query API.** Duplicating transport or frame types splits `/api/ds/query` fallback, response-size limits, and wire decoding across providers.
- **Build generated PromQL with `promql-builder`.** String formatting fails to escape label values safely and breaks on special characters.

The [extension guide](docs/architecture/extensions.md) traces query execution; [DESIGN.md](DESIGN.md) owns output and Explore-link behavior.

## Third-party extensions (`gcx ext`)

`gcx ext` runs third-party executables as go-plugin gRPC plugins, installed by `internal/extensions` from git release tags or local directories. gcx serves `Host.Execute`, which runs a gcx command in a new gcx process with the invoking context and configuration file, so extensions don't handle credentials; `Host.Output` carries the extension's stdout and stderr. Extensions are not sandboxed: they run with the user's permissions. The protocol lives in [`extsdk/proto`](extsdk/proto/extension.proto); the Go SDK in `extsdk/` is a separate module that gcx does not import. See the [extensions guide](docs/sources/guides/extensions.md).

## Configuration and execution context

```text
named context ──┬── stack         → Grafana connection, credentials, provider settings
                ├── cloud profile → Cloud API connection and credentials (optional)
                └── datasource defaults
```

- **Keep configuration kubeconfig-shaped with atomic credential-bearing entries.** A command selects a named context, and process-local overrides apply only to that runtime view. Merging stack or cloud entries at field level would let a higher-priority file swap a destination URL while inheriting another source's credential.
- **Resolve configuration and credentials through `providers.ConfigLoader`.** Reading environment variables or a credential store directly inside a provider bypasses context selection and destination trust checks.

The [config and clients guide](docs/architecture/config-and-clients.md) traces files to a resolved context. The [configuration reference](docs/sources/configuration.md) owns fields and precedence.

## Transport and runtime boundaries

- **Use the Kubernetes REST configuration chain or `httputils` for every HTTP client.** A bare `http.Client` bypasses retries, logging, caller metadata, and the WebAssembly host transport. Use the selected Grafana REST config (`rest.HTTPClientFor` when a plain HTTP client is needed) for Grafana APIs, purpose-built probe clients for discovery and health checks, and `httputils.NewDefaultClient(ctx)` or `CloudRESTConfig.HTTPClient` for external services. Send credentials only to their intended destination.
- **Change native and WebAssembly variants together.** The WebAssembly guest has no outbound sockets or terminal and relies on host imports; drifting native and `wasip1` files breaks the embedded sandbox build. Verify boundary changes with the sandbox build.

[Discovery probes](docs/architecture/config-and-clients.md#namespace-resolution-and-discovery) · [Direct Grafana checks](docs/architecture/config-and-clients.md#other-grafana-protocols) · [WebAssembly transport](docs/architecture/config-and-clients.md#webassembly-host-boundary) · [Sandbox build and runtime](experimental/sandbox/README.md)

## Rules

Every bulleted rule above applies to new work, including when an older implementation still needs migration. Track existing violations in the relevant allowlist or [architecture debt issue](https://github.com/grafana/gcx/issues/1694). A waiver requires maintainer approval in the PR.

| Reviewing a change to… | Binding rules to check |
| --- | --- |
| Package dependencies or provider registration | No `internal/` → `cmd/` or cross-provider imports; atomic `providers.Register()` only ([Framework](#the-gcx-framework) · [Extensions](#commands-and-extension-points)) |
| Resource types, identity, schema, or CRUD | Unstructured pipeline; `native.Bind` for discovered kinds; `adapter.Resource[T]` + `ResourceIdentity` + schema/example; CRUD via `TypedCRUD[T]` ([Contract](#the-resource-contract) · [Backend paths](#how-a-resource-reaches-its-backend)) |
| Transformations, push, pull, or concurrency | Shared pusher/puller/`Processor`; create-or-update respecting external managers; folders before children; bounded `errgroup` concurrency ([Operations](#how-resource-operations-run)) |
| Query construction or execution | Direct datasource HTTP APIs; shared `grafanaquery`/`dataframe`; `promql-builder` for generated PromQL ([Queries](#datasource-extensions-and-queries)) |
| Context selection, clients, or builds | Atomic credential-bearing config entries; `providers.ConfigLoader` only; REST config or `httputils` clients only; native + `wasip1` updated together ([Context](#configuration-and-execution-context) · [Transport](#transport-and-runtime-boundaries)) |

Deep dives: [extensions](docs/architecture/extensions.md) · [resource model](docs/architecture/resource-model.md) · [config and clients](docs/architecture/config-and-clients.md). [Design](DESIGN.md) owns the CLI and agent contract. [RFCs](docs/rfcs/README.md) record design history and proposal status.
