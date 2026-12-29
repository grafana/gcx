# Resource model and operations

Use this guide after choosing a resource extension contract. It owns discovery, selection, routing, and operation flow. See [extensions](extensions.md) for contracts and the provider recipe.

## Manifest identity and descriptors

A manifest uses a Kubernetes-style envelope. gcx owns the common identity and routing fields; the backend defines the spec and mutation semantics.

```yaml
apiVersion: widgets.example.grafana.app/v1alpha1
kind: Widget
metadata:
  name: example
  namespace: stack-namespace
spec:
  title: Example widget
```

[`Resource`](../../internal/resources/resources.go) contains an `unstructured.Unstructured`, a `grafanameta.Accessor` over it, and `SourceInfo{Path, Format}`. The accessor handles Grafana annotations. This envelope does not imply that Grafana serves the kind at `/apis`: an adapter can translate it to a product API.

[`Descriptor`](../../internal/resources/descriptor.go) describes a type with `GroupVersion`, `Kind`, `Singular`, and `Plural`. `GroupVersionKind()` identifies it for adapter lookup; `GroupVersionResource()` supplies the plural API address for the dynamic client. Name and namespace identify an instance within that type.

### Collection identity

`Resources` deduplicates by `Resource.Ref()`: GVK, namespace, and name for named objects. Unnamed native objects with server-derived names use a tagged logical identity. Malformed unnamed inputs retain separate failures by source path, or by in-memory instance when no source exists.

`Resources.Add` replaces an existing key. The local reader instead keeps the first received duplicate and reports it. Concurrent reads make duplicates an unreliable ordering mechanism. Kinds opting into batch push preflight retain duplicates until their adapter checks the complete batch. Collection identity does not replace backend collision rules.

### Manager metadata

Push sets `grafana.app/managedBy: kubectl`, stable `grafana.app/managerId: gcx`, `grafana.app/managerAllowsEdits: true`, and the source path. Version is not part of manager identity. Source checksum/timestamp stay empty: push runs once rather than continuously reconciling a source.

`IsManaged()` accepts unset or `kubectl` manager kinds. Push skips other managers unless inclusion is requested; Grafana still enforces ownership. Updates preserve the live manager identity when both objects use `kubectl`, including identities from older clients. This applies to direct lookups and natural-key matches: changing that identity can make Grafana reject an update.

## Discovery and selection

```text
Selector (partial type, names) -> registry.MakeFilters -> Filter (Descriptor, names)
                                       ^                           |
                     native discovery + static adapters     local match / fetch
```

[`ParseSelectors`](../../internal/resources/selector.go) parses without I/O. Selectors request all instances (`widgets`), one (`widgets/example`), or several (`widgets/first,second`). Kind, singular, plural, and aliases resolve through discovery indexes; short groups use the first DNS label.

Dot-qualified input first tries `resource.version.group`. If that is not served, discovery tries the retained group-only candidate. Structured selectors with an explicit group/version do not get this fallback. Errors describe both failed candidates. A [`Filter`](../../internal/resources/filter.go) combines a resolved descriptor, selection type, and names. Empty filters match all local resources; multiple filters match if any one matches.

`MakeFiltersOptions.PreferredVersionOnly` selects preferred versions per group or all served versions. Supported explicit versions stay exact. A native kind at the server-preferred version takes precedence in preferred lookup. If that version lacks the kind, the index can use the first registered static descriptor for its group/kind. Explicit versions never use this fallback.

### Registry construction

[`NewDefaultRegistry`](../../internal/resources/discovery/registry.go) discovers server types and adds adapters through `adapter.RegisterAll`. Its per-server HTTP discovery cache has a ten-minute default TTL. `NewStaticRegistry` supports adapter-only use without discovery. Static descriptors and aliases enter the same indexes without constructing clients.

