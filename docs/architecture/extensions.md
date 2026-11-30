# Extension contracts and queries

Use this guide to place a capability, connect its command factories, and trace a query. The [provider recipe](../reference/provider-guide.md) shows implementation steps. [ARCHITECTURE.md](../../ARCHITECTURE.md#rules) owns the binding rules; [command naming](../design/command-naming.md) owns the user-facing placement.

## Choosing an extension contract

Start with the operation the user needs. A command extension does not imply a resource registration, and a resource registration does not imply new commands.

| Capability | Contract | What the framework supplies |
| --- | --- | --- |
| Product operations, queries, or operational views | `providers.Provider` | Root command mounting and provider configuration metadata |
| Dedicated operations on a server-discovered kind | Provider commands using `native.Bind` | Deferred discovery, version selection, and dynamic client access |
| A product API resource participating in generic resource operations | Provider with typed registrations | Static discovery metadata and routing to its typed adapter |
| Queries and metadata operations for a datasource kind | `datasources.DatasourceProvider` | A per-kind command parent and shared config loader |

Existing generic resource operations already cover ordinary CRUD on a discovered kind. Add dedicated commands when the product needs another workflow. A command can use a product client directly when its objects do not belong in the resource pipeline. The [resource model](resource-model.md#native-bindings-and-typed-adapters) explains that boundary and its two execution paths.

These contracts are compiled into the binary. They are Go interfaces and package registration hooks, rather than runtime-loaded plugins.

## Provider commands and resource registrations

[`providers.Provider`](../../internal/providers/provider.go) has six methods: `Name`, `ShortDesc`, `Commands`, `Validate`, `ConfigKeys`, and `TypedRegistrations`. They cover three independent contributions:

- `Commands()` builds the Cobra commands mounted at the root.
- `ConfigKeys()` describes provider settings and secrets; `Validate()` checks provider configuration when its callers need it.
- `TypedRegistrations()` describes kinds available to the generic resource pipeline. A command-only provider returns no registrations. A resource-only provider can return no commands.

The provider package's `init()` calls `providers.Register()` once. Registration adds the provider and each typed registration to their registries, including declared deep-link patterns. Root wiring blank-imports the package so `init()` runs, then mounts the commands returned by the provider registry. Omitting the import silently leaves a compiling provider out of the executable.

```text
linked provider package
  → providers.Register(provider)
      ├─ provider registry → Commands() → root command
      └─ TypedRegistrations() → adapter registry → discovery and resource router
```

For resource declarations, `adapter.NewProvider` implements the provider interface and accepts heterogeneous `adapter.Resource[T]` declarations. `WithCommands` attaches a factory; it does not generate CRUD commands. The factory creates fresh commands and flag state each time, because Cobra retains parent pointers and parsed values. A hand-written provider remains useful when `ConfigKeys` and `Validate` need domain behavior.

`Resource[T]` derives the registration's descriptor, schema and example, and retains a lazy client constructor. `NewClient` returns the typed product client; `adapter/capability.go` is the single dispatch seam that checks `Lister[T]`, `Getter[T]`, `Creator[T]`, `Updater[T]`, `Deleter[T]`, and `Validator[T]`. Unsupported CRUD capabilities return `errors.ErrUnsupported`. The [resource operation policies](resource-model.md#adapter-owned-operation-policies) define dry-run behavior for each operation. Providers do not repeat these assertions or invent parallel support flags. The lower-level `BuildRegistration[T, C]` builder retains concrete type parameters and explicit operation functions; it is distinct from this sanctioned capability assertion seam.

At execution time, native bindings resolve a fresh descriptor and client from discovery. Provider-backed command bindings resolve dependencies and call the declaration's `TypedCRUD`. A resource router initializes its registered adapter on first use and retains it for that router. See [routing and conversion](resource-model.md#routing-and-representation-conversion) for envelope handling, identity, and adapter-owned hooks.

### Command configuration

Create a `providers.ConfigLoader` in the command-tree factory and bind it on the parent's persistent flags. Root wiring owns context selection. Leaf commands load through that loader after local validation and any required confirmation. Pass the operation's `context.Context` through every load: resource commands carry their config-file and context selections there, including into lazy adapter factories.

| Loader method | Use |
| --- | --- |
| `LoadGrafanaConfig` | Resolved Grafana REST config |
| `LoadCloudConfig` / `LoadCloudTokenConfig` | Cloud connection and credentials, with or without stack lookup |
| `LoadProviderConfig` | Provider settings and namespace |
| `LoadDirectProviderSnapshot` | One trust-checked snapshot for a direct-auth product endpoint and its credentials |
| `LoadFullConfig` | Cross-cutting config lookups |

`providers.LoadGrafanaDeps` supplies resource factories with the configured HTTP client and destination. `BindGrafanaResource` provides the same construction to commands and returns the config snapshot used for auxiliary queries. A product with its own destination supplies its own dependency loader. Credential selection and transport construction belong to the [client layer](client-api-layer.md); source merging and write-back belong to the [config system](config-system.md).

## Datasource kinds and query command mounting

[`DatasourceProvider`](../../internal/datasources/provider.go) identifies a datasource `Kind`, supplies `ShortDesc` and `QueryCmd`, and optionally returns `ExtraCommands`. Register it through `datasources.RegisterProvider`; duplicate kinds are rejected. The registration package must be linked into the root.

The datasource mounting code creates a parent for each registered kind, creates and flag-binds a `providers.ConfigLoader`, and passes it to the query and extra command factories. Those factories own their operation flags and execution; they do not bind another config loader.

```text
DatasourceProvider → datasource registry → kind parent
                                           ├─ QueryCmd(loader)
                                           └─ ExtraCommands(loader)
```

Managing a configured datasource instance is a different extension job. Its ordinary provider contributes the resource adapter and no commands of its own; the human-facing datasource management tree is mounted separately. Adding a query kind does not register another managed-resource kind.

## Sharing query operations across entry points

When a signal command exposes the same operation as a datasource command, both entry points use the same command factory. Each mounting calls the factory with its own loader and receives a fresh command. `signals.Command` composes signal groups and applies their command metadata; `signals.DatasourceProvider` adapts the same builders to the datasource interface. Request construction, validation, codecs, and execution therefore have one implementation.

The auto-detecting datasource query command has a separate route table. It requires a datasource UID, looks up and normalizes its plugin kind, then either dispatches an expression query or redirects to a typed command with the richer input it needs. The dispatch and redirect sets are disjoint. Registering a `DatasourceProvider` does not populate this table automatically; inspect [`query_routes.go`](../../cmd/gcx/datasources/query_routes.go) when adding a kind. Redirects run before expression resolution so a typed-only kind can explain its entry point even when no expression was supplied.

## Query execution and result handling

A typical typed query follows this path:

```text
validate operation input
  → ConfigLoader → selected context and Grafana REST config
  → resolve datasource UID and verify its kind
  → build typed request → datasource HTTP client → backend
  → decode typed result → selected output codec
```

Shared query options handle expression selection, time parsing, and output setup. Datasource resolution prefers an explicit UID, then the context's default, then discovery. Discovery selects an unambiguous match or the configured stack's canonical datasource; ambiguity is an error. Inferred canonical defaults can be persisted on a best-effort basis through the loader. The generic query route does not use this default resolution because its UID is required.

Query clients use HTTP APIs rather than the resource dynamic client. Clients using Grafana's unified query API share `internal/query/grafanaquery` and `internal/query/dataframe`. The shared client posts to the namespaced query API, falls back to `/api/ds/query` after a non-200 response, bounds response bodies, and converts final HTTP errors to typed query errors. Datasource clients still own request models, successful-response decoding, and errors inside query results. Other operations may use a datasource proxy or another product API; the [client layer](client-api-layer.md) selects their transport.

Optional empty-result assertions run only for response types with defined emptiness semantics. Shared result helpers keep those assertions consistent across signal and datasource mounts.

Provider status and timeline operations often fetch domain objects, execute aggregate queries grouped by a stable identity, and join the results before rendering. Keep this orchestration in the owning domain and share its query client. Construct generated PromQL with `promql-builder` and pass label values through its matcher methods. Batch related objects where the backend supports it. Preserve query errors and missing-data semantics when joining results. Pass the assembled result to the renderer as described in [Preserve the result across renderings](../design/output.md#preserve-the-result-across-renderings).
