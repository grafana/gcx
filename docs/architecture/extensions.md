# Extension contracts and provider recipe

Use this guide to choose an extension point, implement a provider (native or adapter-backed), or wire a datasource query kind. [ARCHITECTURE.md](../../ARCHITECTURE.md#rules) owns the binding rules; [command naming](../design/command-naming.md) owns user-facing placement. Start a contribution through [`contribute`](../../.agents/skills/contribute/SKILL.md) for ownership and review gates.

## Choosing an extension contract

A command extension does not imply a resource registration, and a resource registration does not imply new commands. These contracts are compiled Go interfaces and `init()` registration hooks, not runtime-loaded plugins. Third-party executables plug in separately through `gcx ext`; see [third-party extensions](#third-party-extensions-gcx-ext).

| Caller needs to… | Contract | What the framework supplies |
| --- | --- | --- |
| Run a product workflow, query, or operational view | `providers.Provider` | Root command mounting and provider config metadata |
| Add dedicated commands over a server-discovered kind | Provider commands + `native.Bind` | Deferred discovery, version selection, and dynamic client access |
| Expose a product API object to `gcx resources` push/pull | Provider + `adapter.Resource[T]` | Static discovery metadata and routing to `TypedCRUD[T]` |
| Query or inspect a datasource kind | `datasources.DatasourceProvider` | Per-kind command parent and shared `providers.ConfigLoader` |

Existing `gcx resources` commands already cover ordinary CRUD on any server-discovered kind. Add dedicated commands only when the product needs another workflow. See [native bindings and typed adapters](resource-model.md#native-bindings-and-typed-adapters) for the routing boundary.

## Provider commands and resource registrations

[`providers.Provider`](../../internal/providers/provider.go) has six methods covering three independent contributions:

- `Name()`, `ShortDesc()`, `Commands()` — builds a **fresh** Cobra command tree mounted at root on every call (never reuse Cobra commands or flag state across invocations).
- `ConfigKeys()`, `Validate(map[string]string)` — declares provider settings and secrets (`Secret: true`; unknown keys are redacted by default) and validates required settings offline.
- `TypedRegistrations()` — declares kinds exposed to the generic resource pipeline (empty for command-only or native-only providers).

The provider package's `init()` calls `providers.Register()` once, installing the provider, its adapter registrations, and any deep-link patterns atomically. Add a blank import for the package in `cmd/gcx/root/command.go`; omitting it silently excludes a compiling provider from the binary.

```text
linked provider package
  → providers.Register(provider)
      ├─ provider registry → Commands() → root command
      └─ TypedRegistrations() → adapter registry → discovery and resource router
```

For resource declarations with no custom `ConfigKeys`/`Validate`, `adapter.NewProvider` implements `providers.Provider` and accepts heterogeneous `adapter.Resource[T]` declarations (`WithCommands` attaches a command factory; it does not auto-generate CRUD verbs). `adapter/capability.go` is the single audited seam that asserts `Lister[T]`, `Getter[T]`, `Creator[T]`, `Updater[T]`, `Deleter[T]`, and `Validator[T]` on `NewClient`'s return value; unsupported operations return `errors.ErrUnsupported`. Providers must not repeat those assertions or invent parallel support flags.

### Command configuration

Create one `providers.ConfigLoader` in the command-tree factory and bind it on the parent's persistent flags. Leaf commands load through it after local validation and any confirmation, always passing `cmd.Context()` (resource commands carry explicit config/context selection in context).

```go
func newWidgetCommands() []*cobra.Command {
    loader := &providers.ConfigLoader{}
    cmd := &cobra.Command{Use: "widgets", Short: "Manage widgets."}
    loader.BindFlags(cmd.PersistentFlags())
    cmd.AddCommand(newGetCommand(loader))
    return []*cobra.Command{cmd}
}
```

| Loader method | Use |
| --- | --- |
| `LoadGrafanaConfig` | Resolved Grafana REST config |
| `LoadCloudConfig` / `LoadCloudTokenConfig` | Cloud connection and credentials, with or without stack lookup |
| `LoadProviderConfig` | Provider settings and namespace |
| `LoadDirectProviderSnapshot` | Trust-checked snapshot for a direct-auth product endpoint and its credential |
| `LoadFullConfig` | Cross-cutting config lookups |

`providers.LoadGrafanaDeps` supplies resource factories with the configured HTTP client and destination; `BindGrafanaResource` gives commands the same construction plus the config snapshot. A product with its own destination supplies its own dependency loader following [config and clients](config-and-clients.md#destination-and-credential-selection).

## Bind a native resource

This recipe uses a fictional `Widget` served natively by Grafana at `widgets.example.grafana.app` (plural `widgets`). Bind the group and plural at command construction (no I/O) and load access at execution. Do not register an adapter or schema for a discovered kind.

```go
func bindWidget(loader *providers.ConfigLoader) native.Binding {
    return native.Bind(loader, native.Config{
        Group:    "widgets.example.grafana.app",
        Resource: "widgets",
    })
}

// Call after validating name and apiVersion in the command's options.
func getNativeWidget(ctx context.Context, binding native.Binding,
    name, apiVersion string,
) (*unstructured.Unstructured, error) {
    access, err := binding.Load(ctx, native.LoadOptions{APIVersion: apiVersion})
    if err != nil {
        return nil, err
    }
    return access.Client.Get(ctx, access.Descriptor, name, metav1.GetOptions{})
}
```

An empty `APIVersion` selects the server's preferred version. `Access.Config` holds the same resolved snapshot for helper queries and links. Use `native.Fixed` or `native.Func` in tests without discovery or network access. For kinds with [server-derived native names](resource-model.md#server-derived-native-names), preserve the distinction between the API name and logical identity.

## Declare a provider-backed resource

In this independent example, a product API owns `Widget`. Give the domain model both identity accessors (`ResourceIdentity`) so identity survives envelope conversion even when `id` is stripped from `spec`:

```go
type Widget struct {
    ID    string `json:"id,omitempty"`
    Title string `json:"title"`
}

func (w Widget) GetResourceName() string      { return w.ID }
func (w *Widget) SetResourceName(name string) { w.ID = name }

var _ adapter.ResourceIdentity = (*Widget)(nil)

func WidgetResource() adapter.Resource[Widget] {
    return adapter.Resource[Widget]{
        Group:       "widgets.example.grafana.app",
        Version:     "v1alpha1",
        Kind:        "Widget",
        StripFields: []string{"id"},
        Example:     &Widget{ID: "sample", Title: "Example widget"},
        NewClient: func(ctx context.Context, deps adapter.ClientDeps) (any, error) {
            return newWidgetClient(deps.HTTP, deps.BaseURL), nil
        },
    }
}
```

- Reuse `deps.HTTP` as-is (auth, retries, logging, and timeouts are already wired).
- Assert each supported capability at compile time (`var _ adapter.Getter[Widget] = (*widgetClient)(nil)`) and map missing objects to `adapter.ErrNotFound`.
- Set `Plural` for irregular names, `NaturalKey` only when cross-stack matching is justified, `StripFields` for keys removed from `spec` in manifests, and `PullStripFields` for keys removed only when saving pulled manifests.

Bind the declaration for dedicated commands so dedicated and generic operations share `TypedCRUD[T]` and serialize identically:

```go
func bindWidget(loader *providers.ConfigLoader) providers.BoundResource[Widget] {
    return providers.BindGrafanaResource(loader, WidgetResource())
}

func getWidget(ctx context.Context, binding providers.BoundResource[Widget],
    name string, out io.Writer, format *output.Options,
) error {
    crud, _, err := binding.Load(ctx)
    if err != nil {
        return err
    }
    item, err := crud.Get(ctx, name)
    if err != nil {
        return err
    }
    obj, err := crud.ToUnstructured(item.Spec)
    if err != nil {
        return err
    }
    return format.Encode(out, &obj)
}
```

Register the provider once and add its blank import to `cmd/gcx/root/command.go`:

```go
func NewWidgetProvider() *adapter.Provider {
    return adapter.NewProvider("widgets", "Manage widgets.",
        providers.LoadGrafanaDeps, WidgetResource(),
    ).WithCommands(newWidgetCommands)
}

func init() { //nolint:gochecknoinits // Provider self-registration.
    providers.Register(NewWidgetProvider())
}
```

### Verify a new provider

1. Test HTTP mapping, errors, unsupported capabilities, and dry-run with `httptest`.
2. For adapters, test model ↔ envelope round trips, name restoration, schema/example generation, and dedicated-vs-generic output parity. For native bindings, test preferred/explicit version selection and missing-kind errors.
3. Construct two roots in a test to catch reused Cobra commands or flag state.
4. Build and inspect the real tree: `mise run build && bin/gcx help-tree && bin/gcx providers list` (plus `bin/gcx resources list-types` and `bin/gcx resources list-examples` for registered resources).
5. Check [DESIGN.md § Rules for review](../../DESIGN.md#rules-for-review) and [CONTRIBUTING.md § Submitting a pull request](../../CONTRIBUTING.md#submitting-a-pull-request).

## Datasource kinds and query command mounting

[`DatasourceProvider`](../../internal/datasources/provider.go) identifies a `Kind`, supplies `ShortDesc` and `QueryCmd`, and optionally returns `ExtraCommands`. Register it via `datasources.RegisterProvider` (duplicate kinds fail) in a package linked into root. The framework mounts a parent per kind and passes a flag-bound `providers.ConfigLoader` into `QueryCmd` and `ExtraCommands`; factories must not bind a second loader.

Managing configured datasource **instances** is a separate ordinary provider/adapter; adding a query kind does not register a managed-resource kind. For detailed implementation steps and Explore-link wiring, see [datasource-implementation.md](../../.agents/skills/contribute/references/datasource-implementation.md).

## Sharing query operations across entry points

When a signal command exposes the same query as a datasource command, both entry points call the same command factory (`signals.Command` + `signals.DatasourceProvider`) with their own loader, keeping request construction, validation, codecs, and execution single-sourced.

The auto-detecting `datasources query` command uses a separate route table in [`query_routes.go`](../../cmd/gcx/datasources/query_routes.go). Registering a `DatasourceProvider` does not populate it automatically: add a `dispatch` entry if `<uid> <expr>` fits, or a `redirects` entry naming the typed command if it needs richer inputs.

## Query execution and result handling

```text
validate input → ConfigLoader → resolve datasource UID & kind
  → build request → HTTP client → decode typed result → output codec
```

- **Datasource resolution:** explicit UID → context default → unambiguous discovery (or stack's canonical datasource, persisted best-effort). Ambiguity is an error. Generic `datasources query` requires an explicit UID.
- **Transport:** use `internal/query/grafanaquery` and `internal/query/dataframe` for Grafana's unified query API (handles `/api/ds/query` fallback, response bounds, and typed HTTP errors). Other APIs use the datasource proxy or product client per [config and clients](config-and-clients.md).
- **Generated PromQL:** build with `promql-builder` and pass label values through its matcher methods.
- **Aggregation & rendering:** keep status/timeline joins in the owning domain, preserve query errors and missing-data semantics, and pass the assembled result to the renderer per [Preserve the result across renderings](../design/output.md#preserve-the-result-across-renderings).

## Third-party extensions (`gcx ext`)

`gcx ext NAME` starts an installed executable as a [go-plugin](https://github.com/hashicorp/go-plugin) gRPC plugin (`internal/extensions`). `Host.Execute` runs each gcx command the extension asks for in a new gcx process with the invoking context, config file and agent mode, so the protocol never passes credentials to the extension. The extension still runs as the user and can read anything they can. `Host.Output` carries the extension's own stdout and stderr. `Host.HTTP` sends one request to the same stack from the gcx process itself, with the same client `gcx api` uses, so the extension still never receives credentials.

`Host.HTTP` is a tradeoff: it makes gcx interactions faster, because it doesn't start a new gcx process for each request, but the extension loses the gcx command set and works with the raw Grafana HTTP API instead. `Host.Execute` stays the default; use `Host.HTTP` only where speed matters, such as an interactive extension that makes many calls.

The Go SDK, `extsdk`, is a separate module that gcx never imports. Both sides generate from `extsdk/proto/extension.proto`; regenerate them together with `mise run generate:extsdk`. The [RFC](../rfcs/2026-12-10-third-party-extensions.md) records why, and the [extensions guide](../sources/guides/extensions.md) covers installing and publishing.