Discovery excludes ignored groups and subresources. It keeps cluster-scoped kinds (see [Cluster-scoped kinds](#cluster-scoped-kinds)). Partially exposed groups retain their group/preferred version but expose only allowlisted names. Preserve these filters so new server kinds cannot bypass an explicit exposure policy.

Discovery exposes `configs` in both the alerting notifications and rules groups. An unqualified selector such as `configs/default` can select both Config objects. To select only one, use `configs.notifications.alerting.grafana.app/default` or `configs.rules.alerting.grafana.app/default`.

`Registration.GroupAliases` accepts historical groups for an exact kind/version. GVK normalization is shared by matching and routing. Resource name aliases are separate. Old group inputs can warn on stderr; canonical descriptors govern output.

### Cluster-scoped kinds

Discovery keeps kinds that the server reports as cluster-scoped (`Namespaced: false`). `RegistryIndex` sets `Descriptor.ClusterScoped` for them. The zero value means namespaced, so descriptors that providers register statically stay namespaced. `Descriptor.Scope()` returns `Namespaced` or `Cluster`. `list-types` shows it in wide, JSON and YAML output, and JSON and YAML keep every cluster-scoped kind, also when no OpenAPI schema resolves for it. gcx has no allowlist for these kinds: the app manifest of each app controls which kinds the server exposes.

gcx supports only `get` on cluster-scoped kinds:

- `NamespacedClient` sends their requests without a namespace. It does not refuse writes: `adapter.CheckMutation()` refuses `push`, `edit` and `delete` with `resources.ClusterScopedOperationError` before any request.
- They are not part of a stack backup. Without a selector, `pull` and `dev import` set `PullRequest.ExcludeClusterScoped`, so the puller skips them. `pull` refuses a selector that names one before any read.
- A refusal for a selector (`pull`, `edit`, `delete`) is a `UsageError` (exit 2). A cluster-scoped manifest in a `push` or `delete --path` batch is a resource failure (exit 4).

The namespace of the current context does not apply to cluster-scoped kinds.

## Native bindings and typed adapters

Native bindings provide dedicated commands with a discovered descriptor and dynamic client. They do not register an adapter or change generic routing. Provider-backed kinds contribute static descriptors and lazy factories, connecting their typed model to operations through `TypedCRUD[T]`. Binding construction, declarations, and capability detection belong to [extensions](extensions.md).

### Typed conversion and identity

[`TypedCRUD[T]`](../../internal/resources/adapter/typed.go) wraps domain objects in `TypedObject[T]` (`TypeMeta`, `ObjectMeta`, `Spec T`), exposing an unstructured `ResourceAdapter` through `AsAdapter()`. Dedicated CRUD commands and generic operations must share conversion and data access. Structured output uses envelopes; table codecs can read typed fields. Queries and operational views follow their own output contracts.

`ResourceNamer` requires `GetResourceName() string`. Pointer-side `SetResourceName(string)` restores identity after decoding, including API IDs encoded in names. Setting only a display name is insufficient for round-trip writes. Shared [slug helpers](../../internal/resources/adapter/slug.go) support this without moving product identity into the pipeline.

Hand-built `TypedCRUD` can emulate get-by-name with a full list when `GetFn` is nil. Any list error prevents fallback, even if partial items include the name. Declarative binding makes Get unsupported without `Getter[T]`; it does not enable this fallback. Handle partial-list errors before claiming complete coverage.

Singletons can use a fixed `metadata.name` such as `default`, implementing Get and Update while leaving List/Create/Delete unsupported. They remain available through named selection; bulk pull skips an unsupported List. Where a backend uses ETags, an envelope annotation can carry the value through get/edit/push. An unexported domain field would be lost during serialization; the owning adapter must preserve and apply the annotation.

## Routing and representation conversion

```text
resolved Descriptor + manifest
              |
       ResourceClientRouter
              |
     registered GVK factory?
         /             \
       yes              no
        |                |
 lazy ResourceAdapter    dynamic client -> Grafana /apis
        |
 TypedCRUD conversion -> typed backend client
```

[`ResourceClientRouter`](../../internal/resources/adapter/router.go) receives factories and a dynamic fallback. Adapters initialize once per GVK for that router's lifetime, on first use; instance and initialization error are cached. Unrelated GVKs initialize concurrently. Unregistered GVKs use the dynamic client. The router does not branch on product names.

`TypedCRUD.ToUnstructured` / `FromUnstructured` bridge typed specs and manifests. `StripFields` describes spec fields removed by adapter conversion; `PullStripFields` separately removes fields that cannot be restored from saved manifests. Get/list keep pull-only fields. Nil-client bindings allow offline conversion without credentials.

### Adapter-owned operation policies

Configuration-free mutation guards reject read-only kinds before reads, including empty or unexportable collections. Optional contracts preserve completeness:

- Pull preflight checks identities before name-keyed insertion. Partial reads retain successes with an explicit failure/skip report.
- Push preflight sees the full batch before probes or writes. Envelope push handles complete manifests before generic upsert.
- Delete selection returns minimal identity envelopes before configuration export or deduplication, including annotated identities.

These are the sanctioned seams in [Provider-owned resource hooks](../rfcs/2026-10-15-provider-owned-resource-hooks.md), not permission for new serialization bridges or a general reconciliation framework. Product identity, collisions, and diagnostics stay in adapters; generic code dispatches shared contracts without importing providers. Kinds without hooks retain the ordinary pipeline.

Dry-run guarantees depend on the execution path and operation:

- Typed adapter Create/Update first require support for that operation and decode the manifest. With `ValidateFn`, they call validation instead of the mutation and return the converted result on success. Without it, they make no backend call and return `ErrDryRunUnverified`, which the pipeline reports as skipped/unverified.
- Typed adapter Delete first requires `DeleteFn`, then returns success on dry-run without calling it or a validator. This confirms no deletion was sent; it does not verify that the backend would accept the delete.
- The dynamic fallback sends dry-run mutations only for group/resources in its [built-in or user-asserted allowlist](../../internal/resources/remote/dryrun_allowlist.go). Otherwise the [guard](../../internal/resources/remote/dryrun_guard.go) sends no mutation and reports skipped/unverified; blocked deletes perform a best-effort existence check. Accepting Kubernetes `DryRun` options alone does not prove an API honors them.

The [adapter tests](../../internal/resources/adapter/typed_test.go) cover these operation-specific guarantees. The dynamic fallback keeps [bounded conflict retries](../../internal/resources/remote/conflict_retry.go) inside the dry-run guard, so blocked requests never reach retries or the API. Retries replay the request without refreshing a stale resource version. See [safety](../design/safety.md) for the user-facing guarantees.

## Push, pull, and delete

[Resource commands](../../cmd/gcx/resources/) compose selection, local I/O, processors, routing, and summaries; [`remote`](../../internal/resources/remote/) owns execution. Processors implement `Process(*resources.Resource) error`, run in slice order per resource, and keep transformations separate from file/HTTP I/O.

### Push

```text
selectors -> filters -> FSReader -> full-batch preflight -> ordered batches

per item: descriptor -> processors -> guards -> envelope push / upsert -> summary
```

Push schedules the batch according to its [folder dependencies](#folder-dependencies), wiring `NamespaceOverrider` first and `ManagerFieldsAppender` unless omitted. The target namespace is authoritative for cross-stack pushes. Push resolves descriptors, runs processors, skips read-only natives and excluded managers, and checks mutation and preflight policies.

Upsert resolution order:

1. Probe an explicit `metadata.name` when supplied. Stop on any lookup error other than not-found.
2. When no name is supplied or the probe returns not-found, the [natural-key matcher](../../internal/resources/remote/natural_key_match.go) searches a cached destination list (skipped for adapters without a natural key).
3. Adapters with a natural key match the first hit by default; set `NaturalKeyPolicy.RequireUnique` to reject multiple matches. Native server-derived kinds always reject multiple matches and also fall back to matching when a supplied name points to a different logical object.
4. Updates use the destination name and resource version and preserve live `kubectl` manager identity.

### Pull

```text
selectors -> filters (or all preferred descriptors) -> bounded List/GetMultiple/Get
     -> preflight before identity insertion -> read-only/manager filtering
     -> processors -> Resources -> FSWriter
```

The native fallback is `VersionedClient`, which can refetch stored versions when native conversion fails. Pull applies `ServerFieldsStripper`, then adapter `PullFieldsStripper`. The server stripper rebuilds an envelope with only `apiVersion`, `kind`, selected metadata, and `spec`, removing server annotations, deprecated internal IDs, and source/manager annotations for gcx-managed objects. Fields outside that structure are deliberately lost.

Unsupported collection operations, 404, and 405 count as not listable. `adapter.ErrUnavailable` is skipped only for selector-free collection reads; explicit selections retain their errors. Per-item failures and partial reports remain actionable under the error policy. Incomplete collections cannot prove an object absent.

Pull includes read-only natives unless excluded. Get keeps inventory complete; edit rejects read-only objects before opening an editor. Remote delete selection excludes them.

### Delete

Callers select objects before invoking the deleter. File selection can resolve complete envelopes to adapter-owned identities before any delete. Objects are checked against supported descriptors and mutation policy, then routed by name with dry-run options. Native read-only objects are skipped; unnamed writable server-derived objects fail before a request for that file.

The deleter does not call `IsManaged()`: callers apply manager exclusion. Dry-run behavior follows the [operation policies](#adapter-owned-operation-policies).

### Server-derived native names

The [native identity policy](../../internal/resources/native_identity.go) opts kinds into logical identity matching independently of API version. For these kinds, `metadata.name` is an opaque server address and `spec` supplies the logical identity; gcx never computes encoded names.

- **Push:** a supplied `metadata.name` is only a lookup hint and is reused only if the destination's logical identity matches. Natural-key lookup rejects ambiguous matches; writable local manifests cannot overwrite read-only destinations; creates strip source server identity and concurrency metadata on a deep copy while keeping destination namespace.
- **Read, edit, and delete:** reads keep externally owned objects; pull can exclude them; mutation paths reject read-only objects before writes. Generic delete still requires the actual `metadata.name` rather than resolving unnamed manifests by logical identity.
- **Dry-run:** follows the [operation policies](#adapter-owned-operation-policies), including when an API ignores `DryRun`.

See the [identity](../../internal/resources/native_identity_test.go), [HTTP push](../../internal/resources/remote/native_push_test.go), [read-only](../../internal/resources/remote/native_readonly_test.go), [delete identity](../../internal/resources/remote/native_delete_name_test.go), and [dry-run tests](../../internal/resources/remote/native_dryrun_test.go).

## Ordering, concurrency, and source tracking

### Folder dependencies

Push must preserve folders first, then non-folders. Parent-before-child levels run sequentially, with concurrency within levels. Parents outside the batch must already exist. Cycles fail before folder writes. An unordered batch would race children and dashboards against their parents.

### Concurrency limits

Limits belong where work is scheduled, independently of HTTP rate limiting. File decoding, fetching remote objects, and applying a batch each bound their own work. Push schedules one folder level at a time before scheduling the remaining objects. A provider can supply its own multi-reader when its API supports batch reads.

[`Puller.Pull`](../../internal/resources/remote/puller.go) and [`NamespacedClient.GetMultiple`](../../internal/resources/dynamic/namespaced_client.go) both use `errgroup.SetLimit`. Multiple-name filters schedule bounded nested groups; the outer limit is not a process-wide request cap. `Resources.ForEachConcurrently` supplies push/delete scheduling. With stop-on-error, a returned worker error cancels the group context. Otherwise operations record errors and continue where permitted. Invocation cancellation must still propagate.

### Results and partial failure

[`OperationSummary`](../../internal/resources/remote/summary.go) uses atomic counters and locked result collections. Inspect error and summary: recorded failures need not return errors when continuing. Skips carry reasons, including read-only, unavailable, not listable, and not server-verified. Mutation failures can include source paths. Requested/returned success identities are opt-in, contain no bodies, and require a real successful write with a returned identity.

### Local files and codecs

[`FSReader`](../../internal/resources/local/reader.go) walks paths, schedules bounded reads, and records source paths/formats. Extensions select JSON or YAML (`.json`, `.yaml`, `.yml`), without content sniffing. Each file represents one resource; multi-document YAML reads only the first and warns. Error listeners receive read and identity diagnostics.

[`FSWriter`](../../internal/resources/local/writer.go) writes sequentially with one selected encoder. Files and directories are created through `os.Root`, and each file is written to a temporary file then renamed into place, so links below the output root cannot redirect writes outside it. In parent directories, relative links that stay inside the root still work and absolute links are refused; a link at the file itself is replaced by a regular file, never written through, keeping the mode of an in-root link target, and read-only files are refused. The selected root itself may be a symlink. The default pull layout is `{plural}.{version}.{group}/{name}.{ext}` under the output directory, using descriptor plurals passed to `GroupResourcesByKind` by [pull](../../cmd/gcx/resources/pull.go). Source format does not override the pull encoder. [Codecs](../../internal/format/codec.go) share JSON marshaling hooks. Source format supports save-back; push does not rewrite files. See [title-based filenames](../sources/resources/manage-resources.md#name-pulled-files-by-title) for title selection and collision handling.

### Local preview and save-back

[`dev serve`](../../cmd/gcx/resources/serve.go) pairs local file reading and watching with the [preview server](../../internal/server/server.go). Dashboard reads serve local specs, and saves replace `SourcePath()` in source format the same way, following a symlink at that path (objects without a source path cannot be saved back).

The preview proxy uses the selected REST transport (Token, Basic, and mTLS; OAuth is rejected until rotating-token persistence is wired through a source-aware config handle) and strips browser authorization and `Origin` headers. All routes validate the request Host, reject cross-site and same-site `Sec-Fetch-Site` values other than query-free page navigations to the preview itself, and require browser `Origin` headers to match the request scheme, host and port before credentials are used; wildcard binds accept localhost and literal IP hosts. Responses set `frame-ancestors 'self'`. These checks assume a loopback bind; `gcx dev serve` warns at startup when `--address` is not loopback. See [transport boundaries](config-and-clients.md) before changing proxy authentication.
