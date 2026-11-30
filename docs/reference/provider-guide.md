# Implement a provider capability

Follow the branch that matches the backend. This recipe uses a fictional `Widget` twice: one version is served natively by Grafana, and the other belongs to a product API. They are independent examples, not two registrations for one kind. The Go fragments show the framework calls; product HTTP methods and full command implementations are left to the provider.

The [extension guide](../architecture/extensions.md) explains the contracts; [ARCHITECTURE.md](../../ARCHITECTURE.md#rules) owns their rules. Start a contribution through [`contribute`](../../.agents/skills/contribute/SKILL.md) for placement, ownership, and review requirements.

## Choose the extension surface

1. Check whether existing generic resource commands already cover the operation. A discoverable Grafana kind needs no provider merely to expose CRUD.
2. For a product workflow, contribute commands through `providers.Provider`. Queries and operational views can return their own result types without registering a resource.
3. For dedicated commands over a discovered kind, follow [Bind a native resource](#bind-a-native-resource). For a product API resource that belongs in the generic pipeline, follow [Declare a provider-backed resource](#declare-a-provider-backed-resource).
4. For datasource query support, implement `DatasourceProvider` instead. Follow [datasource mounting](../architecture/extensions.md#datasource-kinds-and-query-command-mounting) and the [datasource implementation reference](../../.agents/skills/contribute/references/datasource-implementation.md).

## Contribute commands and configuration

Create the product package under `internal/providers/` and implement the [provider contract](../architecture/extensions.md#provider-commands-and-resource-registrations). Use a stable, unique lowercase name for its configuration key. For declarations with no custom config behavior, `adapter.NewProvider` implements the interface, as shown below.

Build a fresh command tree on every `Commands()` call. Instantiate the shared loader in that factory and bind its config flag once on the parent:

```go
func newWidgetCommands() []*cobra.Command {
    loader := &providers.ConfigLoader{}
    cmd := &cobra.Command{Use: "widgets", Short: "Manage widgets"}
    loader.BindFlags(cmd.PersistentFlags())
    cmd.AddCommand(newGetCommand(loader)) // Provider-owned command factory.
    return []*cobra.Command{cmd}
}
```

Use the [options pattern and command lifecycle](../../CONTRIBUTING.md#rules-and-code-conventions) for the leaf commands. Local validation and any destructive confirmation precede loading. Preserve root setup if introducing a parent pre-run hook. Pass `cmd.Context()` to the helpers below.

Choose the [loader method](../architecture/extensions.md#command-configuration) for the destination. A direct-auth endpoint uses `LoadDirectProviderSnapshot` with a policy naming its endpoint and credential variables. It must not assemble endpoint and credentials from independent loads. Build the HTTP client according to the [destination and credential rules](../architecture/client-api-layer.md#destination-and-credential-selection).

Declare every provider setting read by commands in `ConfigKeys()`. Mark tokens and passwords with `Secret: true`. Unknown keys are redacted by default; known non-secret keys remain visible. `Validate(map[string]string)` checks required settings without network access and returns an actionable error. A provider with these custom methods can wrap declarations in a hand-written implementation of the interface.

Follow the [config system](../architecture/config-system.md) for source precedence, environment overrides, and persistence.

## Bind a native resource

Assume Grafana discovers `Widget` at `widgets.example.grafana.app` and serves its plural `widgets`. Bind the group and plural once in the command factory; this does no I/O. Do not declare an adapter or schema for the discovered kind.

```go
// Imports used by this branch:
// "context"
// "github.com/grafana/gcx/internal/providers"
// "github.com/grafana/gcx/internal/providers/native"
// metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
// "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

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

An empty API version selects the server's preferred version. `Load` validates an explicit version, loads a fresh config snapshot, resolves the descriptor, and constructs client access. The returned `Access.Config` is the same snapshot for helper queries and links. Use `native.Fixed` or `native.Func` when testing commands without discovery or network access.

```text
dedicated get → binding.Load → discovered descriptor + dynamic client → Grafana
generic get  → discovery → resource router → dynamic client → Grafana
```

Both paths use the discovered kind. Use the shared native helpers when preparing a native manifest. Preserve live update metadata as described under [Push](../architecture/resource-model.md#push). For kinds with [server-derived names](../architecture/resource-model.md#server-derived-native-names), preserve the distinction between the API name and the logical identity. The provider for this branch returns no typed registration for `Widget`.

## Declare a provider-backed resource

In this independent example, a product API owns `Widget`. Give its typed model identity methods and declare it once:

```go
// Imports used by this branch:
// "context"
// "io"
// "github.com/grafana/gcx/internal/output"
// "github.com/grafana/gcx/internal/providers"
// "github.com/grafana/gcx/internal/resources/adapter"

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

`newWidgetClient` is the product client's constructor. Reuse `deps.HTTP` as-is; the dependency loader has already selected authentication, retries, logging, and timeouts. The example assumes a Grafana-hosted product API. A different destination needs a product-specific dependency loader and matching command binding, following the [client layer](../architecture/client-api-layer.md).

The getter below needs `adapter.Getter[Widget]`: implement `Get(context.Context, string) (*Widget, error)` on the returned client and assert that capability at compile time:

```go
var _ adapter.Getter[Widget] = (*widgetClient)(nil)
```

Implement other [capabilities](../architecture/extensions.md#provider-commands-and-resource-registrations) only when the API supports them. Map missing resources to `adapter.ErrNotFound` so generic push can distinguish creation from a failed lookup. Follow the [adapter operation policies](../architecture/resource-model.md#adapter-owned-operation-policies) for dry-run guarantees.

The declaration derives schema, descriptor, and example from the model. Set `Plural` for irregular names. Use `NaturalKey` only when the product's matching semantics justify cross-stack identity matching; choose its ambiguity policy. Use `StripFields` for keys to remove when converting the typed spec to a manifest. Use `PullStripFields` for keys to remove only when saving a pulled manifest. Implement both identity methods so the ID survives envelope conversion even when stripped from `spec`.

Bind that declaration for dedicated commands, rather than writing a second CRUD mapping:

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

Pass the command's output writer and configured output options to `getWidget`. Converting `item.Spec` through the same CRUD object's `ToUnstructured` applies `StripFields` and metadata rules before encoding, matching generic resource output. Encoding the typed object directly would retain `spec.id`.

```text
dedicated get → binding.Load → WidgetResource.TypedCRUD → typed client → product API
generic get  → resource router → registered adapter → same typed operations → product API
```

For a provider with heterogeneous resource types, pass all declarations to `NewProvider`; do not hand-build registrations or reimplement capability detection.

## Register and test

For the product API branch, construct the provider from the declaration and attach the fresh command factory:

```go
func NewWidgetProvider() *adapter.Provider {
    return adapter.NewProvider("widgets", "Manage widgets",
        providers.LoadGrafanaDeps, WidgetResource(),
    ).WithCommands(newWidgetCommands)
}

func init() { //nolint:gochecknoinits // Provider self-registration.
    providers.Register(NewWidgetProvider())
}
```

A command-only or native provider implements the interface with no typed registrations and self-registers through the same single `providers.Register` call. Do not call `adapter.Register` separately. Add the provider package's blank import to `cmd/gcx/root/command.go`; root mounting needs no extra `AddCommand` call.

1. Test HTTP request mapping and API errors with `httptest`. Verify the actual supported capabilities, including unsupported operations and dry-run.
2. For adapters, test model → envelope → model round trips, name restoration, schema and example generation, and output consistency across entry points. For native bindings, test preferred and explicit version selection and a server that does not serve the kind.
3. Construct two roots to catch reused Cobra commands or flag state. Check provider config validation and secret redaction when adding settings.
4. Build with `mise run build`. Inspect `bin/gcx help-tree`, `bin/gcx providers list`, and, for registered resources, `bin/gcx resources list-types` and `bin/gcx resources list-examples`.
5. Apply the [UX review rules](../../DESIGN.md#rules-for-review), [contributor checks](../../CONTRIBUTING.md#submitting-a-pull-request), and the selected contribution route's backend smoke verification.
